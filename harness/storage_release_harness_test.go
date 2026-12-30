package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func readmittedOwingBoth(t *testing.T) *bothApprovals {
	t.Helper()
	c := &bothApprovals{publishedCatchUp: &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}}
	c.root(phase.Implementing, "in_progress")
	c.gates(bothSteps...)
	c.runner.gatedSteps = bothSteps
	c.write("register both gates", func(ctx context.Context, tx pgx.Tx) error {
		for _, owed := range []record.KeptApproval{criteriaApproval, specApproval} {
			if err := c.runner.records.PutGate(ctx, tx, approvedOlder("INFRA-12", owed)); err != nil {
				return err
			}
		}
		return nil
	})
	c.readmit()
	c.write("queue what the root is owed", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	c.owesSteps(bothSteps...)
	return c
}

func (c *bothApprovals) aStartTells(approval record.KeptApproval, retires bool) {
	c.t.Helper()
	for _, row := range catchUpRows(c.t, c.pool, "INFRA-12") {
		c.dropsTheQueued(row.ID)
	}
	kept, err := json.Marshal(record.KeptDecisions{KeptApproval: approval})
	if err != nil {
		c.t.Fatal(err)
	}
	architect := supervise.Claim{Token: storedArchitect(c.t, "INFRA-12"), Project: "infra", Tree: "INFRA-12", Issue: "INFRA-12", Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateReady, Session: "ses_infra_architect"}
	task := supervise.Delivery{ID: "outbox:900", Task: "a person approved version 7", Generation: 2, QueuedAt: c.clock, Kept: kept}
	if _, err := c.sup.store.PutClaimAndDelivery(c.t.Context(), architect, task); err != nil {
		c.t.Fatalf("give the architect the start's task: %v", err)
	}
	if got := c.custody(); !slices.Contains(got, storedApproval{Step: approval.Step, Delivery: task.ID}) {
		c.t.Fatalf("the approvals after the start's task was queued = %+v, want the %s held by it", got, approval.Step)
	}
	task.ConfirmedAt = c.clock.Add(time.Minute)
	if _, err := c.sup.store.PutClaimAndDelivery(c.t.Context(), architect, task); err != nil {
		c.t.Fatalf("confirm the start's task: %v", err)
	}
	if retires {
		if _, err := c.sup.store.RetireDelivery(c.t.Context(), architect, task.ID); err != nil {
			c.t.Fatalf("end the turn of the start's task: %v", err)
		}
	}
	c.write("queue what the root is still owed", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
}

func TestSaveTheStatesOfTwoApprovalsOwedInOneRun(t *testing.T) {
	save := func(c *bothApprovals, name string, sent map[string]sentCatchUp, later ...string) {
		if got, want := c.owedByTheRun(), slices.Sorted(slices.Values(append(later, "INFRA-12 criteria 2", "INFRA-12 spec 2"))); !slices.Equal(got, want) {
			c.t.Fatalf("the approvals that each run is recorded to owe = %q, want %q", got, want)
		}
		saveApprovalState(c.t, c.pool, name, sent)
	}
	ends := func(c *bothApprovals) {
		c.run(c.connect(), c.handler())
		c.sends(notify.Published{}, nil)
		c.ends(listenerwire.ReasonRecipientRefused)
	}
	t.Run("the criteria's catch-up ended unread, a start told it, and the spec is queued", func(t *testing.T) {
		c := readmittedOwingBoth(t)
		c.names(criteriaApproval)
		ends(c)
		criteria := c.sentAs()
		c.aStartTells(criteriaApproval, true)
		c.owesSteps(record.DesignStepSpec)
		c.names(specApproval)
		save(c, "criteria-told-by-a-start", map[string]sentCatchUp{"criteria": criteria})
		c.reads()
		save(c, "two-owed-steps-told", map[string]sentCatchUp{"criteria": criteria, "spec": c.sentAs()})
	})
	t.Run("both were told, and the next admission keeps the spec's alone", func(t *testing.T) {
		c := readmittedOwingBoth(t)
		c.names(criteriaApproval)
		c.reads()
		criteria := c.sentAs()
		c.names(specApproval)
		c.reads()
		spec := c.sentAs()
		c.staleGate(record.DesignStepSpec)
		c.write("register the criteria approved at their latest version", func(ctx context.Context, tx pgx.Tx) error {
			gate := approvedOlder("INFRA-12", criteriaApproval)
			gate.ApprovedVersion = new(gate.LatestVersion)
			return c.runner.records.PutGate(ctx, tx, gate)
		})
		c.admitsAgain(specRow)
		save(c, "one-owed-step-in-a-new-run", map[string]sentCatchUp{"earlier criteria": criteria, "earlier spec": spec}, "INFRA-12 spec 3")
	})
	t.Run("the recorded loss sequence", func(t *testing.T) {
		c := &bothApprovals{publishedCatchUp: newApprovalRig(t)}
		sent := c.theRecordedLossSequence()
		if got, want := c.owedByTheRun(), []string{"INFRA-12 criteria 2", "INFRA-12 criteria 3", "INFRA-12 spec 3"}; !slices.Equal(got, want) {
			t.Fatalf("the approvals that each run is recorded to owe = %q, want %q", got, want)
		}
		saveApprovalState(t, c.pool, "recorded-sequence-of-the-storage-release", sent)
	})
	t.Run("the criteria's catch-up is told, and the spec is queued", func(t *testing.T) {
		c := readmittedOwingBoth(t)
		c.names(criteriaApproval)
		c.reads()
		criteria := c.sentAs()
		c.names(specApproval)
		save(c, "criteria-told-spec-stored", map[string]sentCatchUp{"criteria": criteria})
	})
	t.Run("both catch-ups are told", func(t *testing.T) {
		c := readmittedOwingBoth(t)
		c.names(criteriaApproval)
		c.reads()
		criteria := c.sentAs()
		c.names(specApproval)
		c.reads()
		save(c, "both-told", map[string]sentCatchUp{"criteria": criteria, "spec": c.sentAs()})
	})
	t.Run("a start's confirmed task names the criteria, and the spec's catch-up is told", func(t *testing.T) {
		c := readmittedOwingBoth(t)
		c.aStartTells(criteriaApproval, false)
		c.names(specApproval)
		c.reads()
		if got := c.custody(); len(got) != 0 {
			t.Fatalf("the approvals = %+v, want none stored", got)
		}
		save(c, "a-task-names-the-criteria-spec-told", map[string]sentCatchUp{"spec": c.sentAs()})
	})
	t.Run("a start's confirmed task names the criteria, and the spec is owed again", func(t *testing.T) {
		c := readmittedOwingBoth(t)
		c.aStartTells(criteriaApproval, false)
		c.names(specApproval)
		ends(c)
		if got, want := fmt.Sprint(c.custody()), fmt.Sprint([]storedApproval{{Step: record.DesignStepSpec}}); got != want {
			t.Fatalf("the approvals = %s, want the spec's alone, free: %s", got, want)
		}
		save(c, "a-task-names-the-criteria", nil)
	})
}
