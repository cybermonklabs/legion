package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// acceptPhase moves the root of the status harness's tree into at, the phase that makes it an
// ancestor the daemon has already accepted (setIssue, through recordtest.SeedAt).
func acceptPhase(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	setIssue(t, h, key, func(issue *record.Issue) { issue.Phase = at })
}

// holdFrom stands key at phase.Held, held from at: where a root whose worker died stands. The
// head its task's last step passed is wherever the hold left it, so a root held from retro or
// merging is accepted still (record.Accepted).
func holdFrom(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	setIssue(t, h, key, func(issue *record.Issue) { issue.Phase, issue.Hold = phase.Held, &record.Hold{From: at} })
}

// personsBacklog is a person's write of backlog on key in Dispatch, as the event consumer delivers
// it: Dispatch shows the write at the issue's next sequence, and the write's event, which names no
// session, is applied through handlers, the daemon's own chain. The workflow takes a person's move,
// so key leaves the workflow at the write's sequence and nothing sets it back.
func personsBacklog(t *testing.T, h *harness, handlers []intake.Handler, statuses *statusRecorder, key string) {
	t.Helper()
	shown := statuses.issues[key]
	shown.Status, shown.LastSeq = "backlog", shown.LastSeq+1
	statuses.issues[key] = shown
	parent := ""
	if shown.Parent != nil {
		parent = *shown.Parent
	}
	backlog := intake.DispatchIssue{Key: key, Seq: shown.LastSeq, Type: "issue.updated", Status: "backlog", Title: shown.Title, Parent: parent,
		Rank: shown.Rank, HandedOver: shown.HandedOver, ResolvedRepo: shown.ResolvedRepo}
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", fmt.Sprintf("person-backlog-%s-%d", key, shown.LastSeq), backlog, handlers...); err != nil {
		t.Fatalf("apply a person's backlog of %s: %v", key, err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	if got := recordedChild(t, h, key); got == nil || got.Phase != phase.Done || got.Status != "backlog" || got.LastDispatchSeq != shown.LastSeq {
		t.Fatalf("%s after a person's backlog = %#v, want it out of the workflow at phase done, status backlog, at the write's sequence %d",
			key, got, shown.LastSeq)
	}
}
