package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type heldRig struct {
	standIn  readThroughStandIn
	handler  http.Handler
	database *store.Store
	served   *server
	stamps   *clocktest.Fake
	issue    model.Issue
	recorded recordedResult
}

func newHeldRig(t *testing.T, project string, heard bool) heldRig {
	t.Helper()
	standIn := newReadThroughStandIn(t, "acme/widgets")
	handler, database, served := standIn.process(t, nil)
	rig := heldRig{standIn: standIn, handler: handler, database: database, served: served, stamps: standingResultsClock(served)}
	if heard {
		heardPullRequestEvent(t, database)
	}
	rig.issue = issueInRepository(t, handler, project, "acme/widgets", "Held answers")
	uploadDocument(t, handler, "/api/v1/issues/"+rig.issue.Key, "verification.md", twoChecks)
	rig.recorded = decodeBody[recordedResult](t, recordResult(t, handler, rig.issue.Key, resultBody("k1", "pass", headCommit, nil)))
	forgetCommitPullReads(t, served)
	return rig
}

func (r heldRig) other(t *testing.T) (http.Handler, *clocktest.Fake) {
	t.Helper()
	handler, _, served := r.standIn.process(t, r.database)
	stamps := standingResultsClock(served)
	stamps.Set(r.stamps.Now())
	return handler, stamps
}

func (r heldRig) read(t *testing.T, handler http.Handler) (issueResults, int) {
	t.Helper()
	spent := r.standIn.fake.asks("acme/widgets")
	read := readResults(t, handler, r.issue.Key)
	return read, r.standIn.fake.asks("acme/widgets") - spent
}

func (r heldRig) requireAsks(t *testing.T, handler http.Handler, what string, want int) issueResults {
	t.Helper()
	read, asked := r.read(t, handler)
	if asked != want {
		t.Fatalf("%s asked GitHub for the commit's pull requests %d times, want %d", what, asked, want)
	}
	return read
}

func (r heldRig) requireReadOnlyAsks(t *testing.T, handler http.Handler, what string, want int) {
	t.Helper()
	actor := model.BrowserActor("alice")
	credential := *actor.Credential
	credential.ReadOnly = true
	actor.Credential = &credential
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+r.issue.Key+"/results", nil, "")
	request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: true}))
	spent := r.standIn.fake.asks("acme/widgets")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	if asked := r.standIn.fake.asks("acme/widgets") - spent; asked != want {
		t.Fatalf("%s asked GitHub for the commit's pull requests %d times, want %d", what, asked, want)
	}
}

func (r heldRig) writeHeadAt(t *testing.T, number int, sha, state string, credits *string) {
	t.Helper()
	source := "none"
	if credits != nil {
		source = "title"
	}
	at := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), r.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: sha, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: state, IssueKey: credits, AttributionSource: source, AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), EventAt: &at,
	}); err != nil {
		t.Fatalf("write #%d at %s: %v", number, sha, err)
	}
}

func heldUntil(t *testing.T, database *store.Store, sha string) (time.Time, bool) {
	t.Helper()
	var until time.Time
	err := database.Pool.QueryRow(t.Context(), `
		select not_before from commit_pull_reads where lower(repo) = 'acme/widgets' and sha = $1
	`, sha).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return until, true
}

func requireHeldUntil(t *testing.T, database *store.Store, sha, when string, want time.Time) {
	t.Helper()
	if until, held := heldUntil(t, database, sha); !held || !until.Equal(want) {
		t.Fatalf("the hold of %s %s = %s (a row: %v), want until %s", sha, when, until, held, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAHeldCommitIsAskedOnceUntilAHeadNamesItOrItsBackstopEnds(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "HELD", true)
	writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", rig.issue.Key)
	rig.standIn.fake.answers(behindPullAt(97, rig.issue.Key, newHeadCommit, ""))
	otherHandler, otherStamps := rig.other(t)
	held := delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now())

	standsAt(t, rig.requireAsks(t, rig.handler, "the first read", 1), "k1", rig.recorded.Result.ID,
		"the result a later push left behind", model.CommitOtherCommit, false)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", held)

	rig.stamps.Set(held.Add(-time.Second))
	rig.requireAsks(t, rig.handler, "a read a second before the backstop", 0)
	otherStamps.Set(held.Add(-time.Second))
	rig.requireAsks(t, otherHandler, "the other process's read a second before the backstop", 0)

	rig.stamps.Set(held)
	rig.requireAsks(t, rig.handler, "a read at the backstop", 1)
}

// TestAResultsReadAnswersBesideAnOpenHeadWriteOfItsCommit reads while another transaction stores a head at the result's commit.
// The read can't keep what GitHub answered then, and answers all the same. Another process asks again and keeps it.
func TestAResultsReadAnswersBesideAnOpenHeadWriteOfItsCommit(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "OPEN", true)
	ctx := t.Context()
	writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", rig.issue.Key)
	rig.standIn.fake.answers(behindPullAt(97, rig.issue.Key, newHeadCommit, ""))
	otherHandler, otherStamps := rig.other(t)
	otherStamps.Set(rig.stamps.Now())
	open, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Rollback(ctx)
	if err := delivery.LockPullRequestHead(ctx, open, "acme/widgets", 98); err != nil {
		t.Fatal(err)
	}
	if _, err := open.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		values ('acme/widgets', 98, $1, 'topic-98', 'main', 'open')`, headCommit); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	beside := rig.requireAsks(t, rig.handler, "the read beside the open write", 1)
	// recordAnsweredBound would end the wait for the other transaction.
	if took := time.Since(began); took >= recordAnsweredBound {
		t.Errorf("the read beside the open write took %s, so it waited for that write", took)
	}
	if until, held := heldUntil(t, rig.database, headCommit); held {
		t.Errorf("the read beside the open write kept its answer until %s, want no row", until)
	}
	if err := open.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := rig.requireAsks(t, otherHandler, "the other process's read once the write has ended", 1); !reflect.DeepEqual(after, beside) {
		t.Errorf("the read beside the open write answers\n%+v\nand the one after it\n%+v", beside, after)
	}
	requireHeldUntil(t, rig.database, headCommit, "after the other process's read", delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now()))
}

func TestAHeadWrittenAtAHeldCommitMakesTheNextReadAskOnce(t *testing.T) {
	t.Parallel()
	t.Run("a head written at the commit ends its hold", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, "HEDA", true)
		writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", rig.issue.Key)
		rig.standIn.fake.answers(behindPullAt(97, rig.issue.Key, newHeadCommit, ""))
		rig.requireAsks(t, rig.handler, "the first read", 1)

		rig.writeHeadAt(t, 98, headCommit, "closed", nil)
		if until, held := heldUntil(t, rig.database, headCommit); held {
			t.Fatalf("the hold of the commit after a head was written at it ends at %s, want no row", until)
		}
		rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
		rig.requireAsks(t, rig.handler, "the read after the head write", 1)
		rig.requireAsks(t, rig.handler, "the read after that", 0)
		requireHeldUntil(t, rig.database, headCommit, "after the read that asked again",
			delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now()))
	})
	t.Run("the issue's head at the commit is a basis over the process's own claim", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, "HEDB", true)
		writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", rig.issue.Key)
		rig.standIn.fake.answers(behindPullAt(97, rig.issue.Key, newHeadCommit, ""))
		rig.requireAsks(t, rig.handler, "the first read", 1)

		rig.writeHeadAt(t, 99, headCommit, "open", &rig.issue.Key)
		standsAt(t, rig.requireAsks(t, rig.handler, "the read after the issue's head was written at the commit", 0),
			"k1", rig.recorded.Result.ID, "the result at the issue's new head", model.CommitAtBasis, false)
	})
	t.Run("the issue's head at the commit is a basis over a hold recorded after it", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, "HEDC", true)
		writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", rig.issue.Key)
		writeHead(t, rig.database, "acme/widgets", 99, headCommit, "open", rig.issue.Key)
		now := rig.stamps.Now()
		if err := delivery.RecordCommitPullAnswered(t.Context(), rig.database.Pool, "acme/widgets", headCommit,
			delivery.CommitPullHeldUntil(headCommit, now), now, false); err != nil {
			t.Fatal(err)
		}
		standsAt(t, rig.requireAsks(t, rig.handler, "the read of a commit held after its head was written", 0),
			"k1", rig.recorded.Result.ID, "the result at the issue's head", model.CommitAtBasis, false)
	})
}

func TestANoPullRequestAnswerIsHeldUntilAHeadNamesIt(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "NONE", true)
	held := delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now())
	rig.requireAsks(t, rig.handler, "the first read", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", held)

	rig.stamps.Set(held.Add(-time.Second))
	rig.requireAsks(t, rig.handler, "a read a second before the backstop", 0)

	rig.writeHeadAt(t, 91, headCommit, "closed", nil)
	rig.requireAsks(t, rig.handler, "the read after a head was written at the commit, inside the backstop", 1)
}

func TestAGoneCommitAnswerIsHeldLikeNoPullRequest(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "GONE", true)
	rig.standIn.fake.goneAt(headCommit)
	held := delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now())
	standsAt(t, rig.requireAsks(t, rig.handler, "the first read", 1), "k1", rig.recorded.Result.ID,
		"the result at a commit GitHub no longer holds", model.CommitOtherCommit, false)

	rig.stamps.Set(held.Add(-time.Second))
	rig.requireAsks(t, rig.handler, "a read a second before the backstop", 0)
}

// If this test fails because it is brittle, delete it.
func TestAForksCommitKeepsTheSpans(t *testing.T) {
	t.Parallel()
	behind := newHeldRig(t, "FRKB", true)
	behind.standIn.fake.fork("acme/widgets")
	writeHead(t, behind.database, "acme/widgets", 97, newHeadCommit, "open", behind.issue.Key)
	behind.standIn.fake.answers(behindPullAt(97, behind.issue.Key, newHeadCommit, ""))
	behind.requireAsks(t, behind.handler, "the first read of a fork's commit behind a pull request", 1)
	behind.stamps.Advance(delivery.CommitPullSettledFor)
	behind.requireAsks(t, behind.handler, "the read an hour later", 1)

	none := newHeldRig(t, "FRKN", true)
	none.standIn.fake.fork("acme/widgets")
	none.requireAsks(t, none.handler, "the first read of a fork's commit no pull request names", 1)
	none.stamps.Advance(delivery.CommitPullReadStaleAfter)
	none.requireAsks(t, none.handler, "the read five minutes later", 1)
}

func TestARenamedRepositorysCommitKeepsTheSpans(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNMD", true)
	rig.standIn.fake.renamed("acme/widgets", "acme/gizmos")
	claimed := rig.stamps.Now()
	rig.requireAsks(t, rig.handler, "the first read of a renamed repository's commit", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", claimed.Add(delivery.CommitPullReadStaleAfter))
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read five minutes later", 1)
}

func TestARenamedRepositorysSettleHoldsAnotherProcessOff(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNST", true)
	rig.standIn.fake.renamed("acme/widgets", "acme/gizmos")
	rig.standIn.fake.answers(behindPullAt(97, rig.issue.Key, newHeadCommit, "acme/gizmos"))
	otherHandler, otherStamps := rig.other(t)
	settled := rig.stamps.Now().Add(delivery.CommitPullSettledFor)

	rig.requireAsks(t, rig.handler, "process A's first read", 1)
	requireHeldUntil(t, rig.database, headCommit, "after process A's read", settled)

	otherStamps.Set(settled.Add(-time.Second))
	rig.requireReadOnlyAsks(t, otherHandler, "process B's read-only read a second before the settle ends", 0)
	rig.requireAsks(t, otherHandler, "process B's writer's read a second before the settle ends", 0)

	otherStamps.Set(settled)
	rig.requireReadOnlyAsks(t, otherHandler, "process B's read-only read once the settle ends", 1)
	requireHeldUntil(t, rig.database, headCommit, "after process B's read-only read, which records nothing", settled)
}

func TestARenameEndsAHoldRecordedBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNHB", true)
	held := delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now())
	rig.requireAsks(t, rig.handler, "the first read", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", held)

	rig.standIn.fake.renamed("acme/widgets", "acme/gizmos")
	at := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/gizmos", Number: 98, HeadSHA: headCommit, HeadRef: "topic-98", BaseRef: "main",
		State: "open", IssueKey: &rig.issue.Key, AttributionSource: "title", AttributionComplete: true,
		Title: rig.issue.Key + " the work", URL: "https://github.com/acme/gizmos/pull/98", EventAt: &at,
	}); err != nil {
		t.Fatalf("write #98 under the current name: %v", err)
	}
	requireHeldUntil(t, rig.database, headCommit, "after a head was written under the current name", held)
	rig.standIn.fake.answers(behindPullAt(98, rig.issue.Key, headCommit, "acme/gizmos"))

	rig.stamps.Advance(max(delivery.CommitPullReadStaleAfter, delivery.BranchCommitStaleAfter))
	standsAt(t, rig.requireAsks(t, rig.handler, "the read once the rename is read", 1), "k1", rig.recorded.Result.ID,
		"the result at the head of a pull request opened after the rename", model.CommitAtBasis, false)
}

func TestARenamedWritersShortRecordReplacesAHoldForEveryProcess(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNRP", true)
	held := delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now())
	rig.requireAsks(t, rig.handler, "the first read, before the rename", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", held)

	rig.standIn.fake.renamed("acme/widgets", "acme/gizmos")
	rig.stamps.Advance(max(delivery.CommitPullReadStaleAfter, delivery.BranchCommitStaleAfter))
	short := rig.stamps.Now().Add(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "process A's writer read once the rename is read", 1)
	requireHeldUntil(t, rig.database, headCommit, "after process A's read found the rename", short)

	otherHandler, otherStamps := rig.other(t)
	rig.requireAsks(t, otherHandler, "process B's writer read", 0)
	rig.requireReadOnlyAsks(t, otherHandler, "process B's read-only read", 0)
	rig.requireReadOnlyAsks(t, rig.handler, "process A's read-only read", 0)
	otherStamps.Set(short.Add(-time.Second))
	rig.requireAsks(t, otherHandler, "process B's writer read a second before the short record ends", 0)
	rig.requireReadOnlyAsks(t, otherHandler, "process B's read-only read a second before the short record ends", 0)
	otherStamps.Set(short)
	rig.requireAsks(t, otherHandler, "process B's writer read once the short record ends", 1)
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerNamingAPullRequestOfAnotherRepositoryKeepsTheSpan(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "OTHR", true)
	writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", rig.issue.Key)
	rig.standIn.fake.answers(behindPullAt(96, rig.issue.Key, newHeadCommit, "upstream/widgets"))
	rig.requireAsks(t, rig.handler, "the first read", 1)
	rig.stamps.Advance(delivery.CommitPullSettledFor)
	rig.requireAsks(t, rig.handler, "the read an hour later", 1)
}

// If this test fails because it is brittle, delete it.
func TestADispatchWithNoPullRequestDeliveryKeepsTheSpans(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "UNHD", false)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read five minutes later", 1)
}

func TestTwoProcessesShareAHeldAnswerAndItsEnd(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "TWOP", true)
	writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", rig.issue.Key)
	rig.standIn.fake.answers(behindPullAt(97, rig.issue.Key, newHeadCommit, ""))
	otherHandler, otherStamps := rig.other(t)
	held := delivery.CommitPullHeldUntil(headCommit, rig.stamps.Now())

	rig.requireAsks(t, rig.handler, "process A's first read", 1)
	rig.stamps.Set(held.Add(-time.Second))
	otherStamps.Set(held.Add(-time.Second))
	rig.requireAsks(t, otherHandler, "process B's read a second before the backstop", 0)

	rig.writeHeadAt(t, 98, headCommit, "closed", nil)
	rig.requireAsks(t, otherHandler, "process B's read after a head was written at the commit", 1)

	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "process A's read once B recorded its new answer", 0)
}
