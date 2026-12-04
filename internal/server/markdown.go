package server

import (
	"bytes"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// GFM: tables, task lists, strikethrough, autolinks. Raw HTML in the source is
// dropped (goldmark's default, no html.WithUnsafe), so a paste can't inject script.
var md = goldmark.New(goldmark.WithExtensions(extension.GFM))

func renderMarkdown(src string) (string, error) {
	var buf bytes.Buffer
	err := md.Convert([]byte(src), &buf)
	return buf.String(), err
}
