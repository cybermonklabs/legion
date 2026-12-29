package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const secondBase = "legion/CAPTURE-1-ci-base"

type twoOnTheBranch struct {
	head     string
	updated  time.Time
	activity []string
	reads    pathReads
}

func (g *twoOnTheBranch) serve(t *testing.T) *httptest.Server {
	t.Helper()
	pull := func(number int, base string) string {
		return fmt.Sprintf(`{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d","body":"Dispatch: CAPTURE-1",`+
			`"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/CAPTURE-1","sha":%q,"repo":{"full_name":"acme/widgets"}},"updated_at":%q,"mergeable":true,"mergeable_state":"clean"}`,
			number, number, base, g.head, g.updated.Format(time.RFC3339))
	}
	return githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Record: func(r *http.Request) {
		g.reads.add(r.URL.Path)
	}, Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls":
			if r.URL.Query().Get("head") != "acme:legion/CAPTURE-1" || r.URL.Query().Get("state") != "open" {
				t.Errorf("listed pull requests by %q, want the open ones on acme:legion/CAPTURE-1", r.URL.RawQuery)
				w.Write([]byte(`[]`))
				return
			}
			w.Write([]byte("[" + pull(87, secondBase) + "," + pull(86, "main") + "]"))
		case "/repos/acme/widgets/pulls/86":
			w.Write([]byte(pull(86, "main")))
		case "/repos/acme/widgets/pulls/87":
			w.Write([]byte(pull(87, secondBase)))
		case "/repos/acme/widgets/pulls/86/reviews", "/repos/acme/widgets/pulls/87/reviews":
			w.Write([]byte(`[]`))
		case "/repos/acme/widgets/activity":
			if ref := r.URL.Query().Get("ref"); ref != "refs/heads/legion/CAPTURE-1" {
				t.Errorf("read the activity of %q, want refs/heads/legion/CAPTURE-1", ref)
			}
			w.Write([]byte("[" + strings.Join(g.activity, ",") + "]"))
		default:
			http.NotFound(w, r)
		}
	}})
}

func twoOnTheBranchRecords() []record.PullRequest {
	var prs []record.PullRequest
	for _, pr := range []struct {
		number int
		base   string
	}{{86, "main"}, {87, secondBase}} {
		prs = append(prs, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: pr.number,
			Branch: "legion/CAPTURE-1", Base: pr.base, HeadSHA: "code", HeadUpdatedAt: captureHeadUpdated, CheckedHead: "code", Failing: []string{},
			CheckRuns: []record.AttemptRun{{Name: "pr-checks-result", ID: 1}}, Generation: 1, Snapshot: "settled",
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}
	return prs
}

func seedTwoOnTheBranch(t *testing.T, pool *store.Pool) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
			Project: "CAPTURE", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}); err != nil {
			return err
		}
		for _, row := range []record.PhaseRow{{Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: "implement-claim"},
			{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"}} {
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed CAPTURE-1: %v", err)
	}
	for _, pr := range twoOnTheBranchRecords() {
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutPullRequest(ctx, tx, pr)
		}); err != nil {
			t.Fatalf("seed #%d: %v", pr.Number, err)
		}
	}
}

func assertOpenOnItsBase(t *testing.T, pool *store.Pool, after string, number int, base, head string) {
	t.Helper()
	pr := linkedRow(t, pool, "acme/widgets", number)
	switch {
	case pr == nil:
		t.Errorf("after %s the record holds no row of #%d; want #%d open onto %s at %s: each open pull request on legion/CAPTURE-1 is a row of its own",
			after, number, number, base, head)
	case pr.State != record.PullRequestOpen || pr.Base != base || pr.HeadSHA != head:
		t.Errorf("after %s #%d is %s onto %s at %s; want it open onto %s at %s", after, number, pr.State, pr.Base, pr.HeadSHA, base, head)
	}
}

func TestEachReadByBranchTakesEveryOpenPullRequestOnIt(t *testing.T) {
	t.Parallel()
	read := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	lostPush := activityEntry("legion/CAPTURE-1", "push", "code", "pushed", implementerLogin, read.Add(-time.Minute))

	t.Run("b6 the per-issue read's list of the branch", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedUnrecorded(t, pool, "handoff")
		github := &twoOnTheBranch{head: "handoff", updated: read}
		readCapture(t, readRuntime(pool, github.serve(t).URL, quietLogger()))
		assertOpenOnItsBase(t, pool, "the read of the branch", 86, "main", "handoff")
		assertOpenOnItsBase(t, pool, "the read of the branch", 87, secondBase, "handoff")
		var own *record.PullRequest
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			var err error
			own, err = records.PullRequestOfTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "default"))
			return err
		}); err != nil {
			t.Fatalf("read the pull request of CAPTURE-1's work: %v", err)
		}
		switch {
		case own == nil:
			t.Errorf("after the read of the branch the record holds no pull request of CAPTURE-1's work; want #86, the first opened of the open pull requests on its branch")
		case own.Number != 86:
			t.Errorf("after the read of the branch the pull request of CAPTURE-1's work is #%d onto %s; want #86 onto main, the first opened of the open pull requests on its branch, though GitHub lists #87 first",
				own.Number, own.Base)
		}
	})

	t.Run("b7 the per-issue read's pull request of the task", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedTwoOnTheBranch(t, pool)
		github := &twoOnTheBranch{head: "code", updated: captureHeadUpdated}
		readCapture(t, readRuntime(pool, github.serve(t).URL, quietLogger()))
		if counts := github.reads.counts(); counts["/repos/acme/widgets/pulls/86"] == 0 {
			t.Errorf("the per-issue read of CAPTURE-1 read %v of GitHub; want #86 among them, the pull request of its work, the first opened on its branch", counts)
		}
		assertOpenOnItsBase(t, pool, "the per-issue read", 86, "main", "code")
		assertOpenOnItsBase(t, pool, "the per-issue read", 87, secondBase, "code")
	})

	t.Run("b8 the pushes the read rebuilds from the branch's activity", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedTwoOnTheBranch(t, pool)
		github := &twoOnTheBranch{head: "pushed", updated: read, activity: []string{lostPush}}
		readCapture(t, reviewAppRuntime(pool, github.serve(t).URL, quietLogger()))
		for _, number := range []int{86, 87} {
			pr := linkedRow(t, pool, "acme/widgets", number)
			switch {
			case pr == nil:
				t.Errorf("after the read the record holds no row of #%d to hold the push code..pushed it rebuilt; want it held by each open pull request on legion/CAPTURE-1", number)
			case !slices.ContainsFunc(pr.Pushes, func(push record.ClassifiedPush) bool { return push.Before == "code" && push.SHA == "pushed" }) &&
				!slices.ContainsFunc(pr.Moves, func(move record.Move) bool { return move.Before == "code" && move.SHA == "pushed" }):
				t.Errorf("after the read #%d holds the pushes %+v and the moves %+v; want the push code..pushed the read rebuilt among them: a push names a branch and no number, so it reaches each open pull request on legion/CAPTURE-1",
					number, pr.Pushes, pr.Moves)
			}
		}
	})

	t.Run("b9 the follow of a head", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedTwoOnTheBranch(t, pool)
		github := &twoOnTheBranch{head: "pushed", updated: read, activity: []string{lostPush}}
		w := reviewAppRuntime(pool, github.serve(t).URL, quietLogger())
		listed := twoOnTheBranchRecords()[0]
		client, pull, err := w.readPullRequest(context.Background(), listed)
		if err != nil {
			t.Fatalf("read #86: %v", err)
		}
		got, err := w.followHead(context.Background(), client, listed, pull)
		if err != nil || got.Number != 86 || got.HeadSHA != "pushed" {
			t.Errorf("the follow of #86 = #%d at %q, %v; want #86 at pushed, the head GitHub shows: the follow reads #86's record by its repository and its number", got.Number, got.HeadSHA, err)
		}
		assertOpenOnItsBase(t, pool, "the follow of #86", 86, "main", "pushed")
		assertOpenOnItsBase(t, pool, "the follow of #86", 87, secondBase, "code")
	})
}
