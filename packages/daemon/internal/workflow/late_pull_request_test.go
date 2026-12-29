package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

var lateApplied = time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)

type pullRequestView struct {
	head, decision string
	state          record.PullRequestState
}

func afterEvents(t *testing.T, state record.PullRequestState, facts ...intake.Fact) pullRequestView {
	t.Helper()
	return pullRequestAt(t, appliedEvents(t, state, facts...))
}

func appliedEvents(t *testing.T, state record.PullRequestState, facts ...intake.Fact) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: state, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: "head-c", HeadUpdatedAt: lateApplied, CheckedHead: "head-c",
		Failing: []string{}, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer,
		Decision: &record.ReviewDecision{State: "approved", Head: "head-c"}})
	for i, fact := range facts {
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", fmt.Sprintf("step-%d", i), fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	return pool
}

func pullRequestAt(t *testing.T, pool *pgxpool.Pool) pullRequestView {
	t.Helper()
	var got pullRequestView
	if err := pool.QueryRow(context.Background(), `select coalesce(reviewer.decision ->> 'state', '')
		from pull_requests pr left join phases reviewer on reviewer.issue = pr.issue and reviewer.role = $1
		where pr.issue = $2`, string(claim.RoleReviewer), "LEGION-208").Scan(&got.decision); err != nil {
		t.Fatalf("read the reviewer's decision: %v", err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		pr, err := record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
		if err != nil || pr == nil {
			return fmt.Errorf("read pull request: %v", err)
		}
		got.head, got.state = pr.HeadSHA, pr.State
		return nil
	})
	return got
}

func lateSync(head string, at time.Time) intake.Fact {
	return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head, UpdatedAt: at}
}

func lateOpened(head string, at time.Time) intake.Fact {
	return intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head, UpdatedAt: at}
}

func lateReopened(head string, at time.Time) intake.Fact {
	return intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head, UpdatedAt: at, Reopened: true}
}

func lateClosed(head string, at time.Time) intake.Fact {
	return intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, UpdatedAt: at}
}

func TestALatePullRequestEventChangesNothing(t *testing.T) {
	t.Parallel()
	earlier, later := lateApplied.Add(-time.Hour), lateApplied.Add(time.Minute)
	kept := pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestOpen}
	closed := pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestClosed}
	for _, tc := range []struct {
		name string
		seed record.PullRequestState
		fact intake.Fact
		want pullRequestView
	}{
		{"a synchronize older than the head", record.PullRequestOpen, lateSync("head-b", earlier), kept},
		{"an opened older than the head", record.PullRequestOpen, lateOpened("head-a", earlier), kept},
		{"an opened at the same clock as the head", record.PullRequestOpen, lateOpened("head-a", lateApplied), kept},
		{"an opened newer than the head", record.PullRequestOpen, lateOpened("head-a", later), kept},
		{"a close older than the reopen", record.PullRequestOpen, lateClosed("head-c", earlier), kept},
		{"a reopen older than the close", record.PullRequestClosed, lateReopened("head-c", earlier), closed},
		{"a reopen at the same clock as the open pull request", record.PullRequestOpen, lateReopened("head-c", lateApplied), kept},
		{"a reopen older than the open pull request", record.PullRequestOpen, lateReopened("head-c", earlier), kept},

		{"a newer synchronize", record.PullRequestOpen, lateSync("head-d", later), pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestOpen}},
		{"a synchronize at the same clock", record.PullRequestOpen, lateSync("head-d", lateApplied), pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestOpen}},
		{"a synchronize with no clock", record.PullRequestOpen, lateSync("head-d", time.Time{}), pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestOpen}},
		{"a newer close", record.PullRequestOpen, lateClosed("head-c", later), closed},
		{"a close with no clock", record.PullRequestOpen, lateClosed("head-c", time.Time{}), closed},
		{"a newer reopen", record.PullRequestClosed, lateReopened("head-c", later), pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestOpen}},
		{"a reopen at the same clock as the close", record.PullRequestClosed, lateReopened("head-c", lateApplied), pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestOpen}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := afterEvents(t, tc.seed, tc.fact); got != tc.want {
				t.Fatalf("pull request %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAnEventWithNoClockKeepsTheLatestClock(t *testing.T) {
	t.Parallel()
	earlier, later := lateApplied.Add(-time.Hour), lateApplied.Add(time.Minute)
	for _, tc := range []struct {
		name  string
		facts []intake.Fact
		head  string
		state record.PullRequestState
	}{
		{"a synchronize with no clock, then an older one",
			[]intake.Fact{lateSync("head-d", later), lateSync("head-e", time.Time{}), lateSync("head-b", lateApplied)}, "head-e", record.PullRequestOpen},
		{"a reopen with no clock, then an older synchronize",
			[]intake.Fact{lateReopened("head-c", time.Time{}), lateSync("head-b", earlier)}, "head-c", record.PullRequestOpen},
		{"a close with no clock, then an older reopen",
			[]intake.Fact{lateClosed("head-c", time.Time{}), lateReopened("head-c", earlier)}, "head-c", record.PullRequestClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := afterEvents(t, record.PullRequestOpen, tc.facts...); got.head != tc.head || got.state != tc.state {
				t.Fatalf("pull request at %s, %s; want %s, %s", got.head, got.state, tc.head, tc.state)
			}
		})
	}
}

func TestACloseOrReopenCarriesItsHead(t *testing.T) {
	t.Parallel()
	synchronized, finished := lateApplied.Add(time.Minute), lateApplied.Add(2*time.Minute)
	reopened, resynchronized := lateApplied.Add(time.Minute), lateApplied.Add(90*time.Second)
	for _, tc := range []struct {
		name  string
		seed  record.PullRequestState
		facts []intake.Fact
		want  pullRequestView
	}{
		{"a close delivered before the synchronize it followed", record.PullRequestOpen,
			[]intake.Fact{lateClosed("head-d", finished), lateSync("head-d", synchronized)}, pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestClosed}},
		{"a reopen delivered before the synchronize it followed", record.PullRequestClosed,
			[]intake.Fact{lateReopened("head-e", finished), lateSync("head-e", synchronized)}, pullRequestView{head: "head-e", decision: "approved", state: record.PullRequestOpen}},
		{"a close delivered before the reopen it followed", record.PullRequestClosed,
			[]intake.Fact{lateClosed("head-d", finished), lateReopened("head-c", reopened)}, pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestClosed}},
		{"a close delivered before the reopen and the synchronize it followed", record.PullRequestClosed,
			[]intake.Fact{lateClosed("head-e", finished), lateReopened("head-c", reopened), lateSync("head-e", resynchronized)}, pullRequestView{head: "head-e", decision: "approved", state: record.PullRequestClosed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := afterEvents(t, tc.seed, tc.facts...); got != tc.want {
				t.Fatalf("pull request %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAReopenThatNamesNoHeadKeepsTheRecordedHead(t *testing.T) {
	t.Parallel()
	synchronized, closed, reopened := lateApplied.Add(time.Minute), lateApplied.Add(2*time.Minute), lateApplied.Add(3*time.Minute)
	t.Run("a pull request closed at its head", func(t *testing.T) {
		t.Parallel()
		want := pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestOpen}
		if got := afterEvents(t, record.PullRequestClosed, lateReopened("", reopened)); got != want {
			t.Fatalf("pull request %+v, want %+v", got, want)
		}
	})
	t.Run("a pull request closed while a head run waits for a push", func(t *testing.T) {
		t.Parallel()
		pool := appliedEvents(t, record.PullRequestOpen, lateSync("head-d", synchronized), lateClosed("head-d", closed), lateReopened("", reopened))
		if got, want := pullRequestAt(t, pool), (pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestOpen}); got != want {
			t.Fatalf("after the reopen the pull request is %+v, want %+v", got, want)
		}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "push-head-d", intake.Push{Repo: "sjawhar/legion",
			Branch: "legion/LEGION-208", Before: "head-c", After: "head-d"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatal(err)
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			pr, err := record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
			if err != nil || pr == nil {
				return fmt.Errorf("read pull request: %v", err)
			}
			if pr.HeadSHA != "head-d" || pr.Run != nil {
				t.Errorf("after the push the run waited for, the pull request is at %q with a head run open %t, want head-d and none", pr.HeadSHA, pr.Run != nil)
			}
			return nil
		})
	})
}

func TestALateOpenedOfAPullRequestAnEarlierGenerationClearedRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		seed     record.PullRequestState
		engine   *Engine
		fact     intake.Fact
		reopened bool
	}{
		{name: "a closed pull request's late opened", seed: record.PullRequestClosed, engine: testEngine(config.DesignGateRootIssues, nil),
			fact: lateOpened("head-a", lateApplied.Add(-time.Hour))},
		{name: "a merged pull request's late opened", seed: record.PullRequestMerged, engine: testEngine(config.DesignGateRootIssues, nil),
			fact: lateOpened("head-a", lateApplied.Add(-time.Hour))},
		{name: "a closed pull request's late reopen", seed: record.PullRequestClosed, engine: testEngine(config.DesignGateRootIssues, nil),
			fact: lateReopened("head-b", lateApplied.Add(-30*time.Minute))},
		{name: "a late opened under the name the repository moved to", seed: record.PullRequestClosed, engine: renamedEngine(renamedLegion),
			fact: intake.PullRequestOpened{Repo: "cybermonklabs/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head-a", UpdatedAt: lateApplied.Add(-time.Hour)}},
		{name: "a reopen after the clear", seed: record.PullRequestClosed, engine: testEngine(config.DesignGateRootIssues, nil),
			fact: lateReopened("head-d", lateApplied.Add(time.Hour)), reopened: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := appliedEvents(t, tc.seed)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return clearLateGeneration(t, tx, lateApplied.Add(2*time.Hour))
			})
			apply := githubFacts(t, pool, tc.engine)
			if !tc.reopened {
				lateChangesNothing(t, pool, apply, "late", tc.fact)
				return
			}
			apply("reopened", tc.fact)
			if got := latePullRequest(t, pool); got.Number != 42 || got.State != record.PullRequestOpen || got.HeadSHA != "head-d" {
				t.Fatalf("the record after the reopen is #%d at %s, %s; want #42 open at head-d", got.Number, got.HeadSHA, got.State)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestALateOpenedUnderTheNewNameOfAPullRequestClearedUnderTheOldRecordsNothingOnceThePassRan(t *testing.T) {
	t.Parallel()
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	pool := appliedEvents(t, record.PullRequestClosed)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := clearLateGeneration(t, tx, lateApplied.Add(2*time.Hour)); err != nil {
			return err
		}
		if _, err := record.RenameIssueRepository(t.Context(), tx, "LEGION-208", from, to); err != nil {
			return err
		}
		left, err := record.RenameCandidates(t.Context(), tx, "LEGION", from, nil)
		if err != nil || len(left) != 0 {
			return fmt.Errorf("the issues with rows on %s after the pass = %+v, %v; want none, so the pair can go", from, left, err)
		}
		return nil
	})
	apply := githubFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	lateChangesNothing(t, pool, apply, "late", intake.PullRequestOpened{Repo: to, Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: "head-a", UpdatedAt: lateApplied.Add(-time.Hour)})
}

func clearLateGeneration(t *testing.T, tx pgx.Tx, at time.Time) error {
	t.Helper()
	issue, err := record.NewStore().Issue(t.Context(), tx, "LEGION-208")
	if err != nil {
		return err
	}
	return testEngine(config.DesignGateRootIssues, nil).ClearGeneration(t.Context(), tx, *issue, at)
}
