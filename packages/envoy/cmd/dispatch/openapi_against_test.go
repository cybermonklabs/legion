package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app"
)

// TestTheComparisonWithABaseDocumentExitsAsItFound runs the command on this build's own documents.
func TestTheComparisonWithABaseDocumentExitsAsItFound(t *testing.T) {
	t.Parallel()
	files, err := app.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	write := func(name string, document []byte) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, document, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	v1, v2 := write("v1.json", files[0].Bytes), write("v2.json", files[1].Bytes)
	const id = `"operationId": "getApiV2IssuesByKey"`
	if bytes.Count(files[1].Bytes, []byte(id)) != 1 {
		t.Fatalf("the /api/v2 document does not hold %s once", id)
	}
	renamed := write("renamed.json", bytes.Replace(files[1].Bytes, []byte(id), []byte(`"operationId": "readIssue"`), 1))
	broken := write("broken.json", []byte("{"))
	const named = `GET /api/v2/issues/{key} at /operationId: `
	for _, test := range []struct {
		why  string
		args []string
		exit int
		says string
	}{
		{"this build's /api/v1", []string{"--against", v1}, 0, "No difference from " + v1},
		{"this build's /api/v2", []string{"--against", v2}, 0, "No difference from " + v2},
		{"two files that are the same", []string{"--against", v2, v2}, 0, "No difference from " + v2},
		{"a base with another ID", []string{"--against", renamed}, 1, named + `"readIssue" against "getApiV2IssuesByKey"`},
		{"a head with another ID", []string{"--against", v2, renamed}, 1, named + `"getApiV2IssuesByKey" against "readIssue"`},
		{"a base that is no document", []string{"--against", broken}, 2, "the base document: "},
		{"a head that is no document", []string{"--against", v2, broken}, 2, "the head document: "},
		{"a base that is not there", []string{"--against", filepath.Join(directory, "none.json")}, 2, "none.json"},
		{"documents of two versions", []string{"--against", v1, v2}, 2, "states version 1 of the API, and the head document version 2"},
		{"three files", []string{"--against", v2, v2, v2}, 2, "at most the head document"},
		{"another flag", []string{"--version", "2", "--against", v2}, 2, "no other flag"},
	} {
		var stdout, stderr bytes.Buffer
		if exit := writeOpenAPIDocument(test.args, &stdout, &stderr); exit != test.exit || !strings.Contains(stdout.String()+stderr.String(), test.says) {
			t.Errorf("%s: exit %d, want %d, and it says\n%s%s\nwant %q in it", test.why, exit, test.exit, stdout.String(), stderr.String(), test.says)
		}
	}
}
