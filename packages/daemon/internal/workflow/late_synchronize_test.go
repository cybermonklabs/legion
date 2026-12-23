package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func namedSync(before, head, sender string, at time.Time) intake.Fact {
	return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Before: before, Sender: sender, HeadSHA: head, UpdatedAt: at}
}

func sentPush(before, after, sender string) intake.Fact {
	push := pushedFromTo(before, after, sender).(intake.Push)
	push.Sender = sender
	return push
}

func TestALateSynchronizeOnlyNamesTheMoveAWaitingArrivalTook(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	skipped, arrived := lateApplied.Add(time.Minute), lateApplied.Add(2*time.Minute)
	for _, tc := range []struct {
		name    string
		facts   []intake.Fact
		late    intake.Fact
		changes bool
		closed  bool
	}{
		{name: "with no head run open",
			late: namedSync("head-b", "head-x", dev, lateApplied.Add(-time.Minute))},
		{name: "older than every arrival of the head run",
			facts: []intake.Fact{namedSync("head-x", "head-d", dev, arrived)},
			late:  namedSync("head-b", "head-x", dev, lateApplied.Add(-time.Minute))},
		{name: "named already",
			facts: []intake.Fact{namedSync("head-x", "head-d", dev, arrived), namedSync("head-c", "head-x", dev, skipped)},
			late:  namedSync("head-c", "head-x", dev, skipped)},
		{name: "the move an arrival waits for, its pushes still to come",
			facts: []intake.Fact{namedSync("head-x", "head-d", dev, arrived)},
			late:  namedSync("head-c", "head-x", dev, skipped), changes: true},
		{name: "the move an arrival waits for, its pushes recorded",
			facts: []intake.Fact{namedSync("head-x", "head-d", dev, arrived), sentPush("head-c", "head-x", dev), sentPush("head-x", "head-d", dev)},
			late:  namedSync("head-c", "head-x", dev, skipped), changes: true, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := appliedEvents(t, record.PullRequestOpen, tc.facts...)
			before := testdb.TableRows(t, pool)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "late", tc.late, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the late synchronize: %v", err)
			}
			after := testdb.TableRows(t, pool)
			delete(before, "processed_events")
			delete(after, "processed_events")
			changed := testdb.ChangedTables(before, after)
			if !tc.changes && len(changed) != 0 {
				t.Fatalf("the late synchronize changed %v, want nothing", changed)
			}
			if tc.changes && !slices.Contains(changed, "pull_requests") {
				t.Fatalf("the late synchronize changed %v, want the pull request's head run", changed)
			}
			var pr *record.PullRequest
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var err error
				pr, err = record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
				return err
			})
			want := "head-c"
			if len(tc.facts) > 0 {
				want = "head-d"
			}
			if pr.HeadSHA != want || (pr.Run == nil) != (tc.closed || len(tc.facts) == 0) {
				t.Fatalf("pull request at %s with a head run open %v, want %s and open %v", pr.HeadSHA, pr.Run != nil, want, !tc.closed && len(tc.facts) > 0)
			}
		})
	}
}

func TestASynchronizesSenderPicksItsPushInTheWorkflow(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	pool := migratedPool(t)
	seedReviewOf(t, pool, "head", "red")
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine, sentPush("head", "h1", testReviewApp), sentPush("head", "h1", dev),
		namedSync("head", "h1", dev, time.Date(2026, 9, 22, 23, 51, 0, 0, time.UTC)))
	after := probePullRequest(t, pool)
	if after.HeadSHA != "h1" || after.Run != nil {
		t.Fatalf("at %s, run open %v; want h1 with the run closed: the implementer's push", after.HeadSHA, after.Run != nil)
	}
	for _, p := range append(append([]record.ClassifiedPush{}, after.Pushes...), after.Moves[len(after.Moves)-1].Repeats...) {
		if p.Before == "head" && p.SHA == "h1" && p.Sender == "" {
			t.Fatalf("a push of head..h1 recorded with no sender: %+v", p)
		}
	}
}

func probePullRequest(t *testing.T, pool *pgxpool.Pool) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
		return err
	})
	if pr == nil {
		t.Fatal("no pull request")
	}
	return *pr
}

func TestALateSynchronizeKeepsTheNewerBase(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	skipped, arrived := lateApplied.Add(time.Minute), lateApplied.Add(2*time.Minute)
	retargeted := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "release",
		Before: "head-x", Sender: dev, HeadSHA: "head-d", UpdatedAt: arrived}
	pool := appliedEvents(t, record.PullRequestOpen, retargeted)
	newer := probePullRequest(t, pool)
	if newer.Base != "release" || newer.HeadSHA != "head-d" || newer.Run == nil {
		t.Fatalf("after the newest synchronize the pull request is on %q at %s with a head run open %v; want release, head-d and a run waiting for its move",
			newer.Base, newer.HeadSHA, newer.Run != nil)
	}

	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "late", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", Before: "head-c", Sender: dev, HeadSHA: "head-x", UpdatedAt: skipped},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the late synchronize: %v", err)
	}

	got := probePullRequest(t, pool)
	if got.Base != "release" || got.HeadSHA != "head-d" {
		t.Fatalf("after the late synchronize the pull request is on %q at %s, want release at head-d", got.Base, got.HeadSHA)
	}
	if reflect.DeepEqual(got.Run, newer.Run) {
		t.Fatalf("the late synchronize left the head run as it was, %+v; want it to name the move the arrival waits for", got.Run)
	}
}
