package hook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const answersTestItem = `{"kind":"message","relation":"sent_you_a_message","id":"m1","at":"2026-12-31T11:57:00.000Z","text":"m1","author":{"kind":"user","id":"person@example.com"},"owner":null,"ref":null,"targeted":false}`

func answersTestValue(t *testing.T, text string) any {
	t.Helper()
	value, err := hookkit.DecodeJS([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func answersTestChange(t *testing.T, changes string) any {
	t.Helper()
	item := answersTestValue(t, answersTestItem).(hookkit.Object)
	for _, change := range answersTestValue(t, changes).(hookkit.Object) {
		var next hookkit.Object
		found := false
		for _, field := range item {
			if field.Key == change.Key {
				found = true
				if change.Value == "<delete>" {
					continue
				}
				field.Value = change.Value
			}
			next = append(next, field)
		}
		if !found && change.Value != "<delete>" {
			next = append(next, change)
		}
		item = next
	}
	return item
}

func TestAnswersRenderItemThrowsAsBun(t *testing.T) {
	for _, c := range []struct {
		changes string
		want    string
	}{
		{`{"author":null}`, "null is not an object (evaluating 'item.author.id')"},
		{`{"author":"<delete>"}`, "undefined is not an object (evaluating 'item.author.id')"},
		{`{"ask":null}`, "null is not an object (evaluating 'item.ask.question')"},
		{`{"ask":{"question":5}}`, `text.replace is not a function. (In 'text.replace(/\s+/g, " ")', 'text.replace' is undefined)`},
		{`{"owner":"<delete>"}`, "Cannot destructure property 'issue' from null or undefined value"},
		{`{"owner":{"issue":null}}`, "null is not an object (evaluating 'issue.key')"},
		{`{"kind":"answer","selected":"abc"}`, `selected.join is not a function. (In 'selected.join(", ")', 'selected.join' is undefined)`},
		{`{"deleted_at":"2026-12-31T11:59:00.000Z","deleted_by":{"kind":"session","id":"s1","service":5}}`, `subject.split is not a function. (In 'subject.split(":")', 'subject.split' is undefined)`},
		{`{"command_outcome":null}`, "null is not an object (evaluating 'item.command_outcome.replaceAll')"},
		{`{"command_outcome":5}`, `item.command_outcome.replaceAll is not a function. (In 'item.command_outcome.replaceAll("_", " ")', 'item.command_outcome.replaceAll' is undefined)`},
		{`{"command_outcome":"ran","text":5}`, `item.text.replace is not a function. (In 'item.text.replace(/^/gm, "    ")', 'item.text.replace' is undefined)`},
		{`{"command_outcome":"ran","text":"<delete>"}`, "undefined is not an object (evaluating 'item.text.replace')"},
		{`{"id":{"toString":1}}`, "No default value"},
	} {
		t.Run(c.changes, func(t *testing.T) {
			_, err := answersRenderItem(answersTestChange(t, c.changes), nil)
			if err == nil {
				t.Fatalf("no error, want %q", c.want)
			}
			if got := hookkit.MessageFor(err); got != c.want {
				t.Fatalf("error\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestAnswersRenderItemCoercesAsBun(t *testing.T) {
	text, err := answersRenderItem(answersTestChange(t, `{"relation":["mentioned_you"],"kind":"answer","selected":[["a","b"],"","c"]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mentioned you", "Selected: a,b, , c"} {
		if !strings.Contains(text, want) {
			t.Errorf("render %q lacks %q", text, want)
		}
	}
}

func TestAnswersWindowAndIdentityThrowAsBun(t *testing.T) {
	if _, err := answersInWindow([]any{nil}, 0); err == nil || hookkit.MessageFor(err) != "null is not an object (evaluating 'item.at')" {
		t.Errorf("a null item: error %v", err)
	}
	if _, err := answerIdentityKey(hookkit.Undefined); err == nil || hookkit.MessageFor(err) != "Cannot destructure property 'kind' from null or undefined value" {
		t.Errorf("an undefined identity: error %v", err)
	}
}

func TestAnswersAfterTakesPrintsLinesInBunsOrder(t *testing.T) {
	for _, c := range []struct {
		name    string
		pending bool
		want    []string
	}{
		{name: "takes-order-marker-fail: a fresh list exits before the turns file tells", want: []string{"takes"}},
		{name: "takes-order-after-settle: the settle wait lets the turns file tell after the takes line", pending: true, want: []string{"takes", "turns"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			data, config := t.TempDir(), t.TempDir()
			run := answersTestRun(t, map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": config})
			if err := os.MkdirAll(filepath.Join(takesMarkersDirectory(data, answersTestSession), "t1.taken"), 0o700); err != nil {
				t.Fatal(err)
			}
			takesTestWrite(t, takesTurnsFile(data, answersTestSession), "not JSON", 0o600)
			item := answersTestChange(t, `{"id":"t1","targeted":true}`)
			read := answersRead{pending: c.pending, snapshot: &answersSnapshot{
				items:   []any{item},
				options: answersOptions{object: hookkit.Object{{Key: "now", Value: 1798718400000.0}, {Key: "total", Value: 1.0}}},
				shown:   []any{hookkit.Object{{Key: "kind", Value: "message"}, {Key: "id", Value: "t1"}}},
			}}
			after := answersAfterTakes(run, read, answersTestSession)
			if after.err != nil {
				t.Fatal(after.err)
			}
			lines := map[string]string{
				"takes": "envoy: could not read message takes; targeted messages without a final command outcome left out — the take marker " + filepath.Join(takesMarkersDirectory(data, answersTestSession), "t1.taken") + " cannot be read\n",
				"turns": "envoy: " + takesTurnsFile(data, answersTestSession) + " is damaged, so it counts as missing — JSON Parse error: Unexpected identifier \"not\"\n",
			}
			want := ""
			for _, key := range c.want {
				want += lines[key]
			}
			if got := run.Process.Stderr.(*strings.Builder).String(); got != want {
				t.Fatalf("stderr\n got %q\nwant %q", got, want)
			}
		})
	}
}
