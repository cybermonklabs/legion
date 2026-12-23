package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldRig is one issue of acme/widgets whose `before_merge` check k1 passed at headCommit while
// GitHub named no pull request for it, on a Dispatch process holding the stand-in's App key, with
// every hold rewound to none. heard says whether the process takes GitHub's events to arrive
// (heardPullRequestEvent).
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

// other is a second Dispatch process on the rig's database, as another pod is, its results clock
// at the rig's moment.
func (r heldRig) other(t *testing.T) (http.Handler, *clocktest.Fake) {
	t.Helper()
	handler, _, served := r.standIn.process(t, r.database)
	stamps := standingResultsClock(served)
	stamps.Set(r.stamps.Now())
	return handler, stamps
}

// read reads the issue's results through handler, and answers them with how often the read asked
// GitHub for a commit's pull requests in acme/widgets.
func (r heldRig) read(t *testing.T, handler http.Handler) (issueResults, int) {
	t.Helper()
	spent := r.standIn.fake.asks("acme/widgets")
	read := readResults(t, handler, r.issue.Key)
	return read, r.standIn.fake.asks("acme/widgets") - spent
}

// requireAsks fails t unless a read through handler asks GitHub want times.
func (r heldRig) requireAsks(t *testing.T, handler http.Handler, what string, want int) issueResults {
	t.Helper()
	read, asked := r.read(t, handler)
	if asked != want {
		t.Fatalf("%s asked GitHub for the commit's pull requests %d times, want %d", what, asked, want)
	}
	return read
}

// requireReadOnlyAsks is requireAsks for a read by a read-only credential of alice's
// (readOnlyCredential), which takes no claim and records nothing.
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

// writeHeadAt stores a pull request head at sha as every writer does (delivery.UpsertPullRequestHead),
// which ends the holds of sha; credits is the issue it is attributed to, nil for none.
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

// heldUntil is the moment the commit_pull_reads row of sha in acme/widgets holds the pair until,
// and whether there is one.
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

// requireHeldUntil fails t unless sha's row holds it until want.
func requireHeldUntil(t *testing.T, database *store.Store, sha, when string, want time.Time) {
	t.Helper()
	if until, held := heldUntil(t, database, sha); !held || !until.Equal(want) {
		t.Fatalf("the hold of %s %s = %s (a row: %v), want until %s", sha, when, until, held, want)
	}
}

// A commit a later push left behind is asked about once and then held, for every process, until a
// head is written at it or until its backstop: one ask, no ask a second short of the backstop on
// either process, and one ask at the backstop.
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

// A head written at a held commit ends the hold, so the next read asks once and holds the new
// answer. A head there that is the issue's makes the commit a basis whatever holds it: the read
// reads the stored heads before any hold, the process's own completed claim and a shared row
// recorded after the head write alike.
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

// GitHub naming no pull request for a commit is held as an answer naming one headed elsewhere is:
// once asked, no ask a second short of the backstop, and one ask once a head is written there.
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

// GitHub's 422 for a commit it no longer holds is its answer that no pull request names the
// commit, and is held as that answer is: the result stands at another commit, not unknown.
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

// A fork's commit keeps the short spans: a pull request of its parent can take a head there, and
// its events reach no hold of the fork. An answer naming a pull request headed elsewhere is asked
// again after an hour, and one naming none after the claim's five minutes.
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

// A repository GitHub names otherwise than the name read keeps the short spans: a pull request
// opened under its current name writes its head under that name, which ends no hold under the old.
// The shared row holds the pair for the claim's five minutes, not until a backstop.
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

// A renamed repository's short answers are shared as every repository's are: another process's
// settle holds a second process's read-only read and writer's read of the commit off GitHub until
// it ends. Only a held answer, which stands past the settle's hour, ends at a rename.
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

// A hold recorded before its repository was renamed ends once a read finds the repository renamed:
// a pull request opened under the current name writes its head under that name, which ends no hold
// under the name read and which the stored heads under that name do not show, so the read asks
// GitHub under the name read and stores the pull request there.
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

// A writer that finds the repository renamed asks GitHub past a hold recorded before the rename
// and records its short answer in the hold's place, so every process shares that record, as for any
// renamed repository: one GitHub read across two processes, writers and read-only readers alike,
// until the short record ends.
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

// An answer naming a pull request of another repository keeps the hour: that pull request's later
// heads reach Dispatch as events of its own repository, which end no hold of this one.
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

// A Dispatch that applied no GitHub pull_request delivery within the last day may hear of no head
// moving, so it keeps the short spans: an answer naming no pull request is asked again after the
// claim's five minutes.
// If this test fails because it is brittle, delete it.
func TestADispatchWithNoPullRequestDeliveryKeepsTheSpans(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "UNHD", false)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read five minutes later", 1)
}

// Two processes share a held answer and its end: the second asks nothing inside the first's hold,
// asks once after a head is written at the commit, and then holds the first off with its own new
// record.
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
