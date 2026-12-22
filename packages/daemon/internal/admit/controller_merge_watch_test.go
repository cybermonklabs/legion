package admit

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// deployRepo is the repository of the pull requests a merging issue links in these tests: none of
// its tasks holds a branch there, so its pull requests are the issue's only by its links.
const deployRepo = "acme/deploy"

// readsPullRequests matches a statement that reads the table pull_requests, and no other table
// whose name begins with it, such as pull_request_links.
var readsPullRequests = regexp.MustCompile(`(?i)\b(from|join)\s+pull_requests\b`)

// pullRequestReads counts each statement sent through it that reads pull_requests: the tick's list
// is built inside the fact's shared transaction, so the test holds it to a count of reads that does
// not grow with the number of overdue merges.
type pullRequestReads struct {
	pgx.Tx
	statements int
}

func (tx *pullRequestReads) count(sql string) {
	if readsPullRequests.MatchString(sql) {
		tx.statements++
	}
}

func (tx *pullRequestReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.count(sql)
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *pullRequestReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.count(sql)
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *pullRequestReads) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.count(sql)
	return tx.Tx.Exec(ctx, sql, args...)
}

// pastMergeBound sets admission's clock an hour past the merge bound after the wall clock and
// answers it. A seed opens its runs at the wall clock, so each run a test seeds is overdue at that
// clock, as is a head written before the bound, and a head written inside it is not.
func pastMergeBound(admission *Admission) time.Time {
	now := time.Now().UTC().Add(stalledMergeAfter + time.Hour)
	admission.now = func() time.Time { return now }
	return now
}

// ownPullRequest is the own pull request number of key's default task, on the issue's own branch in
// its own repository, in state, its head last moved at head.
func ownPullRequest(key string, number int, state record.PullRequestState, head time.Time) record.PullRequest {
	return record.PullRequest{Issue: key, Repo: "acme/widgets", Number: number, Branch: "legion/" + key, HeadSHA: fmt.Sprintf("head-%d", number),
		HeadUpdatedAt: head, Generation: 1, State: state, Failing: []string{}}
}

// linkedPullRequest is pull request number of deployRepo, recorded for key, in state, its head last
// moved at head. It is in key's set only where key links it.
func linkedPullRequest(key string, number int, state record.PullRequestState, head time.Time) record.PullRequest {
	return record.PullRequest{Issue: key, Repo: deployRepo, Number: number, Branch: fmt.Sprintf("fix/deploy-%d", number),
		HeadSHA: fmt.Sprintf("linked-%d", number), HeadUpdatedAt: head, Generation: 1, State: state, Failing: []string{}}
}

// putPullRequests records each of prs, as GitHub's events record them. Each write names the own
// pull request of its branch on the open runs of that branch (record.Store.PutPullRequest), so a
// merger's run seeded before names its task's own.
func putPullRequests(t *testing.T, pool *pgxpool.Pool, prs ...record.PullRequest) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		for _, pr := range prs {
			if err := record.NewStore().PutPullRequest(context.Background(), tx, pr, record.PullRequestWritePut); err != nil {
				t.Fatalf("record pull request %s#%d of %s: %v", pr.Repo, pr.Number, pr.Issue, err)
			}
		}
	})
}

// overdueMerges is the tick's list of overdue merges (stalledMerges) over the live issues of the
// test project, read in one transaction as the tick reads it, and the number of statements that
// read pull_requests while it was built.
func overdueMerges(t *testing.T, pool *pgxpool.Pool, admission *Admission) ([]record.StalledMerge, int) {
	t.Helper()
	var listed []record.StalledMerge
	var reads int
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		issues, err := record.NewStore().LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		counted := &pullRequestReads{Tx: tx}
		if listed, err = admission.stalledMerges(ctx, counted, issues); err != nil {
			t.Fatalf("list the overdue merges: %v", err)
		}
		reads = counted.statements
	})
	return listed, reads
}

// The tick lists its overdue merges inside the fact's shared transaction, so the read of the pull
// requests their runs name is one statement whatever the number of merges. Three merges are
// overdue and a fourth, whose head moved inside the bound, is read and not listed.
func TestTheTickReadsThePullRequestsOfEveryOverdueMergeInOneStatement(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	now := pastMergeBound(admission)
	old, young := now.Add(-2*stalledMergeAfter), now.Add(-time.Hour)
	overdue := []string{"LEGION-801", "LEGION-802", "LEGION-803"}
	for at, key := range append(slices.Clone(overdue), "LEGION-804") {
		seedQuietRoot(t, pool, key, string(rune('A'+at)), phase.Merging)
	}
	putPullRequests(t, pool,
		ownPullRequest("LEGION-801", 801, record.PullRequestOpen, old),
		ownPullRequest("LEGION-802", 802, record.PullRequestOpen, old),
		ownPullRequest("LEGION-803", 803, record.PullRequestOpen, old),
		ownPullRequest("LEGION-804", 804, record.PullRequestOpen, young))

	listed, reads := overdueMerges(t, pool, admission)

	var named []string
	for _, entry := range listed {
		named = append(named, entry.Issue)
	}
	if !slices.Equal(named, overdue) {
		t.Fatalf("the tick lists the overdue merges of %v (%+v), want %v: LEGION-804's head moved inside the bound", named, listed, overdue)
	}
	if reads != 1 {
		t.Errorf("listing %d overdue merges sent %d statements that read pull_requests, want 1 whatever the number of merges", len(listed), reads)
	}
}

// A task whose own pull request merged waits in merging while a pull request its issue links is
// open (workflow's setHolds, at the take of the merge). When GitHub merges that link and neither
// its closed nor its merge's push reaches the daemon, the tick names the link once its head has
// not moved past the bound. The issue also links a merged pull request, an open one whose head
// moved inside the bound, a fork's refused link with an open row and one whose read is owed, and
// holds an open row it does not link: none of them is a recorded open pull request of its set the
// merger can report. Another issue's overdue own pull request is the control that the list is
// built.
func TestTheTickNamesTheLinkedPullRequestThatStillHoldsAMergedTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 3)
	const oldDeploy = "acme/deploy-old"
	admission.engine = workflow.New(admission.store, workflow.Config{Project: testProject,
		RepositoryRenames: ghrepo.MustRenames(ghrepo.MustRename(oldDeploy, deployRepo))}, admission.log, workflowtest.Core)
	now := pastMergeBound(admission)
	old, young := now.Add(-2*stalledMergeAfter), now.Add(-time.Hour)
	const held, otherHeld, control = "LEGION-811", "LEGION-812", "LEGION-813"
	seedQuietRoot(t, pool, held, "A", phase.Merging)
	seedQuietRoot(t, pool, otherHeld, "B", phase.Merging)
	seedQuietRoot(t, pool, control, "C", phase.Merging)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		var links []record.PullRequestLink
		for _, number := range []int{7, 8, 10, 11, 13} {
			links = append(links, record.PullRequestLink{Issue: held, Repo: deployRepo, Number: number})
		}
		if err := records.ReplacePullRequestLinks(ctx, tx, held, links); err != nil {
			t.Fatalf("link the pull requests of %s: %v", held, err)
		}
		if err := records.SetPullRequestLinkRefused(ctx, tx, deployRepo, 11, record.LinkRefusedFork); err != nil {
			t.Fatalf("refuse the link of %s#11 as a fork's: %v", deployRepo, err)
		}
		if err := records.ReplacePullRequestLinks(ctx, tx, otherHeld, []record.PullRequestLink{
			{Issue: otherHeld, Repo: oldDeploy, Number: 14},
			{Issue: otherHeld, Repo: oldDeploy, Number: 15},
			{Issue: otherHeld, Repo: oldDeploy, Number: 16},
			{Issue: otherHeld, Repo: oldDeploy, Number: 17},
		}); err != nil {
			t.Fatalf("link the pull requests of %s: %v", otherHeld, err)
		}
		if err := records.MarkPullRequestLinkClearedRead(ctx, tx, oldDeploy, 15); err != nil {
			t.Fatalf("mark the cleared link as read: %v", err)
		}
	})
	own := ownPullRequest(held, 811, record.PullRequestMerged, old)
	own.MergeSHA, own.MergedAt = "merge-811", old
	otherOwn := ownPullRequest(otherHeld, 812, record.PullRequestMerged, old)
	otherOwn.MergeSHA, otherOwn.MergedAt = "merge-812", old
	resolved := linkedPullRequest(held, 8, record.PullRequestMerged, old)
	resolved.MergeSHA, resolved.MergedAt = "merge-8", old
	// A found named row wins over a partner row, even if owned elsewhere or closed.
	foreign := linkedPullRequest(held, 16, record.PullRequestOpen, old)
	foreign.Repo = oldDeploy
	closed := linkedPullRequest(otherHeld, 17, record.PullRequestClosed, old)
	closed.Repo = oldDeploy
	putPullRequests(t, pool, own, otherOwn, ownPullRequest(control, 813, record.PullRequestOpen, old),
		linkedPullRequest(held, 7, record.PullRequestOpen, old), resolved, linkedPullRequest(held, 10, record.PullRequestOpen, young),
		linkedPullRequest(held, 11, record.PullRequestOpen, old), linkedPullRequest(held, 12, record.PullRequestOpen, old),
		linkedPullRequest(otherHeld, 14, record.PullRequestOpen, old),
		linkedPullRequest(otherHeld, 16, record.PullRequestOpen, old), foreign,
		linkedPullRequest(otherHeld, 17, record.PullRequestOpen, old), closed)

	listed, reads := overdueMerges(t, pool, admission)

	if !slices.ContainsFunc(listed, func(entry record.StalledMerge) bool {
		return entry.Issue == control && strings.EqualFold(entry.Repo, "acme/widgets") && entry.Number == 813
	}) {
		t.Fatalf("the tick lists %+v, want %s's own open pull request acme/widgets#813 among them", listed, control)
	}
	want := record.StalledMerge{Issue: held, Task: plan.DefaultTask, Repo: deployRepo, Number: 7}
	var ofHeld []record.StalledMerge
	for _, entry := range listed {
		if entry.Issue == held {
			ofHeld = append(ofHeld, entry)
		}
	}
	if len(ofHeld) != 1 || ofHeld[0].Task != want.Task || !strings.EqualFold(ofHeld[0].Repo, want.Repo) || ofHeld[0].Number != want.Number {
		t.Fatalf("the tick lists %+v for %s, want %+v alone: its own pull request is recorded merged, and the linked %s#7 holds it in merging, open with no move past the bound",
			ofHeld, held, want, deployRepo)
	}
	if !slices.ContainsFunc(listed, func(entry record.StalledMerge) bool {
		return entry.Issue == otherHeld && strings.EqualFold(entry.Repo, deployRepo) && entry.Number == 14
	}) {
		t.Fatalf("the tick omitted %s's overdue linked pull request %s#14: %+v", otherHeld, deployRepo, listed)
	}
	if len(listed) != 3 {
		t.Fatalf("the tick lists %+v, want only the two linked blockers and the open own pull request", listed)
	}
	if reads != 2 {
		t.Errorf("the tick sent %d statements that read pull_requests, want one batch for the own rows and one for all linked rows", reads)
	}
}
