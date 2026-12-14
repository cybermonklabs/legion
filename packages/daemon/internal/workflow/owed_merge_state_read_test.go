package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// plantedPullRequestWrite is a writer of one recorded pull request through the engine's one write
// path (putPullRequest): it reads #42 and writes it back with change made. Where handlerAsks, it
// then asks the read a PullRequestOpened of #42 asks (askMergeState), as the engine's Apply does
// after a reopen's handler, in the same transaction; else it asks no read of its own.
type plantedPullRequestWrite struct {
	engine      *Engine
	change      func(*record.PullRequest)
	handlerAsks bool
}

func (w plantedPullRequestWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	pr, err := w.engine.store.PullRequestByNumber(ctx, tx, "sjawhar/legion", 42)
	if err != nil || pr == nil {
		return intake.Result{}, fmt.Errorf("read #42: %v", err)
	}
	w.change(pr)
	if err := w.engine.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if w.handlerAsks {
		return intake.Result{}, w.engine.askMergeState(ctx, tx, intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42})
	}
	return intake.Result{}, nil
}

// heldScopes records the kind of each take, so the test can say its write ran under a tree scope.
func heldScopes(t *testing.T) *[]treelock.Kind {
	t.Helper()
	var kinds []treelock.Kind
	restore := treelock.UseHooks(treelock.Hooks{AfterTake: func(_ context.Context, scope treelock.Scope, _ []string) error {
		kinds = append(kinds, scope.Kind)
		return nil
	}})
	t.Cleanup(restore)
	return &kinds
}

// A write of a recorded open pull request that moves its base from one recorded base to another,
// or of a closed one that it reopens, asks one read of that pull request's merge state once its
// transaction commits, from the one write path (putPullRequest), whatever fact wrote it. The
// planted writer applies through intake.ApplyFact under the pull request's tree (intake.ScopeOf of
// a fact naming #42), with the engine's ReadMergeState a stand-in that records each read asked. A
// write that moves neither its base nor its state asks none, and neither does the first base
// recorded for a row that held none: that base is what the daemon read of the pull request, and
// the fact that read it asks its own read. A reopen whose fact's handler also asks a read of the
// pull request (askMergeState) asks one read in all: the commit folds the two asks of one pull
// request (store.OnCommitOnce). The negative controls: removing the read from putPullRequest leaves
// the move and the reopen with no read; counting a recorded empty base as a base leaves the first
// recording with a read; and asking with store.OnCommit in place of store.OnCommitOnce leaves the reopen
// with two.
func TestAPullRequestWriteThatMovesItsBaseOrReopensItQueuesAMergeStateRead(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	key := []PullRequestKey{{Repo: "sjawhar/legion", Number: 42}}
	for _, tc := range []struct {
		name   string
		base   string
		state  record.PullRequestState
		change func(*record.PullRequest)
		// handlerAsks says the planted handler also asks the read a PullRequestOpened asks
		// (askMergeState), in the same commit.
		handlerAsks bool
		want        []PullRequestKey
	}{
		{name: "a base moved", base: "main", state: record.PullRequestOpen, change: func(pr *record.PullRequest) { pr.Base = "release" }, want: key},
		{name: "a closed pull request reopened", base: "main", state: record.PullRequestClosed,
			change: func(pr *record.PullRequest) { pr.State = record.PullRequestOpen }, want: key},
		{name: "neither moved", base: "main", state: record.PullRequestOpen, change: func(pr *record.PullRequest) { pr.BaseMoved = "base-2" }},
		{name: "a base recorded for the first time", base: "", state: record.PullRequestOpen, change: func(pr *record.PullRequest) { pr.Base = "main" }},
		{name: "a reopen whose handler also asks", base: "main", state: record.PullRequestClosed,
			change: func(pr *record.PullRequest) { pr.State = record.PullRequestOpen }, handlerAsks: true, want: key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
			if _, err := pool.Exec(context.Background(), `update pull_requests set state = $1, base = $2 where number = 42`, tc.state, tc.base); err != nil {
				t.Fatal(err)
			}
			var asked []PullRequestKey
			engine := mergingEngineAt(firstConflictRead)
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { asked = append(asked, pr) }
			kinds := heldScopes(t)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "planted-"+t.Name(),
				intake.PullRequestReviewRequests{Repo: "sjawhar/legion", Number: 42},
				plantedPullRequestWrite{engine: engine, change: tc.change, handlerAsks: tc.handlerAsks}); err != nil {
				t.Fatalf("apply the planted write: %v", err)
			}
			if !slices.Equal(*kinds, []treelock.Kind{treelock.KindTrees}) {
				t.Fatalf("the planted write took %v, want one take of its tree", *kinds)
			}
			if !slices.Equal(asked, tc.want) {
				t.Fatalf("reads asked after the commit = %v, want %v", asked, tc.want)
			}
		})
	}
}

// A merge-state answer that names another base than the record holds records GitHub's base and
// asks no read of its own: it is a read on that base, and the daemon's batch of the new base
// follows it until GitHub answers a state (daemon's TestARetargetedPullRequestIsFollowedOnTheBaseGitHubNames,
// which an owed read here would send over REST). The control is the planted write's move above,
// which asks its read.
func TestAMergeStateAnswerOnAnotherBaseAsksNoReadOfItsOwn(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	var asked []PullRequestKey
	engine := mergingEngineAt(firstConflictRead)
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { asked = append(asked, pr) }
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "answer-on-release",
		intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "release", HeadSHA: conflictHead,
			Mergeable: record.MergeabilityUnknown, MergeState: record.MergeStateUnknown}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the answer: %v", err)
	}
	if pr := recordedPR(t, pool, "LEGION-208"); pr.Base != "release" {
		t.Fatalf("#42 is recorded on %q after the answer, want GitHub's base release", pr.Base)
	}
	if len(asked) != 0 {
		t.Fatalf("the answer asked reads %v, want none: the batch of the new base follows it", asked)
	}
}
