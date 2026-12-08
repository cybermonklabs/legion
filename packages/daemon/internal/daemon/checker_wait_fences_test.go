package daemon

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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

// A checker's wake is queued while its claim is released, and the claim can come to an end of its
// own before the wake's row runs: the operator stops it, or a resume of it fails until its launch
// budget is spent, while the row waits on its lane or while a project's pause holds it. The row
// then finishes without acting. It records no start against the claim, provisions no workspace,
// and resumes, relaunches or retries nothing, so the claim keeps the state, the budgets, the
// failed launches and the session that end left it.
func TestACheckerWakeQueuedBeforeAStopOrAFailureLeavesTheClaimAsItEnded(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"stopped", "failed", "stopped-while-paused"} {
		t.Run(name, func(t *testing.T) {
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			machine, token := r.claimOf(root, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByReleased)
			check := openCheck(root, "a-merged-commit")
			check.Generation, check.OpenedGeneration, check.LookOpen = root.Generation, root.Generation, false
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			check.WakeAt = &wake
			putProductionCheck(t, r.pool, r.records, check)
			paused := name == "stopped-while-paused"
			if paused {
				if _, err := r.pool.Exec(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', now(), 'operator', 'the test holds all project starts')`); err != nil {
					t.Fatal(err)
				}
			}
			engine := r.wakeEngine()
			if _, err := intake.ApplyFact(t.Context(), r.pool, "listener", "checker-message", intake.ListenerWake{
				Kind: intake.ListenerWakeRole, Role: string(token), At: time.Now().UTC(), Report: "checker-message",
			}, engine); err != nil {
				t.Fatal(err)
			}
			var queued, held bool
			if err := r.pool.QueryRow(t.Context(), `select
				exists (select 1 from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
					and payload ? 'checkOpenedAt' and not payload ? 'checkLook'),
				exists (select 1 from outbox where issue = $1 and kind = 'supervise' and coalesce((payload->>'pause')::bigint, 0) > 0)`,
				root.Key).Scan(&queued, &held); err != nil {
				t.Fatal(err)
			}
			if !queued || held != paused {
				t.Fatalf("the message queued a checker's wake %t, held by the pause %t; want one, held %t", queued, held, paused)
			}

			want := supervise.StateRetired
			if name == "failed" {
				// An operator's resume whose two launches the runtime refuses spends the rig's
				// launch budget of two (newRetroOutboxRig) and fails the claim.
				want = supervise.StateFailed
				refused := fake.SpawnResult{Err: errors.New("the pod did not start")}
				r.rt.ScriptResume(refused, refused)
				_ = machine.Handle(t.Context(), supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
			} else if err := machine.Handle(t.Context(), supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator, Asked: true}); err != nil {
				t.Fatalf("the operator's stop of %s: %v", token, err)
			}
			machine.Wait()
			ended := machine.Claim()
			if ended.State != want || (want == supervise.StateFailed && !ended.Budgets.Spent(r.sup.deps.Limits)) {
				t.Fatalf("the claim before the wake's row runs = %+v, want %s", ended, want)
			}
			if paused {
				if _, err := r.pool.Exec(t.Context(), `update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = ''
					where project = 'LEGION' and ended_at is null`); err != nil {
					t.Fatal(err)
				}
			}
			launches := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn"))
			provisioned := r.provisioned.Load()
			if err := r.runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			machine.Wait()
			if rows := outboxRowsOfKind(t, r.pool, root.Key, record.OutboxKindSupervise); rows != 0 {
				t.Fatalf("%d supervise rows remain, want the wake's row run and finished", rows)
			}
			after := machine.Claim()
			if after.State != ended.State || after.SuspendedBy != ended.SuspendedBy || after.Budgets != ended.Budgets ||
				!slices.EqualFunc(after.LaunchFailureTimes, ended.LaunchFailureTimes, time.Time.Equal) ||
				after.Session != ended.Session || after.SessionFile != ended.SessionFile || after.Generation != ended.Generation ||
				after.LastStartRow != ended.LastStartRow {
				t.Fatalf("the queued wake changed a claim that came to its end before the row ran: %+v -> %+v", ended, after)
			}
			if got := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")); got != launches || r.provisioned.Load() != provisioned {
				t.Fatalf("the queued wake made %d launches and %d workspaces, want none", got-launches, r.provisioned.Load()-provisioned)
			}
		})
	}
}
