package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type mergedChildRig struct {
	*idleRig
	engine *workflow.Engine
	tester claim.Token
	seen   []string
}

func newMergedChildRig(t *testing.T) *mergedChildRig {
	t.Helper()
	ctx := context.Background()
	r := &mergedChildRig{idleRig: newLeftPodRig(t, false)}
	r.engine = workflow.New(r.issues, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester}, quietLogger(), workflowtest.Core)
	if err := r.machine.Handle(ctx, supervise.RequestEnd{Claim: r.token, Reason: "the rig moves the planner into its pod"}); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
	resumeLeftPlannerInPod(t, r.idleRig, releasedPodUID)

	r.tester = mustClaimToken(t, r.issue.Key, claim.RoleTester)
	stored := supervise.Claim{Token: r.tester, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key, Role: claim.RoleTester,
		TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Session: "ses-tester", SessionFile: "/tmp/tester.jsonl",
		PluginContract: api.DaemonAPIVersion(), Locator: podUpdateLocator(r.tester, r.issue.Key, releasedPodUID)}
	if _, err := r.st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed the child's tester: %v", err)
	}
	if _, err := r.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the child's tester: %v", err)
	}

	child := r.issue
	child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.issues, child, phase.Merging); err != nil {
			return err
		}
		return r.issues.PutPullRequest(ctx, tx, record.PullRequest{Issue: child.Key, Repo: "acme/widgets", Number: 43,
			Branch: "legion/LEGION-209", HeadSHA: "head-43", State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("seed the merging child: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_requests set state = 'merged', base = 'main', merge_sha = 'merge-43', merged_at = now()
		where repo = 'acme/widgets' and number = 43`); err != nil {
		t.Fatal(err)
	}
	if err := store.TransactScoped(r.engine.OpenFact(ctx), r.pool, "take the child's early merge", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.issues.Issue(ctx, tx, child.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the child: %v", err)
		}
		return r.engine.TakeMerge(ctx, tx, *issue, "default", "acme/widgets", 43, false)
	}); err != nil {
		t.Fatalf("take the child's merge: %v", err)
	}
	merged := storedIssueOf(t, ctx, r.pool, r.issues, child.Key)
	if merged.Phase != phase.Done || merged.Status != "retro" {
		t.Fatalf("premise: the merged child stands at %s/%s, want done/retro before its own close", merged.Phase, merged.Status)
	}
	r.note("after the merge", r.rows(t))
	r.drain(t)
	quietPod(t, r.idleRig)
	return r
}

func (r *mergedChildRig) note(what string, rows []string) {
	r.seen = append(r.seen, fmt.Sprintf("%s: rows %v, planner %s, tester %s", what, rows, r.state(r.token), r.state(r.tester)))
}

func (r *mergedChildRig) state(token claim.Token) supervise.ClaimState {
	c, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		return "unread"
	}
	return c.State
}

func (r *mergedChildRig) closes(t *testing.T, who string) []string {
	t.Helper()
	fact := intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "acme/widgets", Seq: 9, Type: "issue.closed", Status: record.DoneStatus,
		Title: "root", Rank: "U", HandedOver: true, StatusChanged: true, PersonActor: "smoke"}
	if who != "root" {
		fact.Key, fact.Title, fact.Rank, fact.Parent, fact.PersonActor = r.issue.Key, "child", "V", "LEGION-208", ""
		if who == "child by the daemon" {
			fact.DaemonActor = true
		} else {
			fact.ActorSession = "ses-agent"
		}
	}
	rows := r.queuedBy(t, func() {
		if _, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", who, fact, r.engine); err != nil {
			t.Fatalf("apply the close of the %s: %v", who, err)
		}
	})
	r.note("close of the "+who, rows)
	r.drain(t)
	r.note("its rows ran", r.rows(t))
	if who == "root" {
		if root := storedIssueOf(t, context.Background(), r.pool, r.issues, "LEGION-208"); !root.Lingers() {
			t.Fatalf("premise: the closed root does not linger: %+v", root)
		}
	}
	return rows
}

func (r *mergedChildRig) pass(t *testing.T) []string {
	t.Helper()
	rows := r.queuedBy(t, func() { idlePasses(r.idleRig) })
	r.note("the pod pass", rows)
	return rows
}

func TestAMergedChildsRolesEndOnceItsRootClosed(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{
		{"root"},
		{"child by the daemon", "root"},
		{"root", "child by the daemon"},
		{"child by an agent", "root"},
		{"root", "child by an agent"},
	} {
		for _, turn := range []bool{false, true} {
			name := strings.Join(order, ", then ")
			if turn {
				name += ", the planner in a turn"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newMergedChildRig(t)
				defer func() { fmt.Printf("CASE %s\n  %s\n", name, strings.Join(r.seen, "\n  ")) }()
				ctx := context.Background()
				if turn {
					if err := r.machine.Handle(ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
						t.Fatal(err)
					}
					testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
					r.note("the planner's turn began", nil)
					if got := r.state(r.token); got != supervise.StateWorking {
						t.Fatalf("premise: the planner = %s, want it in a turn", got)
					}
				}
				for n, who := range order {
					rows := r.closes(t, who)
					if n == 0 && !slices.Contains(rows, "supervise:end_session") && !slices.Contains(rows, "supervise:issue_close") {
						t.Errorf("the first close, of the %s, queued %v; want it to end the merged child's roles", who, rows)
					}
				}
				if turn && r.state(r.token) == supervise.StateWorking {
					r.pass(t)
					r.drain(t)
					r.note("the pass's rows ran in the turn", r.rows(t))
					if err := r.machine.Handle(ctx, supervise.StreamTurnEnd{Claim: r.token}); err != nil {
						t.Fatal(err)
					}
					testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
					r.note("the planner's turn ended by itself", nil)
				}
				quietPod(t, r.idleRig)
				r.pass(t)
				r.drain(t)
				r.note("at the end", r.rows(t))
				for _, token := range []claim.Token{r.token, r.tester} {
					if got := r.state(token); got == supervise.StateIdle || got == supervise.StateReady || got == supervise.StateWorking {
						t.Errorf("%s at the end = %s, want it stopped", token, got)
					}
				}
				r.seen = append(r.seen, fmt.Sprintf("Sandbox suspensions authorized: %d", r.rt.authorizedTeardowns()))
				if r.rt.authorizedTeardowns() == 0 {
					t.Error("no Sandbox suspension was authorized, want the child's pod released")
				}
			})
		}
	}
}
