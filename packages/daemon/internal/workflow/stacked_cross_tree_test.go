package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// leaveHold is a handler run after the engine in the transaction of a Dispatch done update of
// issue: it records the update's Dispatch observation, as admission does in the fact's own
// transaction (the engine tests' admissionStub records none; TestAStackedCloseOnlyChecksItsLaterCarrier
// seeds it after the close), and on its first call it reports that the fact's writes are made and
// waits until the test lets it commit.
type leaveHold struct {
	issue         string
	seq           int64
	held, release chan struct{}
	calls         int
}

func (h *leaveHold) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if f, ok := fact.(intake.DispatchIssue); !ok || f.Key != h.issue {
		return intake.Result{}, nil
	}
	st := record.NewStore()
	issue, err := st.Issue(ctx, tx, h.issue)
	if err != nil || issue == nil {
		return intake.Result{}, fmt.Errorf("read %s to record its Dispatch observation: %v", h.issue, err)
	}
	issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = record.DoneStatus, record.DoneStatus, h.seq
	if err := recordtest.WriteIssue(ctx, tx, st, *issue); err != nil {
		return intake.Result{}, err
	}
	h.calls++
	if h.calls == 1 {
		close(h.held)
		<-h.release
	}
	return intake.Result{}, nil
}

// A leave and the merge of its stacked base, on two trees at once, keep the leave's production
// check. Child ACME-4 of root ACME-3 (tree ACME-3) merged its pull request #43 into legion/ACME-0,
// the branch of root ACME-0's pull request #42 (tree ACME-0). The child's close (a Dispatch done
// update, scoped to its own tree) reads #42 open on that branch and writes a wait on #43 for it
// (stackedMergePath), and the test holds it there, before it commits. #42's merge (scoped to
// ACME-0 and the trees of the waits its read before the take finds, which the close's uncommitted
// wait is not among) then applies on another pool. Run serially, either the close reads #42 merged
// and opens the check, or the merge reads the wait and opens it; so after both commit, the child's
// check is open on #42 and its wait is spent. The close's read of a pull request of a tree its
// scope does not hold is a read across trees (treelock.ProjectReadOfIssues), so the close runs
// again exclusive, and the merge waits for it at the barrier. Control: the unguarded read, under
// which the merge commits beside the held close, reads no wait, and the close's wait stays on
// legion/ACME-0 with no check.
func TestALeaveAndItsStackedBasesMergeOnTwoTreesKeepTheCheck(t *testing.T) {
	t.Parallel()
	const baseRoot, root, child, repo, base = "ACME-0", "ACME-3", "ACME-4", "acme/widgets", "legion/ACME-0"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	pool := migratedPool(t)
	cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}
	engine := New(record.NewStore(), cfg, nil, testCore)
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "stacked-cross-tree", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
		}
	}
	for _, issue := range []record.Issue{
		{Key: baseRoot, Tree: baseRoot, Title: "the base's root", Phase: phase.Implementing, Status: "in_progress", Rank: "A"},
		{Key: root, Tree: root, Title: "the child's root", Phase: phase.Implementing, Status: "in_progress", Rank: "B"},
		{Key: child, Parent: new(root), Tree: root, Title: "child", Phase: phase.Merging, Status: "retro", Rank: "C"},
	} {
		issue.Project, issue.Repo, issue.GitHubRepo, issue.DefaultBranch, issue.Generation = "ACME", repo, repo, "main", 1
		seedIssue(t, pool, issue)
		token := stackedArchitect(t, issue.Key)
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'acme', $2, $3, 'architect', 1, $4, '', $5, 0, 0, 0, 0)`,
			token, issue.Tree, issue.Key, "session-"+issue.Key, supervise.StateWorking); err != nil {
			t.Fatalf("seed the architect of %s: %v", issue.Key, err)
		}
	}
	seedPR(t, pool, record.PullRequest{Issue: baseRoot, Repo: repo, Number: 42, Branch: base, Base: "main", HeadSHA: "head", State: record.PullRequestOpen})
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-4", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
	apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base, MergedAt: childAt})
	if pr := recordedPR(t, pool, child); !pr.MergedIntoIssueBase {
		t.Fatalf("premise: %s's pull request #43 = %+v, want merged into another issue's branch", child, pr)
	}

	closeChild := intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: "child", Parent: root, Rank: "C", ActorSession: "session-" + root}
	hold := &leaveHold{issue: child, seq: closeChild.Seq, held: make(chan struct{}), release: make(chan struct{})}
	defer func() {
		select {
		case <-hold.release:
		default:
			close(hold.release)
		}
	}()
	closed := make(chan error, 1)
	go func() {
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "stacked-cross-tree", "child-done", closeChild, engine, admissionStub{}, hold)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("refused: %+v", *result.Refusal)
		}
		closed <- err
	}()
	select {
	case <-hold.held:
	case err := <-closed:
		t.Fatalf("the close ended before it reached its hold: %v", err)
	case <-ctx.Done():
		t.Fatal("the close never reached its hold")
	}
	// The base merges on a pool of its own, as another daemon's consumer's fact would: the two
	// facts meet at the database's locks alone.
	basePool := testpg.ForProject(testpg.OpenPool(t, pool.Config().ConnString()))
	carrier := intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: "main", MergedAt: childAt.Add(2 * time.Minute)}
	mergedBase := make(chan error, 1)
	go func() {
		result, err := intake.ApplyFact(ctx, basePool, "stacked-cross-tree", "base-merged", carrier, New(record.NewStore(), cfg, nil, testCore), admissionStub{})
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("refused: %+v", *result.Refusal)
		}
		mergedBase <- err
	}()
	var baseErr error
	baseEnded := false
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the base's merge to commit or to wait at the barrier", func() bool {
		select {
		case baseErr = <-mergedBase:
			baseEnded = true
			return true
		default:
		}
		var waiting int
		if err := pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory'
			and database = (select oid from pg_database where datname = current_database())
			and classid = 1208004 and objsubid = 2 and not granted`).Scan(&waiting); err != nil {
			t.Fatalf("read the barrier wait in the fixture database: %v", err)
		}
		return waiting > 0
	})
	close(hold.release)
	if err := <-closed; err != nil {
		t.Fatalf("the close: %v", err)
	}
	if !baseEnded {
		baseErr = <-mergedBase
	}
	if baseErr != nil {
		t.Fatalf("the base's merge: %v", baseErr)
	}
	if got := storedIssue(t, pool, child); got.Phase != phase.Done {
		t.Fatalf("premise: %s phase after its close = %s, want done", child, got.Phase)
	}
	var waitBase string
	var waitAfter *time.Time
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select stacked_check_base, stacked_check_after from pull_requests where issue = $1`, child).Scan(&waitBase, &waitAfter)
	})
	check := productionCheck(t, pool, child)
	if check == nil || !check.Open() || check.Number != carrier.Number || check.MergeSHA != carrier.MergeSHA {
		t.Fatalf("%s's production check after its close and its base's merge = %+v and its wait %q after %v, want a check open on #%d at %s: "+
			"the merge read no wait and the close's wait is on a branch that has merged", child, check, waitBase, waitAfter, carrier.Number, carrier.MergeSHA)
	}
	if waitBase != "" || waitAfter != nil {
		t.Fatalf("%s's wait after its check opened = %q after %v, want none", child, waitBase, waitAfter)
	}
}
