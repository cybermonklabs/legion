package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// This file is not in the base overlay: the producer's Part B inputs are new.
func TestTheDaemonRunsItsOwnRecoveryPartBStops(t *testing.T) {
	t.Parallel()
	const (
		root   = "LEGION-208"
		middle = "LEGION-209"
		issue  = "LEGION-210"
		run    = 1
		entry  = 11
		launch = 71
		role   = claim.RoleImplementer
	)
	// The local tree does not contain the root's Dispatch parent. The middle
	// issue's record shows the current lack of a label, not its removal history.
	external := dispatch.Issue{Key: "OTHER-1", Status: "backlog"}
	beforeRemoval := dispatch.Issue{Key: middle, Labels: []string{dispatch.LegionLabel}}
	for _, tc := range []struct {
		name  string
		stops record.RecoveryStops
		fresh bool
	}{
		{name: "no Part B stop", fresh: true},
		{name: "an above-root ancestor is in backlog", stops: record.RecoveryStops{
			Backlog: func(member record.Issue) (bool, bool) {
				if member.Key != root || member.Parent == nil || *member.Parent != external.Key {
					return false, false
				}
				return external.Status == "backlog", true
			},
		}},
		{name: "a middle ancestor lost the legion label", stops: record.RecoveryStops{
			Label: func(member record.Issue) (bool, bool) {
				if member.Key != beforeRemoval.Key {
					return false, false
				}
				return dispatch.CarriesLegionLabel(beforeRemoval.Labels) && !member.HandedOver, true
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := New(record.NewStore(), Config{Project: "LEGION", RecoveryStops: tc.stops}, nil, testCore)
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Parent: record.ParentOf(external.Key), Project: "LEGION",
				Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", Title: root, DefaultBranch: "main",
				Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, phase.Admitted)
			seedBeneath(t, pool, middle, root, root, phase.Admitted, "in_progress")
			seedBeneath(t, pool, issue, root, middle, phase.Implementing, "in_progress")
			seedTreeLifecycle(t, pool, root)
			seedTasks(t, pool, issue, run, planTask{id: "default", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"},
				state: record.TaskRunning, place: stepPlace(1)})
			worker := wakeTokenOf(t, issue, role)
			seedRunAt(t, pool, issue, run, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 1},
				worker, record.RunEntry{Entry: entry}, engine.Now(), true)

			ctx := t.Context()
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			failed, err := st.AdmitClaim(ctx, supervise.Claim{Token: worker, Project: "legion", Tree: root, Issue: issue, Role: role,
				Generation: launch, Session: "failed-implementation-session", State: supervise.StateFailed,
				FailureCause: supervise.CauseProviderError, Failure: "the worker failed while serving the implementation step",
				ServingGeneration: run, GivenEntry: entry, ServedEntry: entry})
			if err != nil {
				t.Fatal(err)
			}
			fact := intake.ClaimFailedOf(failed, supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2})
			for _, id := range []string{"worker-failed", "worker-failure-replayed"} {
				result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", id, fact, engine, admissionStub{})
				if err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
				mustTake(t, id, result)
				// Read the outbox first so ignoring either stop fails on the fresh session it wrote.
				assertWorkerRecoveryOutbox(t, pool, failed, tc.fresh)
				outcome := ""
				if tc.fresh {
					outcome = "queued"
				}
				assertWorkerRecoveryMark(t, pool, worker, launch, outcome)
				assertWorkerNotHeld(t, pool, issue)
				if !tc.fresh {
					assertCoreWorkerFailure(t, pool, failed, entry, true)
				}
			}
			saved, found, err := st.ReadClaim(ctx, worker)
			if err != nil || !found || saved.Generation != launch || saved.Session != failed.Session || saved.State != supervise.StateFailed {
				t.Fatalf("after failure and replay: claim found %t, error %v, launch %d, session %q, state %s; want launch %d, session %q still failed",
					found, err, saved.Generation, saved.Session, saved.State, launch, failed.Session)
			}
		})
	}
}
