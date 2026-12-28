package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const pnForwardMerge = "merge the default branch main into the branch, push, and complete with a new handoff record"

const pnBaseMerge = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result at the head with an `--observed` line naming that base commit, a carried pass too; size the round over the whole tested tree's difference."

func pnMergedChildren(parent string, merged ...string) string {
	return "These Dispatch children of " + parent + " merged during the wait: " + strings.Join(merged, ", ")
}

func pnMerged(child string, number int) string {
	return fmt.Sprintf("%s (pull request acme/widgets#%d)", child, number)
}

const pnImplementHandoffRead = "dispatch handoff-read --issue LEGION-300 --phase implement --version 2"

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

func pnLingering() *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
}

func pnEndPod(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set state = $2 where issue = $1`,
		key, string(supervise.StateQueued)); err != nil {
		t.Fatalf("end the sessions of the claims of %s: %v", key, err)
	}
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

func pnHeldRow(state api.State, key string) (api.HeldIssue, bool) {
	for _, row := range state.Admission.Held {
		if row.Issue == key {
			return row, true
		}
	}
	return api.HeldIssue{}, false
}

func pnInNeitherList(t *testing.T, state api.State, key string) {
	t.Helper()
	if slices.Contains(state.Admission.Active, key) || slices.Contains(state.Admission.Waiting, key) {
		t.Fatalf("admission.active = %v, admission.waiting = %v; want %s in neither", state.Admission.Active, state.Admission.Waiting, key)
	}
}

func pnSlotted(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var keys []string
	for _, slot := range slots(t, pool) {
		keys = append(keys, slot.Issue)
	}
	slices.Sort(keys)
	return keys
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

func pnChildDone(t *testing.T, pool *pgxpool.Pool, admission *Admission) record.Issue {
	t.Helper()
	pnChildMerged(t, pool, spChild, spParent, 51)
	spPass(t, pool, admission)
	return issue(t, pool, spParent)
}

type pnHeldStart struct {
	start  phase.Phase
	from   phase.Phase
	seed   func(*testing.T, *pgxpool.Pool)
	source string
	fact   intake.Fact
	cause  string
}

func pnHeldStarts(t *testing.T) []pnHeldStart {
	t.Helper()
	const replan = "the plan missed the empty list"
	return []pnHeldStart{
		{start: phase.Planning, from: phase.Accepting, source: "api",
			fact:  intake.BackwardMove{Issue: spParent, Requester: claim.RoleArchitect, To: phase.Planning, Reason: replan},
			cause: "moved back to planning by the architect: " + replan},
		{start: phase.Implementing, from: phase.Testing, source: "api",
			fact: intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester, Claim: pwRoleToken(t, spParent, claim.RoleTester), Summary: "the empty list panics",
				Verdict: "fail", Commit: "head-42", HandoffRecord: "test-1", HandoffVersion: 1},
			cause: "the tester completed testing"},
		{start: phase.Testing, from: phase.Implementing, source: "api",
			fact: intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer),
				Summary: "implemented", Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1},
			cause: "the implementer completed implementing"},
		{start: phase.Reviewing, from: phase.Testing, source: "api",
			fact: intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester, Claim: pwRoleToken(t, spParent, claim.RoleTester), Summary: "every check passed",
				Verdict: "pass", Commit: "head-42", HandoffRecord: "test-1", HandoffVersion: 1},
			cause: "the tester completed testing"},
		{start: phase.Accepting, from: phase.Reviewing, seed: func(t *testing.T, pool *pgxpool.Pool) { pwReviewed(t, pool) }, source: "github",
			fact: pwReview("APPROVED", "the change is right"), cause: "a review approved the head"},
	}
}

func pnReturnsAs(held phase.Phase, merged bool) phase.Phase {
	if merged || held == phase.Planning || held == phase.Implementing {
		return held
	}
	return phase.Testing
}

func pnReturnsWhereItTakes(t *testing.T, held pnHeldStart, merged bool) {
	pool, admission, wait := pnMovedParent(t, held.from, held.seed, held.source, held.fact, held.start, held.cause)
	if merged {
		pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"})
		if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren {
			t.Fatalf("the parent after its merge = %s, want awaiting_children still", got.Phase)
		}
	}
	entries := map[claim.Role]int64{}
	for _, role := range claim.Roles {
		entries[role] = roleEntry(t, pool, spParent, role)
	}

	back := pnChildDone(t, pool, admission)

	to := pnReturnsAs(held.start, merged)
	if back.Phase != to || back.ChildrenWait != nil {
		t.Fatalf("the parent after its child is done = phase %s, held start %+v; want %s with nothing held", back.Phase, back.ChildrenWait, to)
	}
	role := recordtest.LineRole(to)
	starts := pwWorkerStarts(t, pool, spParent)
	if role == claim.RoleArchitect {
		if len(starts) != 0 {
			t.Fatalf("starts of %s = %+v, want none: no worker starts in accepting", spParent, starts)
		}
		if told := spNotices(t, pool, spParent); len(told) != 2 || !strings.Contains(told[1].Reason, "It waits on your sign_off") {
			t.Fatalf("awaiting-children notices = %+v, want the move's and the return's, which tells the architect the issue waits on its sign_off", told)
		}
		for _, role := range claim.Roles {
			if got := roleEntry(t, pool, spParent, role); got != entries[role] {
				t.Fatalf("the %s's entry after the return = %d, want it on entry %d still: a return that starts no role raises no entry", role, got, entries[role])
			}
		}
		return
	}
	if len(starts) != 1 || starts[0].role != role {
		t.Fatalf("starts of %s = %+v, want the %s's one start", spParent, starts, role)
	}
	work := starts[0].task
	pnAsksNoForwardMerge(t, "the "+string(role)+"'s task", work)
	if run := entryRun(t, pool, spParent, role); run.Entry.Entry != entries[role]+1 || !run.Entry.MovedBack || run.Entry.From != phase.AwaitingChildren {
		t.Fatalf("the %s's run after the return = %+v, want a new entry above %d raised as a move back out of awaiting_children", role, run.Entry, entries[role])
	}
	named := pnMergedChildren(spParent, pnMerged(spChild, 51))
	switch {
	case merged:
		want := 0
		if to == phase.Testing {
			want = 1
		}
		kept := withoutBranchCreation(wait.Task)
		if !strings.HasPrefix(work, kept) || !strings.Contains(work, named) {
			t.Fatalf("the %s's task = %q, want the held task without its branch creation, %q, followed by %q", role, work, kept, named)
		}
		pnBaseMergeTimes(t, "the "+string(role)+"'s task", work, want)
	case held.start == phase.Planning || held.start == phase.Implementing:
		if !strings.HasPrefix(work, wait.Task) || !strings.Contains(work, named) {
			t.Fatalf("the %s's task = %q, want the held task %q followed by %q", role, work, wait.Task, named)
		}
	default:
		for _, want := range []string{"Phase: testing.", "start of " + string(held.start), wait.Reason, named} {
			if !strings.Contains(work, want) {
				t.Fatalf("the tester's task = %q, want it to say %q", work, want)
			}
		}
		pnBaseMergeTimes(t, "the tester's task", work, 1)
	}
}

type pnParentKind struct {
	name   string
	parent bool
	seed   func(t *testing.T, pool *pgxpool.Pool, key, child string)
}

func pnParentKinds() []pnParentKind {
	done := func(t *testing.T, pool *pgxpool.Pool, key, child string) {
		seedMirrorChild(t, pool, child, "done", key)
	}
	return []pnParentKind{
		{name: "a parent that waited on its children", parent: true, seed: func(t *testing.T, pool *pgxpool.Pool, key, child string) {
			done(t, pool, key, child)
			waited := fixedNow.Add(-3 * time.Hour)
			waiting := issue(t, pool, key)
			waiting.ChildrenWaitedAt = &waited
			putIssue(t, pool, waiting)
		}},
		{name: "a parent whose children all finished before its first phase", parent: true, seed: done},
		{name: "an issue with no child", seed: func(*testing.T, *pgxpool.Pool, string, string) {}},
	}
}

type pnTestingPath struct {
	name    string
	key     string
	child   string
	returns bool
	resume  bool
	seed    func(*testing.T, *pgxpool.Pool) *Admission
	move    func(*testing.T, *pgxpool.Pool, *Admission)
}

func pnTestingPaths(t *testing.T) []pnTestingPath {
	t.Helper()
	slotted := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
		spSeedParent(t, pool, spParent, at, record.MainRule.PhaseKeepsSlot(at), nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	}
	testerOnItsEntry := func(t *testing.T, pool *pgxpool.Pool, state supervise.ClaimState) claim.Token {
		token := putWorkerClaim(t, pool, spParent, spParent, claim.RoleTester, 1, state)
		markGivenEntry(t, pool, token, 3)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleTester, Claim: token}, 3, pwTask(spParent, phase.Testing), fixedNow.Add(-time.Hour))
		return token
	}
	implemented := intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer),
		Summary: "implemented", Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1}
	returned := func(merged bool) func(*testing.T, *pgxpool.Pool) *Admission {
		return func(t *testing.T, pool *pgxpool.Pool) *Admission {
			admission, _ := pnMoveParent(t, pool, phase.Implementing, nil, "api", implemented, phase.Testing, "the implementer completed implementing")
			if merged {
				pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"})
			}
			return admission
		}
	}
	theChildDone := func(t *testing.T, pool *pgxpool.Pool, admission *Admission) { pnChildDone(t, pool, admission) }
	const root, member, memberChild = "LEGION-208", "LEGION-209", "LEGION-210"
	return []pnTestingPath{
		{name: "the transition after the implementer's completion", key: spParent, child: spChild,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				slotted(t, pool, phase.Implementing)
				return pwAdmission(t, 2)
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "api", "implemented", implemented)
			}},
		{name: "the architect's request_backward_move from accepting to testing", key: spParent, child: spChild,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				slotted(t, pool, phase.Accepting)
				return pwAdmission(t, 2)
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "api", "back", pwRouted(t, pool, intake.BackwardMove{Issue: spParent, Requester: claim.RoleArchitect,
					To: phase.Testing, Reason: "the checks must run again"}))
			}},
		{name: "the operator's fresh restart of the tester", key: spParent, child: spChild, seed: pwFailedTestingEntry,
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "api", "fresh-restart", intake.RestartPhase{Issue: spParent, Role: claim.RoleTester, FreshSession: true})
			}},
		{name: "the operator's restart of the tester", key: spParent, child: spChild, seed: pwFailedTestingEntry,
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "api", "restart", intake.RestartPhase{Issue: spParent, Role: claim.RoleTester})
			}},
		{name: "the return of a held testing with its pull request open", key: spParent, returns: true, seed: returned(false), move: theChildDone},
		{name: "the return of a held testing whose pull request merged during the wait", key: spParent, returns: true, seed: returned(true),
			move: theChildDone},
		{name: "the catch-up of the tester's ready claim", key: spParent, child: spChild, resume: true,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				slotted(t, pool, phase.Testing)
				testerOnItsEntry(t, pool, supervise.StateReady)
				return pwAdmission(t, 2)
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "supervisor", "ready", intake.ClaimReady{Issue: spParent, Role: claim.RoleTester, Launch: 1})
			}},
		{name: "the boot's start of the tester whose session the daemon ended", key: spParent, child: spChild, resume: true,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				slotted(t, pool, phase.Testing)
				testerOnItsEntry(t, pool, supervise.StateQueued)
				return pwAdmission(t, 2)
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "daemon", "boot", intake.DaemonBooted{Boot: 1})
			}},
		{name: "a re-admitted tree's promotion of its tester", key: member, child: memberChild, resume: true,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
					Title: "root", Tree: root, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", LastDispatchSeq: 1})
				putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
					Title: "member", Tree: root, Parent: record.ParentOf(root), Phase: phase.Testing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1})
				putWorkerClaim(t, pool, root, member, claim.RoleTester, 1, supervise.StateQueued)
				confirmNeverMerged(t, pool, root)
				return newAdmission(t, 1, nil)
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				apply(t, pool, admission, "readmit", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
					Status: "todo", Title: "root", Rank: "A", HandedOver: handed},
					workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Linger: time.Hour,
						Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core))
			}},
		{name: "the pass's send of an entry whose run names no task", key: spParent, child: spChild, resume: true,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				slotted(t, pool, phase.Testing)
				seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleTester, Claim: pwRoleToken(t, spParent, claim.RoleTester)},
					3, "", fixedNow.Add(-time.Hour))
				return pwAdmission(t, 2)
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyFactPass(t, pool, admission, "pass")
			}},
	}
}

func pnAsksTheBaseMergeRun(t *testing.T, path pnTestingPath, kind pnParentKind) {
	pool := migratedPool(t)
	admission := path.seed(t, pool)
	if !path.returns {
		kind.seed(t, pool, path.key, path.child)
	}

	path.move(t, pool, admission)

	if got := issue(t, pool, path.key); got.Phase != phase.Testing {
		t.Fatalf("%s after %s = phase %s, want testing", path.key, path.name, got.Phase)
	}
	work := pnWorkerStart(t, pool, path.key, claim.RoleTester).Task
	if path.resume && !strings.Contains(work, "Resume the existing phase work.") {
		t.Fatalf("the tester's task after %s = %q, want the phase's resume task", path.name, work)
	}
	want := 0
	if kind.parent {
		want = 1
	}
	pnBaseMergeTimes(t, "the tester's task after "+path.name, work, want)
}

func withoutBranchCreation(task string) string {
	lines := strings.Split(task, "\n")
	return strings.Join(slices.DeleteFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, "Run `legion working-copy --branch ")
	}), "\n")
}
