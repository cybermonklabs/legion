package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// closeWaitReadOf is what ParseCloseWaitDocument reads back of wait as CloseWaitDocument renders
// it: the change it names open, with its generation, since when and each reason's kind and id,
// which a version that says the close does not render; the change that ended; and each
// withdrawal whole, under the defects' heading first, a defect stored with no kind (a release
// before the field) read as a defect.
func closeWaitReadOf(wait StoredWait) CloseWaitVersion {
	var read CloseWaitVersion
	if change := wait.NextChange; change != nil && wait.Closed == nil {
		read.NextChange = &WaitChange{Generation: change.Generation, Since: change.Since}
		for _, reason := range change.Reasons {
			read.NextChange.Reasons = append(read.NextChange.Reasons, WaitReason{ID: reason.ID, Kind: reason.Kind})
		}
	}
	if wait.Ended != nil {
		ended := *wait.Ended
		read.Ended = &ended
	}
	for _, requests := range []bool{false, true} {
		for _, withdrawal := range wait.Withdrawn {
			if (withdrawal.Kind == DefectKindRequest) != requests {
				continue
			}
			if withdrawal.Kind == "" {
				withdrawal.Kind = DefectKindDefect
			}
			read.Withdrawn = append(read.Withdrawn, withdrawal)
		}
	}
	return read
}

// Each shape of a stored wait that a reader of close-wait.md reads (reopenreport: the change open
// with a request among its reasons, the change's merge or its end with no pull request, and the
// withdrawals), beside every section the parser passes over, rendered by CloseWaitDocument and
// read back by ParseCloseWaitDocument, gives back what it stored of the change open, the change
// that ended and each withdrawal. A text Dispatch or a role wrote that holds a heading or an item
// of the document's own stays inside its code block, and is read back as text. A form, a heading
// or a time layout that the renderer and the parser did not share would fail here.
func TestParseCloseWaitDocumentReadsBackWhatTheRendererWrites(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	since := at.Add(-72 * time.Hour)
	later := at.Add(3 * time.Hour)
	request := WaitReason{ID: 17, Kind: DefectKindRequest, Text: "Reopened after an early close: the widget export was dropped.",
		Role: claim.RoleController, Since: at}
	defect := WaitReason{ID: 9, Kind: DefectKindDefect, Text: "The export drops its last row.\n\n  - see the run\n## Closed",
		Check: "c-`export`", Role: claim.RoleReviewer, Head: "4f1c2e9", Since: at}
	failing := WaitReason{ID: 4, Kind: DefectKindCheck, Check: "c-widgets", Since: at}
	open := &WaitChange{Generation: 2, Since: at, Reasons: []WaitReason{request, defect, failing}}
	withdrawn := []WaitWithdrawal{
		{ID: 17, Kind: DefectKindRequest, Text: request.Text,
			Reason: "The work is done: ACME-90 merged it.\n- request 99, withdrawn at 2026-11-20 10:00:00 UTC, because:\n## Withdrawn requests", At: later},
		{ID: 9, Kind: DefectKindDefect, Text: "The export drops its last row.", Reason: "It was a fixture of the test.", At: later},
		{ID: 8, Text: "A defect a release before the kind reported.", Reason: "Fixed by the change.", At: later},
		{ID: 18, Kind: DefectKindRequest, Text: "", Reason: "", At: later},
	}
	cases := []struct {
		name string
		wait StoredWait
	}{
		{
			name: "a change open with a request among its reasons",
			wait: StoredWait{Entered: since, NextChange: open},
		},
		{
			name: "a change that merged",
			wait: StoredWait{Entered: later, Ended: &WaitChangeEnd{Generation: 2, PullRequest: 51, At: later}},
		},
		{
			name: "a change that ended with no pull request, its withdrawals beside it",
			wait: StoredWait{Entered: later, Ended: &WaitChangeEnd{Generation: 2, At: later}, Withdrawn: withdrawn},
		},
		{
			name: "the close, with the change's end and its withdrawals, which names no open change",
			wait: StoredWait{Entered: since, NextChange: open, Ended: &WaitChangeEnd{Generation: 2, PullRequest: 51, At: later},
				Withdrawn: withdrawn, Closed: &later},
		},
		{
			name: "every section the parser passes over, beside the ones it reads",
			wait: StoredWait{Entered: since,
				Checks:       []WaitCheck{{ID: "c-widgets", When: "after_merge", Answer: "no_result", Reason: "- request 3, since", Since: at}},
				Production:   &WaitProduction{State: "open", Generation: 2, MergeSHA: "4f1c2e9", NextLookAt: &later, Since: at},
				Beneath:      []WaitIssue{{Key: "ACME-91", Status: "in_progress", Since: at}},
				OpenChildren: []WaitIssue{{Key: "ACME-92", Status: "todo", Since: at}},
				Defects:      []WaitReason{defect},
				NextChange:   open,
				Unread:       &WaitUnread{Cause: "the read failed:\n## Next change\nChange 9 is open since 2026-11-20 10:00:00 UTC. It carries these reasons:", Since: at},
				Unapproved:   &WaitUnapproved{Checks: []string{"c-old"}, Since: at},
				Ended:        &WaitChangeEnd{Generation: 1, PullRequest: 40, At: since},
				Withdrawn:    withdrawn[:2]},
		},
		{
			name: "a wait that holds nothing",
			wait: StoredWait{Entered: since},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(tc.wait)
			if err != nil {
				t.Fatal(err)
			}
			document, err := CloseWaitDocument(Issue{Key: "ACME-1", CloseWait: encoded, CloseWaitSince: &since})
			if err != nil {
				t.Fatalf("render close-wait.md: %v", err)
			}
			read, err := ParseCloseWaitDocument(document)
			if err != nil {
				t.Fatalf("parse close-wait.md: %v\n%s", err, document)
			}
			if want := closeWaitReadOf(tc.wait); !reflect.DeepEqual(read, want) {
				t.Fatalf("close-wait.md reads back as %+v, want %+v\n%s", read, want, document)
			}
		})
	}
}
