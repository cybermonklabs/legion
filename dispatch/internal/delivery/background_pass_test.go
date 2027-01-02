//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestAPassOfDeployedEventsLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 502, merged.Add(time.Minute), deployedOtherIssue)
	seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: pool}, store.IssueOwner(deployedIssue), store.IssueOwner(deployedOtherIssue), func(context.Context) error {
		written, err := RecordDeployedEvents(ctx, pool, settings, events.NewBroker())
		if err == nil && written != 2 {
			err = fmt.Errorf("the pass wrote %d events, want 2", written)
		}
		return err
	})
}

func TestAPassOfDefaultBranchesLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issues := map[string]string{deliveryRepo: seedHeadIssue(t, ctx, pool, 58), gadgetsRepo: seedGadgetsIssue(t, ctx, pool, 59)}
	for repo, issue := range issues {
		head := attributedHeadRow(58, &issue, sourceBranch)
		head.Repo, head.URL = repo, fmt.Sprintf("https://github.com/%s/pull/%d", repo, head.Number)
		head.PullRepositoryID, head.PullRequestID = testRepositoryID(repo), testPullRequestID(repo, head.Number)
		head.State, head.MergeCommitSHA = "merged", finalizedMerge
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			t.Fatalf("store the merged pull request of %s: %v", repo, err)
		}
		if _, err := pool.Exec(ctx, `insert into repository_default_branches (repo, default_branch, read_at, corrections_after)
			values ($1, 'main', now(), 0)`, repo); err != nil {
			t.Fatalf("store the default branch of %s: %v", repo, err)
		}
	}
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: pool}, store.IssueOwner(issues[deliveryRepo]), store.IssueOwner(issues[gadgetsRepo]), func(ctx context.Context) error {
		return refreshRepositoryBranches(ctx, pool, broker, nil, "")
	})
	for repo, issue := range issues {
		if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 2 || !found[1].Protected {
			t.Errorf("%s holds %+v, want the merge in %s before its branch was known and one correction", issue, found, repo)
		}
	}
}

func TestTheBatchesOfAFanOutLetTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := make([]string, DeployFanOutBatch+1)
	for index := range issues {
		issues[index] = seedLiveCheck(t, ctx, pool, 1000+index, "")
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: pool}, store.IssueOwner(issues[0]), store.IssueOwner(issues[DeployFanOutBatch]), func(context.Context) error {
		appended, err := FanOutDeploys(ctx, pool, events.NewBroker())
		if err == nil && appended != len(issues) {
			err = fmt.Errorf("the fan-out appended %d events, want %d", appended, len(issues))
		}
		return err
	})
}

func TestEachReadOfTheMergeWindowLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		name string
		run  func(*WindowReconcile, context.Context) error
	}{
		{"a sweep", (*WindowReconcile).Pass},
		{"a refresh", (*WindowReconcile).Refresh},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			r.broker = events.NewBroker()
			ctx := t.Context()
			seedLinkIssues(t, ctx, r.pool, 2)
			for number, issue := range map[int]string{20: "LINK-1", 21: "LINK-2"} {
				seedReadHead(t, ctx, r.pool, "acme/widgets", number, "open", "")
				fake.mu.Lock()
				fake.rest[number] = linkTestPull(number, issue+": the work")
				fake.mu.Unlock()
			}
			for _, number := range []int{20, 21} {
				markLinks(t, ctx, r.pool, windowAttributor(), fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number))
			}
			storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: r.pool}, store.IssueOwner("LINK-1"), store.IssueOwner("LINK-2"), func(ctx context.Context) error {
				if err := read.run(r, ctx); err != nil {
					return err
				}
				if reads := windowRESTReads(fake); reads["acme/widgets#20"] != 1 || reads["acme/widgets#21"] != 1 {
					return fmt.Errorf("%s read %v from GitHub, want #20 and #21 once each", read.name, reads)
				}
				return nil
			})
		})
	}
}

func TestTheStoredPullsOfACommitLetTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedLinkIssues(t, ctx, pool, 2)
	pulls := CommitPulls{Heads: []PullRequestHead{
		readHeadOf(t, ctx, pool, "acme/widgets", 20, "open", "LINK-1"),
		readHeadOf(t, ctx, pool, "acme/widgets", 21, "open", "LINK-2"),
	}}
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: pool}, store.IssueOwner("LINK-1"), store.IssueOwner("LINK-2"), func(ctx context.Context) error {
		written, err := StoreCommitPulls(ctx, pool, events.NewBroker(), pulls, StoredCommitPulls{})
		if err == nil && written != len(pulls.Heads) {
			err = fmt.Errorf("%d heads were stored, want %d", written, len(pulls.Heads))
		}
		return err
	})
}

func TestAReconcileLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	refreshed, closed := seedHeadIssue(t, ctx, pool, 56), seedHeadIssue(t, ctx, pool, 57)
	seedUnreadHead(t, ctx, pool, 56)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"GET /repos/acme/widgets/pulls/56": func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, linkTestPull(56, refreshed+": the work"))
		},
		"GET /repos/acme/widgets/pulls/56/commits": func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{})
		},
	})
	broker := events.NewBroker()
	head := readHeadOf(t, ctx, pool, deliveryRepo, 57, "closed", closed)
	reconcile := NewReconcile(pool, fake.newTestClient(), broker, NewAttributor()).ClosePullRequests(
		testPullRequestCloser(func(ctx context.Context, _ time.Time) error { return UpsertPullRequestHead(ctx, pool, broker, head) }))
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: pool}, store.IssueOwner(refreshed), store.IssueOwner(closed), func(ctx context.Context) error {
		reconcile.runOnce(ctx)
		return nil
	})
	for number, issue := range map[int]string{56: refreshed, 57: closed} {
		if got, want := headIssue(readHead(t, ctx, pool, deliveryRepo, number)), issue+", read"; got != want {
			t.Errorf("after the pass #%d = %s, want %s", number, got, want)
		}
	}
}
