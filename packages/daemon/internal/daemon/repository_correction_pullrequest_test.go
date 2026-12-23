package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	leftPullRequestKey     = "LEGION-500"
	leftPullRequestProject = "legion"
	leftRepo               = "acme/widgets"
	workedRepo             = "zeta/tools"
	leftPullRequestNumber  = 1251
)

var leftPullRequestMoment = time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)

const correctionSentences = "The daemon changed your issue's repository from acme/widgets at 2026-11-12T09:30:00Z. " +
	"Your issue's branch and your issue's pull request are on acme/widgets. " +
	"Your work on this issue is on zeta/tools now."

const leftPullRequestSentences = "The pull request acme/widgets#1251 is open on acme/widgets. " +
	"The daemon does not apply GitHub events of that pull request to this issue."

type leftPullRequestRig struct {
	t       *testing.T
	pool    *store.Pool
	records record.Store
	specs   specs
	token   claim.Token
}

func newLeftPullRequestRig(t *testing.T, at ...phase.Phase) *leftPullRequestRig {
	t.Helper()
	from := phase.Implementing
	if len(at) > 0 {
		from = at[0]
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	token, err := claim.NewToken(leftPullRequestProject, leftPullRequestKey, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	r := &leftPullRequestRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore(), token: token}
	w := launchReadRuntime(r.pool, r.records, quietLogger(), leftRepo, workedRepo)
	r.specs = specs{
		stateDir: r.t.TempDir(), project: leftPullRequestProject, prompts: composer,
		repository: w.issueLaunchRepository,
		appOwners:  func(appauth.AppRole, claim.Role) []string { return []string{"acme", "zeta"} },
	}
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: leftPullRequestKey, Tree: leftPullRequestKey, Project: "LEGION", Title: "the issue that moved",
		Phase: from, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true,
		LastDispatchSeq: 1, Repo: leftRepo, DefaultBranch: "main", GitHubRepo: leftRepo})
	return r
}

func (r *leftPullRequestRig) opens(repo string, number int, state record.PullRequestState) {
	r.t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: leftPullRequestKey, Repo: repo, Number: number,
			Branch: "legion/" + leftPullRequestKey, HeadSHA: "c4a7f0b", State: state})
	}); err != nil {
		r.t.Fatalf("record the pull request of %s: %v", leftPullRequestKey, err)
	}
}

func (r *leftPullRequestRig) corrects(repo, branch string) {
	r.t.Helper()
	correctRecord(r.t, r.pool, r.records, leftPullRequestKey, repo, branch, leftPullRequestMoment)
}

func (r *leftPullRequestRig) task() string {
	r.t.Helper()
	spec, err := r.specs.SpawnSpec(context.Background(), supervise.Claim{Token: r.token, Issue: leftPullRequestKey,
		Tree: leftPullRequestKey, Role: claim.RoleImplementer})
	if err != nil {
		r.t.Fatalf("the launch of %s: %v", r.token, err)
	}
	return spec.Prompt.Addressing
}

func TestARepositoryCorrectionMovesEachTasksPullRequest(t *testing.T) {
	t.Parallel()
	r := newLeftPullRequestRig(t, phase.Admitted)
	ctx := t.Context()
	const key = leftPullRequestKey
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1,
			ArtifactID: "tasks", Source: record.PlanSourceOwner, GivenBy: r.token, GivenAt: leftPullRequestMoment}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, PlanVersion: 1, Task: "a", BlockText: "Build.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, PlanVersion: 1, Task: "b", BlockText: "Test.", Needs: []string{"a"}, Merges: true, State: record.TaskWaiting},
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		for _, task := range tasks {
			if _, err := r.records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, r.records, key, 1, task.Task)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.opens(leftRepo, leftPullRequestNumber, record.PullRequestOpen)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: leftPullRequestKey, Repo: leftRepo, Number: leftPullRequestNumber + 1,
			Branch: "legion/" + leftPullRequestKey + ".b", HeadSHA: "c4a7f0c", State: record.PullRequestOpen,
		})
	}); err != nil {
		t.Fatal(err)
	}
	r.corrects(workedRepo, "release/v7.1")
	w := launchReadRuntime(r.pool, r.records, quietLogger(), leftRepo, workedRepo)
	launch, err := w.issueLaunchRepository(ctx, leftPullRequestKey)
	if err != nil {
		t.Fatal(err)
	}
	if launch.Repo.String() != workedRepo || launch.Corrected == nil {
		t.Fatalf("launch after correction = %+v, want the correction to %s", launch, workedRepo)
	}
	got := launch.Corrected.PullRequests
	if len(got) != 2 ||
		got[0] != (LeftPullRequest{Repo: leftRepo, Number: leftPullRequestNumber}) ||
		got[1] != (LeftPullRequest{Repo: leftRepo, Number: leftPullRequestNumber + 1}) {
		t.Fatalf("correction left open %+v; want both pull requests on %s", got, leftRepo)
	}
}

// A correction that left an open pull request on the repository the issue has left names it in
// the next task of every claim of the issue, beside both repositories: the pull request's number
// and the repository it is open on, and that the daemon applies no event of it to this issue any
// more. Nothing else is sent — no notice of its own — and the sentences are rendered at every
// launch from then on, as the correction's own are.
func TestRepositoryCorrectionNamesThePullRequestLeftOnTheRepositoryTheIssueLeft(t *testing.T) {
	t.Parallel()
	r := newLeftPullRequestRig(t)
	r.opens(leftRepo, leftPullRequestNumber, record.PullRequestOpen)
	r.corrects(workedRepo, "release/v7.1")

	task := r.task()
	if !strings.HasSuffix(task, correctionSentences+" "+leftPullRequestSentences) {
		t.Fatalf("the task of a corrected issue whose pull request is open on the repository it left = %q, want it to end with %q",
			task, correctionSentences+" "+leftPullRequestSentences)
	}
	if !strings.Contains(task, "Your issue's repository is zeta/tools (default branch release/v7.1);") {
		t.Fatalf("the task = %q, want the repository the issue works now named before the correction", task)
	}
	if again := r.task(); again != task {
		t.Fatalf("the second launch's task = %q, want the first's %q", again, task)
	}
}

// A correction that left two open pull requests on the repository the issue has left names each
// in the next task, in the order of their numbers whatever the order they opened in. A record
// keeps one row for each pull request (dispatch://INFRA-5910 D1), so the read answers both
// (record.Store.LeftPullRequests), and a merged one beside them is no work left open and is not
// named.
func TestRepositoryCorrectionNamesEachPullRequestLeftOnTheRepositoryTheIssueLeft(t *testing.T) {
	t.Parallel()
	r := newLeftPullRequestRig(t)
	r.opens(leftRepo, 1260, record.PullRequestOpen)
	r.opens(leftRepo, leftPullRequestNumber, record.PullRequestOpen)
	r.opens(leftRepo, 1240, record.PullRequestMerged)
	r.corrects(workedRepo, "release/v7.1")

	task := r.task()
	if first, second := strings.Index(task, "acme/widgets#1251"), strings.Index(task, "acme/widgets#1260"); first < 0 || second < first {
		t.Fatalf("the task of a corrected issue with two pull requests open on the repository it left = %q, want it to name acme/widgets#1251, then acme/widgets#1260",
			task)
	}
	if strings.Contains(task, "#1240") {
		t.Fatalf("the task = %q, want no name of the merged acme/widgets#1240", task)
	}
}

// Where no pull request of the issue stands on a repository the issue has left, the task carries
// no such sentence: a corrected issue with no pull request recorded at all, one whose pull request
// was merged or closed before the correction, and one whose pull request is on the repository the
// issue works now — a pull request opened after the correction, which nothing left behind. The
// correction's own sentences are told in every one of them.
func TestRepositoryCorrectionNamesNoPullRequestWhereNoneIsOpenOnARepositoryTheIssueLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		opens func(r *leftPullRequestRig)
	}{
		{name: "no pull request recorded"},
		{name: "merged before the correction", opens: func(r *leftPullRequestRig) {
			r.opens(leftRepo, leftPullRequestNumber, record.PullRequestMerged)
		}},
		{name: "closed before the correction", opens: func(r *leftPullRequestRig) {
			r.opens(leftRepo, leftPullRequestNumber, record.PullRequestClosed)
		}},
		{name: "open on the repository the issue works now", opens: func(r *leftPullRequestRig) {
			r.opens(workedRepo, 17, record.PullRequestOpen)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLeftPullRequestRig(t)
			if tc.opens != nil {
				tc.opens(r)
			}
			r.corrects(workedRepo, "release/v7.1")
			task := r.task()
			if !strings.HasSuffix(task, correctionSentences) {
				t.Fatalf("the task = %q, want it to end with the correction's own sentences %q", task, correctionSentences)
			}
			if strings.Contains(task, "The pull request") {
				t.Fatalf("the task = %q, want no sentence about a pull request left behind", task)
			}
		})
	}
}

// An issue no correction has reached is told nothing of either kind, whatever its pull request:
// there is no repository it left, so its pull request is on the repository it works and there is
// nothing to say.
func TestRepositoryCorrectionNamesNoPullRequestForAnIssueNoCorrectionHasReached(t *testing.T) {
	t.Parallel()
	r := newLeftPullRequestRig(t)
	r.opens(leftRepo, leftPullRequestNumber, record.PullRequestOpen)
	task := r.task()
	if strings.Contains(task, "The pull request") || strings.Contains(task, "changed your issue's repository") {
		t.Fatalf("the task of an issue no correction has reached = %q, want neither the correction's sentences nor the pull request's", task)
	}
	if !strings.HasSuffix(task, RepositoriesClause([]string{"acme", "zeta"})) {
		t.Fatalf("the task = %q, want it to end with the reach clause", task)
	}
}
