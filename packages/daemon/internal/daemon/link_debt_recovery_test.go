package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type firstLinkNoteTimeout struct {
	record.Store
	tries int
}

func (s *firstLinkNoteTimeout) NoteListedLinksOwed(ctx context.Context, pool pg.BeginPool, project string, revisions map[string]int64) (int, error) {
	s.tries++
	if s.tries == 1 {
		<-ctx.Done()
		return 0, errors.New("the interrupted link note did not finish")
	}
	return s.Store.NoteListedLinksOwed(ctx, pool, project, revisions)
}

func TestBootRetriesWhenTheLinkNoteRunsOutOfTime(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	w := rig.w
	event := rig.client.linkPullRequest(t, reconcileRunning, aloneLinkURL)
	timed := &firstLinkNoteTimeout{Store: w.records}
	w.records = timed
	orderReads := 0
	w.dispatch = bootLinkDebtDispatch{Client: w.dispatch, readOrder: func(_ context.Context, project string) (dispatch.RankOrder, error) {
		orderReads++
		if timed.tries != 0 {
			t.Error("the link note ran before the rank order was read")
		}
		return dispatch.RankOrder{Project: project, Revision: 1, Keys: []string{reconcileRunning}}, nil
	}}
	if err := w.admitAtBoot(t.Context(), w.log, 2*time.Second); err != nil {
		t.Fatalf("boot refused after one link note ran out of time: %v", err)
	}
	if listings, _, _ := rig.client.reads(); timed.tries != 2 || listings != 1 || orderReads != 1 {
		t.Fatalf("boot made %d link note attempts, %d listings, and %d rank reads, want 2, 1, and 1", timed.tries, listings, orderReads)
	}
	assertLinkDebt(t, rig, reconcileRunning, 0, event.Seq)
	w.payLinkDebt(t.Context(), true)
	linked(t, rig, reconcileRunning, "the link from the retried boot note", linkedPull{Repo: "acme/widgets", Number: 8})
}

func TestAnUnconfirmedLinkNoticeCannotBlockAConfirmedLinkRead(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	confirmed := rig.client.linkPullRequest(t, key, aloneLinkURL)
	invented := intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 2000 + confirmed.Seq, Revision: confirmed.Seq + 100, Links: true}
	err := rig.w.taskIssues.reconcile(t.Context(), invented)
	var behind *intake.DispatchEventUnconfirmedError
	if !errors.As(err, &behind) {
		t.Fatalf("reconcile of an unconfirmed link notice answered %v, want an unconfirmed revision", err)
	}
	assertLinkDebt(t, rig, key, 0, 0)
	rig.receiveWithTaskWorker(t, confirmed)
	assertLinkDebt(t, rig, key, 0, confirmed.Seq)
	rig.w.payLinkDebt(t.Context(), true)
	assertLinkDebt(t, rig, key, confirmed.Seq, confirmed.Seq)
	linked(t, rig, key, "the confirmed link below the unconfirmed revision", linkedPull{Repo: "acme/widgets", Number: 8})
}
