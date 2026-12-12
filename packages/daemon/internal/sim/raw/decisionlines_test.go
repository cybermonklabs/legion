package raw

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A phase entry's line where the entered task has no pull request, while another task of the issue
// has one, is a fact of the move it names: the move takes the line's task and an entry that names
// no pull request (NoPullRequest), since the frozen builds' mergeForwardOnEntry reads nothing at an
// entry whose task has none, which a move no line pairs with does not establish. The conflict
// rule's line of that phase entry fills nothing: its inputs are the entry's own conflict state,
// which its PhaseEntryConflict line names.
func TestAnEntryLineWithNoPullRequestGivesTheMoveAnEntryOfNoPullRequest(t *testing.T) {
	t.Parallel()
	w, err := Build(writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"workflow: the conflict state at a phase entry","project":"ACME","issue":"ACME-1","tree":"ACME-1","generation":1,"task":"b","phase":"planning","from":"admitted","heldForChildren":false,"line":["planning","implementing","merging"],"place":{"kind":"step","position":1},"treeLingers":false}`,
			`{"time":"2001-03-05T10:00:00.000001Z","level":"INFO","msg":"workflow: the conflict rule was evaluated","site":"phase-entry","project":"ACME","issue":"ACME-1","tree":"ACME-1","generation":1,"task":"a","phase":"planning","heldForChildren":false,"repo":"acme/repo-1","pullRequest":10,"state":"open","head":"1111111111111111111111111111111111111111","base":"main","headChecks":"","checkRuns":[],"statuses":[],"conflictingHead":"1111111111111111111111111111111111111111","line":["implementing","merging"],"treeLingers":false,"why":"none"}`),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(createdLine),
	}), BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	timeline := w.Issues["ACME-1"].Timeline
	want := []window.PhaseMove{{At: mustAt(t, "2001-03-05T10:00:00Z"), From: "admitted", To: "planning", Task: "b",
		RecordedFrom: "admitted", RecordedTo: "planning", Trigger: "gate_opened",
		ConflictEntry: &window.ConflictEntry{Evidence: "native: workflow: the conflict state at a phase entry",
			At: mustAt(t, "2001-03-05T10:00:00Z"), Phase: "planning", NoPullRequest: true}}}
	if !reflect.DeepEqual(timeline.Moves, want) || len(timeline.MergeStateReads) != 0 {
		t.Errorf("moves %+v and reads %+v; want the move into planning of task b with an entry of no pull request, and no read",
			timeline.Moves, timeline.MergeStateReads)
	}
}

// Only the window's project's rank lines that changed its stored state make its rank states: a
// decision taken stands from the moment it was taken to the unread line written after it, that
// unread state to the start of the next daemon process, and that process's start line that found
// no state starts none. A line of another project, and an unread line for an answer set aside for
// the reason that already stood, which wrote nothing, change nothing.
func TestOnlyTheProjectsRankLinesThatWroteItsStateMakeItsRankStates(t *testing.T) {
	t.Parallel()
	const decision = `{"project":"ACME","rank_order":"priority_first","bands":[{"band":"none","returned":[],"starting":["ACME-1"]}],"first":"ACME-1","holders":[],"read_set":{"issues":{"ACME-1":3},"projects":{}},"hidden_inputs":false,"read_at":"2001-03-05T09:29:59Z","requested_at":"2001-03-05T09:29:58Z","waiting":["ACME-1"],"returned":[]}`
	const other = `{"project":"OTHER","rank_order":"board_rank_alone","bands":[],"holders":[],"read_set":{"issues":{},"projects":{}},"hidden_inputs":false,"read_at":"2001-03-05T09:39:59Z","requested_at":"2001-03-05T09:39:58Z","waiting":[],"returned":[]}`
	w, err := Build(writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T09:30:00.000001Z","level":"INFO","msg":"admission: a delivery rank decision was taken","project":"ACME","askId":3,"takenAt":"2001-03-05T09:30:00Z","decision":`+decision+`}`,
			`{"time":"2001-03-05T09:40:00.000001Z","level":"INFO","msg":"admission: a delivery rank decision was taken","project":"OTHER","askId":1,"takenAt":"2001-03-05T09:40:00Z","decision":`+other+`}`,
			`{"time":"2001-03-05T09:50:00.000001Z","level":"INFO","msg":"admission: the delivery rank is unread","project":"ACME","askId":4,"at":"2001-03-05T09:50:00Z","reason":"The line changed since Dispatch read its delivery rank decision.","since":"2001-03-05T09:45:00Z","setAside":true,"written":false}`,
			`{"time":"2001-03-05T10:00:00.000001Z","level":"INFO","msg":"admission: the delivery rank is unread","project":"ACME","askId":3,"at":"2001-03-05T10:00:00Z","reason":"The line changed since Dispatch read its delivery rank decision.","since":"2001-03-05T10:00:00Z","setAside":false,"written":true}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`,
			`{"time":"2001-03-05T10:30:01.000001Z","level":"INFO","msg":"admission: the delivery rank state at the daemon's start","project":"ACME","at":"2001-03-05T10:30:01Z","state":"none"}`),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(createdLine),
	}), BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.RankRead{
		{From: mustAt(t, "2001-03-05T09:30:00Z"), To: mustAt(t, "2001-03-05T10:00:00Z"), Evidence: "native: admission: a delivery rank decision was taken",
			Decision: &window.RankDecision{Project: "ACME", Setting: "priority_first",
				Bands: []window.RankBand{{Band: "none", Returned: []string{}, Starting: []string{"ACME-1"}}}, First: "ACME-1", Holders: []window.RankHolder{},
				ReadSet: window.RankReadSet{Issues: map[string]int64{"ACME-1": 3}, Projects: map[string]int64{}},
				ReadAt:  mustAt(t, "2001-03-05T09:29:59Z"), RequestedAt: mustAt(t, "2001-03-05T09:29:58Z"), Waiting: []string{"ACME-1"}, Returned: []string{}}},
		{From: mustAt(t, "2001-03-05T10:00:00Z"), To: mustAt(t, "2001-03-05T10:30:00Z"), Evidence: "native: admission: the delivery rank is unread",
			Unread: "The line changed since Dispatch read its delivery rank decision."},
	}
	if !reflect.DeepEqual(w.RankReads, want) {
		t.Errorf("rank states %+v; want %+v", w.RankReads, want)
	}
}
