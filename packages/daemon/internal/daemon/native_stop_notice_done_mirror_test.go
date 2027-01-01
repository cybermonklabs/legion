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

func doneMirrorTaken(t *testing.T, r listedProofRig, seq int64) bool {
	t.Helper()
	var taken bool
	if err := r.w.pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
		intake.DispatchEventID(1000+seq)).Scan(&taken); err != nil {
		t.Fatalf("read whether the event at %d of %s was taken: %v", seq, writeChild, err)
	}
	return taken
}

func doneMirrorReceipt(t *testing.T, r listedProofRig) int64 {
	t.Helper()
	var bySeq int64
	if err := r.w.pool.QueryRow(t.Context(), `select coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $2), 0)`,
		writeChild, listedProofSource).Scan(&bySeq); err != nil {
		t.Fatalf("read the receipt of the stop of %s on %s: %v", listedProofSource, writeChild, err)
	}
	return bySeq
}

func doneMirrorIdle(t *testing.T, r listedProofRig, what string) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func doneMirrorRead(t *testing.T, r listedProofRig, seq int64, status string, labeled bool) {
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
	doneMirrorIdle(t, r, "the issue worker runs the read")
}

func doneMirrorRow(t *testing.T, r listedProofRig, seq int64, blocker string) {
	t.Helper()
	blockers := []string{}
	if blocker != "" {
		blockers = []string{blocker}
		if _, err := r.w.pool.Exec(t.Context(), `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
			values ($1, 'CAPTURE', 'in_progress', '{}', 9, null)`, blocker); err != nil {
			t.Fatalf("mirror the blocker %s of %s: %v", blocker, writeChild, err)
		}
	}
	if _, err := r.w.pool.Exec(t.Context(), `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
		values ($1, 'CAPTURE', 'done', $2, $3, $4)
		on conflict (key) do update set status = excluded.status, blockers = excluded.blockers, dispatch_seq = excluded.dispatch_seq, parent = excluded.parent`,
		writeChild, blockers, seq, writeRoot); err != nil {
		t.Fatalf("mirror %s at done at %d: %v", writeChild, seq, err)
	}
}

func TestAStopNoticeJudgedByADoneMirrorHoldsTheRunItsRecordStillRuns(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	running := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Planning,
		Generation: 2, NextChange: 2, NextChanges: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", HandedOver: true,
		LastDispatchSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	atFour := running
	atFour.LastDispatchSeq = 4
	verifying := running
	verifying.Phase, verifying.DispatchStatus, verifying.LastDispatchSeq = phase.Verifying, record.DoneStatus, 3
	movedBack := []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, true),
		listedProofMove(4, listedProofPerson, "in_progress", true),
		listedProofNotice(5, 9),
	}
	reopened := []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, true),
		issueEvent(writeChild, 4, "issue.reopened", listedProofPerson, map[string]any{"key": writeChild, "title": writeChild, "status": "in_progress",
			"rank": "B", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "parent": writeRoot}),
		listedProofNotice(5, 9),
	}
	stayedDone := []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, true),
		listedProofComment(4),
		listedProofNotice(5, 9),
	}
	for _, tc := range []struct {
		name    string
		record  record.Issue
		log     []json.RawMessage
		mirror  int64
		blocker string
		held    bool
	}{
		{name: "control: no mirror row", record: running, log: movedBack, held: true},
		{name: "the mirror shows it done at 3", record: running, log: movedBack, mirror: 3, held: true},
		{name: "the mirror shows it done at 3, and a blocker's row sorts first", record: running, log: movedBack, mirror: 3, blocker: "CAPTURE-100", held: true},
		{name: "the mirror shows it done at the record's own cursor 4", record: atFour, log: movedBack, mirror: 4, held: true},
		{name: "the mirror shows it done at 3, and Dispatch reopens it at 4", record: running, log: reopened, mirror: 3, held: true},
		{name: "its record keeps Dispatch's done at 3 while the run verifies", record: verifying, log: movedBack, held: true},
		{name: "control: the mirror shows it done at 3, and it stays done", record: running, log: stayedDone, mirror: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newListedProofRig(t, tc.log, tc.record)
			if tc.mirror > 0 {
				doneMirrorRow(t, r, tc.mirror, tc.blocker)
			}
			r.notice(5)
			if !tc.held {
				if got := r.child(); got.StoppedBy != "" || !doneMirrorTaken(t, r, 5) || doneMirrorReceipt(t, r) != 0 {
					t.Fatalf("%s, running at cursor 2, after its notice at 5 while Dispatch shows it done from 3 = stopped by %q at %d, notice taken %t, receipt %d; want the notice taken with no hold and no receipt",
						writeChild, got.StoppedBy, got.StopSeq, doneMirrorTaken(t, r, 5), doneMirrorReceipt(t, r))
				}
				return
			}
			doneMirrorRead(t, r, 5, "in_progress", true)
			got := r.child()
			if got.StoppedBy != listedProofSource || doneMirrorReceipt(t, r) != 9 {
				t.Fatalf("%s, %s at cursor %d, after its notice at 5 and the issue worker's read at 5 = stopped by %q at %d, phase %s, status %s, cursor %d, notice taken %t, receipt %d, %d start rows, %d end_session rows; "+
					"want it held by %s with the receipt at 9: the stop at 5 came after the issue left done at 4",
					writeChild, tc.record.Phase, tc.record.LastDispatchSeq, got.StoppedBy, got.StopSeq, got.Phase, got.Status, got.LastDispatchSeq,
					doneMirrorTaken(t, r, 5), doneMirrorReceipt(t, r), r.starts(), endSessionRows(t, r.w, writeChild), listedProofSource)
			}
		})
	}
}
