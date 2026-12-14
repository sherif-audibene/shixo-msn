// Command shixo-cli is a terminal client for the same paste server the GUI
// talks to. Reads the GUI's config at ~/.clip/config.toml (or env vars).
package main

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/sherifhamad/shixo-msn/internal/client"
	"github.com/sherifhamad/shixo-msn/internal/proto"
)

// terminalWidth returns the current terminal width in columns, or 0 if stdout
// isn't a tty (piped to a file, etc). Width 0 disables the auto-fit shrink.
func terminalWidth() int {
	w, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w <= 0 {
		return 0
	}
	return w
}

// effectiveTermWidth honors an explicit override; falls back to detection.
func effectiveTermWidth(override int) int {
	if override > 0 {
		return override
	}
	return terminalWidth()
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	api, err := newAPI()
	if err != nil && cmd != "help" && cmd != "-h" && cmd != "--help" {
		fail(err)
	}
	switch cmd {
	case "send":
		runSend(api, args)
	case "list", "ls":
		runList(api, args)
	case "get", "cat":
		runGet(api, args)
	case "rm", "del", "delete":
		runRm(api, args)
	case "copy", "cp":
		runCopy(api, args)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `shixo-cli — terminal client for the shixo paste server

Usage:
  shixo-cli send [-t TITLE] [-d FOLDER] [TEXT]      # text from arg or stdin
  shixo-cli send -f PATH [-t TITLE] [-d FOLDER]     # file upload
  shixo-cli list [-n N] [-d FOLDER] [-f COLS] [-w WIDTH] [-l]   # -l = long format
  shixo-cli get ID [-o PATH]                        # text → stdout, file → ./name or PATH
  shixo-cli copy ID                                 # copy a text item to the system clipboard
  shixo-cli rm ID                                   # delete an item

Columns for -f: id, when, kind, source, folder, title, preview, text,
                filename, size, sha256, mime

Config: reads ~/.clip/config.toml (shared with the GUI).
Override with SHIXO_URL and SHIXO_TOKEN.
`)
}

func newAPI() (*client.API, error) {
	cfg := client.Config{
		ServerURL: os.Getenv("SHIXO_URL"),
		Token:     os.Getenv("SHIXO_TOKEN"),
		Source:    os.Getenv("SHIXO_SOURCE"),
	}
	if cfg.ServerURL == "" || cfg.Token == "" {
		path, err := client.DefaultPath()
		if err != nil {
			return nil, err
		}
		loaded, err := client.Load(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w (or set SHIXO_URL + SHIXO_TOKEN)", path, err)
		}
		cfg = loaded
	}
	if cfg.Source == "" {
		h, _ := os.Hostname()
		cfg.Source = h
	}
	return client.NewAPI(cfg), nil
}

func runSend(api *client.API, args []string) {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	title := fs.String("t", "", "title (optional)")
	folder := fs.String("d", "", "folder (optional)")
	file := fs.String("f", "", "file to upload (omit for text)")
	_ = fs.Parse(args)

	ctx := context.Background()

	if *file != "" {
		it, err := api.PushFile(ctx, *title, *folder, *file, progressBar(filepath.Base(*file)))
		fmt.Fprintln(os.Stderr) // newline after progress
		if err != nil {
			fail(err)
		}
		fmt.Println(it.ID)
		return
	}

	var text string
	if rest := fs.Args(); len(rest) > 0 {
		text = strings.Join(rest, " ")
	} else {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			fail(err)
		}
		text = string(b)
	}
	if text == "" {
		fail(fmt.Errorf("nothing to send (pass text as args or pipe via stdin, or use -f for files)"))
	}
	it, err := api.PushText(ctx, *title, *folder, text)
	if err != nil {
		fail(err)
	}
	fmt.Println(it.ID)
}

// listColumns maps a column name to its header and a renderer. Order in the
// output is whatever the user passes to -f; the keys here are the allowed set.
var listColumns = map[string]struct {
	header string
	render func(proto.Item) string
}{
	"id":       {"ID", func(it proto.Item) string { return it.ID }},
	"when":     {"WHEN", func(it proto.Item) string { return it.CreatedAt.Local().Format("2006-01-02 15:04") }},
	"kind":     {"KIND", func(it proto.Item) string { return string(it.Kind) }},
	"source":   {"SOURCE", func(it proto.Item) string { return it.Source }},
	"folder":   {"FOLDER", func(it proto.Item) string { return dash(it.Folder) }},
	"title":    {"TITLE", func(it proto.Item) string { return dash(it.Title) }},
	"preview":  {"TITLE / PREVIEW", preview},
	"text":     {"TEXT", func(it proto.Item) string { return oneLine(it.Text) }},
	"filename": {"FILENAME", func(it proto.Item) string { return dash(it.Filename) }},
	"size":     {"SIZE", func(it proto.Item) string { return humanSize(it.Size) }},
	"sha256":   {"SHA256", func(it proto.Item) string { return it.SHA256 }},
	"mime":     {"MIME", func(it proto.Item) string { return dash(it.MIME) }},
}

func runList(api *client.API, args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	limit := fs.Int("n", 20, "max items to show (0 = all)")
	folder := fs.String("d", "", "filter by folder")
	query := fs.String("q", "", "search title, folder, filename, source and text (server-side, reaches old items)")
	fieldsCSV := fs.String("f", "id,when,kind,source,folder,preview",
		"comma-separated columns: id,when,kind,source,folder,title,preview,text,filename,size,sha256,mime")
	maxWidth := fs.Int("w", 60, "max width per cell (0 = no per-cell cap)")
	termWidthOverride := fs.Int("W", 0, "override total terminal width for auto-fit (0 = detect)")
	long := fs.Bool("l", false, "long format: one field per line, full text preserved (use with text-heavy columns)")
	_ = fs.Parse(args)

	cols := strings.Split(*fieldsCSV, ",")
	for i, c := range cols {
		cols[i] = strings.ToLower(strings.TrimSpace(c))
		if _, ok := listColumns[cols[i]]; !ok {
			fail(fmt.Errorf("unknown field %q (allowed: id,when,kind,source,folder,title,preview,text,filename,size,sha256,mime)", cols[i]))
		}
	}

	items, err := api.Search(context.Background(), *query)
	if err != nil {
		fail(err)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })

	if *long {
		shown := 0
		for _, it := range items {
			if *folder != "" && !strings.EqualFold(it.Folder, *folder) {
				continue
			}
			if shown > 0 {
				fmt.Println()
			}
			rows := make([][]string, 0, len(cols))
			for _, c := range cols {
				rows = append(rows, []string{listColumns[c].header, longValue(it, c)})
			}
			renderTable(os.Stdout, nil, rows, *maxWidth, effectiveTermWidth(*termWidthOverride))
			shown++
			if *limit > 0 && shown >= *limit {
				break
			}
		}
		return
	}

	headers := make([]string, len(cols))
	for i, c := range cols {
		headers[i] = listColumns[c].header
	}
	rows := make([][]string, 0, len(items))
	shown := 0
	for _, it := range items {
		if *folder != "" && !strings.EqualFold(it.Folder, *folder) {
			continue
		}
		row := make([]string, len(cols))
		for i, c := range cols {
			row[i] = listColumns[c].render(it)
		}
		rows = append(rows, row)
		shown++
		if *limit > 0 && shown >= *limit {
			break
		}
	}
	renderTable(os.Stdout, headers, rows, *maxWidth, effectiveTermWidth(*termWidthOverride))
}

// wrapCell splits a cell into lines: honors hard \n, then wraps each segment
// at width (rune-count). width <= 0 disables wrapping.
func wrapCell(s string, width int) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if width <= 0 {
			out = append(out, line)
			continue
		}
		r := []rune(line)
		if len(r) == 0 {
			out = append(out, "")
			continue
		}
		for len(r) > width {
			out = append(out, string(r[:width]))
			r = r[width:]
		}
		out = append(out, string(r))
	}
	return out
}

// renderTable prints a Unicode box-drawing table. Cells wider than the
// column's allowance (or containing \n) wrap into multiple lines. If the
// table would overflow termWidth, the widest column is shrunk repeatedly
// until it fits (down to a minimum). A horizontal separator is drawn
// between items when any cell wraps.
// Widths are rune-counted, not display-width — CJK / emoji misalign by one
// cell each. Latin/Arabic render correctly.
// ponytail: rune-width only, swap for go-runewidth if CJK/emoji matter.
func renderTable(out io.Writer, headers []string, rows [][]string, maxWidth, termWidth int) {
	cols := len(headers)
	if cols == 0 && len(rows) > 0 {
		cols = len(rows[0])
	}
	if cols == 0 {
		return
	}

	// Natural width per column = max rune count of any \n-split line, including
	// headers. Cells aren't wrapped yet — that comes after we decide widths.
	natural := make([]int, cols)
	for i, h := range headers {
		natural[i] = utf8.RuneCountInString(h)
	}
	for _, row := range rows {
		for ci := 0; ci < cols; ci++ {
			if ci >= len(row) {
				continue
			}
			for _, line := range strings.Split(row[ci], "\n") {
				if n := utf8.RuneCountInString(line); n > natural[ci] {
					natural[ci] = n
				}
			}
		}
	}

	// Cap each column by the user's -w (when set).
	widths := make([]int, cols)
	for i, n := range natural {
		if maxWidth > 0 && n > maxWidth {
			widths[i] = maxWidth
		} else {
			widths[i] = n
		}
	}

	// Auto-shrink to fit the terminal: borders add 3*cols+1 chars (one " │ "
	// per column, plus the leading "│"). Keep a 4-char floor per column so
	// content stays at least somewhat readable.
	const minColWidth = 4
	tableWidth := func() int {
		t := 3*cols + 1
		for _, w := range widths {
			t += w
		}
		return t
	}
	if termWidth > 0 {
		for tableWidth() > termWidth {
			maxI := -1
			for i, w := range widths {
				if w <= minColWidth {
					continue
				}
				if maxI < 0 || w > widths[maxI] {
					maxI = i
				}
			}
			if maxI < 0 {
				break // every column is at the floor; can't shrink further
			}
			widths[maxI]--
		}
	}

	// Now wrap every cell + header at the final per-column width.
	wrapAll := func(row []string) [][]string {
		out := make([][]string, cols)
		for ci := 0; ci < cols; ci++ {
			var cell string
			if ci < len(row) {
				cell = row[ci]
			}
			out[ci] = wrapCell(cell, widths[ci])
		}
		return out
	}
	headerLines := wrapAll(headers)
	wrapped := make([][][]string, len(rows))
	multi := false
	for ri, r := range rows {
		wrapped[ri] = wrapAll(r)
		for _, lines := range wrapped[ri] {
			if len(lines) > 1 {
				multi = true
			}
		}
	}

	var b strings.Builder
	border := func(l, mid, r string) {
		b.WriteString(l)
		for i, w := range widths {
			b.WriteString(strings.Repeat("─", w+2))
			if i < cols-1 {
				b.WriteString(mid)
			}
		}
		b.WriteString(r + "\n")
	}
	writeLines := func(cellLines [][]string) {
		height := 1
		for _, lines := range cellLines {
			if len(lines) > height {
				height = len(lines)
			}
		}
		for h := 0; h < height; h++ {
			b.WriteString("│")
			for i, w := range widths {
				cell := ""
				if h < len(cellLines[i]) {
					cell = cellLines[i][h]
				}
				pad := w - utf8.RuneCountInString(cell)
				if pad < 0 {
					pad = 0
				}
				b.WriteString(" " + cell + strings.Repeat(" ", pad) + " │")
			}
			b.WriteString("\n")
		}
	}

	border("┌", "┬", "┐")
	if len(headers) > 0 {
		writeLines(headerLines)
		border("├", "┼", "┤")
	}
	for ri, row := range wrapped {
		if multi && ri > 0 {
			border("├", "┼", "┤")
		}
		writeLines(row)
	}
	border("└", "┴", "┘")
	fmt.Fprint(out, b.String())
}

func runGet(api *client.API, args []string) {
	fs := flag.NewFlagSet("get", flag.ExitOnError)
	out := fs.String("o", "", "output path (text: write to file instead of stdout; file: override destination)")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fail(fmt.Errorf("usage: shixo-cli get ID [-o PATH]"))
	}
	id := fs.Arg(0)
	ctx := context.Background()

	// Resolve the item so we know whether it's text or file. List is the only
	// existing endpoint that gives us the metadata without downloading.
	items, err := api.List(ctx)
	if err != nil {
		fail(err)
	}
	var it *proto.Item
	for i := range items {
		if items[i].ID == id || strings.HasPrefix(items[i].ID, id) {
			it = &items[i]
			break
		}
	}
	if it == nil {
		fail(fmt.Errorf("no item with id %q", id))
	}

	if it.Kind == proto.KindText {
		txt, err := api.GetText(ctx, it.ID)
		if err != nil {
			fail(err)
		}
		if *out == "" {
			fmt.Print(txt)
			return
		}
		if err := os.WriteFile(*out, []byte(txt), 0o600); err != nil {
			fail(err)
		}
		return
	}

	dest := *out
	if dest == "" {
		dest = it.Filename
	}
	if err := api.DownloadFile(ctx, it.ID, dest, progressBar(it.Filename)); err != nil {
		fmt.Fprintln(os.Stderr)
		fail(err)
	}
	fmt.Fprintln(os.Stderr)
	fmt.Println(dest)
}

func runCopy(api *client.API, args []string) {
	fs := flag.NewFlagSet("copy", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fail(fmt.Errorf("usage: shixo-cli copy ID"))
	}
	id := fs.Arg(0)
	ctx := context.Background()

	items, err := api.List(ctx)
	if err != nil {
		fail(err)
	}
	var it *proto.Item
	for i := range items {
		if items[i].ID == id || strings.HasPrefix(items[i].ID, id) {
			it = &items[i]
			break
		}
	}
	if it == nil {
		fail(fmt.Errorf("no item with id %q", id))
	}
	if it.Kind != proto.KindText {
		fail(fmt.Errorf("item %s is a file, not text (use `get` to download)", it.ID))
	}
	txt, err := api.GetText(ctx, it.ID)
	if err != nil {
		fail(err)
	}
	if err := writeClipboard(txt); err != nil {
		fail(err)
	}
	fmt.Fprintln(os.Stderr, "copied to clipboard")
}

// writeClipboard pipes s into the OS clipboard helper. Tries native helpers
// first, then falls back to OSC 52 (works over SSH if the terminal supports
// it: iTerm2, kitty, wezterm, tmux with `set -g set-clipboard on`, …).
func writeClipboard(s string) error {
	var candidates [][]string
	switch runtime.GOOS {
	case "darwin":
		candidates = [][]string{{"pbcopy"}}
	case "windows":
		candidates = [][]string{{"clip"}}
	default:
		candidates = [][]string{{"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}}
	}
	var lastErr error
	for _, argv := range candidates {
		if _, err := exec.LookPath(argv[0]); err != nil {
			lastErr = err
			continue
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = strings.NewReader(s)
		if err := cmd.Run(); err != nil {
			lastErr = fmt.Errorf("%s: %w", argv[0], err)
			continue
		}
		return nil
	}
	if err := writeOSC52(s); err == nil {
		return nil
	} else if lastErr == nil {
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no clipboard helper found")
	}
	return lastErr
}

// writeOSC52 sends the OSC 52 clipboard escape to the controlling terminal.
// Goes to /dev/tty so it works even when stdout is piped. Requires terminal
// support; silent no-op otherwise (we can't tell from the sender side).
func writeOSC52(s string) error {
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer tty.Close()
	enc := base64.StdEncoding.EncodeToString([]byte(s))
	_, err = fmt.Fprintf(tty, "\x1b]52;c;%s\x07", enc)
	return err
}

func runRm(api *client.API, args []string) {
	if len(args) < 1 {
		fail(fmt.Errorf("usage: shixo-cli rm ID"))
	}
	if err := api.Delete(context.Background(), args[0]); err != nil {
		fail(err)
	}
}

// longValue returns the raw field value for long-format output: keeps newlines
// in `text` / `preview`, falls back to the tabular renderer for everything else.
func longValue(it proto.Item, col string) string {
	switch col {
	case "text":
		return it.Text
	case "preview":
		if it.Title != "" {
			return it.Title
		}
		if it.Kind == proto.KindText {
			return it.Text
		}
		return fmt.Sprintf("%s (%s)", it.Filename, humanSize(it.Size))
	default:
		return listColumns[col].render(it)
	}
}

func preview(it proto.Item) string {
	if it.Title != "" {
		return it.Title
	}
	if it.Kind == proto.KindText {
		return oneLine(it.Text)
	}
	return fmt.Sprintf("%s (%s)", it.Filename, humanSize(it.Size))
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ⏎ ")
	s = strings.ReplaceAll(s, "\n", " ⏎ ")
	return s
}

// truncate cuts a string to n runes. n <= 0 disables truncation. Rune-based
// (not byte-based) so multi-byte chars like Arabic don't get sliced mid-codepoint.
func truncate(s string, n int) string {
	if n <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func humanSize(n int64) string {
	const k = 1024
	if n < k {
		return fmt.Sprintf("%dB", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	f := float64(n) / k
	i := 0
	for f >= k && i < len(units)-1 {
		f /= k
		i++
	}
	return fmt.Sprintf("%.1f%s", f, units[i])
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// progressBar returns a ProgressFunc that prints a single self-rewriting line
// to stderr. Throttled to avoid flooding the terminal.
func progressBar(name string) client.ProgressFunc {
	var last time.Time
	return func(done, total int64) {
		if time.Since(last) < 100*time.Millisecond && done != total {
			return
		}
		last = time.Now()
		if total > 0 {
			pct := float64(done) / float64(total) * 100
			fmt.Fprintf(os.Stderr, "\r%s  %s / %s  (%5.1f%%)", name, humanSize(done), humanSize(total), pct)
		} else {
			fmt.Fprintf(os.Stderr, "\r%s  %s", name, humanSize(done))
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
