package githubbody_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/githubbody"
)

// A CI copy holds the members its event's shape names, each as the body sent it, in the body's
// order: a number as written, a string with its escapes, a member a body names twice twice, an
// object or an array where the shape reads a scalar as an empty one, and an item of a listed pull
// request as an empty object. It drops every other member, at any depth, a member named in another
// letter case among them. Mutant: a duplicate member written once (the second action), which the
// want string fails.
func TestACICopyHoldsTheMembersItsShapeNamesAsSent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ event, body, want string }{
		{"check_run",
			`{"zen":"x","action":"created","action":"completed","check_run":{"id":12345678901234567890,"ID":7,"name":"a\u00e9","head_sha":"abc","status":null,` +
				`"output":{"title":"t","text":"dropped","annotations_count":3},"app":{"id":1,"slug":"s","owner":{"login":"o"}},` +
				`"check_suite":{"id":2,"created_at":"2026-01-02T03:04:05Z","head_sha":"x"},"pull_requests":[{"number":1}],"started_at":5,` +
				`"conclusion":{"a":1},"html_url":["x"]},"repository":{"id":9,"full_name":"o/r","private":false},"sender":{"login":"s"}}`,
			`{"action":"created","action":"completed","check_run":{"id":12345678901234567890,"name":"a\u00e9","head_sha":"abc","status":null,` +
				`"output":{"title":"t"},"app":{"id":1,"slug":"s"},"check_suite":{"id":2,"created_at":"2026-01-02T03:04:05Z"},"started_at":5,` +
				`"conclusion":{},"html_url":[]},"repository":{"id":9,"full_name":"o/r"}}`},
		{"check_suite",
			`{"action":"completed","check_suite":{"id":3,"head_branch":null,"pull_requests":[{"number":1,"head":{"sha":"x"}},5,"x"],"before":"b","app":"none"},` +
				`"repository":{"id":9,"full_name":"o/r","default_branch":"main"}}`,
			`{"action":"completed","check_suite":{"id":3,"head_branch":null,"pull_requests":[{},5,"x"],"app":"none"},"repository":{"id":9,"full_name":"o/r"}}`},
		{"workflow_job",
			`{"action":"queued","workflow_job":{"id":1,"run_id":2,"steps":[{"name":"s"}],"labels":["x"]},"repository":{"id":9,"full_name":"o/r"}}`,
			`{"action":"queued","workflow_job":{"id":1,"run_id":2},"repository":{"full_name":"o/r"}}`},
		{"workflow_run",
			`{"action":"requested","workflow_run":{"id":1,"path":".github/workflows/ci.yaml","head_commit":{"id":"x"}},"workflow":{"id":3},` +
				`"repository":{"full_name":"o/r","default_branch":"main","id":9}}`,
			`{"action":"requested","workflow_run":{"id":1,"path":".github/workflows/ci.yaml"},"repository":{"full_name":"o/r","default_branch":"main"}}`},
		{"status",
			`{"id":1.5e3,"sha":"s","name":"o/r","state":"failure","commit":{"sha":"s"},"branches":[],"repository":{"id":"7","full_name":"o/r","name":"r",` +
				`"owner":{"login":"o","id":3}}}`,
			`{"id":1.5e3,"sha":"s","state":"failure","repository":{"id":"7","full_name":"o/r","name":"r","owner":{"login":"o"}}}`},
		{"merge_group",
			`{"action":"checks_requested","merge_group":{"head_sha":"s"},"repository":{"id":9,"full_name":"o/r"}}`,
			`{"action":"checks_requested","repository":{"full_name":"o/r"}}`},
		{"pull_request",
			`{"action":"enqueued","number":1,"pull_request":{"id":2},"repository":{"id":9,"full_name":"o/r"}}`,
			`{"action":"enqueued","repository":{"full_name":"o/r"}}`},
	} {
		got, err := githubbody.ProjectCICopy(row.event, []byte(row.body))
		if err != nil || got != row.want {
			t.Errorf("the %s copy = %s, %v; want %s", row.event, got, err, row.want)
		}
	}
	for _, event := range []string{"push", "pull_request_review", "issues", ""} {
		if got, err := githubbody.ProjectCICopy(event, []byte(`{"action":"opened"}`)); !errors.Is(err, githubbody.ErrNoCICopyShape) {
			t.Errorf("the %q copy = %q, %v; want ErrNoCICopyShape", event, got, err)
		}
	}
}

// A check run's output title and summary are each cut to their shortest head that holds 2,000
// characters other than U+0000, which is all the intake keeps of them; a text that needs no cut, a
// text of exactly 2,000 such characters and a member that is no string are kept as sent. Mutant:
// U+0000 counted as a character, which the title that starts with three fails.
func TestACICopyCutsACheckRunsOutputToWhatTheIntakeKeeps(t *testing.T) {
	t.Parallel()
	const runes = 2000
	long := strings.Repeat("\x00", 3) + strings.Repeat("é", runes+5)
	for _, row := range []struct {
		name, title string
		want        string
	}{
		{"longer, with U+0000", long, strings.Repeat("\x00", 3) + strings.Repeat("é", runes)},
		{"exactly the characters kept", strings.Repeat("ab", runes/2), strings.Repeat("ab", runes/2)},
		{"one character more", strings.Repeat("x", runes+1), strings.Repeat("x", runes)},
		{"U+0000 between", strings.Repeat("a\x00", runes+1), strings.Repeat("a\x00", runes-1) + "a"},
	} {
		title, err := json.Marshal(row.title)
		if err != nil {
			t.Fatal(err)
		}
		body := `{"action":"completed","check_run":{"id":1,"output":{"title":` + string(title) + `,"summary":` + string(title) + `}}}`
		var copied struct {
			CheckRun struct {
				Output struct{ Title, Summary string } `json:"output"`
			} `json:"check_run"`
		}
		got, err := githubbody.ProjectCICopy("check_run", []byte(body))
		if err != nil || json.Unmarshal([]byte(got), &copied) != nil {
			t.Fatalf("%s: the copy %q, %v", row.name, got, err)
		}
		if output := copied.CheckRun.Output; output.Title != row.want || output.Summary != row.want {
			t.Errorf("%s: the copy holds an output of %d and %d bytes, want %d", row.name, len(output.Title), len(output.Summary), len(row.want))
		}
	}
	for _, kept := range []string{`"t\u00e9"`, `7`, `null`, `{}`} {
		body := `{"check_run":{"output":{"title":` + kept + `}}}`
		if got, err := githubbody.ProjectCICopy("check_run", []byte(body)); err != nil || got != body {
			t.Errorf("the copy of %s = %s, %v; want it as sent", body, got, err)
		}
	}
}

func TestACutCheckRunOutputKeepsItsJSONSpelling(t *testing.T) {
	t.Parallel()
	const escaped = `\u0000<\u003E\"\/\n\\é\uD83d\uDE00`
	for _, row := range []struct {
		name   string
		prefix string
	}{
		{"mixed escapes and a surrogate pair at the cut", strings.Repeat("x", 1992) + escaped},
		{"unpaired high surrogate at the cut", strings.Repeat("x", 1999) + `\uD800`},
		{"unpaired low surrogate at the cut", strings.Repeat("x", 1999) + `\udc00`},
		{"invalid UTF-8 at the cut", strings.Repeat("x", 1999) + "\xff"},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := `{"check_run":{"output":{"summary":"` + row.prefix
			got, err := githubbody.ProjectCICopy("check_run", []byte(start+`z"}}}`))
			if err != nil || got != start+`"}}}` {
				t.Fatalf("the projected summary must keep the first 2,000 non-null characters with their original JSON spelling (got %d bytes, want %d): %v", len(got), len(start+`"}}}`), err)
			}
		})
	}
}

// Member reads a member as absent, null, a value, or a value that is no T, and decoding an object
// that holds one never fails: the reader decides what a member of another type means. A member that
// is an object of Members keeps its own members' errors. Mutant: UnmarshalJSON returning the
// value's error, which fails the decode of the wrong type.
func TestAMemberIsAbsentNullAValueOrOfAnotherType(t *testing.T) {
	t.Parallel()
	type inner struct {
		N githubbody.Member[int64] `json:"n"`
	}
	type shape struct {
		A githubbody.Member[int64] `json:"a"`
		O githubbody.Member[inner] `json:"o"`
	}
	for _, row := range []struct {
		body                 string
		set, null, wrong     bool
		value                int64
		innerSet, innerWrong bool
	}{
		{body: `{}`},
		{body: `{"a":null}`, set: true, null: true},
		{body: `{"a":5}`, set: true, value: 5},
		{body: `{"a":"5"}`, set: true, wrong: true},
		{body: `{"a":1.5,"o":{"n":"x"}}`, set: true, wrong: true, innerSet: true, innerWrong: true},
		{body: `{"A":6,"o":{"n":2}}`, set: true, value: 6, innerSet: true},
	} {
		var got shape
		if err := json.Unmarshal([]byte(row.body), &got); err != nil {
			t.Fatalf("decode %s: %v", row.body, err)
		}
		if got.A.Set != row.set || got.A.Null != row.null || (got.A.Err != nil) != row.wrong || !row.wrong && got.A.Value != row.value {
			t.Errorf("%s: a = %+v", row.body, got.A)
		}
		if got.O.Err != nil || got.O.Value.N.Set != row.innerSet || (got.O.Value.N.Err != nil) != row.innerWrong {
			t.Errorf("%s: o = %+v", row.body, got.O)
		}
	}
}

// ciShapes are the shapes the intake decodes a copy of each event into.
var ciShapes = map[string]func() any{
	"check_run":    func() any { return new(githubbody.CheckRunEvent) },
	"check_suite":  func() any { return new(githubbody.CheckSuiteEvent) },
	"workflow_job": func() any { return new(githubbody.WorkflowJobEvent) },
	"workflow_run": func() any { return new(githubbody.WorkflowRunEvent) },
	"status":       func() any { return new(githubbody.StatusEvent) },
	"merge_group":  func() any { return new(githubbody.RoutedEvent) },
	"pull_request": func() any { return new(githubbody.RoutedEvent) },
}

// The copy of each recorded CI body, and of each body made from one by deleting, nulling or
// retyping a member its shape reads, by naming that member twice or in capitals, or by a check run
// output longer than the intake keeps, decodes into its event's shape as the body does: the same
// members absent, null, of another type (with the same error) or of the same value, but a check run
// output cut as the intake cuts it, and a member named in capitals absent, as the copy subject's
// router reads it. So the intake reads a copy as it reads the body it stands for. Mutant: a
// mistyped object written as null in the copy, which the retyped rows fail.
func TestACICopyDecodesAsItsBodyDoes(t *testing.T) {
	t.Parallel()
	fixtures := map[string][]string{
		"check_run":    {"check_run-completed", "check_run-created", "check_run-rerequested", "legion-check_run-completed", "legion-check_run-completed-output"},
		"check_suite":  {"check_suite-completed", "check_suite-requested", "legion-check_suite-completed"},
		"workflow_job": {"workflow_job-completed", "workflow_job-in_progress", "workflow_job-queued", "workflow_job-waiting", "legion-workflow_job-completed"},
		"workflow_run": {"workflow_run-completed", "workflow_run-requested", "legion-workflow_run-completed"},
		"status":       {"legion-status-failure"},
		"merge_group":  {"merge_group-checks_requested", "legion-merge_group-checks_requested"},
		"pull_request": {"legion-pull_request-enqueued"},
	}
	cases := 0
	for event, names := range fixtures {
		paths := shapePaths(reflect.TypeOf(ciShapes[event]()).Elem(), "")
		for _, name := range names {
			raw, _ := recordedBody(t, name+".json")
			variants := ciVariants(t, raw, paths)
			for variant, body := range variants {
				cases++
				copied, err := githubbody.ProjectCICopy(event, body)
				if err != nil {
					t.Fatalf("%s %s: project: %v", name, variant, err)
				}
				read := body
				if path, ok := strings.CutSuffix(variant, " in capitals"); ok {
					read = variants[path+" deleted"]
				}
				whole, kept := ciShapes[event](), ciShapes[event]()
				if err := json.Unmarshal(read, whole); err != nil {
					t.Fatalf("%s %s: decode the body: %v", name, variant, err)
				}
				if err := json.Unmarshal([]byte(copied), kept); err != nil {
					t.Fatalf("%s %s: decode the copy %s: %v", name, variant, copied, err)
				}
				cutOutput(whole)
				cutOutput(kept)
				if w, k := fmt.Sprintf("%+v", whole), fmt.Sprintf("%+v", kept); w != k {
					t.Errorf("%s %s: the copy decodes as\n%s\nthe body as\n%s", name, variant, k, w)
				}
			}
		}
	}
	if cases < 1000 {
		t.Errorf("only %d bodies were compared", cases)
	}
}

// shapePaths is each member path of shape t below prefix, objects' and leaves' alike.
func shapePaths(t reflect.Type, prefix string) []string {
	var paths []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			continue
		}
		path := strings.TrimPrefix(prefix+"."+name, ".")
		paths = append(paths, path)
		value, ok := f.Type.FieldByName("Value")
		if !ok {
			continue
		}
		if inner := value.Type; inner.Kind() == reflect.Struct && inner.PkgPath() == f.Type.PkgPath() {
			paths = append(paths, shapePaths(inner, path)...)
		}
	}
	return paths
}

// ciVariants are body and the bodies made from it, by name: for each path whose parent object the
// body holds, the member deleted, null, a string, a number, an object, an array, a string with
// U+0000, and named in capitals; each top-level member named again before and after with another
// value; and a check run's output longer than the intake keeps.
func ciVariants(t *testing.T, raw []byte, paths []string) map[string][]byte {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	body := compact.Bytes()
	out := map[string][]byte{"as recorded": body}
	values := map[string]any{"null": nil, "a string": "x", "a number": 7, "an object": map[string]any{"k": 1},
		"an array": []any{1, "a"}, "a string with U+0000": "a\x00é"}
	for _, path := range paths {
		parentPath, key := "", path
		if i := strings.LastIndex(path, "."); i >= 0 {
			parentPath, key = path[:i], path[i+1:]
		}
		edit := func(name string, change func(parent map[string]any)) {
			decoded := decodeNumbers(t, body)
			parent, ok := walk(decoded, parentPath)
			if !ok {
				return
			}
			change(parent)
			encoded, err := json.Marshal(decoded)
			if err != nil {
				t.Fatal(err)
			}
			out[path+" "+name] = encoded
		}
		edit("deleted", func(parent map[string]any) { delete(parent, key) })
		for name, value := range values {
			edit(name, func(parent map[string]any) { parent[key] = value })
		}
		edit("in capitals", func(parent map[string]any) {
			if value, ok := parent[key]; ok {
				delete(parent, key)
				parent[strings.ToUpper(key)] = value
			}
		})
		if parentPath == "" {
			out[path+" named first with another value"] = append([]byte(`{"`+key+`":"other",`), body[1:]...)
			out[path+" named last with another value"] = append(slices.Clone(body[:len(body)-1]), []byte(`,"`+key+`":"other"}`)...)
		}
	}
	if slices.Contains(paths, "check_run.output.summary") {
		for name, output := range map[string]map[string]any{
			"a long title":             {"title": strings.Repeat("\x00", 3) + strings.Repeat("é", 2005), "summary": "s"},
			"a long summary":           {"title": "t", "summary": strings.Repeat("ab\x00", 2000)},
			"a long title and summary": {"title": strings.Repeat("x", 4000), "summary": strings.Repeat("y", 4000)},
			"a title of 1,999 characters and a summary of 2,000": {"title": strings.Repeat("x", 1999), "summary": strings.Repeat("y", 2000)},
		} {
			decoded := decodeNumbers(t, body)
			run, ok := walk(decoded, "check_run")
			if !ok {
				continue
			}
			run["output"] = output
			encoded, err := json.Marshal(decoded)
			if err != nil {
				t.Fatal(err)
			}
			out["check_run.output "+name] = encoded
		}
	}
	return out
}

func decodeNumbers(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// walk is the object at path in v, "" for v itself.
func walk(v map[string]any, path string) (map[string]any, bool) {
	if path == "" {
		return v, true
	}
	at := v
	for _, key := range strings.Split(path, ".") {
		next, ok := at[key].(map[string]any)
		if !ok {
			return nil, false
		}
		at = next
	}
	return at, true
}

// cutOutput cuts a decoded check run's output title and summary as the intake reads them: without
// U+0000, at most 2,000 characters each (cievidence.CutOutput then keeps 2,000 of the two).
func cutOutput(shape any) {
	event, ok := shape.(*githubbody.CheckRunEvent)
	if !ok {
		return
	}
	output := &event.CheckRun.Value.Output.Value
	for _, text := range []*githubbody.Member[githubbody.OutputText]{&output.Title, &output.Summary} {
		cut, kept := strings.ReplaceAll(string(text.Value), "\x00", ""), 0
		for i := range cut {
			if kept == 2000 {
				cut = cut[:i]
				break
			}
			kept++
		}
		text.Value = githubbody.OutputText(cut)
	}
}
