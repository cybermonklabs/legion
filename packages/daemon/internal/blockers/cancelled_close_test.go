package blockers

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestACancelledCloseDoesNotFinishTheWorkADependentWaitsOn reads the one judgement left after the
// blocker merge reads went: a done a managing parent cancelled ends the issue without finishing its
// work, so an issue blocked_by it still waits. The control beside it is the ordinary done, which
// finishes the wait, so a pass here cannot come from the rule refusing everything.
func TestACancelledCloseDoesNotFinishTheWorkADependentWaitsOn(t *testing.T) {
	t.Parallel()
	const dependent, blocker = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name      string
		mirrored  record.DispatchIssueRow
		unfinshed bool
	}{
		{name: "a close its managing parent cancelled", unfinshed: true,
			mirrored: record.DispatchIssueRow{Key: blocker, Status: record.DoneStatus, Seq: 7, CancelledCloseSeq: 7}},
		{name: "control: an ordinary done",
			mirrored: record.DispatchIssueRow{Key: blocker, Status: record.DoneStatus, Seq: 7}},
		{name: "control: an issue still at work", unfinshed: true,
			mirrored: record.DispatchIssueRow{Key: blocker, Status: "in_progress", Seq: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := Rows([]record.DispatchIssueRow{
				{Key: dependent, Status: "in_progress", Blockers: []string{blocker}, Seq: 3},
				tc.mirrored,
			})
			waits := Unfinished(rows, dependent)
			if slices.Contains(waits, blocker) != tc.unfinshed {
				t.Fatalf("%s waits on %v after %s, want it waiting = %t", dependent, waits, tc.name, tc.unfinshed)
			}
		})
	}
}

// TestTheMirrorKeepsADependentWaitingOnAReasonedCancellation pins the daemon mirror: an issue waits
// on a blocker at work. Dispatch's issue.closed of the blocker's cancellation with a close request and
// a reason, decoded and applied by the Mirror, and Dispatch's listing of the same close, applied by
// Reconcile, each mirror the blocker as cancelled at the close's sequence and leave the dependent
// waiting, in either order and with a later comment between them. The mirror is read after each
// input, so the event alone must mirror the cancellation.
func TestTheMirrorKeepsADependentWaitingOnAReasonedCancellation(t *testing.T) {
	const dependent, blocker = "LEGION-208", "LEGION-209"
	closed := []byte(`{"id":107,"issue_key":"LEGION-209","seq":7,"type":"issue.closed","notify":true,"created_at":"2026-12-31T08:00:00Z",` +
		`"actor":{"kind":"session","id":"tree-architect","proven":true},` +
		`"payload":{"key":"LEGION-209","status":"done","title":"Ended work","parent":"LEGION-200","rank":"B",` +
		`"close":{"disposition":"cancelled","reason":"The work was superseded.",` +
		`"actor":{"kind":"session","id":"tree-architect","proven":true},"request_id":"3f9d1c52-8a4e-4b7a-9f0e-2d6c1b5a7e93"}}}`)
	comment := []byte(`{"id":108,"issue_key":"LEGION-209","seq":8,"type":"comment.created","notify":true,"created_at":"2026-12-31T08:01:00Z",` +
		`"actor":{"kind":"user","id":"alice"},"payload":{"id":"7c1e2f4a-0b3d-4e5f-8a9b-1c2d3e4f5a6b","body":"A note after the close."}}`)
	for _, order := range []struct {
		name   string
		inputs []string
	}{
		{name: "the event, then the listing", inputs: []string{"the event", "the listing"}},
		{name: "the listing, then the event", inputs: []string{"the listing", "the event"}},
		{name: "the event, a comment, then the listing", inputs: []string{"the event", "a comment", "the listing"}},
	} {
		t.Run(order.name, func(t *testing.T) {
			pool := migratedPool(t)
			records := record.NewStore()
			mirror := NewMirror(records, testProject)
			reconcile := func(listed dispatch.IssueSummary) {
				t.Helper()
				inTx(t, pool, func(tx pgx.Tx) {
					if err := Reconcile(t.Context(), tx, records, testProject, []dispatch.IssueSummary{
						{Key: dependent, Status: "in_progress", LastSeq: 3, BlockedBy: []string{blocker}}, listed,
					}); err != nil {
						t.Fatalf("reconcile the listing: %v", err)
					}
				})
			}
			apply := func(event []byte, required bool) {
				t.Helper()
				fact, _, err := intake.DecodeDispatchEvent(testProject, blocker, event)
				if err != nil || (fact == nil && required) {
					t.Fatalf("decode %s answered %#v, %v, want a fact", event, fact, err)
				}
				if fact == nil {
					return
				}
				inTx(t, pool, func(tx pgx.Tx) {
					if _, err := mirror.Apply(t.Context(), tx, fact); err != nil {
						t.Fatalf("apply %#v: %v", fact, err)
					}
				})
			}
			waiting := func(after string) []record.DispatchIssueRow {
				t.Helper()
				rows := mirrored(t, pool, records)
				if waits := Unfinished(Rows(rows), dependent); !slices.Contains(waits, blocker) {
					t.Fatalf("%s waits on %v after %s, want it waiting on %s", dependent, waits, after, blocker)
				}
				return rows
			}
			reconcile(dispatch.IssueSummary{Key: blocker, Status: "in_progress", LastSeq: 6})
			waiting("the listing of the blocker at work")
			listed := int64(7)
			for _, input := range order.inputs {
				switch input {
				case "the event":
					apply(closed, true)
				case "a comment":
					apply(comment, false)
					listed = 8
				case "the listing":
					reconcile(dispatch.IssueSummary{Key: blocker, Status: record.DoneStatus, LastSeq: listed, CancelledCloseSeq: 7})
				}
				rows := waiting(input)
				at := slices.IndexFunc(rows, func(row record.DispatchIssueRow) bool { return row.Key == blocker })
				if at < 0 || rows[at].Status != record.DoneStatus || rows[at].CancelledCloseSeq != 7 {
					t.Fatalf("after %s the mirror holds %+v, want %s done and cancelled at sequence 7", input, rows, blocker)
				}
			}
		})
	}
}
