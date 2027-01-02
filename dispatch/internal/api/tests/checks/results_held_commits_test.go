//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type heldRig struct {
	standIn  testserver.ReadThroughStandIn
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	stamps   *clocktest.Fake
	issue    model.Issue
	recorded apitest.RecordedResult
}

func newHeldRig(t *testing.T, project string, heard bool) heldRig {
	t.Helper()
	standIn := testserver.NewReadThroughStandIn(t, "acme/widgets")
	handler, database, served := standIn.Process(t, nil)
	rig := heldRig{standIn: standIn, handler: handler, database: database, served: served, stamps: standingResultsClock(served)}
	if heard {
		heardPullRequestEvent(t, database)
	}
	rig.issue = testserver.IssueInRepository(t, handler, project, "acme/widgets", "Held answers")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+rig.issue.Key, "verification.md", apitest.TwoChecks)
	rig.recorded = apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, rig.issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	testserver.ForgetCommitPullReads(t, served)
	return rig
}

func (r heldRig) other(t *testing.T) (http.Handler, *clocktest.Fake) {
	t.Helper()
	handler, _, served := r.standIn.Process(t, r.database)
	stamps := standingResultsClock(served)
	stamps.Set(r.stamps.Now())
	return handler, stamps
}

func (r heldRig) Read(t *testing.T, handler http.Handler) (apitest.IssueResults, int) {
	t.Helper()
	spent := r.standIn.Fake.Asks("acme/widgets")
	read := apitest.ReadResults(t, handler, r.issue.Key)
	return read, r.standIn.Fake.Asks("acme/widgets") - spent
}

func (r heldRig) requireAsks(t *testing.T, handler http.Handler, what string, want int) apitest.IssueResults {
	t.Helper()
	read, asked := r.Read(t, handler)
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
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+r.issue.Key+"/results", nil, "")
	request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: true})))
	spent := r.standIn.Fake.Asks("acme/widgets")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	if asked := r.standIn.Fake.Asks("acme/widgets") - spent; asked != want {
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
	if err := delivery.UpsertPullRequestHead(t.Context(), r.database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: sha, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: state, IssueKey: credits, AttributionSource: source, AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), EventAt: &at,
	})); err != nil {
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

func TestAHeadWrittenAtAHeldCommitMakesTheNextReadAskOnce(t *testing.T) {
	t.Parallel()
	t.Run("a head written at the commit ends its hold", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, "HEDA", true)
		apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", rig.issue.Key)
		rig.standIn.Fake.Answers(behindPullAt(97, rig.issue.Key, apitest.NewHeadCommit, ""))
		rig.requireAsks(t, rig.handler, "the first read", 1)

		rig.writeHeadAt(t, 98, apitest.HeadCommit, "closed", nil)
		if until, held := heldUntil(t, rig.database, apitest.HeadCommit); held {
			t.Fatalf("the hold of the commit after a head was written at it ends at %s, want no row", until)
		}
		rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
		rig.requireAsks(t, rig.handler, "the read after the head write", 1)
		rig.requireAsks(t, rig.handler, "the read after that", 0)
		requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the read that asked again",
			delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now()))
	})
	t.Run("the issue's head at the commit is a basis over the process's own claim", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, "HEDB", true)
		apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", rig.issue.Key)
		rig.standIn.Fake.Answers(behindPullAt(97, rig.issue.Key, apitest.NewHeadCommit, ""))
		rig.requireAsks(t, rig.handler, "the first read", 1)

		rig.writeHeadAt(t, 99, apitest.HeadCommit, "open", &rig.issue.Key)
		apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "the read after the issue's head was written at the commit", 0),
			"k1", rig.recorded.Result.ID, "the result at the issue's new head", model.CommitAtBasis, false)
	})
	t.Run("the issue's head at the commit is a basis over a hold recorded after it", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, "HEDC", true)
		apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", rig.issue.Key)
		apitest.WriteHead(t, rig.database, "acme/widgets", 99, apitest.HeadCommit, "open", rig.issue.Key)
		now := rig.stamps.Now()
		if err := delivery.RecordCommitPullAnswered(t.Context(), rig.database.Pool, "acme/widgets", apitest.HeadCommit,
			delivery.CommitPullHeldUntil(apitest.HeadCommit, now), now, false); err != nil {
			t.Fatal(err)
		}
		apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "the read of a commit held after its head was written", 0),
			"k1", rig.recorded.Result.ID, "the result at the issue's head", model.CommitAtBasis, false)
	})
}

// A daily results sweep asks GitHub nothing about a commit it asked about the day before, where
// GitHub named no pull request headed at it: the hold lasts 36 h or more (INFRA-3663). A head
// written at the commit still ends the hold at once (TestAHeadWrittenAtAHeldCommitMakesTheNextReadAskOnce).
func TestANoPullRequestAnswerIsHeldPastTheNextDailySweep(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "DAYS", true)
	first := rig.stamps.Now()
	held := delivery.CommitPullHeldUntil(apitest.HeadCommit, first)
	rig.requireAsks(t, rig.handler, "the first read", 1)

	rig.stamps.Set(first.Add(25 * time.Hour))
	rig.requireAsks(t, rig.handler, "the next day's read", 0)
	rig.stamps.Set(first.Add(36*time.Hour - time.Second))
	rig.requireAsks(t, rig.handler, "a read a second before a day and a half", 0)

	rig.stamps.Set(held)
	rig.requireAsks(t, rig.handler, "a read at the backstop", 1)
}

func TestOnlyAnAnswerOfMergedPullRequestsIsHeldForWeeks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project                     string
		none, closedBeside, commitsUnread bool
		noIssue, noIssueBeside            bool
		asksAfterSeventyThreeHours        int
	}{
		{name: "merged pull requests", project: "MRGD"},
		{name: "a merged pull request whose commits were not read", project: "MRGU", commitsUnread: true, asksAfterSeventyThreeHours: 1},
		{name: "a merged pull request beside a closed one", project: "MRGC", closedBeside: true, asksAfterSeventyThreeHours: 1},
		{name: "a merged pull request of no issue", project: "MRGN", noIssue: true, asksAfterSeventyThreeHours: 1},
		{name: "a merged pull request of the issue beside one of no issue", project: "MRGB", noIssueBeside: true, asksAfterSeventyThreeHours: 1},
		{name: "no pull request", project: "NONE", none: true, asksAfterSeventyThreeHours: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newHeldRig(t, row.project, true)
			named := rig.issue.Key
			if row.noIssue || row.commitsUnread {
				named = "Undecided"
			}
			if row.commitsUnread {
				rig.standIn.Fake.ListsCommits(func(string, string) string { return "{" })
			}
			merged := strings.Replace(behindPullAt(97, named, apitest.NewHeadCommit, "")("acme/widgets", ""),
				`"state":"open"`, `"state":"closed","merged_at":"2026-11-05T07:15:08Z"`, 1)
			if row.closedBeside || row.noIssueBeside {
				beside, mergedAt := named, `null`
				if row.noIssueBeside {
					beside, mergedAt = "Undecided", `"2026-11-05T07:15:08Z"`
				}
				second := strings.Replace(behindPullAt(96, beside, apitest.NewHeadCommit, "")("acme/widgets", ""),
					`"state":"open"`, `"state":"closed","merged_at":`+mergedAt, 1)
				merged = strings.TrimSuffix(merged, "]") + "," + strings.TrimPrefix(second, "[")
			}
			if row.none {
				merged = "[]"
			}
			rig.standIn.Fake.Answers(func(string, string) string { return merged })
			first := rig.stamps.Now()
			rig.requireAsks(t, rig.handler, "the first read", 1)
			rig.stamps.Set(first.Add(73 * time.Hour))
			rig.requireAsks(t, rig.handler, "the read after 73 hours", row.asksAfterSeventyThreeHours)
			if row.asksAfterSeventyThreeHours > 0 {
				return
			}
			held := delivery.CommitPullMergedHeldUntil(apitest.HeadCommit, first)
			if held.Before(first.AddDate(0, 0, 15)) || !held.Before(first.AddDate(0, 0, 30)) {
				t.Errorf("the hold lasts %s, want 15 days or more and under 30", held.Sub(first))
			}
			requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the read after 73 hours", held)
			rig.writeHeadAt(t, 98, apitest.HeadCommit, "closed", nil)
			rig.requireAsks(t, rig.handler, "the read after a head was written at the commit", 1)
		})
	}
}

func TestAGoneCommitAnswerIsHeldLikeNoPullRequest(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "GONE", true)
	rig.standIn.Fake.GoneAt(apitest.HeadCommit)
	held := delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now())
	apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "the first read", 1), "k1", rig.recorded.Result.ID,
		"the result at a commit GitHub no longer holds", model.CommitOtherCommit, false)

	rig.stamps.Set(held.Add(-time.Second))
	rig.requireAsks(t, rig.handler, "a read a second before the backstop", 0)
}

// If this test fails because it is brittle, delete it.
func TestAForksCommitKeepsTheSpans(t *testing.T) {
	t.Parallel()
	behind := newHeldRig(t, "FRKB", true)
	behind.standIn.Fake.Fork("acme/widgets")
	apitest.WriteHead(t, behind.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", behind.issue.Key)
	behind.standIn.Fake.Answers(behindPullAt(97, behind.issue.Key, apitest.NewHeadCommit, ""))
	behind.requireAsks(t, behind.handler, "the first read of a fork's commit behind a pull request", 1)
	behind.stamps.Advance(delivery.CommitPullSettledFor)
	behind.requireAsks(t, behind.handler, "the read an hour later", 1)

	none := newHeldRig(t, "FRKN", true)
	none.standIn.Fake.Fork("acme/widgets")
	none.requireAsks(t, none.handler, "the first read of a fork's commit no pull request names", 1)
	none.stamps.Advance(delivery.CommitPullReadStaleAfter)
	none.requireAsks(t, none.handler, "the read five minutes later", 1)
}

func TestARenamedRepositorysCommitKeepsTheSpans(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNMD", true)
	rig.standIn.Fake.Renamed("acme/widgets", "acme/gizmos")
	claimed := rig.stamps.Now()
	rig.requireAsks(t, rig.handler, "the first read of a renamed repository's commit", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the first read", claimed.Add(delivery.CommitPullReadStaleAfter))
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read five minutes later", 1)
}

func TestARenamedRepositorysSettleHoldsAnotherProcessOff(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNST", true)
	rig.standIn.Fake.Renamed("acme/widgets", "acme/gizmos")
	rig.standIn.Fake.Answers(behindPullAt(97, rig.issue.Key, apitest.NewHeadCommit, "acme/gizmos"))
	otherHandler, otherStamps := rig.other(t)
	settled := rig.stamps.Now().Add(delivery.CommitPullSettledFor)

	rig.requireAsks(t, rig.handler, "process A's first read", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after process A's read", settled)

	otherStamps.Set(settled.Add(-time.Second))
	rig.requireReadOnlyAsks(t, otherHandler, "process B's read-only read a second before the settle ends", 0)
	rig.requireAsks(t, otherHandler, "process B's writer's read a second before the settle ends", 0)

	otherStamps.Set(settled)
	rig.requireReadOnlyAsks(t, otherHandler, "process B's read-only read once the settle ends", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after process B's read-only read, which records nothing", settled)
}

func TestARenameEndsAHoldRecordedBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNHB", true)
	held := delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now())
	rig.requireAsks(t, rig.handler, "the first read", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the first read", held)

	rig.standIn.Fake.Renamed("acme/widgets", "acme/gizmos")
	at := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/gizmos", Number: 98, HeadSHA: apitest.HeadCommit, HeadRef: "topic-98", BaseRef: "main",
		PullRepositoryID: apitest.TestRepositoryIDOf("acme/widgets"), PullRequestID: apitest.TestPullID(apitest.TestRepositoryIDOf("acme/widgets"), 98),
		State: "open", IssueKey: &rig.issue.Key, AttributionSource: "title", AttributionComplete: true,
		Title: rig.issue.Key + " the work", URL: "https://github.com/acme/gizmos/pull/98", EventAt: &at,
	}); err != nil {
		t.Fatalf("write #98 under the current name: %v", err)
	}
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after a head was written under the current name", held)
	rig.standIn.Fake.Answers(behindPullAt(98, rig.issue.Key, apitest.HeadCommit, "acme/gizmos"))

	rig.stamps.Advance(max(delivery.CommitPullReadStaleAfter, delivery.BranchCommitStaleAfter))
	apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "the read once the rename is read", 1), "k1", rig.recorded.Result.ID,
		"the result at the head of a pull request opened after the rename", model.CommitAtBasis, false)
}

func TestAForkThatTookTheNameEndsAHoldRecordedBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "FRKT", true)
	held := delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now())
	rig.requireAsks(t, rig.handler, "the first read", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the first read", held)

	rig.standIn.Fake.Fork("acme/widgets")
	rig.stamps.Advance(max(delivery.CommitPullReadStaleAfter, delivery.BranchCommitStaleAfter))
	short := rig.stamps.Now().Add(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read once a fork has the name", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after that read", short)
}

func TestARenamedWritersShortRecordReplacesAHoldForEveryProcess(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RNRP", true)
	held := delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now())
	rig.requireAsks(t, rig.handler, "the first read, before the rename", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the first read", held)

	rig.standIn.Fake.Renamed("acme/widgets", "acme/gizmos")
	rig.stamps.Advance(max(delivery.CommitPullReadStaleAfter, delivery.BranchCommitStaleAfter))
	short := rig.stamps.Now().Add(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "process A's writer read once the rename is read", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after process A's read found the rename", short)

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
	apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", rig.issue.Key)
	rig.standIn.Fake.Answers(behindPullAt(96, rig.issue.Key, apitest.NewHeadCommit, "upstream/widgets"))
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
	apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", rig.issue.Key)
	rig.standIn.Fake.Answers(behindPullAt(97, rig.issue.Key, apitest.NewHeadCommit, ""))
	otherHandler, otherStamps := rig.other(t)
	held := delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now())

	rig.requireAsks(t, rig.handler, "process A's first read", 1)
	rig.stamps.Set(held.Add(-time.Second))
	otherStamps.Set(held.Add(-time.Second))
	rig.requireAsks(t, otherHandler, "process B's read a second before the backstop", 0)

	rig.writeHeadAt(t, 98, apitest.HeadCommit, "closed", nil)
	rig.requireAsks(t, otherHandler, "process B's read after a head was written at the commit", 1)

	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "process A's read once B recorded its new answer", 0)
}
