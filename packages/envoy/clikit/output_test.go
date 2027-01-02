package clikit_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
)

func TestOutputWrite(t *testing.T) {
	object := []byte("{\"id\": \"a\",  \"name\": \"Ann\", \"owner\": {\"session\": \"s/1\"}, \"n\": 1.50}\n")
	list := []byte(`[{"id":"a","name":"Ann"},{"id":"b","name":null}]`)
	envelope := []byte(`{"items":[{"id":"a","name":"Ann"},{"id":"b"}],"total":2}`)
	for _, tc := range []struct {
		name string
		out  clikit.Output
		kind clikit.Kind
		body []byte
		want string
	}{
		{"json passes bytes through", clikit.Output{JSON: true}, clikit.Resource, object, string(object)},
		{"json list passes bytes through", clikit.Output{JSON: true}, clikit.List, list, string(list)},
		{"text is the command's own", clikit.Output{}, clikit.Resource, object, "text form\n"},
		{"one field in text is the bare value", clikit.Output{Fields: "name"}, clikit.Resource, object, "Ann\n"},
		{"several fields in text are named", clikit.Output{Fields: "id,name"}, clikit.Resource, object, "id: a\nname: Ann\n"},
		{"a number keeps its form", clikit.Output{Fields: "n"}, clikit.Resource, object, "1.50\n"},
		{"a pointer reads a nested member", clikit.Output{Fields: "/owner/session"}, clikit.Resource, object, "s/1\n"},
		{"fields in JSON project the object", clikit.Output{JSON: true, Fields: "id,/owner/session"}, clikit.Resource, object, `{"/owner/session":"s/1","id":"a"}` + "\n"},
		{"fields apply to each item of a list", clikit.Output{JSON: true, Fields: "id"}, clikit.List, list, `[{"id":"a"},{"id":"b"}]` + "\n"},
		{"a missing value is null", clikit.Output{JSON: true, Fields: "name"}, clikit.List, list, `[{"name":"Ann"},{"name":null}]` + "\n"},
		{"an envelope keeps its other members", clikit.Output{JSON: true, Fields: "id"}, clikit.List, envelope, `{"items":[{"id":"a"},{"id":"b"}],"total":2}` + "\n"},
		{"list text prints each item", clikit.Output{Fields: "id"}, clikit.List, list, "a\nb\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got strings.Builder
			if err := tc.out.Write(&got, tc.kind, tc.body, "text form\n"); err != nil {
				t.Fatal(err)
			}
			if got.String() != tc.want {
				t.Fatalf("Write = %q, want %q", got.String(), tc.want)
			}
		})
	}
}

func TestValidateFields(t *testing.T) {
	schema := []string{"id", "name", "/owner/session", "a/b", "tags", "/tags/-", "/owners/-/session"}
	for _, selection := range []string{"", "id", "id,name", "/id", "/owner/session", "/a~1b", "/tags", "/tags/0", "/tags/12", "/owners/3/session", "id,/tags/0,/owners/0/session"} {
		if err := clikit.ValidateFields(selection, schema); err != nil {
			t.Errorf("ValidateFields(%q) = %v", selection, err)
		}
	}
	for _, selection := range []string{"absent", "id,absent", "/owner", "/owner/other", "/id/extra", "/a~2b", "ID", "/tags/-", "/tags/01", "/tags/-1", "/tags/x", "/tags/0/x", "/owners", "/owners/0", "/owners/0/other", "/owners/-/session", "tags/0", "/name/0"} {
		err := clikit.ValidateFields(selection, schema)
		var refusal *clikit.CommandError
		if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage || !strings.Contains(refusal.Problem.Problems[0], "Available fields: id, name, /owner/session, a/b, tags, /tags/-, /owners/-/session") {
			t.Errorf("ValidateFields(%q) = %v, want a usage refusal listing the schema", selection, err)
		}
	}
}

func TestOutputWriteCutsLongTextOnACappedHost(t *testing.T) {
	text := strings.Repeat("0123456789", 30) + "é" + strings.Repeat("abcdefghij", 20) + "\n"
	capped := func() bool { return true }
	uncapped := func() bool { return false }
	for _, tc := range []struct {
		name   string
		out    clikit.Output
		text   string
		cut    bool
		reason string
	}{
		{"text past the limit on a capped host is cut", clikit.Output{Cut: &clikit.TextCut{Limit: 300, Capped: capped}}, text, true, ""},
		{"text at the limit is whole", clikit.Output{Cut: &clikit.TextCut{Limit: utf8.RuneCountInString(text), Capped: capped}}, text, false, ""},
		{"an uncapped host gets the whole text", clikit.Output{Cut: &clikit.TextCut{Limit: 100, Capped: uncapped}}, text, false, ""},
		{"JSON is never cut", clikit.Output{JSON: true, Cut: &clikit.TextCut{Limit: 10, Capped: capped}}, text, false, ""},
		{"selected fields in text are cut", clikit.Output{Fields: "text", Cut: &clikit.TextCut{Limit: 300, Capped: capped}}, text, true, ""},
		{"a rest that cannot be saved is cut and says why", clikit.Output{Cut: &clikit.TextCut{Limit: 300, Dir: "/dev/null/output", Capped: capped}}, text, true, "could not be saved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.out.Cut != nil && tc.out.Cut.Dir == "" {
				tc.out.Cut.Dir = filepath.Join(t.TempDir(), "output")
			}
			body, err := json.Marshal(map[string]string{"text": tc.text})
			if err != nil {
				t.Fatal(err)
			}
			whole := tc.text
			if tc.out.JSON {
				whole = string(body)
			}
			if tc.out.Fields != "" {
				whole = tc.text + "\n"
			}
			var got strings.Builder
			if err := tc.out.Write(&got, clikit.Resource, body, tc.text); err != nil {
				t.Fatal(err)
			}
			if !tc.cut {
				if got.String() != whole {
					t.Fatalf("Write = %q, want the whole %q", got.String(), whole)
				}
				return
			}
			printed := got.String()
			if n := utf8.RuneCountInString(printed); n > tc.out.Cut.Limit {
				t.Errorf("printed %d characters, more than the limit %d", n, tc.out.Cut.Limit)
			}
			at := strings.LastIndex(printed, "\n[")
			if at < 0 || !strings.HasSuffix(printed, "]\n") || !strings.HasPrefix(whole, printed[:at]) {
				t.Fatalf("printed %q, want a start of the text, then a note line", printed)
			}
			kept, note := printed[:at], strings.TrimSuffix(printed[at+1:], "\n")
			if tc.reason != "" {
				if !strings.Contains(note, tc.reason) {
					t.Errorf("note %q does not say %q", note, tc.reason)
				}
				return
			}
			path := strings.TrimSuffix(note[strings.LastIndex(note, " ")+1:], "]")
			if filepath.Dir(path) != tc.out.Cut.Dir {
				t.Fatalf("note %q names %q, not a file in %s", note, path, tc.out.Cut.Dir)
			}
			rest, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if kept+string(rest) != whole {
				t.Errorf("start %q and file %q do not make the text %q", kept, rest, whole)
			}
			if info, err := os.Stat(tc.out.Cut.Dir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("directory %s: %v, mode %v; want 0700", tc.out.Cut.Dir, err, info.Mode().Perm())
			}
		})
	}
}

func TestTextCutIndexesEachSpill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "output")
	out := clikit.Output{Cut: &clikit.TextCut{Limit: 100, Dir: dir, Capped: func() bool { return true }}}
	texts := []string{strings.Repeat("a", 250), strings.Repeat("é", 180)}
	var files []string
	for _, text := range texts {
		var got strings.Builder
		if err := out.Write(&got, clikit.Resource, nil, text); err != nil {
			t.Fatal(err)
		}
		note := strings.TrimSuffix(got.String(), "]\n")
		files = append(files, note[strings.LastIndex(note, " ")+1:])
	}
	data, err := os.ReadFile(filepath.Join(dir, clikit.SpillIndexName))
	if err != nil {
		t.Fatalf("no spill index: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != len(texts) {
		t.Fatalf("the spill index holds %d lines %q, want one for each of the %d spills", len(lines), lines, len(texts))
	}
	for i, line := range lines {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil || string(raw["v"]) != "1" {
			t.Fatalf("line %d %q has no v field of 1 (%v)", i+1, line, err)
		}
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()
		var entry clikit.SpillIndexLine
		if err := decoder.Decode(&entry); err != nil {
			t.Fatalf("line %d %q is not a SpillIndexLine: %v", i+1, line, err)
		}
		rest, err := os.ReadFile(files[i])
		if err != nil {
			t.Fatal(err)
		}
		if entry.V != clikit.SpillIndexVersion || entry.File != filepath.Base(files[i]) || entry.Limit != 100 || entry.Bytes != len(rest) {
			t.Errorf("line %d = %+v, want version %d, file %s, limit 100 and %d bytes", i+1, entry, clikit.SpillIndexVersion, filepath.Base(files[i]), len(rest))
		}
	}
}
