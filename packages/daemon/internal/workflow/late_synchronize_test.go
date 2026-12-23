package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// namedSync is a synchronize from a listener that sends its before and its sender.
func namedSync(before, head, sender string, at time.Time) intake.Fact {
	return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Before: before, Sender: sender, HeadSHA: head, UpdatedAt: at}
}

// sentPush is a push by sender, the account the push's webhook names.
func sentPush(before, after, sender string) intake.Fact {
	push := pushedFromTo(before, after, sender).(intake.Push)
	push.Sender = sender
	return push
}

// A synchronize older than the newest applied (classify.LateLifecycle) moves no head and opens and
// reopens no head run. With no head run open, or with one none of whose arrivals it can be a
// skipped move of (classify.NameMove), it changes nothing at all: every table reads as before it.
// With an arrival that waits for it - a synchronize said the branch moved from a head the record
// never held - it records the move's push by its sender on the head run and replays the run, which
// can close it; the head stays where it was.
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

func TestRed4SynchronizeReturnBeforeDeparture(t *testing.T) {
	t.Parallel()
	departure := lateApplied.Add(time.Minute)
	for _, sameSecond := range []bool{false, true} {
		returned := departure
		if !sameSecond {
			returned = returned.Add(time.Second)
		}
		p, q := recoverySync(headOne, headTwo, departure), recoverySync(headTwo, headOne, returned)
		for _, tc := range []struct {
			order string
			facts []intake.Fact
			read  bool
		}{
			{"P Q", []intake.Fact{p, q}, false},
			{"Q P", []intake.Fact{q, p}, true},
		} {
			t.Run(fmt.Sprintf("same-second=%t/%s", sameSecond, tc.order), func(t *testing.T) {
				pool, apply, answer := headRecoveryFixture(t, headOne, lateApplied)
				apply(tc.facts...)
				read := answer(headOne, returned)
				if got := probePullRequest(t, pool).HeadSHA; got != headOne || read != tc.read {
					t.Fatalf("recorded head %s with a head read %t, want %s with a head read %t", got, read, headOne, tc.read)
				}
			})
		}
	}
}

func TestNewerAmbiguousSynchronizeStillAsksForMergeState(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := reviewRoot()
	root.Repo, root.GitHubRepo = "acme/widgets", "acme/widgets"
	seedAt(t, pool, root, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{Repo: root.Repo, Number: 42, Branch: "legion/LEGION-208",
		Issue: root.Key, State: record.PullRequestOpen, HeadSHA: headOne, HeadUpdatedAt: lateApplied})
	var asked []PullRequestKey
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { asked = append(asked, pr) }

	at := lateApplied.Add(time.Second)
	applyRefusingNothing(t, pool, engine, recoverySync(headTwo, headThree, at))

	ordinary := PullRequestKey{Repo: root.Repo, Number: 42}
	delayed := PullRequestKey{Repo: root.Repo, Number: 42, RecheckClock: at}
	if len(asked) != 2 || !slices.Contains(asked, ordinary) || !slices.Contains(asked, delayed) {
		t.Fatalf("reads after newer ambiguous synchronize = %+v, want one ordinary read %+v and one delayed head read %+v", asked, ordinary, delayed)
	}
}

func TestTwoMovesInOneSecondDeliveredReversedKeepTheHeadGitHubRead(t *testing.T) {
	t.Parallel()
	second := lateApplied.Add(time.Minute)
	pool, apply, answer := headRecoveryFixture(t, headOne, lateApplied)
	apply(recoverySync(headTwo, headThree, second), recoverySync(headOne, headTwo, second))
	if got := probePullRequest(t, pool).HeadSHA; got != headThree {
		t.Errorf("head before the read = %s, want %s", got, headThree)
	}
	read := answer(headThree, second)
	if got := probePullRequest(t, pool).HeadSHA; got != headThree || !read {
		t.Fatalf("recorded head %s with a head read %t, want %s with a head read", got, read, headThree)
	}
}

func TestSameSecondSynchronizeRotatedLoopTakesGitHubHead(t *testing.T) {
	t.Parallel()
	second := lateApplied.Add(time.Minute)
	pool, apply, answer := headRecoveryFixture(t, headOne, lateApplied)
	apply(recoverySync(headTwo, headThree, second), recoverySync(headThree, headOne, second),
		recoverySync(headOne, headTwo, second))
	read := answer(headOne, second)
	if got := probePullRequest(t, pool).HeadSHA; got != headOne || !read {
		t.Fatalf("head after rotated loop = %s with a head read %t, want %s with a head read", got, read, headOne)
	}
}

func TestTwoRecordedPushesInOneSecondKeepTheReadHead(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	second := time.Date(2026, 9, 22, 23, 51, 0, 0, time.UTC)
	pool := migratedPool(t)
	seedReviewOf(t, pool, "head", "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine, sentPush("head", "h1", dev), sentPush("h1", "h2", dev),
		namedSync("h1", "h2", dev, second), namedSync("head", "h1", dev, second))
	if got := probePullRequest(t, pool).HeadSHA; got != "h2" {
		t.Fatalf("recorded head with both pushes = %s, want h2", got)
	}
}

func TestSameSecondSynchronizeAwayAndBackThroughAnUnseenHead(t *testing.T) {
	t.Parallel()
	second := lateApplied.Add(time.Minute)
	pool, apply, answer := headRecoveryFixture(t, headOne, lateApplied)
	apply(recoverySync(headOne, headTwo, second), recoverySync(headThree, headOne, second))
	if got := probePullRequest(t, pool).HeadSHA; got != headTwo {
		t.Errorf("head before the read = %s, want %s until GitHub confirms the return", got, headTwo)
	}
	read := answer(headOne, second)
	if got := probePullRequest(t, pool).HeadSHA; got != headOne || !read {
		t.Fatalf("recorded head %s with a head read %t, want %s with a head read", got, read, headOne)
	}
}

func recoverySync(before, head string, at time.Time) intake.PullRequestSynchronized {
	return intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", Before: before, HeadSHA: head, UpdatedAt: at}
}

// An open pull request on a finished issue receives no ordinary merge-state reads. A head
// read requested here can only come from recovery, not from a review waiting to advance.
func headRecoveryFixture(t *testing.T, head string, at time.Time) (*pgxpool.Pool, func(...intake.Fact), func(string, time.Time) bool) {
	t.Helper()
	pool := migratedPool(t)
	root := reviewRoot()
	root.Repo, root.GitHubRepo, root.Status = "acme/widgets", "acme/widgets", "done"
	seedAt(t, pool, root, phase.Done)
	seedPR(t, pool, record.PullRequest{Repo: root.Repo, Number: 42, Branch: "legion/LEGION-208",
		Issue: root.Key, State: record.PullRequestOpen, HeadSHA: head, HeadUpdatedAt: at})
	asked := make(map[time.Time]struct{})
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.ReadMergeState = func(pr PullRequestKey) {
		if pr.RecheckClock.IsZero() {
			return
		}
		if pr.Repo != root.Repo || pr.Number != 42 {
			t.Fatalf("head read for %s#%d, want acme/widgets#42", pr.Repo, pr.Number)
		}
		asked[pr.RecheckClock] = struct{}{}
	}
	apply := func(facts ...intake.Fact) {
		t.Helper()
		applyRefusingNothing(t, pool, engine, facts...)
	}
	return pool, apply, func(head string, at time.Time) bool {
		t.Helper()
		if len(asked) == 0 {
			return false
		}
		if _, ok := asked[at]; !ok || len(asked) != 1 {
			t.Fatalf("head read clocks = %v, want one distinct clock at %s", asked, at)
		}
		pr := probePullRequest(t, pool)
		if head != pr.HeadSHA {
			fact := recoverySync("", head, at)
			fact.ReadHeadSHA, fact.ReadHeadUpdatedAt = pr.HeadSHA, pr.HeadUpdatedAt
			apply(fact)
		}
		return true
	}
}

// A same-second synchronize that does not follow the recorded head waits for the read,
// even when the branch really moved and the daemon missed the intervening synchronize.
func TestSameSecondSynchronizeAfterAMissedMoveTakesTheReadHead(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	second := time.Date(2026, 9, 22, 23, 51, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		facts []intake.Fact
		head  string
	}{
		{"a stale push to an awaited head", []intake.Fact{namedSync("x", "h2", dev, second), sentPush("y", "x", dev), sentPush("b", "y", dev),
			namedSync("b", "y", dev, second)}, "y"},
		{"an awaited head reached again after a missed reset", []intake.Fact{sentPush("head", "h1", dev), sentPush("h1", "h2", dev), namedSync("h1", "h2", dev, second),
			sentPush("head", "h1", dev), namedSync("head", "h1", dev, second)}, "h1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, "head", "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyRefusingNothing(t, pool, engine, tc.facts...)
			takeHeadRecoveryAnswer(t, pool, engine, tc.head, second)
			if pr := probePullRequest(t, pool); pr.HeadSHA != tc.head {
				t.Fatalf("head after the read = %s, want %s", pr.HeadSHA, tc.head)
			}
		})
	}
}

// A reset can return to a head the daemon held before, even if it missed the reset's
// synchronize. The read can take that head whether or not the reset's push arrived.
func TestSameSecondSynchronizeAfterAMissedResetTakesTheReadHead(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	first, second := time.Date(2026, 9, 22, 23, 50, 0, 0, time.UTC), time.Date(2026, 9, 22, 23, 51, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		reset []intake.Fact
	}{
		{"the reset's push delivered", []intake.Fact{sentPush("h2", "head", dev)}},
		{"the reset's push missed too", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, "head", "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyRefusingNothing(t, pool, engine, sentPush("head", "h1", dev), namedSync("head", "h1", dev, first), sentPush("h1", "h2", dev), namedSync("h1", "h2", dev, second))
			applyRefusingNothing(t, pool, engine, tc.reset...)
			applyRefusingNothing(t, pool, engine, sentPush("head", "h1", dev), namedSync("head", "h1", dev, second))
			takeHeadRecoveryAnswer(t, pool, engine, "h1", second)
			if pr := probePullRequest(t, pool); pr.HeadSHA != "h1" {
				t.Fatalf("head after the read = %s, want h1", pr.HeadSHA)
			}
		})
	}
}

func takeHeadRecoveryAnswer(t *testing.T, pool *pgxpool.Pool, engine *Engine, head string, at time.Time) {
	t.Helper()
	pr := probePullRequest(t, pool)
	if pr.HeadSHA != "h2" {
		t.Errorf("head before the read = %s, want h2", pr.HeadSHA)
	}
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch,
		HeadSHA: head, UpdatedAt: at, ReadHeadSHA: pr.HeadSHA, ReadHeadUpdatedAt: pr.HeadUpdatedAt})
}

// The push handler records each push's sender, and the synchronize's sender picks its move's push
// by it: two pushes of head..h1 on their way, the review App's first and the implementer's
// second, and h1's synchronize naming the implementer. The implementer's push is the one the move
// takes, so the head run closes on it, and neither push is left recorded without its sender.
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

// probePullRequest reads the pull request back.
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

// A synchronize carries the base GitHub named when it was sent, so one older than the newest
// applied (classify.LateLifecycle) - late, or replayed from a message the intake gave up on, however
// late - names a base the pull request may have left since. Here the newest synchronize, the
// arrival of head-d, came after the pull request was retargeted onto release; the late synchronize
// of the move to head-x, sent while it was still on main, is the move that arrival waits for, so it
// records its push on the head run (classify.NameMove) and writes the pull request. It writes no
// base: the record keeps release, and the head the arrival left.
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
