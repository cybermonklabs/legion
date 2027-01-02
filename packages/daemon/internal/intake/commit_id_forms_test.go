package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	cifiResultID = "6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"
	cifiClosed   = `{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-2","created_at":"2026-12-10T12:00:00Z","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"key":"ACME-2","parent":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`
	cifiReopen   = `{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-2","created_at":"2026-12-10T12:05:00Z","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-2","parent":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`
)

var cifiClosedAt = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func cifiMalformed() []string {
	return []string{
		"", strings.Repeat("e", 39), strings.Repeat("e", 41), strings.Repeat("e", 63), strings.Repeat("e", 65),
		strings.Repeat("E", 40), strings.Repeat("E", 64), strings.Repeat("g", 64), strings.Repeat("e", 64) + "\n",
	}
}

func cifiChild(lastSeq int64) record.Issue {
	parent := "ACME-1"
	return record.Issue{Key: "ACME-2", Project: "ACME", Parent: &parent, Tree: "ACME-1", Generation: 3, LastDispatchSeq: lastSeq}
}

// cifiChildClose reads the close proof of a failing result on commit, recorded after the child's
// verified close.
func cifiChildClose(t *testing.T, commit string) (*TaskChildClose, error) {
	t.Helper()
	snapshot := dispatch.WorkflowSnapshot{
		Issue: "ACME-2", Project: "ACME", Revision: 17, Status: record.DoneStatus,
		Parent: &dispatch.WorkflowTaskReference{Issue: "ACME-1", TaskKey: "default/work"},
		People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
			Value: record.DoneStatus, IssueRevision: 17, Changed: &dispatch.WorkflowPeopleSource{
				EventID: 115, Sequence: 15, At: cifiClosedAt, Actor: dispatch.Actor{Kind: "session", ID: "legion-daemon:ACME"},
			},
		}},
	}
	result := DispatchResultChanged{CheckIssue: "ACME-2", RecordingIssue: "ACME-2", Key: "ACME-2", Seq: 16, ResultID: cifiResultID,
		Check: "doc", Verdict: "fail", Commit: commit, RecordedAt: cifiClosedAt.Add(time.Minute)}
	read := func(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
		if issue != "ACME-2" || id != 115 {
			t.Fatalf("read %s event %d, want ACME-2 event 115", issue, id)
		}
		return json.RawMessage(cifiClosed), true, nil
	}
	return ReadTaskChildClose(t.Context(), read, snapshot, cifiChild(16), result)
}

func TestCommitIDFormsChildCloseTakesAFailureOnAWholeCommitOfEitherWidth(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			for _, commit := range []string{strings.Repeat("a", width), strings.Repeat("0", width)} {
				close, err := cifiChildClose(t, commit)
				if err != nil || close == nil || close.Result().Commit != commit {
					t.Fatalf("the close proof of a failure at %s = %+v, %v; want it with the whole commit", commit, close, err)
				}
			}
		})
	}
	for _, bad := range cifiMalformed() {
		if close, err := cifiChildClose(t, bad); err != nil || close != nil {
			t.Errorf("the close proof of a failure at %q = %+v, %v; want none", bad, close, err)
		}
	}
}

func TestPersonalDoneChildRoutesOnlyTheFailureOfItsCommittedClose(t *testing.T) {
	t.Parallel()
	actor := dispatch.Actor{Kind: "user", ID: "person"}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: "ACME-2", Project: "ACME", Revision: 17, Status: record.DoneStatus,
		Parent: &dispatch.WorkflowTaskReference{Issue: "ACME-1", TaskKey: "default/work"},
		People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
			Value: record.DoneStatus, IssueRevision: 17, Changed: &dispatch.WorkflowPeopleSource{
				EventID: 115, Sequence: 15, At: cifiClosedAt, Actor: actor,
			},
		}},
	}
	closeEvent := `{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-2","created_at":"2026-12-10T12:00:00Z","actor":{"kind":"user","id":"person","proven":true},"payload":{"key":"ACME-2","parent":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"ordinary","request_id":null,"production_results_pending":true}}}`
	for _, tc := range []struct {
		name  string
		mark  int
		seq   int
		event string
		want  bool
	}{
		{"matching late failure", 15, 16, closeEvent, true},
		{"no production qualification", 0, 16, closeEvent, false},
		{"another close", 14, 16, closeEvent, false},
		{"failure before Done", 15, 14, closeEvent, false},
		{"moved parent", 15, 16, strings.Replace(closeEvent, `"parent":"ACME-1"`, `"parent":"ACME-3"`, 1), false},
		{"cancellation", 15, 16, strings.Replace(closeEvent, `"disposition":"ordinary"`, `"disposition":"cancelled"`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"id":116,"seq":%d,"type":"result.recorded","issue_key":"ACME-2","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":%q,"check_block_id":"doc","commit_sha":%q,"check_issue":"ACME-2","issue":"ACME-2","after_personal_done":%d}}`,
				tc.seq, cifiResultID, strings.Repeat("e", 40), tc.mark)
			read := func(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
				if id == 116 {
					return json.RawMessage(raw), true, nil
				}
				return json.RawMessage(tc.event), id == 115, nil
			}
			fact, err := ReadTaskIssueFact(t.Context(), read, IssueHint{Issue: "ACME-2", Event: 116, Revision: int64(tc.seq), Kind: "result.recorded"})
			if err != nil {
				t.Fatal(err)
			}
			result := fact.(DispatchResultChanged)
			proof, err := ReadTaskChildClose(t.Context(), read, snapshot, cifiChild(16), result)
			if err != nil || (proof != nil) != tc.want {
				t.Fatalf("child late-failure proof = %+v, %v, want present=%t", proof, err, tc.want)
			}
			if !tc.want {
				return
			}
			closed, err := ReadTaskChildClosure(t.Context(), read, snapshot)
			if err != nil || closed.Event != 115 {
				t.Fatalf("the proved personal close was not read: %+v, %v", closed, err)
			}
			if fact := closed.Fact.(DispatchIssue); fact.VerifiedCloseAt != nil || fact.PersonalDoneAt == nil {
				t.Fatalf("ordinary Done became verified: %+v", fact)
			}
			reopened := snapshot
			reopened.Open, reopened.Status = true, "todo"
			reopened.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
				Value: "todo", IssueRevision: 17, Changed: &dispatch.WorkflowPeopleSource{
					EventID: 117, Sequence: 17, At: cifiClosedAt.Add(5 * time.Minute), Actor: actor,
				},
			}}
			readTodo := func(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
				return json.RawMessage(cifiReopen), id == 117, nil
			}
			pages := func(_ context.Context, _ string, _ int64) (dispatch.EventPage, error) {
				return dispatch.EventPage{Events: []json.RawMessage{
					json.RawMessage(closeEvent), json.RawMessage(raw), json.RawMessage(cifiReopen),
				}, Last: 17}, nil
			}
			recovered, err := ReadTaskChildReopen(t.Context(), readTodo, pages, reopened, cifiChild(14))
			if err != nil || recovered == nil || len(recovered.Failures) != 1 || recovered.Failures[0].Result().ResultID != cifiResultID {
				t.Fatalf("the next authorized start lost the stored failure: %+v, %v", recovered, err)
			}
		})
	}
}

// cifiChildReopen recovers the failures of the verified closed period before an authorized reopen;
// the one failure in it was recorded at commit.
func cifiChildReopen(t *testing.T, commit string) (*TaskChildReopen, error) {
	t.Helper()
	snapshot := dispatch.WorkflowSnapshot{
		Issue: "ACME-2", Project: "ACME", Revision: 17, Status: "todo", Open: true,
		Parent: &dispatch.WorkflowTaskReference{Issue: "ACME-1", TaskKey: "default/work"},
		People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
			Value: "todo", IssueRevision: 17, Changed: &dispatch.WorkflowPeopleSource{
				EventID: 117, Sequence: 17, At: cifiClosedAt.Add(5 * time.Minute), Actor: dispatch.Actor{Kind: "user", ID: "person"},
			},
		}},
	}
	failed := `{"id":116,"seq":16,"type":"result.recorded","issue_key":"ACME-2","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":"` +
		cifiResultID + `","check_block_id":"doc","commit_sha":` + cifiJSON(commit) + `,"check_issue":"ACME-2","issue":"ACME-2"}}`
	read := func(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
		if issue != "ACME-2" || id != 117 {
			t.Fatalf("read %s event %d, want ACME-2 event 117", issue, id)
		}
		return json.RawMessage(cifiReopen), true, nil
	}
	pages := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
		if issue != "ACME-2" || after != 14 {
			t.Fatalf("read %s after %d, want ACME-2 after 14", issue, after)
		}
		return dispatch.EventPage{Events: []json.RawMessage{json.RawMessage(cifiClosed), json.RawMessage(failed), json.RawMessage(cifiReopen)}, Last: 17}, nil
	}
	return ReadTaskChildReopen(t.Context(), read, pages, snapshot, cifiChild(14))
}

func cifiJSON(value string) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestCommitIDFormsChildReopenKeepsAFailureOnAWholeCommitOfEitherWidth(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			for _, commit := range []string{strings.Repeat("a", width), strings.Repeat("0", width)} {
				reopen, err := cifiChildReopen(t, commit)
				if err != nil || reopen == nil || len(reopen.Failures) != 1 || reopen.Failures[0].Result().Commit != commit ||
					reopen.Failures[0].Result().ResultID != cifiResultID {
					t.Fatalf("the reopen after a failure at %s = %+v, %v; want that failure with the whole commit", commit, reopen, err)
				}
			}
		})
	}
	for _, bad := range cifiMalformed() {
		if reopen, err := cifiChildReopen(t, bad); err != nil || reopen != nil {
			t.Errorf("the reopen after a failure at %q = %+v, %v; want no recovered failure", bad, reopen, err)
		}
	}
}
