package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// lateApplied is the clock of the newest lifecycle event the seeded pull request has applied.
var lateApplied = time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)

// pullRequestView is the pull request state and reviewer-round decision a lifecycle event must
// preserve or update. It carries no CI verdict: a CI result moves nothing and the daemon keeps
// no verdict of its own (dispatch://INFRA-714/spec R1).
type pullRequestView struct {
	head, decision string
	state          record.PullRequestState
}

// afterEvents seeds a reviewing issue whose pull request is at head-c, its checks settled there,
// and whose reviewer round is approved, with lateApplied as its clock. It applies facts and
// reads both records back.
func afterEvents(t *testing.T, state record.PullRequestState, facts ...intake.Fact) pullRequestView {
	t.Helper()
	return pullRequestAt(t, appliedEvents(t, state, facts...))
}

// appliedEvents is afterEvents' database: the seeded issue and pull request, with facts applied in
// order.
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
		if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "github", fmt.Sprintf("step-%d", i), fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	return pool
}

// pullRequestAt reads back the pull request and the reviewer round's decision.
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

// GitHub redelivers a failed delivery on request, hours late if need be, and nothing orders a
// webhook against those that followed it. Every pull request lifecycle event carries the pull
// request's updated_at, so one older than the newest applied is a late redelivery and changes
// nothing: it neither moves the head back nor reopens or closes the pull request against a newer
// close or reopen. The decision belongs to the reviewer round, rather than the pull request,
// because a push after the review moves the head; lifecycle observations leave it until
// the round ends. An event at the same clock applies (GitHub's clock is to the second, so two real
// events can share one), and so does one that carries no clock. A close or reopen of a task's own
// pull request at the same clock that would change its state is the exception: no clock orders
// it against the change the record holds, so it changes nothing and a read of GitHub decides
// (TestATiedLifecycleChangeOfATaskPullRequestIsReadFromGitHub).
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
		// GitHub sends opened once per pull request, so another one is a redelivery whatever its
		// clock: an opened and a synchronize can share GitHub's one-second clock.
		{"an opened at the same clock as the head", record.PullRequestOpen, lateOpened("head-a", lateApplied), kept},
		{"an opened newer than the head", record.PullRequestOpen, lateOpened("head-a", later), kept},
		{"a close older than the reopen", record.PullRequestOpen, lateClosed("head-c", earlier), kept},
		{"a reopen older than the close", record.PullRequestClosed, lateReopened("head-c", earlier), closed},
		// A reopen of the pull request the record holds open, at its clock, is the reopen that
		// opened it delivered again: the CI settlement is kept.
		{"a reopen at the same clock as the open pull request", record.PullRequestOpen, lateReopened("head-c", lateApplied), kept},
		{"a reopen older than the open pull request", record.PullRequestOpen, lateReopened("head-c", earlier), kept},

		{"a newer synchronize", record.PullRequestOpen, lateSync("head-d", later), pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestOpen}},
		{"a synchronize at the same clock", record.PullRequestOpen, lateSync("head-d", lateApplied), pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestOpen}},
		{"a synchronize with no clock", record.PullRequestOpen, lateSync("head-d", time.Time{}), pullRequestView{head: "head-d", decision: "approved", state: record.PullRequestOpen}},
		{"a newer close", record.PullRequestOpen, lateClosed("head-c", later), closed},
		{"a close with no clock", record.PullRequestOpen, lateClosed("head-c", time.Time{}), closed},
		{"a newer reopen", record.PullRequestClosed, lateReopened("head-c", later), pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestOpen}},
		{"a reopen at the same clock as the close", record.PullRequestClosed, lateReopened("head-c", lateApplied), closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := afterEvents(t, tc.seed, tc.fact); got != tc.want {
				t.Fatalf("pull request %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A close or reopen of a task's own pull request in the second the record holds is ordered by
// GitHub's state, not by when it arrives: one that would change the state queues one read and
// changes nothing, and one of the state the record already holds tells nothing new and queues none.
func TestATiedLifecycleChangeOfATaskPullRequestIsReadFromGitHub(t *testing.T) {
	t.Parallel()
	reads := func(t *testing.T, pool *pgxpool.Pool) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and coalesce((payload->>'reconcile')::boolean, false)`,
			string(record.OutboxKindTaskPullRequestsClose)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	closed := pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestClosed}
	opened := pullRequestView{head: "head-c", decision: "approved", state: record.PullRequestOpen}
	for _, tc := range []struct {
		name      string
		seed      record.PullRequestState
		facts     []intake.Fact
		want      pullRequestView
		wantReads int
	}{
		{"a tied reopen of the closed pull request", record.PullRequestClosed, []intake.Fact{lateReopened("head-c", lateApplied)}, closed, 1},
		{"a tied close of the open pull request", record.PullRequestOpen, []intake.Fact{lateClosed("head-c", lateApplied)}, opened, 1},
		{"two tied changes queue one read", record.PullRequestOpen,
			[]intake.Fact{lateClosed("head-c", lateApplied), lateReopened("head-c", lateApplied)}, opened, 1},
		{"a tied close of the closed pull request", record.PullRequestClosed, []intake.Fact{lateClosed("head-c", lateApplied)}, closed, 0},
		{"a tied reopen of the open pull request", record.PullRequestOpen, []intake.Fact{lateReopened("head-c", lateApplied)}, opened, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := appliedEvents(t, tc.seed, tc.facts...)
			if got := pullRequestAt(t, pool); got != tc.want {
				t.Fatalf("pull request %+v, want %+v", got, tc.want)
			}
			if got := reads(t, pool); got != tc.wantReads {
				t.Fatalf("queued reads of the pull request = %d, want %d", got, tc.wantReads)
			}
		})
	}
}

// The read a tied close of a task's own pull request queues records a change GitHub shows through
// the handler a webhook of that change reaches, so the task moves as it would: the close of a
// reviewing task's last open pull request asks for the read of its branches, as closed() does. A
// read that finds the state the record already holds changes nothing and runs no handler.
func TestAReadOfATiedChangeMovesTheTaskThroughItsHandler(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		github          string
		want            record.PullRequestState
		wantBranchReads int
	}{
		{"GitHub shows the tied close", "closed", record.PullRequestClosed, 1},
		{"GitHub shows the pull request still open", "open", record.PullRequestOpen, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := appliedEvents(t, record.PullRequestOpen, lateClosed("head-c", lateApplied))
			ctx := t.Context()
			branchReads := func() int {
				t.Helper()
				var n int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`,
					string(record.OutboxKindPullRequestBranchRead)).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			// Lease the read the tied close queued, as the outbox does before it runs it.
			const lease = "read-lease"
			var id int64
			var raw []byte
			if err := pool.QueryRow(ctx, `update outbox set lease_token = $1
				where kind = $2 and coalesce((payload->>'reconcile')::boolean, false) returning id, payload`,
				lease, string(record.OutboxKindTaskPullRequestsClose)).Scan(&id, &raw); err != nil {
				t.Fatalf("lease the read the tied close queued: %v", err)
			}
			var read record.TaskPullRequestsClose
			if err := json.Unmarshal(raw, &read); err != nil || read.ClosingHead == nil {
				t.Fatalf("the queued read %s names no head: %v", raw, err)
			}
			before := branchReads()
			var baseline record.SiblingCloseBaseline
			seedRecord(t, pool, func(tx pgx.Tx) error {
				pr, err := record.NewStore().PullRequestOnBranch(ctx, tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
				baseline = record.SiblingCloseBaselineOf(pr)
				return err
			})
			pull := &githubrest.PullRequest{Number: 42, State: tc.github, UpdatedAt: lateApplied}
			pull.Head.SHA, pull.Head.Ref, pull.Base.Ref = "head-c", "legion/LEGION-208", "main"
			if tc.github == "closed" {
				closedAt := lateApplied
				pull.ClosedAt = &closedAt
			}
			fact := intake.SiblingCloseSettled{Issue: "LEGION-208", Generation: 1, RowID: id, Lease: lease,
				Candidate: *read.ClosingHead, Before: baseline, Pull: pull, CloseRevision: read.CloseRevision}
			if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "outbox", "settle-tied-read", fact,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("settle the read: %v", err)
			}
			if got := pullRequestAt(t, pool).state; got != tc.want {
				t.Fatalf("pull request %s after the read, want %s", got, tc.want)
			}
			if got := branchReads() - before; got != tc.wantBranchReads {
				t.Fatalf("reads of the task's branches queued by the read's answer = %d, want %d", got, tc.wantBranchReads)
			}
		})
	}
}

// An event with no clock (from a listener that did not carry updated_at) is applied, but it never
// lowers the pull request's clock: the stored clock stays the latest one known, so an older
// timestamped event redelivered afterwards is still late and changes nothing.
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

// GitHub's close and reopen payloads carry the head every synchronize before them left, so a close
// or reopen that is not late records that head with its clock. A synchronize older than the close,
// delivered after it, is late and changes nothing, and the pull request still ends at the head
// GitHub ended at. A close that finds the pull request already closed is not late either: closed,
// reopened and closed again, with the reopen delivered last, the second close records its head and
// clock, so the reopen changes nothing.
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

// A reopen the daemon applies from GitHub's REST answer (daemon's issuePullRequest and
// intake.OpenedRead, which copy the answer's head unchecked) can name no head, which the webhook's
// reopened never does (intake's decodePullRequest drops one). Such a reopen moves no head
// (classify.Reopen): the pull request reopens at the head it was closed at, and a head run it
// carries replays to that head, so the push the run waits for leaves the head there too.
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
		if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "github", "push-head-d", intake.Push{Repo: "sjawhar/legion",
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

// A new generation of the issue deletes its pull request when it is not open (record.Store's
// ClearGeneration), and keeps the clock of the newest event that pull request applied
// (cleared_pull_requests). An opened or reopened of that pull request no newer than the clock -
// late, or replayed from a message the intake gave up on, however late - records nothing: it
// neither brings the pull request back open at the head it had then nor moves the issue, under
// the name the pull request was recorded with or the other name of a configured rename. A reopen
// newer than the clock is a person reopening it since, and records it open, as before.
func TestALateOpenedOfAPullRequestAnEarlierGenerationClearedRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		seed   record.PullRequestState
		engine *Engine
		fact   intake.Fact
		// reopened is whether the fact records the pull request open again.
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

// The one-time rename pass writes a configured pair's `to` over its `from` on a cleared pull
// request's row (cleared_pull_requests), as on the issue's other rows (record.RenameIssueRepository),
// so once it has run no row names the `from` and the pair can leave `repository_renames`. A late
// opened of a pull request a new generation cleared under the `from`, delivered under the `to` with
// the pair no longer configured, then finds the clock under the name it carries and records
// nothing. Control: with the pass leaving the cleared row on the `from`, the opened records the
// pull request again, at the head it had.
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

// clearLateGeneration clears the generation of LEGION-208, the issue these tests seed, as every
// clear of the workflow does (Engine.ClearGeneration), with at as the engine's moment.
func clearLateGeneration(t *testing.T, tx pgx.Tx, at time.Time) error {
	t.Helper()
	issue, err := record.NewStore().Issue(t.Context(), tx, "LEGION-208")
	if err != nil {
		return err
	}
	return testEngine(config.DesignGateRootIssues, nil).ClearGeneration(t.Context(), tx, *issue, at)
}
