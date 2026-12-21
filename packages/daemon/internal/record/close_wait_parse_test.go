package record

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// The published fixture is also checked against the renderer. To exercise the released parser and
// its own heading list, not a copy, run the published and unknown_heading subtests on
// legion-v30.35.0: it skips Pull requests items but rejects any other new heading before it can
// return the next change. The draft-heading cases pass only with the current parser.
const (
	taskHeadWaitOpenItems = "- acme/widgets#44, task `revise`, head `abc123` not proved on `main`, since 2026-12-05 09:00:00 UTC\n" +
		"- acme/widgets#45, task `export`, open at `bcd234` after an unconfirmed close, since 2026-12-05 09:00:00 UTC\n" +
		"- acme/widgets#47, task `import`, closed at `def456` by a close GitHub does not name as Legion's, since 2026-12-05 09:00:00 UTC\n"
	taskHeadWaitCleanupItem      = "- acme/widgets#46, task `assemble`, head `cde345` awaiting pull request cleanup, since 2026-12-05 09:00:00 UTC\n"
	taskHeadWaitDraftCleanupItem = "- acme/widgets#46, task `assemble`, head `cde345`, since 2026-12-05 09:00:00 UTC\n"
	taskHeadWaitPRSection        = "\n## Pull requests\n\n"
	taskHeadWaitDraftOpen        = "\n## Open task pull requests that hold the close\n\n"
	taskHeadWaitDraftCleanup     = "\n## Confirmed task heads awaiting pull request cleanup\n\n"
	taskHeadWaitNextChange       = "\n## Next change\n\n" +
		"Change 4 is open since 2026-12-05 09:00:00 UTC. It carries these reasons:\n\n" +
		"- request 17, since 2026-12-05 09:00:00 UTC:\n\n" +
		"      The export dropped a column.\n\n"
	taskHeadWaitPublished = taskHeadWaitPRSection + taskHeadWaitOpenItems + taskHeadWaitCleanupItem + taskHeadWaitNextChange
)

func TestParseCloseWaitDocumentReadsNextChangeWithTaskHeadHolds(t *testing.T) {
	t.Parallel()
	const preamble = "# What the close of ACME-1 waits for\n\nIt entered verifying at 2026-12-05 09:00:00 UTC.\n"
	want := CloseWaitVersion{NextChange: &WaitChange{
		Generation: 4,
		Since:      time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC),
		Reasons:    []WaitReason{{ID: 17, Kind: DefectKindRequest}},
	}}
	for _, tc := range []struct {
		name     string
		sections string
	}{
		{"published", taskHeadWaitPublished},
		{"draft_open_heading", taskHeadWaitDraftOpen + taskHeadWaitOpenItems + taskHeadWaitPRSection + taskHeadWaitCleanupItem + taskHeadWaitNextChange},
		{"draft_cleanup_heading", taskHeadWaitPRSection + taskHeadWaitOpenItems + taskHeadWaitDraftCleanup + taskHeadWaitDraftCleanupItem + taskHeadWaitNextChange},
		{"draft_both_headings", taskHeadWaitDraftOpen + taskHeadWaitOpenItems + taskHeadWaitDraftCleanup + taskHeadWaitDraftCleanupItem + taskHeadWaitNextChange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseCloseWaitDocument(preamble + tc.sections)
			if err != nil {
				t.Errorf("read next change: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("next change = %+v, want %+v", got.NextChange, want.NextChange)
			}
		})
	}
	t.Run("unknown_heading", func(t *testing.T) {
		got, err := ParseCloseWaitDocument(preamble + taskHeadWaitPublished + "\n## Unrecognized wait\n")
		if err == nil || !strings.Contains(err.Error(), `section "Unrecognized wait"`) {
			t.Errorf("parse error = %v, want refusal of the unknown heading", err)
		}
		if got.NextChange != nil {
			t.Errorf("next change = %+v, want no data from an unread version", got.NextChange)
		}
	})
}
