package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func approvedAcceptanceFixture(t *testing.T) *mergesOfMainGate {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "d", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "rev-d", "owner"},
			state: record.TaskRunning, place: stepPlace(3)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.SetPassedHead(ctx, tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleReviewer, Claim: agentClaim(t, f.issue.Key, "rev-d"),
			StepTask: "d", StepPlace: 2, Entry: 1, HandoffCommit: "head-d", HandoffRecord: "rev-d-d", HandoffVersion: 1, Verdict: "pass",
			CompletedAt: stepClock, Decision: &record.ReviewDecision{State: "approved", Head: "head-d"}}); err != nil {
			return err
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "d", Attester: "d", Position: 2,
			Entry: 1, SourceHead: "head-d", ReadHead: "head-d", Verdict: "pass", Report: "rev-d-d"})
	})
	seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 2}, agentClaim(t, f.issue.Key, "rev-d"),
		record.RunEntry{Entry: 1, Task: "the completed review of d"}, stepClock, false)
	return &mergesOfMainGate{attestationFixture: f, head: "head-d"}
}

type mergesOfMainGate struct {
	*attestationFixture
	head  string
	moved int
}

func (f *mergesOfMainGate) signOff() {
	f.t.Helper()
	onTask(f.t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := f.engine.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		report, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		place, _ := s.walk.PlaceOf(phase.Accepting)
		if err := f.engine.store.MarkSignedOff(ctx, tx, s.taskID, place, f.engine.now()); err != nil {
			return err
		}
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, report, pr, "")
	})
}

func (f *mergesOfMainGate) answerOwnRead() {
	f.t.Helper()
	read, queued := f.queuedRead("d")
	if !queued {
		f.t.Fatal("no ancestry read of D's head was queued at the merge's gate")
	}
	joined := tasksOf(f.t, f.pool, f.engine, f.issue.Key)["d"].JoinedHead
	f.answerRead(read, joined, map[string]string{}, map[string]string{"head:d": joined})
}

func (f *mergesOfMainGate) queuedForwardRead(id string) (record.ForwardMergeRead, bool) {
	f.t.Helper()
	var found record.ForwardMergeRead
	queued := false
	for _, row := range issueOutboxOf(f.t, f.pool, f.issue.Key, string(record.OutboxKindForwardMergeRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindForwardMergeRead, Issue: f.issue.Key, Payload: row.payload})
		if err != nil {
			f.t.Fatal(err)
		}
		if read := payload.(record.ForwardMergeRead); read.Task == id {
			found, queued = read, true
		}
	}
	return found, queued
}
