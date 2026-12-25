package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type wakeChild struct {
	key, parent string
	generation  uint64
	rank        string
	pr          int
	head        string
}

var (
	acceptingChild      = wakeChild{key: "LEGION-209", parent: "LEGION-208", generation: 3, rank: "V", pr: 43, head: "child1"}
	acceptingGrandchild = wakeChild{key: "LEGION-210", parent: "LEGION-209", generation: 5, rank: "W", pr: 44, head: "grandchild1"}
)

func (child wakeChild) seed(t *testing.T, pool *pgxpool.Pool, p phase.Phase, status string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: child.key, Parent: new(child.parent), Repo: "sjawhar/legion", DefaultBranch: "main",
		GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: child.key, Phase: p,
		Generation: child.generation, Status: status, Rank: child.rank, LastDispatchSeq: 1}, p)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child.key, Repo: "sjawhar/legion",
		Number: child.pr, Branch: "legion/" + child.key, HeadSHA: child.head, Failing: []string{}})
}

func (child wakeChild) accepting(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	child.seed(t, pool, phase.Accepting, PhaseStatus(phase.Accepting))
}

func (child wakeChild) releasedArchitect(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedReleasedClaimOf(t, pool, child.key, claim.RoleArchitect, "session-architect-"+child.key, 0)
}

func (child wakeChild) settlement(failing ...string) intake.PullRequestChecks {
	fact := settlement(child.head, failing...)
	fact.Number = child.pr
	return fact
}

func TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt(t *testing.T) {
	t.Parallel()
	for _, owner := range []struct {
		name       string
		seed       func(t *testing.T, pool *pgxpool.Pool)
		issue      string
		pr         int
		head       string
		woken      string
		generation uint64
	}{
		{name: "the root's own acceptance", seed: func(t *testing.T, pool *pgxpool.Pool) { setWakeIssuePhase(t, pool, phase.Accepting) },
			issue: "LEGION-208", pr: 42, head: "head1", woken: "LEGION-208", generation: wakeIssueGeneration},
		{name: "a child's acceptance, owned by its own released architect", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.accepting(t, pool)
			acceptingChild.releasedArchitect(t, pool)
		}, issue: acceptingChild.key, pr: acceptingChild.pr, head: acceptingChild.head,
			woken: acceptingChild.key, generation: acceptingChild.generation},
		{name: "a child without an architect claim", seed: acceptingChild.accepting,
			issue: acceptingChild.key, pr: acceptingChild.pr, head: acceptingChild.head},
		{name: "a grandchild without an architect claim", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.seed(t, pool, phase.Implementing, PhaseStatus(phase.Implementing))
			acceptingChild.releasedArchitect(t, pool)
			acceptingGrandchild.accepting(t, pool)
		}, issue: acceptingGrandchild.key, pr: acceptingGrandchild.pr, head: acceptingGrandchild.head},
	} {
		for _, verdict := range []struct {
			name               string
			failing, cancelled []string
			statuses           []record.CommitStatus
			quotedNames        []string
		}{
			{name: "green"},
			{
				name: "red", failing: []string{`build "linux"`},
				statuses:    []record.CommitStatus{status(`ci "linux"`, "failure", 1)},
				quotedNames: []string{`"build \"linux\""`, `"ci \"linux\""`},
			},
			{name: "cancelled", cancelled: []string{`build "arm64"`}, quotedNames: []string{`"build \"arm64\""`}},
		} {
			t.Run(owner.name+", "+verdict.name, func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				owner.seed(t, rig.pool)
				fact := settlement(owner.head, verdict.failing...)
				fact.Number, fact.Cancelled, fact.Statuses = owner.pr, verdict.cancelled, verdict.statuses
				rig.apply("settled", fact)

				want := []string{string(wakeTokenOf(t, owner.issue, claim.RoleImplementer))}
				if owner.woken == "" {
					noWake(t, rig, "a settlement with no acceptance owner claim")
					want = append(want, string(wakeTokenOf(t, owner.issue, claim.RoleArchitect)))
				} else {
					start := oneWakeOf(t, rig.pool, owner.woken, claim.RoleArchitect, pods.WakeChecks)
					if start.Generation != owner.generation {
						t.Fatalf("the wake starts the architect of %s at generation %d, want %d", owner.woken, start.Generation, owner.generation)
					}
					for _, name := range verdict.quotedNames {
						if !strings.Contains(start.Task, name) {
							t.Errorf("architect wake task does not carry %s as a quoted name; task = %q", name, start.Task)
						}
					}
				}
				told := roleMessageTokens(t, rig.pool)
				slices.Sort(told)
				slices.Sort(want)
				if !slices.Equal(told, want) {
					t.Fatalf("role messages = %v, want %v", told, want)
				}
			})
		}
	}
}

func TestASettlementOfAnAcceptingIssueOutOfTheWorkflowWakesNoArchitect(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	acceptingChild.seed(t, rig.pool, phase.Accepting, "backlog")
	acceptingChild.releasedArchitect(t, rig.pool)
	rig.apply("settled", acceptingChild.settlement())

	if pr := recordedPR(t, rig.pool, acceptingChild.key); pr.CheckedHead != acceptingChild.head {
		t.Fatalf("after the settlement the pull request of %s is settled at %q, want %s: the settlement must apply", acceptingChild.key, pr.CheckedHead, acceptingChild.head)
	}
	noWake(t, rig, "a settlement of an issue in accepting that stands in backlog")
	if resumes := podResumesOf(t, rig.pool, acceptingChild.key); len(resumes) != 0 {
		t.Fatalf("pod resumes of %s = %v, want none", acceptingChild.key, resumes)
	}
	child := issueOf(t, rig.pool, rig.engine, acceptingChild.key)
	if got := settlementWakeRoles(child, child.Hold, child.Running); len(got) != 0 {
		t.Fatalf("the settlement wake roles of a backlog acceptance = %v, want none", got)
	}
	child.Status = PhaseStatus(phase.Accepting)
	if got, want := settlementWakeRoles(child, child.Hold, child.Running), []claim.Role{claim.RoleArchitect}; !slices.Equal(got, want) {
		t.Fatalf("the settlement wake roles of an accepting issue in the workflow = %v, want %v", got, want)
	}
}
