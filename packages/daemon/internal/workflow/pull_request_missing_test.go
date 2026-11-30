package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The pass lists GitHub before it applies what it found, and the record can change in between, so
// the workflow tells the architect a pull request is missing only while the issue still waits for
// one at the completion the pass named: in implementing, its implementer's handoff at that commit,
// and no open or merged pull request recorded. A pull request recorded closed is not an open one;
// one recorded merged told the architect (pr-merged), and a completion moves the issue on it.
func TestAMissingPullRequestIsToldOnlyWhileTheCompletionWaitsForOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		phase    phase.Phase
		handoff  string
		recorded record.PullRequestState
		told     bool
	}{
		{"the completion waits with no pull request", phase.Implementing, "handoff", "", true},
		{"the completion waits with its pull request closed", phase.Implementing, "handoff", record.PullRequestClosed, true},
		{"an open pull request is recorded since", phase.Implementing, "handoff", record.PullRequestOpen, false},
		{"its pull request merged since", phase.Implementing, "handoff", record.PullRequestMerged, false},
		{"the implementer completed again at another commit", phase.Implementing, "later", "", false},
		{"the issue moved on", phase.Testing, "handoff", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
				Title: "root", Phase: tc.phase, Generation: 1, Status: "in_progress", Rank: "U"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: tc.handoff})
			if tc.recorded != "" {
				seedPR(t, pool, record.PullRequest{State: tc.recorded, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "handoff", Failing: []string{}})
			}
			fact := intake.PullRequestMissing{Issue: "LEGION-208", Repo: "sjawhar/legion", Branch: "legion/LEGION-208", HandoffCommit: "handoff"}
			if _, err := intake.ApplyFact(context.Background(), pool, "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			if told := slices.Contains(noticeKinds(t, pool, "LEGION-208"), "pull-request-missing"); told != tc.told {
				t.Fatalf("pull-request-missing told: %v, want %v (notices %v)", told, tc.told, noticeKinds(t, pool, "LEGION-208"))
			}
		})
	}
}

// The notice tells the architect who opens the missing pull request: the claim that works the
// implementer's step (workerClaim). Where that claim is another agent's, here key a's agent,
// `…-checker`, which the implementer's row names on its step, the notice names that claim's topic,
// and not a topic spelled from the role, which reaches the implementer's own claim. Where it is the
// owner's, as on an issue of the group owner-alone whose owner reported its step 1 while no pull
// request is recorded, the notice says the step is the owner's, names the owner's topic, and says
// that the owner opens the pull request from the branch itself, which is true for the owner and for
// an architect above it that reads the notice while the owner's claim does not hold its role; it
// asks nobody to tell an implementer. The fault the second row catches is a notice that has the
// owner tell itself through its own topic.
func TestAMissingPullRequestNamesTheTopicOfTheImplementersStepWorker(t *testing.T) {
	t.Parallel()
	const keyed = "legion-legion-legion-208-checker"
	for _, tc := range []struct {
		name string
		// seed records LEGION-208 in implementing, its implementer's completion recorded and no pull
		// request open, and returns the engine the fact is applied through and the handoff commit.
		seed func(t *testing.T, pool *pgxpool.Pool) (*Engine, string)
		// want is words the notice's reason holds, and wantNot words it must not hold ("" for none).
		want, wantNot string
	}{
		{
			name: "a keyed agent works the implementer's step",
			seed: func(t *testing.T, pool *pgxpool.Pool) (*Engine, string) {
				seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
					Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: keyed, StepTask: "a", StepPlace: 1, Entry: 1, HandoffCommit: "handoff"})
				return testEngine(config.DesignGateRootIssues, nil), "handoff"
			},
			want: "envoy_publish to `notifications.role." + keyed + "`",
		},
		{
			name: "the owner works the one step of an issue of owner-alone",
			seed: func(t *testing.T, pool *pgxpool.Pool) (*Engine, string) {
				engine := returnEngine()
				seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
					Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
				seedTreeLifecycle(t, pool, "LEGION-208")
				drawnInto(t, pool, "LEGION-208", "planning", "c", "owner-alone")
				firstStep(t, pool, engine, "LEGION-208")
				ownerReportsStep1(t, pool, engine, "LEGION-208")
				assertWalksAt(t, pool, engine, "LEGION-208", phase.Implementing, stepPlace(1))
				if row := roleRowOf(t, pool, engine, "LEGION-208", claim.RoleImplementer); row.HandoffCommit != stepHead {
					t.Fatalf("the implementer's row after the owner's report of step 1 = %+v, want its handoff at %s", row, stepHead)
				}
				return engine, stepHead
			},
			want:    "Its implementer's step is its owner's (`notifications.role.legion-legion-legion-208-architect`): that architect opens the pull request from legion/LEGION-208 itself",
			wantNot: "Tell its implementer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, handoff := tc.seed(t, pool)
			fact := intake.PullRequestMissing{Issue: "LEGION-208", Repo: "sjawhar/legion", Branch: "legion/LEGION-208", HandoffCommit: handoff}
			if _, err := intake.ApplyFact(context.Background(), pool, "github", "missing", fact, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			var reason string
			if err := pool.QueryRow(context.Background(), `select payload->>'reason' from outbox where kind = 'notice' and payload->>'kind' = 'pull-request-missing'`).Scan(&reason); err != nil {
				t.Fatalf("read the notice: %v", err)
			}
			if !strings.Contains(reason, tc.want) {
				t.Fatalf("the notice says %q, want it naming %q", reason, tc.want)
			}
			if tc.wantNot != "" && strings.Contains(reason, tc.wantNot) {
				t.Fatalf("the notice says %q, want it naming no %q", reason, tc.wantNot)
			}
		})
	}
}
