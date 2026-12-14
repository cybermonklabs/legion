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
			issue, issues, run := root, []record.Issue{root}, root.Generation
			if name == "running-again" {
				// A child set back to todo after its check opened runs again at a later
				// generation, under a root that has since left the workflow at done. The check
				// and the released claim are the earlier run's.
				parent := root.Key
				issue = record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Tree,
					Parent: &parent, Title: "child", Phase: phase.Implementing, Generation: run + 1, Status: "in_progress", Rank: "V"}
				issues = append(issues, issue)
			}
			r := newRetroOutboxRig(t, issues)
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
			machine, token := r.claimOf(issue, role, state, by)
			check := openCheck(issue, "a-merged-commit")
			check.Generation, check.OpenedGeneration, check.LookOpen = run, run, false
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
				r.openRetroAfterClose(issue, token)
			}
			if name == "paused" {
				if _, err := r.pool.Exec(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', now(), 'operator', 'the test holds all project starts')`); err != nil {
					t.Fatal(err)
				}
			}
			engine := r.wakeEngine()
			before := machine.Claim()
			beforeIssue := readIssue(t, r.pool, issue.Key)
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
			if got := readIssue(t, r.pool, issue.Key); !checkerWaitSameLifecycle(got, beforeIssue) {
				t.Fatalf("message changed the issue's lifecycle: %+v -> %+v", beforeIssue, got)
			}
			if name != "no-open-check" {
				if got := readCheckOpenedAt(t, r.pool, r.records, check); !reflect.DeepEqual(got, beforeCheck) {
					t.Fatalf("message changed the check: %+v -> %+v", beforeCheck, got)
				}
			}
			if name == "paused" {
				if got := outboxRowsOfKind(t, r.pool, issue.Key, record.OutboxKindSupervise); got != 1 {
					t.Fatalf("paused checker has %d start rows, want its one held wake", got)
				}
			}
		})
	}
}

// A checker's wake is queued while its claim is released. The claim can end before the row runs,
// including while a project's pause holds it, or after its early fence and before its final state
// decision. The early refusal records no start. Both refusals leave the end's state, budgets,
// failed launches and session unchanged, provision no workspace and retry or launch nothing.
// The rejected wake's unfinished resume closes without a first turn or a later stuck warning.
func TestACheckerWakeQueuedBeforeAStopOrAFailureLeavesTheClaimAsItEnded(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"stopped", "failed", "stopped-while-paused", "stopped-after-start-fence", "failed-after-start-fence"} {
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
			var queued bool
			if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
					and payload ? 'checkOpenedAt' and not payload ? 'checkLook')`, root.Key).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			held, err := checkerWaitPauseHeldStart(t.Context(), r.pool, root.Key)
			if err != nil {
				t.Fatal(err)
			}
			if !queued || held != paused {
				t.Fatalf("the message queued a checker's wake %t, held by the pause %t; want one, held %t", queued, held, paused)
			}

			resume, _, open, err := r.st.OpenPodResume(t.Context(), "legion", root.Key, token)
			if err != nil || !open {
				t.Fatalf("the queued checker's wake has no unfinished resume: open=%t, %v", open, err)
			}
			other := checkerWaitOtherResume(t, r, root.Key, token)
			beforeIssue := readIssue(t, r.pool, root.Key)
			beforeCheck := readCheckOpenedAt(t, r.pool, r.records, check)
			late := name == "stopped-after-start-fence" || name == "failed-after-start-fence"
			var ended supervise.Claim
			var launches int
			var provisioned int32
			endClaim := func() {
				want := supervise.StateRetired
				if name == "failed" || name == "failed-after-start-fence" {
					// An operator's resume whose two launches the runtime refuses spends the
					// rig's launch budget of two and fails the actual machine.
					want = supervise.StateFailed
					refused := fake.SpawnResult{Err: errors.New("the pod did not start")}
					r.rt.ScriptResume(refused, refused)
					_ = machine.Handle(t.Context(), supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
				} else if err := machine.Handle(t.Context(), supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator, Asked: true}); err != nil {
					t.Fatalf("the operator's stop of %s: %v", token, err)
				}
				machine.Wait()
				ended = machine.Claim()
				if ended.State != want || (want == supervise.StateFailed && !ended.Budgets.Spent(r.sup.deps.Limits)) {
					t.Fatalf("the claim at the wake's terminal interleaving = %+v, want %s", ended, want)
				}
				launches = len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn"))
				provisioned = r.provisioned.Load()
			}
			if late {
				checkerWaitBeforeMessageMark(t, r, endClaim)
			} else {
				endClaim()
			}
			if paused {
				if _, err := r.pool.Exec(t.Context(), `update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = ''
					where project = 'LEGION' and ended_at is null`); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			machine.Wait()
			if ended.Token == "" || (ended.LastStartRow > 0) != late {
				t.Fatalf("the terminal interleaving did not reach the intended fence: late=%t, ended=%+v", late, ended)
			}
			if rows := outboxRowsOfKind(t, r.pool, root.Key, record.OutboxKindSupervise); rows != 0 {
				t.Fatalf("%d supervise rows remain, want the wake's row run and finished", rows)
			}
			after := machine.Claim()
			if after.State != ended.State || after.SuspendedBy != ended.SuspendedBy || after.Budgets != ended.Budgets ||
				!slices.EqualFunc(after.LaunchFailureTimes, ended.LaunchFailureTimes, time.Time.Equal) ||
				after.FailureCause != ended.FailureCause || !after.FailedAt.Equal(ended.FailedAt) ||
				after.LastStartFailure != ended.LastStartFailure || !after.LastStartFailureAt.Equal(ended.LastStartFailureAt) ||
				after.LastDeathCause != ended.LastDeathCause || !after.LastDeathAt.Equal(ended.LastDeathAt) ||
				after.Session != ended.Session || after.SessionFile != ended.SessionFile || after.Generation != ended.Generation ||
				after.LastStartRow != ended.LastStartRow {
				t.Fatalf("the queued wake changed the claim after its terminal interleaving: %+v -> %+v", ended, after)
			}
			if got := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")); got != launches || r.provisioned.Load() != provisioned {
				t.Fatalf("the queued wake made %d launches and %d workspaces, want none", got-launches, r.provisioned.Load()-provisioned)
			}
			if got := readIssue(t, r.pool, root.Key); !checkerWaitSameLifecycle(got, beforeIssue) {
				t.Fatalf("the rejected wake changed the issue: %+v -> %+v", beforeIssue, got)
			}
			if got := readCheckOpenedAt(t, r.pool, r.records, check); !reflect.DeepEqual(got, beforeCheck) {
				t.Fatalf("the rejected wake changed the check: %+v -> %+v", beforeCheck, got)
			}
			checkerWaitRejectedResume(t, r, resume, other)
		})
	}
}
