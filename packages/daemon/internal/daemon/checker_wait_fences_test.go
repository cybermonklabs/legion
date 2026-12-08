package daemon

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnOpenCheckWakesOnlyItsWaitingClaimWithoutBypassingIndependentHolds(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"eligible", "active-look", "closed-check", "other-role", "running-again", "operator", "controller", "failed", "retired", "no-open-check", "paused", "retro"} {
		t.Run(name, func(t *testing.T) {
			root := checkRoot()
			if name == "running-again" {
				root.Phase, root.Status = phase.Implementing, "in_progress"
			}
			r := newRetroOutboxRig(t, []record.Issue{root})
			state, by, role := supervise.StateSuspended, supervise.SuspendedByReleased, claim.RoleImplementer
			switch name {
			case "operator":
				by = supervise.SuspendedByOperator
			case "controller":
				by = supervise.SuspendedByController
			case "failed":
				state, by = supervise.StateFailed, ""
			case "retired":
				state, by = supervise.StateRetired, ""
			case "other-role":
				role = claim.RoleTester
			}
			machine, token := r.claimOf(root, role, state, by)
			check := openCheck(root, "a-merged-commit")
			check.Generation, check.OpenedGeneration, check.LookOpen = root.Generation, root.Generation, false
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			check.WakeAt = &wake
			if name == "active-look" {
				check.LookOpen = true
			}
			if name == "closed-check" || name == "retro" {
				at := time.Now().UTC()
				check.ClosedAt, check.Outcome = &at, record.CheckRecorded
			}
			if name != "no-open-check" {
				putProductionCheck(t, r.pool, r.records, check)
			}
			if name == "retro" {
				r.openRetroAfterClose(root, token)
			}
			if name == "paused" {
				if _, err := r.pool.Exec(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', now(), 'operator', 'the test holds all project starts')`); err != nil {
					t.Fatal(err)
				}
			}
			engine := r.wakeEngine()
			before := machine.Claim()
			beforeIssue := readIssue(t, r.pool, root.Key)
			var beforeCheck record.ProductionCheck
			if name != "no-open-check" {
				beforeCheck = readCheckOpenedAt(t, r.pool, r.records, check)
			}
			if _, err := intake.ApplyFact(t.Context(), r.pool, "listener", "checker-message", intake.ListenerWake{
				Kind: intake.ListenerWakeRole, Role: string(token), At: time.Now().UTC(), Report: "checker-message",
			}, engine); err != nil {
				t.Fatal(err)
			}
			if err := r.runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			machine.Wait()
			acts := name == "eligible" || name == "retro"
			if got := len(r.rt.CallsOf("Resume")); (got > 0) != acts {
				t.Fatalf("%s made %d runtime resumes, want acts=%t", name, got, acts)
			}
			if !acts {
				after := machine.Claim()
				if after.State != before.State || after.SuspendedBy != before.SuspendedBy || after.Session != before.Session || after.Generation != before.Generation {
					t.Fatalf("a message bypassed %s: %+v -> %+v", name, before, after)
				}
			}
			if got := readIssue(t, r.pool, root.Key); got.Phase != beforeIssue.Phase || got.Status != beforeIssue.Status || got.Generation != beforeIssue.Generation || !got.LingerUntil.Equal(*beforeIssue.LingerUntil) {
				t.Fatalf("message changed the issue's lifecycle: %+v -> %+v", beforeIssue, got)
			}
			if name != "no-open-check" {
				if got := readCheckOpenedAt(t, r.pool, r.records, check); !reflect.DeepEqual(got, beforeCheck) {
					t.Fatalf("message changed the check: %+v -> %+v", beforeCheck, got)
				}
			}
			if name == "paused" {
				if got := outboxRowsOfKind(t, r.pool, root.Key, record.OutboxKindSupervise); got != 1 {
					t.Fatalf("paused checker has %d start rows, want its one held wake", got)
				}
			}
		})
	}
}
