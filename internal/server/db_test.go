package server

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sherifhamad/shixo-msn/internal/proto"
)

func TestListSearch(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i, it := range []proto.Item{
		{ID: "a", Kind: proto.KindText, Source: "mac", Text: "kubectl get PODS"},
		{ID: "b", Kind: proto.KindText, Source: "mac", Title: "Pods cheat sheet", Text: "100% _done_"},
		{ID: "c", Kind: proto.KindFile, Source: "web", Filename: "notes.txt"},
	} {
		it.CreatedAt = time.UnixMilli(int64(i + 1))
		if err := db.Insert(it, ""); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]string{
		"":      "cba", // no filter, newest first
		"pods":  "ba",  // text + title, case-insensitive
		"NOTES": "c",   // filename
		"web":   "c",   // source
		"%":     "b",   // literal, not a wildcard
		"_d":    "b",
		"nope":  "",
	} {
		items, err := db.List(200, q)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, it := range items {
			got += it.ID
		}
		if got != want {
			t.Errorf("q=%q: got %q, want %q", q, got, want)
		}
	}
}
