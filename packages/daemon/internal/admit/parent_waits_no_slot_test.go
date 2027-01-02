package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const pnForwardMerge = "merge the default branch main into the branch, push, and complete with a new handoff record"

const pnBaseMerge = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result you decide at the head with an `--observed` line naming that base commit, or, for a carried pass, name that commit in its `--reason`; size the round over the whole tested tree's difference."

func pnMergedChildren(parent string, merged ...string) string {
	return "These Dispatch children of " + parent + " merged during the wait: " + strings.Join(merged, ", ")
}

func pnMerged(child string, number int) string {
	return fmt.Sprintf("%s (pull request acme/widgets#%d)", child, number)
}

func pnChildMerged(t *testing.T, pool *pgxpool.Pool, child, parent string, number int) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: child, Tree: parent, Parent: record.ParentOf(parent), Phase: phase.Done, Generation: 1,
		Status: "done", DispatchStatus: "done", Rank: child, HandedOver: true, LastDispatchSeq: 2})
	seedPullRequest(t, pool, child, number, record.PullRequestMerged)
	spMirror(t, pool, child, "done", parent, 2)
}

func pnAsksNoForwardMerge(t *testing.T, what, task string) {
	t.Helper()
	if strings.Contains(task, pnForwardMerge) || strings.Contains(task, spMergeLine) {
		t.Fatalf("%s = %q, want it to ask for no forward merge and to carry no %s", what, task, spMergeLine)
	}
}

func pnBaseMergeTimes(t *testing.T, what, task string, want int) {
	t.Helper()
	if got := strings.Count(task, pnBaseMerge); got != want {
		t.Fatalf("%s = %q, which carries the base-merge sentence %d times; want %d: %q", what, task, got, want, pnBaseMerge)
	}
}

func pnAdmission(t *testing.T, pool *pgxpool.Pool, cap int) *Admission {
	t.Helper()
	pods, err := claimStore(t, pool).PodRecordsOf(testProject)
	if err != nil {
		t.Fatalf("the pod records of %s: %v", testProject, err)
	}
	admission := quiet(t, cap)
	admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow }, Pods: pods}, nil, workflowtest.Core)
	return admission
}

func pnSession(t *testing.T, pool *pgxpool.Pool, token claim.Token) string {
	t.Helper()
	var session string
	if err := pool.QueryRow(context.Background(), `select session from claims where token = $1`, string(token)).Scan(&session); err != nil {
		t.Fatalf("read the session of %s: %v", token, err)
	}
	return session
}

func pnState(t *testing.T, pool *pgxpool.Pool, admission *Admission) api.State {
	t.Helper()
	var state api.State
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if state, err = projection.Project(context.Background(), projection.Inputs{Tx: tx, Store: record.NewStore(), Project: testProject,
			Steps: admission.engine.GatedSteps(), Now: fixedNow}); err != nil {
			t.Fatalf("project the state: %v", err)
		}
	})
	return state
}

func pnBlocked(state api.State, key string) ([]string, bool) {
	for _, row := range state.Admission.Blocked {
		if row.Issue == key {
			return row.BlockedBy, true
		}
	}
	return nil, false
}

func pnWorkerStart(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.SuperviseRequest {
	t.Helper()
	var found *record.SuperviseRequest
	for _, effect := range effects(t, pool) {
		if start, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == key && start.Op == "start" && start.Role == role && start.Task != "" {
			found = &start
		}
	}
	if found == nil {
		t.Fatalf("no start of the %s of %s carries a task; outbox %+v", role, key, effects(t, pool))
	}
	return *found
}

func pnMovedParent(t *testing.T, from phase.Phase, seed func(*testing.T, *pgxpool.Pool), source string, fact intake.Fact,
	start phase.Phase, cause string,
) (*pgxpool.Pool, *Admission, record.ChildrenWait) {
	t.Helper()
	pool := migratedPool(t)
	admission, wait := pnMoveParent(t, pool, from, seed, source, fact, start, cause)
	return pool, admission, wait
}

func pnMoveParent(t *testing.T, pool *pgxpool.Pool, from phase.Phase, seed func(*testing.T, *pgxpool.Pool), source string, fact intake.Fact,
	start phase.Phase, cause string,
) (*Admission, record.ChildrenWait) {
	t.Helper()
	admission := pnAdmission(t, pool, 2)
	spSeedParent(t, pool, spParent, from, record.MainRule.PhaseKeepsSlot(from), nil)
	pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "todo", spParent)
	if seed != nil {
		seed(t, pool)
	}
	pwApplied(t, pool, admission, source, "move", pwRouted(t, pool, fact))
	return admission, pwHeld(t, pool, spParent, start, cause, spChild+" (todo)")
}
