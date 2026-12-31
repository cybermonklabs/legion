//go:build testhooks

package testserver

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func RoundTripRefusals(t *testing.T) []apitest.RoundTripRefusal {
	t.Helper()
	raw, err := os.ReadFile(apitest.TextRefusalsFile)
	if err != nil {
		t.Fatalf("read the text refusals: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var rows []apitest.TextRefusalRow
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("decode %s: %v", apitest.TextRefusalsFile, err)
	}
	refusals := make([]apitest.RoundTripRefusal, 0, len(rows))
	named := make(map[string]apitest.RoundTripRefusal, len(rows))
	for _, row := range rows {
		text, err := apitest.TextRefusalText(row.Text)
		if err != nil {
			t.Fatalf("%s: the text of %q: %v", apitest.TextRefusalsFile, row.Name, err)
		}
		if _, ok := named[row.Name]; ok {
			t.Fatalf("%s names two rows %q", apitest.TextRefusalsFile, row.Name)
		}
		for _, way := range row.Sent {
			if way != "inline" && way != "file" {
				t.Fatalf(`%s gives %q the way %q in sent, want "inline" or "file"`, apitest.TextRefusalsFile, row.Name, way)
			}
		}
		for _, way := range row.Command {
			if way != "inline" {
				t.Fatalf(`%s gives %q the way %q in command, want "inline"`, apitest.TextRefusalsFile, row.Name, way)
			}
		}
		if row.Scope != apitest.UploadScope && row.Scope != apitest.NewDocumentScope {
			t.Fatalf(`%s gives %q the scope %q, want %q or %q`, apitest.TextRefusalsFile, row.Name, row.Scope, apitest.UploadScope, apitest.NewDocumentScope)
		}
		refusal := apitest.RoundTripRefusal{
			Name: row.Name, Text: text, Sent: row.Sent, Status: row.Status, Code: row.Code, Words: row.Words, Scope: row.Scope,
			Replaced: apitest.RoundTripReplaced{
				Status: row.Replaced.Status, Code: row.Replaced.Code, Words: row.Replaced.Words, Rendering: row.Replaced.Rendering,
			},
		}
		refusals = append(refusals, refusal)
		named[row.Name] = refusal
	}
	rowNamed := func(name string) apitest.RoundTripRefusal {
		t.Helper()
		refusal, ok := named[name]
		if !ok {
			t.Fatalf("%s holds no row named %q", apitest.TextRefusalsFile, name)
		}
		return refusal
	}

	pastBytesRows := []string{"text past the bytes one document holds", "a file past the bytes one document holds holding a byte that is not UTF-8"}
	for _, name := range pastBytesRows {
		if pastBytes := rowNamed(name).Text; len(pastBytes) <= core.MaxDocumentMarkdownBytesForTest {
			t.Fatalf("%q is %d bytes, want more than a document's %d", name, len(pastBytes), core.MaxDocumentMarkdownBytesForTest)
		}
	}
	unended := rowNamed("text at the bytes whose rendering adds a final line feed").Text
	if len(unended) != core.MaxDocumentMarkdownBytesForTest || strings.HasSuffix(unended, "\n") {
		t.Fatalf("the text is %d bytes, want a document's %d with no final line feed", len(unended), core.MaxDocumentMarkdownBytesForTest)
	}
	if escaped := rowNamed("text whose rendering escapes 1,100 backticks past the bytes").Text; len(escaped) != core.MaxDocumentMarkdownBytesForTest-1_000 {
		t.Fatalf("the text is %d bytes, want a thousand short of a document's %d", len(escaped), core.MaxDocumentMarkdownBytesForTest)
	}
	if blank := rowNamed("text strings.TrimSpace empties, past the elements one write may make").Text; strings.TrimSpace(blank) != "" {
		t.Fatal("the no-break space paragraphs are not blank to strings.TrimSpace")
	}

	return refusals
}
