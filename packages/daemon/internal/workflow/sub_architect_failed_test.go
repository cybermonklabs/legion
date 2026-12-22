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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A child's own architect's claim failing holds nothing, even at accepting, its own phase. While
// that claim no longer holds its role the child's notices go on up to the architect above it,
// which must hear why: the failure is one worker-died on the child, naming the architect, the
// child's phase and the failure the fact carries, whose reason names the child and says its
// notices come to the reader until the daemon starts the child's architect again. The owner walk
// sends it above the child (record.OwningArchitect). The controller hears nothing of it, since an
// architect inside the tree is left to act. A done child, a child that left the workflow and a
// child of a lingering tree tell nobody: a done child's claims were closed (retired, sessions
// kept), a parked child's had their sessions ended, and a lingering tree holds its members where they stood.
func TestASubArchitectsFailedClaimTellsTheArchitectAboveIt(t *testing.T) {
	t.Parallel()
	const sentence = "the architect's process died with its catch-up outstanding, and its relaunches ran out"
	root, until := "LEGION-208", time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	liveRoot := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child",
		Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"}
	// apply fails the child's architect claim, with every count against its own limit and no two
	// pairs alike, so a notice that paired a count with another's limit reads differently.
	apply := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		failed := intake.ClaimFailed{Issue: child.Key, Role: claim.RoleArchitect, Reason: sentence, Death: "the pod was evicted", Cause: supervise.CauseDied,
			Budgets: supervise.Budgets{LaunchFailures: 1, Deaths: 3, PromptFailures: 2, PromptRetires: 1},
			Limits:  supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "sub-architect-failed", failed, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the child architect's failed claim: %v", err)
		}
	}

	t.Run("a child in the workflow", func(t *testing.T) {
		pool := migratedPool(t)
		seedAt(t, pool, liveRoot, phase.Implementing)
		seedAt(t, pool, child, phase.Testing)
		before := storedIssue(t, pool, child.Key)

		apply(t, pool)
		if after := storedIssue(t, pool, child.Key); !reflect.DeepEqual(after, before) || after.Phase != phase.Testing || after.Hold != nil {
			t.Fatalf("the child after its architect's failure = %#v, want it as it was, in testing and not held", after)
		}
		// One row in the whole outbox: the worker-died, and no controller copy beside it.
		assertOutboxKinds(t, pool, []string{string(record.OutboxKindNotice)})
		died := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Testing,
			Reason: "LEGION-209's own architect failed; its notices come to you until it runs again, and the daemon starts it again at LEGION-209's next phase start",
			Failure: &record.NoticeFailure{Cause: string(supervise.CauseDied), Detail: sentence,
				LaunchFailures: record.FailureBudget{Count: 1, Limit: 3},
				Deaths:         record.FailureBudget{Count: 3, Limit: 3},
				PromptFailures: record.FailureBudget{Count: 2, Limit: 5},
				PromptRetires:  record.FailureBudget{Count: 1, Limit: 2},
				Death:          "the pod was evicted"}}
		if got, want := noticeRows(t, pool), []record.OutboxPayload{died}; !sameNotices(got, want) {
			t.Fatalf("notice rows = %+v, want %+v: one worker-died naming the failure", got, want)
		}
		var on string
		if err := pool.QueryRow(t.Context(), "select issue from outbox where kind = $1", string(record.OutboxKindNotice)).Scan(&on); err != nil {
			t.Fatalf("read the worker-died's issue: %v", err)
		}
		if on != child.Key {
			t.Fatalf("the worker-died is queued on %s, want the child %s", on, child.Key)
		}
	})

	for _, tc := range []struct {
		name        string
		root, child record.Issue
	}{
		{
			name: "a done child",
			root: liveRoot,
			child: func() record.Issue {
				done := child
				done.Phase, done.Status = phase.Done, "done"
				return done
			}(),
		},
		{
			name: "a child that left the workflow",
			root: liveRoot,
			child: func() record.Issue {
				left := child
				left.Phase, left.Status = phase.Done, "backlog"
				return left
			}(),
		},
		{
			name: "a child of a lingering tree",
			root: func() record.Issue {
				lingering := liveRoot
				lingering.Phase, lingering.Status, lingering.LingerUntil = phase.Done, "done", &until
				return lingering
			}(),
			child: child,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, tc.root, tc.root.Phase)
			seedAt(t, pool, tc.child, tc.child.Phase)
			before := storedIssue(t, pool, tc.child.Key)

			apply(t, pool)
			if after := storedIssue(t, pool, tc.child.Key); !reflect.DeepEqual(after, before) {
				t.Fatalf("the child after its architect's failure = %#v, want it as it was, %#v", after, before)
			}
			assertOutboxKinds(t, pool, []string{})
		})
	}
}

// Repeated deaths are told apart from failed launches (design row 32), in the failure cause and in
// the worker-died notice that carries it: a claim whose process kept dying fails `died`, and its
// notice names that cause with the deaths it ran out of and what the runtime said of the last
// death; one whose launches kept being refused fails `launch_refused`, and its notice names that
// cause with the launch failures it ran out of and what the launcher said of the last refusal.
func TestTheWorkerDiedNoticeTellsRepeatedDeathsFromFailedLaunches(t *testing.T) {
	t.Parallel()
	root := "LEGION-208"
	liveRoot := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child",
		Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"}
	limits := supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}
	for _, tc := range []struct {
		name   string
		failed intake.ClaimFailed
		want   record.NoticeFailure
	}{
		{
			name: "repeated deaths",
			failed: intake.ClaimFailed{Issue: child.Key, Role: claim.RoleArchitect, Reason: "the process died three times", Death: "the pod was evicted",
				Cause: supervise.CauseDied, Budgets: supervise.Budgets{Deaths: 3}, Limits: limits},
			want: record.NoticeFailure{Cause: string(supervise.CauseDied), Detail: "the process died three times",
				LaunchFailures: record.FailureBudget{Limit: 3}, Deaths: record.FailureBudget{Count: 3, Limit: 3},
				PromptFailures: record.FailureBudget{Limit: 5}, PromptRetires: record.FailureBudget{Limit: 2}, Death: "the pod was evicted"},
		},
		{
			name: "failed launches",
			failed: intake.ClaimFailed{Issue: child.Key, Role: claim.RoleArchitect, Reason: "the launcher refused three launches", StartFailure: "the pod's launcher refused the start",
				Cause: supervise.CauseLaunchRefused, Budgets: supervise.Budgets{LaunchFailures: 3}, Limits: limits},
			want: record.NoticeFailure{Cause: string(supervise.CauseLaunchRefused), Detail: "the launcher refused three launches",
				LaunchFailures: record.FailureBudget{Count: 3, Limit: 3}, Deaths: record.FailureBudget{Limit: 3},
				PromptFailures: record.FailureBudget{Limit: 5}, PromptRetires: record.FailureBudget{Limit: 2}, StartFailure: "the pod's launcher refused the start"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, liveRoot, phase.Implementing)
			seedAt(t, pool, child, phase.Testing)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "failed-"+string(tc.failed.Cause), tc.failed,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the child architect's failed claim: %v", err)
			}
			rows := noticeRows(t, pool)
			if len(rows) != 1 {
				t.Fatalf("notice rows = %+v, want one worker-died", rows)
			}
			died, ok := rows[0].(record.Notice)
			if !ok || died.Kind != "worker-died" || died.Failure == nil || !reflect.DeepEqual(*died.Failure, tc.want) {
				t.Fatalf("the notice = %+v, want a worker-died whose failure is %+v", rows[0], tc.want)
			}
		})
	}
}
