package daemon

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestSaveTheStartThatHoldsAnApprovalItDoesNotName runs in an older release. A start names the criteria's approval and waits. In two states
// the next admission keeps another approval at the same versions in its place, and the older store then writes the waiting start again. In the
// third a later start that names a decision alone takes its place, and the older store moves the approval to it.
func TestSaveTheStartThatHoldsAnApprovalItDoesNotName(t *testing.T) {
	decided := record.KeptDecisions{Decisions: []record.DecisionMark{{Issue: "INFRA-12", Ref: "dispatch://INFRA-12/ask/1", Decision: "approved", Actor: "ada",
		At: time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)}}}
	named := record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-criteria", Approved: 7, Latest: 8}
	for _, tc := range []struct {
		state string
		owed  record.KeptApproval
		row   string
		later *record.KeptDecisions
	}{
		{"another-step", record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}, "spec artifact-spec 7/8", nil},
		{"another-document", record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-replaced", Approved: 7, Latest: 8}, "criteria artifact-replaced 7/8", nil},
		{"moved-from-a-replaced-start", named, "criteria artifact-criteria 7/8", &decided},
	} {
		t.Run(tc.state, func(t *testing.T) {
			c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}
			c.gates(bothDesignSteps...)
			c.runner.gatedSteps = bothDesignSteps
			c.root(phase.Implementing, "in_progress")
			keeps := func(approval record.KeptApproval) {
				c.write("register the gate of the "+string(approval.Step)+" and keep its approval", func(ctx context.Context, tx pgx.Tx) error {
					if err := c.runner.records.PutGate(ctx, tx, record.DesignGate{Issue: "INFRA-12", Step: approval.Step, ArtifactID: approval.Artifact,
						LatestVersion: approval.Latest, ApprovedVersion: new(approval.Approved), ApprovedMark: record.EventMark{Seq: 7}}); err != nil {
						return err
					}
					return c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-12", approval)
				})
			}
			keeps(named)
			names := func(id string, names record.KeptDecisions) supervise.Delivery {
				kept, err := json.Marshal(names)
				if err != nil {
					t.Fatal(err)
				}
				return supervise.Delivery{ID: id, Task: "Take up INFRA-12.", Generation: 1, Entry: 2, QueuedAt: c.clock, Kept: kept}
			}
			start := names("outbox:900", record.KeptDecisions{KeptApproval: named})
			architect := supervise.Claim{Token: storedArchitect(t, "INFRA-12"), Project: "infra", Tree: "INFRA-12", Issue: "INFRA-12", Role: claim.RoleArchitect,
				Generation: 1, State: supervise.StateReady, Session: "ses_infra_architect"}
			writes := func() {
				if _, err := c.sup.store.PutClaimAndDelivery(t.Context(), architect, start); err != nil {
					t.Fatalf("write the start's task: %v", err)
				}
			}
			writes()
			c.approvalsAre("once the start waits", "criteria artifact-criteria 7/8 held by outbox:900")
			if tc.later == nil {
				keeps(tc.owed)
				c.approvalsAre("once the next admission kept another approval", tc.row)
			} else {
				start = names("outbox:901", *tc.later)
			}
			writes()
			c.approvalsAre("once the older release wrote the start that waits now", tc.row+" held by "+start.ID)
			saveApprovalState(t, c.pool, os.Getenv("APPROVAL_RELEASE")+"-start-holds-"+tc.state, nil)
		})
	}
}

// TestSaveTheStartThatWasTakenBack runs in an older release. The architect confirms a start that names the criteria's approval, a provider
// error takes the start back, and it waits to be sent again. The older store has no row for the approval then.
func TestSaveTheStartThatWasTakenBack(t *testing.T) {
	named := record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-criteria", Approved: 7, Latest: 8}
	c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}
	c.gates(bothDesignSteps...)
	c.runner.gatedSteps = bothDesignSteps
	c.root(phase.Implementing, "in_progress")
	c.write("register the gate of the criteria and keep its approval", func(ctx context.Context, tx pgx.Tx) error {
		if err := c.runner.records.PutGate(ctx, tx, record.DesignGate{Issue: "INFRA-12", Step: named.Step, ArtifactID: named.Artifact,
			LatestVersion: named.Latest, ApprovedVersion: new(named.Approved), ApprovedMark: record.EventMark{Seq: 7}}); err != nil {
			return err
		}
		return c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-12", named)
	})
	kept, err := json.Marshal(record.KeptDecisions{KeptApproval: named})
	if err != nil {
		t.Fatal(err)
	}
	architect := supervise.Claim{Token: storedArchitect(t, "INFRA-12"), Project: "infra", Tree: "INFRA-12", Issue: "INFRA-12", Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateReady, Session: "ses_infra_architect"}
	start := supervise.Delivery{ID: "outbox:900", Task: "Take up INFRA-12.", Generation: 1, Entry: 2, QueuedAt: c.clock, Kept: kept}
	runtime := &workflowRuntime{pool: c.pool, records: c.runner.records, engine: c.runner.engine, gatedSteps: bothDesignSteps}
	writes := func(what string) {
		if _, err := c.sup.store.PutClaimAndDelivery(t.Context(), architect, start); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	writes("write the start's task")
	if start.Task, start.Kept, start.News, err = runtime.rootTask(t.Context(), architect, start); err != nil {
		t.Fatalf("write the start's text: %v", err)
	}
	if !strings.Contains(start.Task, "A person approved version 7 of the Verification document") {
		t.Fatalf("the start says %q, want the criteria's approval in it", start.Task)
	}
	writes("write the start's text")
	c.approvalsAre("while the start waits", "criteria artifact-criteria 7/8 held by outbox:900")
	start.DeliveredAt, start.ConfirmedAt = c.clock.Add(time.Minute), c.clock.Add(time.Minute)
	writes("confirm the start")
	c.approvalsAre("once the start was confirmed")
	start.DeliveredAt, start.ConfirmedAt, start.ProviderErrorRetries = time.Time{}, time.Time{}, 1
	writes("take the start back after a provider error")
	c.approvalsAre("once the start was taken back")
	saveApprovalState(t, c.pool, os.Getenv("APPROVAL_RELEASE")+"-start-was-taken-back", nil)
}
