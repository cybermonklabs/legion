package raw

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// An entry keeps the tree it named when the issue entered, and each tree the daemon's lines move
// the issue into later is a fact of its own, at the moment of the first line that names it:
// ACME-1 enters as the root of its own tree at 10:05, its planning is ACME-1's at 10:10, and the
// lines from 11:00 on name ACME-9's tree, where the daemon has moved it.
func TestAnEntryKeepsItsTreeAndEachTreeTheLinesMoveItInto(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T10:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T11:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:05:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status","labels"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.Entry{{At: mustAt(t, "2001-03-05T10:05:00Z"), Tree: "ACME-1", Generation: 1,
		Trees: []window.TreeAt{{At: mustAt(t, "2001-03-05T11:00:00Z"), Tree: "ACME-9"}}}}
	if got := w.Issues["ACME-1"].Timeline.Entries; !reflect.DeepEqual(got, want) {
		t.Errorf("Entries = %+v, want %+v", got, want)
	}
}
