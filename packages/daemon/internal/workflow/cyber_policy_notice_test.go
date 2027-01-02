package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const cyberPolicyFailure = "a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: OpenAI's cyber_policy refusal of this session's content"

func TestAWorkerDiedForCyberPolicyPromisesWhatAnyFailuresPromises(t *testing.T) {
	t.Parallel()
	root := "LEGION-208"
	liveRoot := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child",
		Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"}
	apply := func(t *testing.T, pool *pgxpool.Pool, role claim.Role, cause supervise.FailureCause) {
		t.Helper()
		failed := intake.ClaimFailed{Issue: child.Key, Role: role, Cause: cause, Reason: cyberPolicyFailure,
			Budgets: supervise.Budgets{}, Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}}
		if role == claim.RoleArchitect {
			seedIssuesArchitect(t, pool, child.Key, supervise.StateFailed)
			failed.Launch = 1
		}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "worker-died-"+string(role), failed, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the %s's failed claim: %v", role, err)
		}
	}
	for _, cause := range []supervise.FailureCause{supervise.CauseCyberPolicy, supervise.CauseDied} {
		for _, tc := range []struct {
			name string
			role claim.Role
		}{
			{"a child's own architect", claim.RoleArchitect},
			{"a role outside its issue's phase", claim.RoleReviewer},
			{"the phase's worker", claim.RoleTester},
		} {
			t.Run(string(cause)+": "+tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				seedAt(t, pool, liveRoot, liveRoot.Phase)
				seedAt(t, pool, child, child.Phase)
				apply(t, pool, tc.role, cause)
				if got := storedIssue(t, pool, child.Key); got.Phase != phase.Testing || got.Hold != nil {
					t.Errorf("the child stands in %s with hold %+v, want testing with no hold", got.Phase, got.Hold)
				}
				starts := architectStartsOf(t, pool, child.Key)
				notices := noticesOfKind(t, pool, child.Key, "worker-died")
				if tc.role == claim.RoleReviewer {
					if len(notices) != 0 || len(starts) != 0 {
						t.Fatalf("the out-of-phase reviewer produced notices %+v and starts %+v, want neither", notices, starts)
					}
					return
				}
				if len(notices) != 1 {
					t.Fatalf("worker-died notices = %+v, want one", notices)
				}
				notice := notices[0]
				if notice.Role != tc.role || notice.Failure == nil || notice.Failure.Cause != string(cause) {
					t.Fatalf("the failed %s's notice is %+v, want the failure with cause %s", tc.role, notice, cause)
				}
				if strings.Contains(notice.Reason, "does not start again by itself") {
					t.Errorf("the worker-died says %q, which denies the start of the daemon's own that comes", notice.Reason)
				}
				if tc.role == claim.RoleTester && notice.Reason != "" {
					t.Errorf("the phase worker has a separate reason %q beside the recorded failure", notice.Reason)
				}
				if tc.role == claim.RoleArchitect {
					if len(starts) != 1 || starts[0].RetryFailedLaunch == nil || *starts[0].RetryFailedLaunch != 1 ||
						notice.ChildArchitectFailure == nil || notice.ChildArchitectFailure.Launch != 1 {
						t.Fatalf("starts %+v and notice %+v, want one retry and notice of the architect's failed launch", starts, notice)
					}
				} else if len(starts) != 0 || notice.ChildArchitectFailure != nil {
					t.Fatalf("the %s's failure produced starts %+v and notice %+v, want only its worker notice", tc.role, starts, notice)
				}
			})
		}
	}
}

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
			seedAt(t, pool, lingering, lingering.Phase)
			seedAt(t, pool, child, child.Phase)
			seedIssuesArchitect(t, pool, child.Key, supervise.StateFailed)
			failed := intake.ClaimFailed{Issue: child.Key, Role: claim.RoleArchitect, Launch: 1, Cause: cause, Reason: cyberPolicyFailure,
				Budgets: supervise.Budgets{}, Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "worker-died-architect", failed, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the architect's failed claim: %v", err)
			}
			if notices := noticesOfKind(t, pool, child.Key, "worker-died"); len(notices) != 0 {
				t.Fatalf("the failure of the child's own architect in a lingering tree told %+v, want nobody told", notices)
			}
		})
	}
}

func TestAProductionCheckRoleFailedForCyberPolicyNamesItsCauseAndTheChecksNotRunClose(t *testing.T) {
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
			reason := notices[0].Reason
			for _, want := range []string{"; its cause is " + string(cause), "; the check closed as not run, since Legion starts no production look"} {
				if !strings.Contains(reason, want) {
					t.Fatalf("the worker-died says %q, want it to say %q", reason, want)
				}
			}
			if strings.Contains(reason, "retries") {
				t.Fatalf("the worker-died says %q, which promises a retry", reason)
			}
		})
	}
}
