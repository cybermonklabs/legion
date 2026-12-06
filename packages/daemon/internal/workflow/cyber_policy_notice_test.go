package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// cyberPolicyFailure is the sentence a daemon before this one wrote for a claim it failed on
// OpenAI's cyber-policy refusal of a turn that ran no prompt of the daemon's.
const cyberPolicyFailure = "a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: OpenAI's cyber_policy refusal of this session's content"

// A claim that failed on OpenAI's cyber-policy refusal is started again by the daemon's own starts
// as a claim that failed for any other cause (dispatch://LINUX-2309), so its worker-died notices
// carry what any failure's carry: a child's own architect's names no owner_restart away from the
// child's acceptance, so the daemon starts it again at its child's next phase start; a role that
// fails outside its issue's phase names the phase the issue works (Working) and that nothing is
// held (NothingHeld), and starts again at that phase's next start; and the held phase's worker is
// held for its architect, and its notice names neither (the checking role's notice is
// TestAProductionCheckRoleFailedForCyberPolicyNamesTheLookThatRetriesIt's). The daemon before said
// in place of each start that the role does not start again by itself. A claim that died is the
// control: each notice carries the same fields for it, but the cause its failure record names.
func TestAWorkerDiedForCyberPolicyPromisesWhatAnyFailuresPromises(t *testing.T) {
	t.Parallel()
	root := "LEGION-208"
	liveRoot := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child",
		Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"}
	apply := func(t *testing.T, pool *pgxpool.Pool, role claim.Role, cause supervise.FailureCause) record.Notice {
		t.Helper()
		failed := intake.ClaimFailed{Issue: child.Key, Role: role, Cause: cause, Reason: cyberPolicyFailure,
			Budgets: supervise.Budgets{}, Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}}
		if _, err := intake.ApplyFact(context.Background(), pool, "supervise", "worker-died-"+string(role), failed, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the %s's failed claim: %v", role, err)
		}
		notices := noticesOfKind(t, pool, child.Key, "worker-died")
		if len(notices) != 1 {
			t.Fatalf("worker-died notices = %+v, want one", notices)
		}
		return notices[0]
	}
	for _, tc := range []struct {
		name string
		role claim.Role
		// outside is whether the role does not work the child's phase, so the notice names the
		// phase the child works (Working) and holds nothing (NothingHeld). held is whether the
		// child's worker failed in its phase, which holds the child.
		outside, held bool
	}{
		{"a child's own architect", claim.RoleArchitect, false, false},
		{"a role outside its issue's phase", claim.RoleReviewer, true, false},
		{"the held phase's worker", claim.RoleTester, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			told := map[supervise.FailureCause]record.Notice{}
			for _, cause := range []supervise.FailureCause{supervise.CauseCyberPolicy, supervise.CauseDied} {
				pool := migratedPool(t)
				seedIssue(t, pool, liveRoot)
				seedIssue(t, pool, child)
				died := apply(t, pool, tc.role, cause)
				if died.Role != tc.role || died.OwnerRestart != "" {
					t.Errorf("the worker-died of %s = %+v, want the %s's with no owner_restart: the child stands away from its acceptance, so its next phase start starts the role", cause, died, tc.role)
				}
				if tc.outside != (died.Working != "" || died.NothingHeld) || tc.outside && (died.Working != child.Phase || !died.NothingHeld) {
					t.Errorf("the worker-died of %s = %+v, want the role %s the child's phase %s: naming the phase the child works and holding nothing only where it does not", cause, died, map[bool]string{true: "outside", false: "inside"}[tc.outside], child.Phase)
				}
				if got := storedIssue(t, pool, child.Key); tc.held != (got.Phase == phase.Held) {
					t.Errorf("after the failure of %s the child stands in %s, want it held for its architect only where its worker failed in its phase (%t)", cause, got.Phase, tc.held)
				}
				if died.Failure == nil || died.Failure.Cause != string(cause) {
					t.Fatalf("the worker-died of %s carries the failure %+v, want its cause named", cause, died.Failure)
				}
				named := *died.Failure
				named.Cause = ""
				died.Failure = &named
				told[cause] = died
			}
			if !reflect.DeepEqual(told[supervise.CauseCyberPolicy], told[supervise.CauseDied]) {
				t.Errorf("the worker-died of a cyber_policy refusal = %+v, want the fields of a death's, %+v, but the cause",
					told[supervise.CauseCyberPolicy], told[supervise.CauseDied])
			}
		})
	}
}

// A child's own architect that fails in a tree that lingers tells nobody, whatever failed it: the
// tree is finished, and nothing of it waits on that architect (claimFailed's guard of a live issue).
// The control is the same failure in a live tree, which tells the architect above
// (TestAWorkerDiedForCyberPolicyPromisesWhatAnyFailuresPromises).
func TestAChildsArchitectThatFailsInALingeringTreeTellsNobody(t *testing.T) {
	t.Parallel()
	root := "LEGION-208"
	linger := time.Now().Add(time.Hour)
	lingering := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root",
		Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &linger}
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child",
		Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"}
	for _, cause := range []supervise.FailureCause{supervise.CauseCyberPolicy, supervise.CauseDied} {
		t.Run(string(cause), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedIssue(t, pool, lingering)
			seedIssue(t, pool, child)
			failed := intake.ClaimFailed{Issue: child.Key, Role: claim.RoleArchitect, Cause: cause, Reason: cyberPolicyFailure,
				Budgets: supervise.Budgets{}, Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}}
			if _, err := intake.ApplyFact(context.Background(), pool, "supervise", "worker-died-architect", failed, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the architect's failed claim: %v", err)
			}
			if notices := noticesOfKind(t, pool, child.Key, "worker-died"); len(notices) != 0 {
				t.Fatalf("the failure of the child's own architect in a lingering tree told %+v, want nobody told", notices)
			}
		})
	}
}

// The checking role of a production check is started again by the look after a failed one, a
// start of the daemon's own, so its worker-died names that look (checkRoleFailed: RetryLook and
// RetryAt), for a checking role that failed on OpenAI's cyber-policy refusal as for one a provider
// error that cannot clear failed. The daemon before retried the first by no look, and its
// worker-died said that the role does not start again by itself.
func TestAProductionCheckRoleFailedForCyberPolicyNamesTheLookThatRetriesIt(t *testing.T) {
	t.Parallel()
	for _, cause := range []supervise.FailureCause{supervise.CauseCyberPolicy, supervise.CauseProviderError} {
		t.Run(string(cause), func(t *testing.T) {
			rig := childCheckRig(t)
			rig.apply("tester-failed", intake.ClaimFailed{Issue: "LEGION-209", Role: claim.RoleTester, Cause: cause,
				Reason:  "a provider error that cannot clear ended this claim's turn",
				Budgets: supervise.Budgets{LaunchFailures: 3}, Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}})
			notices := noticesOfKind(t, rig.pool, "LEGION-209", "worker-died")
			if len(notices) != 1 {
				t.Fatalf("the outbox holds %d worker-died notices of the ended look, want one", len(notices))
			}
			if died := notices[0]; died.RetryLook != 2 || died.RetryAt.IsZero() || died.RetryAtBound {
				t.Fatalf("the worker-died = %+v, want the look that retries the claim (retry_look 2, with the time)", died)
			}
		})
	}
}
