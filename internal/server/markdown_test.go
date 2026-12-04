package server

import (
	"strings"
	"testing"
)

func TestRenderMarkdown(t *testing.T) {
	out, err := renderMarkdown("# Hi\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n<script>alert(1)</script>\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<h1>Hi</h1>", "<table>"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Contains(out, "<script>") {
		t.Errorf("raw html leaked: %s", out)
	}
}
