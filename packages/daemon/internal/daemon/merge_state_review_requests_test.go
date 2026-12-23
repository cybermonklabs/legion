package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The record keeps how many review requests GitHub holds open on a pull request beside its merge
// state, since a `blocked` head with one open waits for that review rather than ending its round
// (classify.MergeOutcomeOf). A GET /pulls/{number} answers them as `requested_reviewers` and
// `requested_teams`, people, Apps and teams alike, and both count; an answer that holds neither
// list is no count at all, which the round does not end on, never a count of zero.
func TestAReadOfOnePullRequestCountsItsOpenReviewRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       *int
	}{
		{"two reviewers and a team", `"requested_reviewers":[{"login":"octocat"},{"login":"legion-reviewer[bot]"}],"requested_teams":[{"slug":"engineering"}]`, new(3)},
		{"two empty lists", `"requested_reviewers":[],"requested_teams":[]`, new(0)},
		{"null lists", `"requested_reviewers":null,"requested_teams":null`, nil},
		{"no lists at all", `"title":"no lists"`, nil},
	} {
		var pull githubPullRequest
		if err := json.Unmarshal([]byte(`{"number":86,"state":"open","mergeable":true,"mergeable_state":"blocked",`+tc.body+`}`), &pull); err != nil {
			t.Fatal(err)
		}
		if got := pull.reviewsRequested(); (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: the read counts %v review requests, want %v", tc.name, got, tc.want)
		}
	}
}

// A base's batch reads the count as `reviewRequests { totalCount }` and the head's rollup as the
// last commit's `statusCheckRollup`, its check runs and commit statuses counted by state, in its
// one query. The rollup speaks of the head only when the last commit is the head the answer
// names; a null rollup is a commit with no check and no status, so nothing of it runs; and the
// counts decide, never the rollup's own state: GitHub answers FAILURE as soon as one context fails
// while others still run (cybermonklabs/legion#4432: BLOCKED, MERGEABLE, rollup FAILURE, one
// check run IN_PROGRESS). A status GitHub counts EXPECTED, required and never reported, is not
// running. A rollup with no counts reads as no rollup.
func TestABatchAnswerReadsTheHeadsRollupOnlyForTheHeadItNames(t *testing.T) {
	t.Parallel()
	node := func(head string, commits map[string]any) graphQLPull {
		var pull graphQLPull
		body := batchNode(86, head, "MERGEABLE", "BLOCKED")
		body["commits"] = commits
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &pull); err != nil {
			t.Fatal(err)
		}
		return pull
	}
	for _, tc := range []struct {
		name   string
		pull   graphQLPull
		checks record.HeadChecks
	}{
		{"every check run succeeded", node("h2", rollupOf("h2", "SUCCESS")), record.HeadChecksConcluded},
		{"a check run failed and none runs", node("h2", rollupCounted("h2", "FAILURE", map[string]int{"FAILURE": 3, "SUCCESS": 65, "SKIPPED": 18}, nil)), record.HeadChecksConcluded},
		{"a check run failed while another runs (#4432)", node("h2", rollupCounted("h2", "FAILURE",
			map[string]int{"FAILURE": 3, "SUCCESS": 65, "SKIPPED": 18, "IN_PROGRESS": 1}, nil)), record.HeadChecksRunning},
		{"a check run queued", node("h2", rollupCounted("h2", "PENDING", map[string]int{"QUEUED": 1, "SUCCESS": 4}, nil)), record.HeadChecksRunning},
		{"a check run waiting on an environment", node("h2", rollupCounted("h2", "PENDING", map[string]int{"WAITING": 1}, nil)), record.HeadChecksRunning},
		{"a commit status pending", node("h2", rollupCounted("h2", "PENDING", map[string]int{"SUCCESS": 2}, map[string]int{"PENDING": 1})), record.HeadChecksRunning},
		{"a required status nobody reported", node("h2", rollupCounted("h2", "FAILURE", map[string]int{"SUCCESS": 2}, map[string]int{"EXPECTED": 1})), record.HeadChecksConcluded},
		{"no check and no status", node("h2", rollupOf("h2", "")), record.HeadChecksConcluded},
		{"a rollup with no counts", node("h2", map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": "h2",
			"statusCheckRollup": map[string]any{"state": "SUCCESS"}}}}}), record.HeadChecksUnread},
		{"the rollup of another commit", node("h2", rollupOf("h1", "SUCCESS")), record.HeadChecksUnread},
		{"no commit at all", node("h2", map[string]any{"nodes": []any{}}), record.HeadChecksUnread},
	} {
		if got := tc.pull.headChecksFromCounts(); got != tc.checks {
			t.Errorf("%s: the rollup reads %q, want %q", tc.name, got, tc.checks)
		}
	}
	nullCount := node("h2", rollupOf("h2", "SUCCESS"))
	nullCount.ReviewRequests = nil
	if got := nullCount.githubPullRequest(record.HeadChecksConcluded).reviewsRequested(); got != nil {
		t.Errorf("a null reviewRequests counts %d, want no count", *got)
	}
}

// A base push records the count and the rollup the batch read beside the merge state, so a
// `blocked` head's round decides on what GitHub answered, never on a zero it did not.
func TestABasePushRecordsTheReviewRequestsAndRollupGitHubAnswered(t *testing.T) {
	t.Parallel()
	query := chunkQuery([]int{86})
	for _, field := range []string{"reviewRequests { totalCount }", "checkRunCountsByState { state count }", "statusContextCountsByState { state count }"} {
		if !strings.Contains(query, field) {
			t.Fatalf("the batch query asks %q, want each pull request's %s", query, field)
		}
	}
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		node := batchNode(86, "head-86", "MERGEABLE", "BLOCKED")
		node["reviewRequests"] = map[string]any{"totalCount": 2}
		node["commits"] = rollupOf("head-86", "PENDING")
		return http.StatusOK, batchAnswer(t, asked, node)
	}, oneHeadContext("head-86", checkRunContext("ci-ok", "IN_PROGRESS")))

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "the batch's answer for 86 to be recorded", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked && rig.ended()
	})
	pr := recordedPull(t, pool, "CAPTURE-1")
	if pr.ReviewsRequested == nil || *pr.ReviewsRequested != 2 || pr.HeadChecks != record.HeadChecksRunning || !classify.EvidenceStands(*pr) {
		t.Fatalf("the record holds %v review requests and checks %q read at %v beside a read at %v for 86, want the 2 and the running rollup GitHub answered, written by that read",
			pr.ReviewsRequested, pr.HeadChecks, pr.EvidenceReadAt, pr.StateReadAt)
	}
}

// An error inside an answered pull request names one of its fields, and GitHub answers that field
// null. A batch that met one reads neither the count nor the rollup of that pull request - they are
// the nullable parts the round decides on - so the record holds no count and no rollup rather than
// none open and nothing running, and the base's reads keep reading it, since a `blocked` answer
// missing either is one the round cannot decide on (classify.MergeAnswerIncomplete).
func TestAFieldErrorLeavesTheCountAndRollupUnread(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		body := batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "BLOCKED"))
		if query > 1 {
			return http.StatusOK, body
		}
		var answer map[string]any
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Errorf("decode the batch answer: %v", err)
		}
		answer["errors"] = []map[string]any{{"type": "FORBIDDEN", "path": []any{"repository", pullAlias(86), "reviewRequests"},
			"message": "Resource not accessible by integration"}}
		raw, err := json.Marshal(answer)
		if err != nil {
			t.Errorf("encode the batch answer: %v", err)
		}
		return http.StatusOK, string(raw)
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "the first answer for 86 to be recorded", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked
	})
	if first := recordedPull(t, pool, "CAPTURE-1"); rig.queries.Load() == 1 && (first.ReviewsRequested != nil || first.HeadChecks != record.HeadChecksUnread) {
		t.Fatalf("after the field error the record holds %v review requests and checks %q, want neither read", first.ReviewsRequested, first.HeadChecks)
	}
	testwait.Eventually(t, "the base's reads to read 86 again and end on a whole answer", func() bool {
		pr := recordedPull(t, pool, "CAPTURE-1")
		return rig.queries.Load() >= 2 && pr.ReviewsRequested != nil && pr.HeadChecks == record.HeadChecksConcluded && rig.ended()
	})
}

// A REST read answers no rollup of the head, so a read GitHub answers `blocked` and MERGEABLE asks
// GitHub's GraphQL API for its whole answer before it is applied (readWholeAnswer), and takes the
// count of review requests from that same answer, so the count and the rollup are one response's:
// a review requested between the REST read and the query is in both or in neither. A GraphQL
// answer about another head, or none, is no rollup and no count, which the readers read again for.
func TestAReadOfABlockedHeadAsksForItsRollup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		rollup    string
		head      string
		requested int
		want      record.HeadChecks
		count     *int
	}{
		{"a check still running", "PENDING", "code", 0, record.HeadChecksRunning, new(0)},
		{"every check done", "SUCCESS", "code", 0, record.HeadChecksConcluded, new(0)},
		// The REST answer lists no request, and a review requested before the query is in its
		// answer: the record takes the query's count beside the query's rollup.
		{"a review requested between the two calls", "SUCCESS", "code", 1, record.HeadChecksConcluded, new(1)},
		{"an answer about another head with checks running", "PENDING", "older", 0, record.HeadChecksUnread, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			captureInTesting(t, pool)
			rest := `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`
			var contextReads atomic.Int32
			contextAnswer := oneHeadContext(tc.head, checkRunContext("ci-ok", "IN_PROGRESS"))
			api := pullStandInWith(t, rest, func(asked []int) string {
				node := batchNode(86, tc.head, "MERGEABLE", "BLOCKED")
				node["commits"] = rollupOf(tc.head, tc.rollup)
				node["reviewRequests"] = map[string]any{"totalCount": tc.requested}
				return batchAnswer(t, asked, node)
			}, func(head, after string) (int, string) {
				contextReads.Add(1)
				return contextAnswer(head, after)
			})
			w := readRuntime(pool, api.URL, quietLogger())
			state, incomplete, _, err := w.readMergeState(context.Background(), ownWork("CAPTURE-1"))
			if err != nil || state != record.MergeStateBlocked {
				t.Fatalf("the read answered %s, %v; want blocked", state, err)
			}
			pr := recordedPull(t, pool, "CAPTURE-1")
			if pr.HeadChecks != tc.want || !reflect.DeepEqual(pr.ReviewsRequested, tc.count) {
				t.Fatalf("the record holds checks %q and %v review requests, want %q and %v", pr.HeadChecks, pr.ReviewsRequested, tc.want, tc.count)
			}
			if wantIncomplete := tc.want == record.HeadChecksUnread; incomplete != wantIncomplete {
				t.Fatalf("the read is incomplete = %t, want %t", incomplete, wantIncomplete)
			}
			if tc.head != "code" && contextReads.Load() != 0 {
				t.Errorf("made %d context reads for another head; want none", contextReads.Load())
			}
		})
	}
}

func TestAReadOfATechnicallyReviewedConflictAsksForItsRollup(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review")
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `update pull_requests set conflicting_head = head_sha where issue = 'CAPTURE-1'`); err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer,
			HandoffCommit: "code", HandoffRecord: "review-record", HandoffVersion: 1})
	}); err != nil {
		t.Fatal(err)
	}
	rest := `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":false,"mergeable_state":"dirty"}`
	api := pullStandInWith(t, rest, func(asked []int) string {
		node := batchNode(86, "code", "CONFLICTING", "DIRTY")
		node["commits"] = rollupOf("code", "PENDING")
		return batchAnswer(t, asked, node)
	}, oneHeadContext("code", checkRunContext("ci-ok", "IN_PROGRESS")))
	w := readRuntime(pool, api.URL, quietLogger())
	state, _, _, err := w.readMergeState(ctx, ownWork("CAPTURE-1"))
	if err != nil || state != record.MergeStateDirty {
		t.Fatalf("merge-state read returned %s, %v; want dirty", state, err)
	}
	if got := recordedPull(t, pool, "CAPTURE-1"); got.HeadChecks != record.HeadChecksRunning || got.MergeForward != nil {
		t.Fatalf("checks = %s, merge request = %+v; want running checks and no request", got.HeadChecks, got.MergeForward)
	}
}

func TestAConfirmedConflictWaitsForItsRequiredDispatchCheck(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Implementing, "in_progress")
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `update pull_requests set conflicting_head = head_sha where issue = 'CAPTURE-1'`); err != nil {
		t.Fatal(err)
	}
	const repoPath = "/repos/acme/widgets"
	followup := []headContextAnswer{oneHeadContext("code", checkRunContext("Dispatch verification", "QUEUED"))}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case repoPath + "/pulls/86":
			_, _ = io.WriteString(w, `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":false,"mergeable_state":"dirty"}`)
		case repoPath + "/branches/main":
			_, _ = io.WriteString(w, `{"name":"main","protected":false}`)
		case repoPath + "/rules/branches/main":
			_, _ = io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Dispatch verification"}]}}]`)
		case "/graphql":
			asked, handled := readMergeQueryWithContexts(t, w, r, followup)
			if handled {
				return
			}
			node := batchNode(86, "code", "CONFLICTING", "DIRTY")
			node["commits"] = rollupCounted("code", "PENDING", map[string]int{"QUEUED": 1}, nil)
			_, _ = io.WriteString(w, batchAnswer(t, asked, node))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	w := readRuntime(pool, api.URL, quietLogger())
	state, _, _, err := w.readMergeState(ctx, ownWork("CAPTURE-1"))
	if err != nil || state != record.MergeStateDirty {
		t.Fatalf("merge-state read = %s, %v; want dirty", state, err)
	}
	pr := recordedPull(t, pool, "CAPTURE-1")
	if pr.ConflictingHead != "code" || pr.HeadChecks != record.HeadChecksRunning || pr.MergeForward != nil {
		t.Errorf("conflict = %q, checks = %q, merge-forward request = %+v; want a confirmed conflict and running checks with no merge-forward request",
			pr.ConflictingHead, pr.HeadChecks, pr.MergeForward)
	}
}

// The shape cybermonklabs/legion#4432 was read in: GitHub answers the head BLOCKED and MERGEABLE
// with its rollup FAILURE, three check runs failed and one still IN_PROGRESS, no review asked for,
// and the head's own settlement concluded. The round waits in reviewing, and nobody is told: a
// check of the head runs. The control is the same head once that run concludes - the rollup still
// FAILURE, nothing running - and the next read ends the round, which moves the issue to accepting.
func TestAFailedRollupBesideARunningCheckKeepsTheRoundUntilTheRunConcludes(t *testing.T) {
	t.Parallel()
	var running atomic.Bool
	running.Store(true)
	pool := isolatedOutboxPool(t)
	approvedCapture(t, pool)
	rest := `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`
	api := pullStandInWith(t, rest, func(asked []int) string {
		runs := map[string]int{"FAILURE": 3, "SUCCESS": 65, "SKIPPED": 18}
		if running.Load() {
			runs["IN_PROGRESS"] = 1
		}
		node := batchNode(86, "code", "MERGEABLE", "BLOCKED")
		node["commits"] = rollupCounted("code", "FAILURE", runs, nil)
		return batchAnswer(t, asked, node)
	}, oneHeadContext("code", checkRunContext("pr-checks-result", "IN_PROGRESS")))
	w := readRuntime(pool, api.URL, quietLogger())
	w.mergeStateRetry = readRigWait
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.readMergeStates(ctx)
	applyFact(t, pool, "github", "checks-on-code", settledChecksOnCode(), w.handlers...)
	testwait.Eventually(t, "the read of the running head to be recorded", func() bool {
		pr := recordedPull(t, pool, "CAPTURE-1")
		running, waiting := ladders(w)
		return pr.MergeState == record.MergeStateBlocked && pr.HeadChecks == record.HeadChecksRunning && running == 0 && waiting == 0
	})
	if got, _ := capturePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("with a check of the head IN_PROGRESS beside a FAILURE rollup the issue is in %s, want reviewing", got)
	}
	if told := noticeReasons(t, pool, "review-stuck"); len(told) != 0 {
		t.Fatalf("review-stuck notices %q, want none while a check of the head runs", told)
	}
	// Control: the run concludes, and its settlement asks for a read that finds nothing running.
	running.Store(false)
	later := settledChecksOnCode()
	later.Generation, later.Snapshot = 2, "settled-later"
	later.CheckRuns = []record.AttemptRun{{Name: "pr-checks-result", ID: 4}}
	applyFact(t, pool, "github", "checks-on-code-concluded", later, w.handlers...)
	testwait.Eventually(t, "the round to end once nothing of the head runs", func() bool {
		got, _ := capturePhase(t, pool)
		return got == phase.Accepting
	})
	if pr := recordedPull(t, pool, "CAPTURE-1"); pr.HeadChecks != record.HeadChecksConcluded || pr.MergeState != record.MergeStateBlocked {
		t.Fatalf("the record holds %s with checks %q, want the same blocked with nothing running", pr.MergeState, pr.HeadChecks)
	}
}

func TestAQueuedDispatchCheckDoesNotHoldTheReviewRound(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"merge-window", "merge-bot", "Dispatch verification", "Legion verification", "legion-verdict", "Legion merge order"} {
		t.Run(name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			approvedCapture(t, pool)
			rest := `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked"}`
			api := pullStandInWith(t, rest, func(asked []int) string {
				node := batchNode(86, "code", "MERGEABLE", "BLOCKED")
				node["commits"] = rollupCounted("code", "PENDING", map[string]int{"QUEUED": 1, "SUCCESS": 1}, nil)
				return batchAnswer(t, asked, node)
			}, func(head, after string) (int, string) {
				if head != "code" || after != "" {
					t.Errorf("context request for %q after %q, want code's first page", head, after)
					return http.StatusBadRequest, ""
				}
				return http.StatusOK, headContextPage("code", 2, "", checkRunContext(name, "QUEUED"), checkRunContext("ci-ok", "COMPLETED"))
			})
			w := readRuntime(pool, api.URL, quietLogger())
			settlement := settledChecksOnCode()
			settlement.CheckRuns = []record.AttemptRun{{Name: "ci-ok", ID: 3, Conclusion: "success"}}
			applyFact(t, pool, "github", "checks-on-code", settlement, w.handlers...)
			if state, _, _, err := w.readMergeState(t.Context(), ownWork("CAPTURE-1")); err != nil || state != record.MergeStateBlocked {
				t.Fatalf("merge-state read = %s, %v; want blocked", state, err)
			}
			if got, _ := capturePhase(t, pool); got != phase.Accepting {
				t.Errorf("phase = %s; want accepting with only %s queued", got, name)
			}
			if got := recordedPull(t, pool, "CAPTURE-1").HeadChecks; got != record.HeadChecksConcluded {
				t.Errorf("head checks = %q; want concluded", got)
			}
		})
	}
}

func TestBatchAndSingleReadsRefineTheExactHeadsRunningContexts(t *testing.T) {
	t.Parallel()
	queued := checkRunContext("merge-bot", "QUEUED")
	for _, tc := range []struct {
		name     string
		first    string
		second   string
		status   int
		conflict bool
		want     record.HeadChecks
	}{
		{name: "only Dispatch runs", first: headContextPage("code", 1, "", queued), want: record.HeadChecksConcluded},
		{name: "queued CI", first: headContextPage("code", 2, "", queued, checkRunContext("ci-ok", "QUEUED")), want: record.HeadChecksRunning},
		{name: "requested CI", first: headContextPage("code", 2, "", queued, checkRunContext("ci-ok", "REQUESTED")), want: record.HeadChecksRunning},
		{name: "pending commit status", first: headContextPage("code", 2, "", queued, `{"__typename":"StatusContext","context":"external-ci","state":"PENDING"}`), want: record.HeadChecksRunning},
		{name: "lookalike", first: headContextPage("code", 1, "", checkRunContext("merge-bot-check", "WAITING")), want: record.HeadChecksRunning},
		{name: "pending status with a Dispatch check name", first: headContextPage("code", 2, "", checkRunContext("merge-window", "QUEUED"), `{"__typename":"StatusContext","context":"merge-window","state":"PENDING"}`), want: record.HeadChecksRunning},
		{name: "running on the next page", first: headContextPage("code", 2, "next", queued), second: headContextPage("code", 2, "", checkRunContext("ci-ok", "IN_PROGRESS")), want: record.HeadChecksRunning},
		{name: "only Dispatch runs over two pages", first: headContextPage("code", 2, "next", queued), second: headContextPage("code", 2, "", checkRunContext("legion-verdict", "IN_PROGRESS")), want: record.HeadChecksConcluded},
		{name: "read fails", first: "unavailable", status: http.StatusServiceUnavailable, want: record.HeadChecksUnread},
		{name: "partial GraphQL answer", first: strings.TrimSuffix(headContextPage("code", 1, "", queued), "}") + `,"errors":[{"message":"field unavailable","path":["repository","object","statusCheckRollup","contexts"]}]}`, want: record.HeadChecksUnread},
		{name: "truncated page", first: headContextPage("code", 2, "", queued), want: record.HeadChecksUnread},
		{name: "missing context name", first: headContextPage("code", 1, "", `{"__typename":"CheckRun","status":"QUEUED"}`), want: record.HeadChecksUnread},
		{name: "wrong head", first: headContextPage("different", 1, "", queued), want: record.HeadChecksUnread},
		{name: "wrong head on the next page", first: headContextPage("code", 2, "next", queued), second: headContextPage("different", 2, "", queued), want: record.HeadChecksUnread},
		{name: "only Dispatch runs on a conflict", first: headContextPage("code", 1, "", checkRunContext("merge-window", "QUEUED")), conflict: true, want: record.HeadChecksRunning},
		{name: "none running in the rollup", want: record.HeadChecksConcluded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages atomic.Int32
			var chunks atomic.Int32
			api := pullStandInWith(t, "", func(asked []int) string {
				chunks.Add(1)
				node := batchNode(86, "code", "MERGEABLE", "BLOCKED")
				if tc.conflict {
					node["mergeable"], node["mergeStateStatus"] = "CONFLICTING", "DIRTY"
				}
				if tc.first != "" {
					node["commits"] = rollupOf("code", "PENDING")
				}
				return batchAnswer(t, asked, node, batchNode(87, "other", "MERGEABLE", "BLOCKED"))
			}, func(head, after string) (int, string) {
				pages.Add(1)
				switch {
				case head == "code" && after == "" && tc.first != "":
					if tc.status != 0 {
						return tc.status, tc.first
					}
					return http.StatusOK, tc.first
				case head == "code" && after == "next" && tc.second != "":
					return http.StatusOK, tc.second
				default:
					t.Errorf("unexpected context read of %q after %q", head, after)
					return http.StatusBadRequest, ""
				}
			})
			w := readRuntime(nil, api.URL, quietLogger())
			ctx := t.Context()
			got, err := w.queryChunk(ctx, ghrepo.MustParse("acme/widgets"), []int{86, 87}, "")
			if err != nil || len(got.answers) != 2 {
				t.Fatalf("batch returned %d answers and %v; want two answers and no error", len(got.answers), err)
			}
			if checks := got.answers[86].batch.checks; checks != tc.want {
				t.Errorf("batch read checks = %q; want %q", checks, tc.want)
			}
			if checks := got.answers[87].batch.checks; checks != record.HeadChecksConcluded {
				t.Errorf("batch read changed checks for the other head to %q; want concluded", checks)
			}

			rest := githubPullRequest{}
			rest.Head.SHA = "code"
			single, _ := w.readWholeAnswer(ctx, record.PullRequest{Repo: "acme/widgets", Number: 86}, rest, time.Now())
			if single.batch == nil || single.batch.checks != tc.want {
				t.Errorf("single read = %+v; want checks %q", single.batch, tc.want)
			}
			var wantPages int32
			if tc.first != "" && !tc.conflict {
				wantPages = 2
			}
			if tc.second != "" {
				wantPages += 2
			}
			if got := pages.Load(); got != wantPages || chunks.Load() != 2 {
				t.Errorf("got %d context pages and %d count reads across the batch and single read; want %d pages and two count reads", got, chunks.Load(), wantPages)
			}
		})
	}
}

type headContextAnswer func(head, after string) (status int, body string)

func readMergeQueryWithContexts(t *testing.T, w http.ResponseWriter, r *http.Request, contexts []headContextAnswer) ([]int, bool) {
	t.Helper()
	var handled bool
	asked := readMergeQuery(t, r, func(request batchRequest) {
		handled = true
		if len(contexts) == 0 {
			t.Errorf("unexpected head context query for %q", request.Variables.Head)
			http.Error(w, "no context fixture", http.StatusBadRequest)
			return
		}
		for _, field := range []string{"object(oid: $head)", "after: $after", "pageInfo", "totalCount", "oid", "CheckRun", "name", "status", "StatusContext", "context", "state"} {
			if !strings.Contains(request.Query, field) {
				t.Errorf("head context query does not request %s", field)
			}
		}
		status, body := contexts[0](request.Variables.Head, request.Variables.After)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	return asked, handled
}

func oneHeadContext(wantHead, node string) headContextAnswer {
	return func(head, after string) (int, string) {
		if head != wantHead || after != "" {
			return http.StatusBadRequest, "unexpected head or cursor"
		}
		return http.StatusOK, headContextPage(head, 1, "", node)
	}
}

func headContextPage(head string, total int, next string, nodes ...string) string {
	return fmt.Sprintf(`{"data":{"repository":{"object":{"oid":%q,"statusCheckRollup":{"contexts":{"totalCount":%d,"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}}}}}`,
		head, total, next != "", next, strings.Join(nodes, ","))
}

func checkRunContext(name, status string) string {
	return fmt.Sprintf(`{"__typename":"CheckRun","name":%q,"status":%q}`, name, status)
}

// GitHub answers a `blocked` head `mergeable` null while it computes whether the head merges, and
// may go on doing so. Nothing here injects a read: the record holds a null read of the head two
// minutes old, past classify.NullMergeableFloor, the settlement asks for a read, the ladder reads
// the head again because a null is no answer the round can decide on
// (classify.MergeAnswerIncomplete), and that read, the second null one in a row, tells the
// architect, once, naming the reads. The round stays in reviewing.
func TestAMergeabilityGitHubNeverComputesIsToldOnItsSecondRead(t *testing.T) {
	t.Parallel()
	nullPull := pullAnswer{body: `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":null,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`}
	nullTwoMinutesAgo := func(t *testing.T, pool *store.Pool) {
		t.Helper()
		approvedCapture(t, pool)
		if _, err := pool.Exec(context.Background(), `update pull_requests set merge_state = 'blocked', mergeability = 'UNKNOWN',
			null_mergeable_reads = 1, null_mergeable_since = now() - interval '2 minutes', state_read_at = now() - interval '2 minutes',
			evidence_read_at = now() - interval '2 minutes' where issue = 'CAPTURE-1'`); err != nil {
			t.Fatalf("record the first null read: %v", err)
		}
	}
	rig := newReadRig(t, nullTwoMinutesAgo, func(int32) pullAnswer { return nullPull })
	rig.start(t)
	testwait.Eventually(t, "the review-stuck notice of the null mergeability", func() bool {
		return len(noticeReasons(t, rig.pool, "review-stuck")) > 0
	})
	told := noticeReasons(t, rig.pool, "review-stuck")
	if len(told) != 1 || !strings.Contains(told[0], "GitHub has answered `mergeable` null for it on 2 read(s) in a row") {
		t.Fatalf("review-stuck notices %q, want one naming two null reads in a row", told)
	}
	if got, _ := capturePhase(t, rig.pool); got != phase.Reviewing {
		t.Fatalf("the issue is in %s, want reviewing: GitHub has not said the head merges", got)
	}
	testwait.Eventually(t, "the ladder to read the head past its second read", func() bool { return rig.reads.Load() > 2 })
	if again := noticeReasons(t, rig.pool, "review-stuck"); len(again) != 1 {
		t.Fatalf("review-stuck notices %q after more null reads, want the one", again)
	}
}

// A climb whose first read GitHub refuses - 403 once the REST budget is spent - hands the head to
// its base's reads when no base holds the issue yet, so the head is read again although no event
// is coming: the base's read answers clean, and the round ends. Before, such a climb answered
// nothing and the head stood unread until its next event (dispatch://INFRA-4192 review
// 6049029052).
func TestAClimbWhoseFirstReadFailsHandsTheHeadToItsBase(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, approvedOnMain, func(int32) pullAnswer { return cleanPull })
	rig.refuseREST.Store(true)
	rig.start(t)
	testwait.Eventually(t, "the base's read to end the round and log its follow line", func() bool {
		got, _ := capturePhase(t, rig.pool)
		return got == phase.Accepting && len(rig.follows(t)) > 0
	})
	const climbRead = "read GitHub's merge state for an issue whose read was asked for"
	refused := loggedLines(t, rig.logs.String(), climbRead)
	if len(refused) != 1 || refused[0]["read"] != float64(1) || refused[0]["handedToBase"] != true {
		t.Fatalf("the climb logged %v failed reads, want its first read refused and the head handed to its base", refused)
	}
	if follows := rig.follows(t); len(follows) == 0 || follows[0]["answered"] != string(record.MergeStateClean) {
		t.Fatalf("the base's reads logged %v, want a read of the handed head answering clean", follows)
	}
}

// approvedOnMain is approvedCapture with the base the pull request's opened event records
// (workflow's pullRequestOpened), so the record names main before any read of GitHub has answered.
func approvedOnMain(t *testing.T, pool *store.Pool) {
	t.Helper()
	approvedCapture(t, pool)
	if _, err := pool.Exec(context.Background(), "update pull_requests set base = 'main' where issue = 'CAPTURE-1'"); err != nil {
		t.Fatalf("record the base: %v", err)
	}
}

// After a restart the start read is what reads each issue's pull request, and a round that waits
// quietly has no handoff coming that would read it again. So a start read that fails - here
// GitHub's 502, which is no rate limit - hands the record's head to its base's reads, whose read
// answers clean, and the round ends; nothing injects a read.
func TestAStartReadThatFailsHandsTheHeadToItsBase(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, approvedOnMain, func(read int32) pullAnswer {
		if read == 1 {
			return unavailablePull
		}
		return cleanPull
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.readMergeStates(ctx)
	concludedOnCode(t, rig.pool)
	rig.w.readIssuesAtStart(ctx)
	testwait.Eventually(t, "the base's read to end the round after the start read failed", func() bool {
		got, _ := capturePhase(t, rig.pool)
		return got == phase.Accepting
	})
	if failed := loggedLines(t, rig.logs.String(), "read an issue's pull request as the daemon starts; with an open pull request recorded the reads of its base read it again"); len(failed) != 1 {
		t.Fatalf("the start read logged %v failures, want the one 502", failed)
	}
}

// A base's read whose token the implement App cannot mint stops before GitHub answers, and a
// failure that repeats would stop every turn. Each pull request's round is asked again all the
// same (readFailed), so a head whose `mergeable` GitHub answered null on a read the bound has
// outlived is told though no read answers; nothing injects the fact.
func TestABaseReadWhoseMintFailsStillTellsAPersistentNull(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, approvedOnMain, func(int32) pullAnswer { return cleanPull })
	concludedOnCode(t, rig.pool)
	// The record a null read wrote an hour ago: GitHub has not computed whether head code merges.
	if _, err := rig.pool.Exec(context.Background(), `update pull_requests set merge_state = 'blocked', mergeability = 'UNKNOWN',
		null_mergeable_reads = 1, null_mergeable_since = now() - interval '1 hour', state_read_at = now() - interval '1 hour',
		evidence_read_at = now() - interval '1 hour' where issue = 'CAPTURE-1'`); err != nil {
		t.Fatalf("record the null read: %v", err)
	}
	rig.w.tokens = neverMints{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.readMergeStates(ctx)
	rig.w.queueBaseReads(ghrepo.MustParse("acme/widgets"), "main", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "code"}}, false)
	testwait.Eventually(t, "the review-stuck notice of the null mergeable", func() bool {
		return len(noticeReasons(t, rig.pool, "review-stuck")) > 0
	})
	if told := noticeReasons(t, rig.pool, "review-stuck"); len(told) != 1 || !strings.Contains(told[0], "GitHub has answered `mergeable` null for it on 1 read(s) in a row") {
		t.Fatalf("review-stuck notices %q, want one naming the null read the bound has outlived", told)
	}
	if got := rig.reads.Load(); got != 0 {
		t.Fatalf("GitHub was read %d times, want none: no token could be minted", got)
	}
}

// neverMints is a token source whose every mint fails, as an implement App that cannot mint does.
type neverMints struct{ appauth.Tokens }

func (neverMints) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{}, mintTimedOut(role, owner)
}

// concludedOnCode records head code's own checks concluded, as a settlement before a restart left
// them, straight into the row: a settlement applied as a fact would ask a read of its own, whose
// climb would read the head and hide the path a test holds.
func concludedOnCode(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update pull_requests set checked_head = 'code',
		check_runs = '[{"name":"pr-checks-result","id":3,"head":"code","conclusion":"succeeded"}]' where issue = 'CAPTURE-1'`); err != nil {
		t.Fatalf("record head code's checks concluded: %v", err)
	}
}

// The verdict, the checks and the count of a REST read GitHub answered `blocked` and MERGEABLE all
// come from the one GraphQL answer the read asks next: a push to the base between the two turns
// the head CONFLICTING and DIRTY, and the record takes that, not the REST answer it replaced.
func TestABlockedRestReadTakesItsVerdictFromTheGraphQLAnswer(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	captureInTesting(t, pool)
	rest := `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`
	api := pullStandInWith(t, rest, func(asked []int) string {
		return batchAnswer(t, asked, batchNode(86, "code", "CONFLICTING", "DIRTY"))
	})
	w := readRuntime(pool, api.URL, quietLogger())
	state, _, _, err := w.readMergeState(context.Background(), ownWork("CAPTURE-1"))
	if err != nil || state != record.MergeStateDirty {
		t.Fatalf("the read answered %s, %v; want the GraphQL answer's dirty", state, err)
	}
	if pr := recordedPull(t, pool, "CAPTURE-1"); pr.MergeState != record.MergeStateDirty || pr.Mergeability != record.MergeabilityConflicting {
		t.Fatalf("the record holds %s/%s, want the GraphQL answer's dirty/CONFLICTING", pr.MergeState, pr.Mergeability)
	}
}

// A start read that GitHub's rate limit refuses ends the start read, since every read after it on
// the installation meets the same limit, but it hands the limited head, and the head of every issue
// after it, to their base's reads all the same: the hand-off makes no GitHub call. Two approved
// issues wait; the first start read is refused; the base's reads answer both clean, and both
// rounds end - the second issue's start read never ran. Nothing injects a read.
func TestARateLimitedStartReadHandsEveryHeadLeftToItsBase(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	for i, key := range []string{"CAPTURE-1", "CAPTURE-2"} {
		number := 86 + i
		seedOnMain(t, pool, key, number, phase.Reviewing, "needs_review", string(rune('U'+i)))
		if _, err := pool.Exec(context.Background(), `update phases set decision = jsonb_build_object('state', 'approved', 'head', $2::text)
			where issue = $1 and role = 'reviewer'`, key, fmt.Sprintf("head-%d", number)); err != nil {
			t.Fatalf("approve %s: %v", key, err)
		}
		if _, err := pool.Exec(context.Background(), `update pull_requests set merge_state = '', mergeability = '' where issue = $1`, key); err != nil {
			t.Fatalf("leave %s unread: %v", key, err)
		}
	}
	var restReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer outbox-token" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/graphql" {
			asked := readBatchRequest(t, r)
			var nodes []map[string]any
			for _, number := range asked {
				nodes = append(nodes, batchNode(number, fmt.Sprintf("head-%d", number), "MERGEABLE", "CLEAN"))
			}
			_, _ = io.WriteString(w, batchAnswer(t, asked, nodes...))
			return
		}
		restReads.Add(1)
		w.Header().Set("X-Ratelimit-Remaining", "0")
		http.Error(w, `{"message":"API rate limit exceeded for installation ID 171972716."}`, http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	logs := &syncBuffer{}
	w := readRuntime(pool, server.URL, slog.New(slog.NewJSONHandler(logs, nil)))
	w.mergeStateRetry = readRigWait
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.readMergeStates(ctx)
	w.readIssuesAtStart(ctx)
	for _, key := range []string{"CAPTURE-1", "CAPTURE-2"} {
		testwait.Eventually(t, key+"'s round to end on its base's read after the start read was rate-limited", func() bool {
			recorded, err := issueRecord(context.Background(), pool, record.NewStore(), key, "")
			return err == nil && recorded.issue != nil && recorded.issue.Phase == phase.Accepting
		})
	}
	if got := restReads.Load(); got != 1 {
		t.Fatalf("the start read made %d REST reads, want the one the rate limit refused", got)
	}
	limited := loggedLines(t, logs.String(), "read an issue's pull request as the daemon starts: GitHub's rate limit")
	if len(limited) != 1 || limited[0]["left"] != float64(2) {
		t.Fatalf("the start read logged %v, want one rate limit with both issues left", limited)
	}
}

// A base query the rate limit refuses sends each pull request in it back along its ladder and asks
// its round again once (readStopped): a head whose null `mergeable` run stands gets one
// PullRequestMergeStateUnread for the refused query, not one from the query and one from the stop.
func TestARateLimitedBaseQueryAsksEachRoundOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	if _, err := pool.Exec(context.Background(), `update pull_requests set merge_state = 'blocked', mergeability = 'UNKNOWN',
		null_mergeable_reads = 1, null_mergeable_since = now(), state_read_at = now(), evidence_read_at = now()
		where issue = 'CAPTURE-1'`); err != nil {
		t.Fatalf("record the null read: %v", err)
	}
	rig := newBatchRig(t, pool, func(query int32, asked []int, header http.Header) (int, string) {
		if query == 1 {
			header.Set("Retry-After", "1")
			return http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		}
		return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "BLOCKED"))
	})
	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "86 answered after the limit and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").Mergeability == record.MergeabilityMergeable && rig.ended()
	})
	var asked int
	if err := pool.QueryRow(context.Background(),
		`select count(*) from processed_events where source = 'github' and event_id like 'merge-state-unread:%'`).Scan(&asked); err != nil {
		t.Fatalf("count the rounds asked again: %v", err)
	}
	if asked != 1 {
		t.Fatalf("the refused query asked the round again %d times, want once", asked)
	}
}

// The GraphQL answer a REST read of a `blocked`, MERGEABLE head takes in its place is recorded with
// the moment it arrived, not the REST read's: the workflow drops a read older than the one it
// holds, so a batch answer that landed between the two calls must not outdate this one. Both
// moments are read off the ladders' clock (mergeStateClock), which the GraphQL stand-in moves on
// 300 ms before it answers, and the record's read time is no earlier than the moment the stand-in
// served the GraphQL answer.
func TestAWholeAnswerIsRecordedAtItsOwnReadTime(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	captureInTesting(t, pool)
	rest := `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`
	// The record keeps the times to the microsecond.
	ladder := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	var served atomic.Int64
	api := pullStandInWith(t, rest, func(asked []int) string {
		ladder.Advance(300 * time.Millisecond)
		served.Store(ladder.Now().UnixNano())
		return batchAnswer(t, asked, batchNode(86, "code", "MERGEABLE", "BLOCKED"))
	})
	w := readRuntime(pool, api.URL, quietLogger())
	w.mergeStateClock = ladder
	if state, _, _, err := w.readMergeState(context.Background(), ownWork("CAPTURE-1")); err != nil || state != record.MergeStateBlocked {
		t.Fatalf("the read answered %s, %v; want blocked", state, err)
	}
	servedAt := time.Unix(0, served.Load()).UTC().Truncate(time.Microsecond)
	if pr := recordedPull(t, pool, "CAPTURE-1"); served.Load() == 0 || pr.StateReadAt.Before(servedAt) {
		t.Fatalf("the record was read at %v, want no earlier than the GraphQL answer served at %v", pr.StateReadAt, servedAt)
	}
}

// A conflict's second read decides on the answer it applied. A REST read that answers `blocked`
// and MERGEABLE is replaced by GitHub's GraphQL answer, which here is `mergeable` null: that is no
// answer that decides, so the row reads GitHub again rather than finishing on the REST answer it
// replaced.
func TestAConflictSecondReadDecidesOnTheAnswerItApplied(t *testing.T) {
	t.Parallel()
	blockedPull := pullAnswer{body: `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`}
	rig := newReadRig(t, captureInTesting, func(read int32) pullAnswer {
		switch read {
		case 1:
			return blockedPull
		case 2:
			return unknownPull
		}
		return conflictingPull
	})
	first := time.Now().UTC().Truncate(time.Microsecond)
	rig.firstRead(t, first)
	if ran := runSecondReads(t, rig.runner, first.Add(time.Minute)); ran != 1 {
		t.Fatalf("%d second reads ran a minute after the first read, want one", ran)
	}
	if got := rig.reads.Load(); got != 2 {
		t.Fatalf("GitHub was read %d times, want the REST read and the GraphQL read that replaced it", got)
	}
	if _, attempts, found := secondReadRow(t, rig.pool); !found || attempts != 1 {
		t.Fatalf("the second read's row is queued %t after %d attempts, want it queued to read again: the applied answer was unknown", found, attempts)
	}
}
