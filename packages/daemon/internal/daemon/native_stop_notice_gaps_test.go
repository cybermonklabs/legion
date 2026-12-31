package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func stopGapDone() record.Issue {
	parent := writeRoot
	return record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func stopGapTaken(t *testing.T, r listedProofRig, seq int64) bool {
	t.Helper()
	var taken bool
	if err := r.w.pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
		intake.DispatchEventID(1000+seq)).Scan(&taken); err != nil {
		t.Fatalf("read whether the event at %d of %s was taken: %v", seq, writeChild, err)
	}
	return taken
}

func stopGapReceipt(t *testing.T, r listedProofRig) int64 {
	t.Helper()
	var bySeq int64
	if err := r.w.pool.QueryRow(t.Context(), `select coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $2), 0)`,
		writeChild, listedProofSource).Scan(&bySeq); err != nil {
		t.Fatalf("read the receipt of the stop of %s on %s: %v", listedProofSource, writeChild, err)
	}
	return bySeq
}

func stopGapIdle(t *testing.T, r listedProofRig, what string) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func stopGapRead(t *testing.T, r listedProofRig, seq int64, status string, labeled bool) {
	t.Helper()
	r.snaps.mu.Lock()
	r.snaps.snapshot.Revision, r.snaps.snapshot.Status, r.snaps.snapshot.Labeled = seq, status, labeled
	r.snaps.mu.Unlock()
	under := writeRoot
	client := r.w.dispatch.(listedProofLog).eventLogDispatch
	client.issues = map[string]dispatch.Issue{writeChild: {Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: status,
		Rank: "B", Parent: &under, HandedOver: labeled, LastSeq: seq}}
	if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Reload: true}, nil) {
		t.Fatalf("the issue worker took no read of %s at %d", writeChild, seq)
	}
	stopGapIdle(t, r, "the issue worker runs the read")
}

func TestAStopNoticeJudgedByADoneMirrorHoldsTheRunItsRecordStillRuns(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		name := "control: no mirror row"
		if mirrored {
			name = "the mirror shows it done at 3"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			running := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Planning,
				Generation: 2, NextChange: 2, NextChanges: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", HandedOver: true,
				LastDispatchSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, true),
				listedProofMove(4, listedProofPerson, "in_progress", true),
				listedProofNotice(5, 9),
			}, running)
			if mirrored {
				if _, err := r.w.pool.Exec(t.Context(), `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
					values ($1, 'CAPTURE', 'done', '{}', 3, $2)
					on conflict (key) do update set status = excluded.status, blockers = excluded.blockers, dispatch_seq = excluded.dispatch_seq, parent = excluded.parent`,
					writeChild, writeRoot); err != nil {
					t.Fatalf("mirror %s at done at 3: %v", writeChild, err)
				}
			}
			r.notice(5)
			stopGapRead(t, r, 5, "in_progress", true)
			got := r.child()
			if got.StoppedBy != listedProofSource || stopGapReceipt(t, r) != 9 {
				t.Fatalf("%s, running at cursor 2, after its notice at 5 and the issue worker's read at 5 = stopped by %q at %d, phase %s, status %s, cursor %d, notice taken %t, receipt %d, %d start rows, %d end_session rows; "+
					"want it held by %s with the receipt at 9: the stop at 5 came after the move back to in_progress at 4",
					writeChild, got.StoppedBy, got.StopSeq, got.Phase, got.Status, got.LastDispatchSeq, stopGapTaken(t, r, 5), stopGapReceipt(t, r), r.starts(),
					endSessionRows(t, r.w, writeChild), listedProofSource)
			}
		})
	}
}

func TestAPersonsTodoAfterAParkThatPassedAStopNoticeReadmitsTheIssue(t *testing.T) {
	t.Parallel()
	for _, notice := range []bool{false, true} {
		name := "control: a comment at 6"
		if notice {
			name = "the stop notice at 6"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sixth := listedProofComment(6)
			if notice {
				sixth = listedProofNotice(6, 9)
			}
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofComment(4),
				listedProofMove(5, listedProofPerson, "todo", false),
				sixth,
				listedProofMove(7, listedProofPerson, "backlog", false),
				listedProofMove(8, listedProofPerson, "todo", false),
			}, stopGapDone())
			if notice {
				r.notice(6)
			}
			stopGapRead(t, r, 8, "todo", false)
			r.queue.retry(t.Context())
			stopGapIdle(t, r, "the issue worker runs the retry")
			got := r.child()
			if got.LastDispatchSeq != 8 || got.Phase == phase.Done || got.Status == record.DoneStatus || got.StoppedBy != "" {
				t.Fatalf("%s after a person's todo at 5, the event at 6, a person's backlog at 7, a person's todo at 8 and the issue worker's read at 8 = cursor %d, status %s, phase %s, generation %d, re-admitted at %d, stopped by %q at %d, notice taken %t, receipt %d, %d start rows, a retry owed %t; "+
					"want the person's todo at 8 taken: cursor 8, the issue out of done and unheld",
					writeChild, got.LastDispatchSeq, got.Status, got.Phase, got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, stopGapTaken(t, r, 6),
					stopGapReceipt(t, r), r.starts(), r.queue.owesRetry())
			}
		})
	}
}

func TestAStopNoticeToADoneIssueReachesItsStopperOnceAParkPassesTheMove(t *testing.T) {
	t.Parallel()
	for _, early := range []bool{false, true} {
		name := "control: the notice at 6 comes after the record takes the todo at 5"
		if early {
			name = "the notice at 6 comes while the record holds it done at 3"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofComment(4),
				listedProofMove(5, listedProofPerson, "todo", false),
				listedProofNotice(6, 9),
				listedProofMove(7, listedProofPerson, "backlog", false),
			}, stopGapDone())
			if early {
				r.notice(6)
			} else {
				r.listing(5, false)
				r.notice(6)
			}
			r.snaps.mu.Lock()
			r.snaps.snapshot.Revision, r.snaps.snapshot.Status = 7, "backlog"
			r.snaps.mu.Unlock()
			if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1007, Revision: 7, Lifecycle: true}, nil) {
				t.Fatalf("the issue worker took no hint of the park of %s at 7", writeChild)
			}
			stopGapIdle(t, r, "the issue worker runs the park at 7")
			r.queue.retry(t.Context())
			stopGapIdle(t, r, "the issue worker runs the retry")
			got := r.child()
			if stopGapReceipt(t, r) != 9 || !stopGapTaken(t, r, 6) {
				t.Fatalf("%s after the park at 7 = cursor %d, status %s, phase %s, stopped by %q at %d, generation %d, notice taken %t, receipt %d, %d start rows, a retry owed %t; "+
					"want the notice at 6 taken with the receipt of %s at 9",
					writeChild, got.LastDispatchSeq, got.Status, got.Phase, got.StoppedBy, got.StopSeq, got.Generation, stopGapTaken(t, r, 6), stopGapReceipt(t, r),
					r.starts(), r.queue.owesRetry(), listedProofSource)
			}
		})
	}
}

func TestALateStopNoticeToADoneIssueLeavesTheRunAPersonStartedAfterIt(t *testing.T) {
	t.Parallel()
	t.Run("control: the notice at 6 comes after the todo at 5", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, []json.RawMessage{
			listedProofMove(3, listedProofPerson, record.DoneStatus, false),
			listedProofComment(4),
			listedProofMove(5, listedProofPerson, "todo", false),
			listedProofNotice(6, 9),
		}, stopGapDone())
		r.listing(5, false)
		r.notice(6)
		if got := r.child(); got.StoppedBy != listedProofSource {
			t.Fatalf("%s after a person's todo at 5 and the notice at 6 = stopped by %q at %d, phase %s, generation %d; want it held by %s",
				writeChild, got.StoppedBy, got.StopSeq, got.Phase, got.Generation, listedProofSource)
		}
	})
	t.Run("the notice at 5 comes again after the todo at 6", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, []json.RawMessage{
			listedProofMove(3, listedProofPerson, record.DoneStatus, false),
			listedProofComment(4),
			listedProofNotice(5, 9),
			listedProofMove(6, listedProofPerson, "todo", false),
		}, stopGapDone())
		r.notice(5)
		r.listing(6, false)
		readmitted := r.child()
		r.notice(5)
		r.queue.retry(t.Context())
		stopGapIdle(t, r, "the issue worker runs the retry")
		got := r.child()
		if readmitted.Phase == phase.Done || got.StoppedBy != "" || got.Generation != readmitted.Generation {
			t.Fatalf("%s after the notice at 5, a person's todo at 6 and the notice at 5 again = re-admitted phase %s at generation %d, then stopped by %q at %d, phase %s, generation %d, notice taken %t, receipt %d, %d start rows, %d end_session rows; "+
				"want the run the todo at 6 opened left running and unheld: the stop at 5 came before that todo",
				writeChild, readmitted.Phase, readmitted.Generation, got.StoppedBy, got.StopSeq, got.Phase, got.Generation, stopGapTaken(t, r, 5),
				stopGapReceipt(t, r), r.starts(), endSessionRows(t, r.w, writeChild))
		}
	})
}
