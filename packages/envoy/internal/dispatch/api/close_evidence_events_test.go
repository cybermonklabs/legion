package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAVerifiedCloseDefersItsAttributionMoveUntilOrdinaryRefresh(t *testing.T) {
	t.Parallel()
	const elsewhere = "5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
	var armed atomic.Bool
	var pullBody []byte
	rig := newCloseRig(t, "VCEF", gitHubRoute{
		pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
		handler: func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.PathValue("sha") == elsewhere {
				fmt.Fprintf(w, "[%s]", pullBody)
				return
			}
			fmt.Fprint(w, `[]`)
		},
	}, gitHubRoute{
		pattern: "GET /repos/{owner}/{repo}/pulls/{number}",
		handler: func(w http.ResponseWriter, r *http.Request) {
			if !armed.Load() || r.PathValue("number") != "91" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(pullBody)
		},
	}, closeCommitList)
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	other := createOutcomeIssue(t, rig.handler, rig.project, "The issue that now owns the pull request")
	rig.record(t, "k1", "pass", headCommit)
	rig.record(t, "k1", "fail", elsewhere)
	pull := afterMergePull(other, 91, elsewhere, "legion/x", "main", "", "")
	pull["state"], pull["merged"], pull["updated_at"] = "open", false, "2026-11-21T07:15:08Z"
	delete(pull, "merged_at")
	var err error
	if pullBody, err = json.Marshal(pull); err != nil {
		t.Fatal(err)
	}
	oldAt, checked := time.Date(2026, 11, 20, 10, 15, 8, 0, time.UTC), time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, withTestPullIDs(delivery.PullRequestHead{
		Repo: closeRepo, Number: 91, HeadSHA: nearHeadCommit, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &rig.issue, AttributionSource: "title_body", AttributionComplete: true,
		Title: rig.issue + ": the previous credit", URL: "https://github.com/" + closeRepo + "/pull/91",
		EventAt: &oldAt, CheckedAt: &checked,
	})); err != nil {
		t.Fatalf("store the previously checked credit: %v", err)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and issue_key = $2 and head_sha = $3
		and attribution_complete and checked_at is not null`, closeRepo, rig.issue, nearHeadCommit); got != 1 {
		t.Fatalf("premise: %d previously checked rows retain the closing issue's old head, want one", got)
	}
	forgetCommitPullReads(t, rig.served)
	closeUnstoredPredicate(t, rig.database, closeRepo, elsewhere, rig.issue)
	armed.Store(true)
	expected := rig.revision(t)
	otherRevision := readMarkedIssueState(t, rig.database, other).lastSeq
	discovery := "/repos/" + closeRepo + "/commits/" + elsewhere + "/pulls"
	discovered := closeRequestGets(rig.github, discovery)
	before := len(rig.github.Requests())
	gate := storetest.NewStatementGate()
	rig.served.deps.Store = storetest.TracedStore(t, rig.database, gate)
	var captured atomic.Bool
	var fetched delivery.CommitPulls
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update pull_request_heads h set checked_at = null")
	}, func(ctx context.Context, _ *pgx.Conn) {
		if answer, held := closeRequestOf(ctx).pullsAt(closeRepo, elsewhere); held && answer.err == nil {
			fetched = answer.pulls
			captured.Store(true)
		}
	})

	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), expected),
		apicode.ClosePullRequestOpen, closeRepo+"#91")
	if !captured.Load() {
		t.Fatal("the refused close retained no authenticated answer for its unread mark")
	}
	if rig.status(t) == "done" || rig.events(t, "issue.closed") != 0 || rig.closeRecords(t) != 1 {
		t.Fatalf("the refused close left %s %s with %d close records, want open with one refusal", rig.issue, rig.status(t), rig.closeRecords(t))
	}
	if got := closeRequestGets(rig.github, discovery) - discovered; got != 1 {
		t.Errorf("the close fetched the moving discovery %d times, want once", got)
	}
	seen := map[string]bool{}
	for _, request := range rig.github.Requests()[before:] {
		key := request.Method + " " + request.Path + "?" + request.Query
		if seen[key] {
			t.Errorf("the close fetched %s more than once across its attempts", key)
		}
		seen[key] = true
	}
	if len(fetched.Heads) != 1 || fetched.Heads[0].IssueKey == nil || *fetched.Heads[0].IssueKey != other || fetched.Heads[0].HeadSHA != elsewhere {
		t.Fatalf("the close fetched %+v, want the moved head credited to %s", fetched.Heads, other)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and issue_key = $2 and head_sha = $3 and head_ref = 'legion/work'
		and state = 'open' and attribution_complete and checked_at is null`, closeRepo, rig.issue, nearHeadCommit); got != 1 {
		t.Fatalf("the refused close retained %d unread rows with the old credit and head, want one", got)
	}
	stale, err := delivery.ListStalePullRequestHeads(t.Context(), rig.database.Pool, delivery.PullRequestHeadBatch)
	if err != nil {
		t.Fatal(err)
	}
	recoverable := false
	for _, head := range stale {
		if head.Repo == closeRepo && head.Number == 91 {
			recoverable = true
		}
	}
	if !recoverable {
		t.Fatalf("the ordinary recovery writer cannot find the deferred head in %+v", stale)
	}
	if rig.served.commitPulls.Completions() != 0 || rig.served.commitPulls.Refuses(closeRepo, elsewhere, rig.served.resultsNow()) {
		t.Fatal("the deferred close completed or retained a discovery claim")
	}
	if got := countRows(t, rig.database, `select count(*) from commit_pull_reads where repo = $1 and sha = $2`, closeRepo, elsewhere); got != 0 {
		t.Fatalf("the deferred discovery left %d durable claim or answered rows, want none", got)
	}
	for issue, revision := range map[string]int{rig.issue: expected, other: otherRevision} {
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 0 {
			t.Errorf("the deferred close appended %d attribution events to %s, want none", got, issue)
		}
		if got := readMarkedIssueState(t, rig.database, issue).lastSeq; got != revision {
			t.Errorf("the deferred close moved %s's revision from %d to %d", issue, revision, got)
		}
	}
	if accepted, err := delivery.StoreHeadEvidence(t.Context(), rig.database.Pool, rig.served.deps.Events, fetched, []string{rig.issue}); err != nil || accepted != 0 {
		t.Fatalf("repeating the close's deferred evidence accepted %d rows, %v; want zero", accepted, err)
	}

	for range 2 {
		if err := rig.served.deps.Attributor.RefreshPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.resultsGitHub(),
			rig.served.deps.Events, nil, closeRepo, 91, time.Now()); err != nil {
			t.Fatalf("ordinary eventful recovery: %v", err)
		}
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and issue_key = $2 and head_sha = $3
		and attribution_complete and checked_at is not null`, closeRepo, other, elsewhere); got != 1 {
		t.Fatalf("ordinary recovery stored %d checked rows with the new credit and head, want one", got)
	}
	for issue, revision := range map[string]int{rig.issue: expected, other: otherRevision} {
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("ordinary recovery appended %d attribution events to %s, want one", got, issue)
		}
		if got := countRows(t, rig.database, `select count(*) from events
			where issue_key = $1 and type = $2 and seq = $3 and not notify
			and actor->>'kind' = 'system' and actor->>'id' = 'delivery-attribution'
			and payload->>'repo' = $4 and payload->>'number' = '91'
			and payload->>'url' = $5 and payload->>'from' = $6 and payload->>'to' = $7
			and payload->>'source' = 'title_body' and coalesce(payload->>'reason', '') <> ''`,
			issue, delivery.AttributionEventType, revision+1, closeRepo, "https://github.com/"+closeRepo+"/pull/91", rig.issue, other); got != 1 {
			t.Fatalf("%s has %d ordinary move events with the complete payload at revision %d, want one", issue, got, revision+1)
		}
		if got := readMarkedIssueState(t, rig.database, issue).lastSeq; got != revision+1 {
			t.Fatalf("ordinary recovery left %s at revision %d, want %d", issue, got, revision+1)
		}
	}
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), expected), apicode.CloseRevisionStale)
	state := rig.closeState(t, rig.daemon)
	if state.State != "open" || state.Revision != int64(expected+1) || len(state.Blockers) != 0 {
		t.Fatalf("the caller reread %+v after ordinary recovery, want open at revision %d with no blockers", state, expected+1)
	}
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), int(state.Revision)), closeOutcomeClosed)
	if rig.status(t) != "done" || rig.events(t, "issue.closed") != 1 || rig.closeRecords(t) != 3 {
		t.Fatalf("the fresh-revision close left %s %s with %d close records, want done once after two refusals", rig.issue, rig.status(t), rig.closeRecords(t))
	}
	for _, issue := range []string{rig.issue, other} {
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Errorf("closing after recovery left %d attribution events on %s, want the one ordinary move", got, issue)
		}
	}
}

func TestAVerifiedCloseLeavesAnIrrelevantMixedDiscoveryUnstored(t *testing.T) {
	t.Parallel()
	const elsewhere = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	var armed atomic.Bool
	var pullsBody []byte
	rig := newCloseRig(t, "VCEM", gitHubRoute{
		pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
		handler: func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.PathValue("sha") == elsewhere {
				_, _ = w.Write(pullsBody)
				return
			}
			fmt.Fprint(w, `[]`)
		},
	}, closeCommitList)
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	other := createOutcomeIssue(t, rig.handler, rig.project, "The issue that owns the open pull request")
	rig.record(t, "k1", "pass", headCommit)
	rig.record(t, "k1", "fail", elsewhere)
	open := afterMergePull(other, 92, nearHeadCommit, "legion/y", "main", "", "")
	open["state"] = "open"
	closed := afterMergePull(rig.issue, 91, elsewhere, "legion/x", "main", "", "")
	for _, pull := range []map[string]any{open, closed} {
		pull["merged"], pull["updated_at"] = false, "2026-11-21T07:15:08Z"
		delete(pull, "merged_at")
	}
	var err error
	if pullsBody, err = json.Marshal([]map[string]any{open, closed}); err != nil {
		t.Fatal(err)
	}
	forgetCommitPullReads(t, rig.served)
	closeUnstoredPredicate(t, rig.database, closeRepo, elsewhere, rig.issue)
	armed.Store(true)
	expected := rig.revision(t)
	otherRevision := readMarkedIssueState(t, rig.database, other).lastSeq
	discovery := "/repos/" + closeRepo + "/commits/" + elsewhere + "/pulls"
	fetched := closeRequestGets(rig.github, discovery)

	record := wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), expected), closeOutcomeClosed)
	if record.ExpectedRevision != int64(expected) {
		t.Fatalf("the close used revision %d, want the caller's %d", record.ExpectedRevision, expected)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 92`, closeRepo); got != 0 {
		t.Errorf("the close stored %d irrelevant open heads, want none", got)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91`, closeRepo); got != 0 {
		t.Errorf("the close stored %d irrelevant closed heads, want none", got)
	}
	if got := closeRequestGets(rig.github, discovery) - fetched; got != 1 {
		t.Errorf("the close fetched the irrelevant mixed answer %d times, want once", got)
	}
	for _, issue := range []string{rig.issue, other} {
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 0 {
			t.Errorf("the irrelevant answer appended %d attribution events to %s, want none", got, issue)
		}
	}
	if got := readMarkedIssueState(t, rig.database, other).lastSeq; got != otherRevision {
		t.Errorf("the irrelevant answer moved %s from revision %d to %d", other, otherRevision, got)
	}
}

const closeEvidenceHead = "5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f"

type closeEvidenceRig struct {
	verifiedCloseRig
	repo, other     string
	answer          *[]byte
	pullAnswer      *atomic.Pointer[http.HandlerFunc]
	discoveryAnswer *atomic.Pointer[http.HandlerFunc]
}

func newCloseEvidenceRig(t *testing.T, project, stored, fetched string, parent, moves, needed bool, branchChecks ...string) closeEvidenceRig {
	t.Helper()
	repo, readVia := closeRepo, ""
	if parent {
		repo, readVia = parityParentRepo, closeRepo
	}
	var armed atomic.Bool
	var pullBody []byte
	var answer []byte
	var pullAnswer, discoveryAnswer atomic.Pointer[http.HandlerFunc]
	routes := []gitHubRoute{{
		pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
		handler: func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.PathValue("sha") == closeEvidenceHead {
				if handler := discoveryAnswer.Load(); handler != nil {
					(*handler)(w, r)
					return
				}
				_, _ = w.Write(answer)
				return
			}
			fmt.Fprint(w, `[]`)
		},
	}, {
		pattern: "GET /repos/{owner}/{repo}/pulls/{number}",
		handler: func(w http.ResponseWriter, r *http.Request) {
			if !armed.Load() || r.PathValue("owner")+"/"+r.PathValue("repo") != repo || r.PathValue("number") != "91" {
				http.NotFound(w, r)
				return
			}
			if handler := pullAnswer.Load(); handler != nil {
				(*handler)(w, r)
				return
			}
			_, _ = w.Write(pullBody)
		},
	}, closeCommitList}
	if parent {
		routes = append(routes, gitHubRoute{pattern: "GET /repos/" + closeRepo, handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main","fork":true,"parent":{"full_name":%q}}`,
				testRepositoryIDOf(closeRepo), closeRepo, parityParentRepo)
		}})
	}
	rig := closeEvidenceRig{
		verifiedCloseRig: newCloseRig(t, project, routes...), repo: repo,
		pullAnswer: &pullAnswer, discoveryAnswer: &discoveryAnswer,
	}
	checks := checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully.")
	for _, check := range branchChecks {
		checks += "\n" + checkStatesBlock(check, ciCheckOrdinary+` when="default_branch"`, "The merge is on the default branch.")
	}
	rig.approveVerification(t, checks)
	rig.protectedMerge(t, 70)
	rig.other = createOutcomeIssue(t, rig.handler, rig.project, "The other issue involved in the pull request credit")
	storedIssue, fetchedIssue := rig.issue, rig.issue
	if needed {
		rig.record(t, "k1", "pass", closeEvidenceHead)
		if moves {
			storedIssue = rig.other
		}
	} else {
		rig.record(t, "k1", "pass", headCommit)
		rig.record(t, "k1", "fail", closeEvidenceHead)
		if moves {
			fetchedIssue = rig.other
		}
	}

	for _, check := range branchChecks {
		rig.record(t, check, "pass", mergeCommit)
	}
	pull := afterMergePull(fetchedIssue, 91, closeEvidenceHead, fetchedIssue+"-fix", "main",
		"6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f", "2026-11-21T07:10:00Z")
	if fetched != "merged" {
		pull["state"], pull["merged"], pull["merge_commit_sha"] = fetched, false, nil
		delete(pull, "merged_at")
	}
	repositoryID, pullID := testPullIDs(repo, 91)
	pull["id"], pull["html_url"], pull["updated_at"] = pullID, "https://github.com/"+repo+"/pull/91", "2026-11-21T07:15:08Z"
	pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"id": repositoryID, "full_name": repo}}
	var err error
	if pullBody, err = json.Marshal(pull); err != nil {
		t.Fatal(err)
	}
	answer = append(append([]byte{'['}, pullBody...), ']')
	rig.answer = &answer
	if stored != "" {
		seedExec(t, rig.database, "the pull request as Dispatch last read it", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				attribution_complete, read_via, event_at, checked_at, pull_repository_id, pull_request_id)
			values ($1, 91, $2, 'legion/work', 'main', $3, $4, 'title_body', true, nullif($5::text, ''),
				'2026-11-20T10:15:08Z', now(), $6, $7)
		`, repo, nearHeadCommit, stored, storedIssue, readVia, repositoryID, pullID)
		if err := delivery.MarkPullRequestHeadChecked(t.Context(), rig.database.Pool, repo, 91, 0, time.Now()); err != nil {
			t.Fatalf("settle the stored pull request: %v", err)
		}
	}
	forgetCommitPullReads(t, rig.served)
	closeUnstoredPredicate(t, rig.database, closeRepo, closeEvidenceHead, rig.issue)
	armed.Store(true)
	return rig
}

func TestAVerifiedCloseAppliesNeededClosedCreditBeforeItsRevisionFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, stored, fetched string
		parent, needed                 bool
	}{
		{name: "closed then reopened", project: "VCEA", stored: "closed", fetched: "open", needed: true},
		{name: "closed then merged", project: "VCEB", stored: "closed", fetched: "merged", needed: true},
		{name: "closed then merged in the fork's parent", project: "VCED", stored: "closed", fetched: "merged", parent: true, needed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, tc.stored, tc.fetched, tc.parent, true, tc.needed)
			fromIssue, toIssue := rig.issue, rig.other
			if tc.needed {
				fromIssue, toIssue = rig.other, rig.issue
			}
			expected := rig.revision(t)
			otherRevision := readMarkedIssueState(t, rig.database, rig.other).lastSeq
			discovery := "/repos/" + closeRepo + "/commits/" + closeEvidenceHead + "/pulls"
			before := closeRequestGets(rig.github, discovery)
			response := rig.close(t, rig.daemon, uuid.NewString(), expected)
			if got := countRows(t, rig.database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and state = $2 and head_sha = $3 and issue_key = $4
				and attribution_complete and checked_at is not null`,
				rig.repo, tc.fetched, closeEvidenceHead, toIssue); got != 1 {
				t.Fatalf("the verified POST left %d checked %s rows credited to %s, want one before any refresh", got, tc.fetched, toIssue)
			}
			if got := closeRequestGets(rig.github, discovery) - before; got != 1 {
				t.Errorf("the verified POST fetched the held discovery %d times, want once", got)
			}
			if got := closeRequestGets(rig.github, "/repos/"+rig.repo+"/pulls/91"); got != 0 {
				t.Errorf("the verified POST explicitly refreshed the pull request %d times, want none", got)
			}
			wantIssueRevision := expected + 1
			if toIssue == rig.issue && tc.fetched != "open" {
				wantIssueRevision++
			}
			for issue, revision := range map[string]int{rig.issue: expected, rig.other: otherRevision} {
				wantRevision := revision + 1
				if issue == toIssue && tc.fetched != "open" {
					wantRevision++
				}
				if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 1 {
					t.Fatalf("the verified POST appended %d attribution events to %s, want one", got, issue)
				}
				if got := readMarkedIssueState(t, rig.database, issue).lastSeq; got != wantRevision {
					t.Fatalf("the verified POST left %s at revision %d, want %d", issue, got, wantRevision)
				}
				if got := countRows(t, rig.database, `select count(*) from events
					where issue_key = $1 and type = $2 and seq = $3 and not notify
					and actor->>'kind' = 'system' and actor->>'id' = 'delivery-attribution'
					and payload->>'repo' = $4 and payload->>'number' = '91'
					and payload->>'from' = $5 and payload->>'to' = $6`,
					issue, delivery.AttributionEventType, revision+1, rig.repo, fromIssue, toIssue); got != 1 {
					t.Fatalf("%s has %d ordinary credit move events at revision %d, want one", issue, got, revision+1)
				}
			}
			refused := wantCloseRefused(t, response, apicode.CloseRevisionStale)
			if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(wantIssueRevision) {
				t.Fatalf("the stale refusal answered %+v, want the original expected revision %d and current %d", refused, expected, wantIssueRevision)
			}
			if rig.status(t) == "done" || rig.closeRecords(t) != 1 || rig.events(t, "issue.closed") != 0 {
				t.Fatalf("the stale close left %s %s with %d close records, want open with one refusal", rig.issue, rig.status(t), rig.closeRecords(t))
			}
			if rig.served.commitPulls.Completions() != 0 || rig.served.commitPulls.Refuses(closeRepo, closeEvidenceHead, rig.served.resultsNow()) {
				t.Fatal("the precommit write completed or retained a discovery claim")
			}
			state := rig.closeState(t, rig.daemon)
			if tc.fetched == "open" && toIssue == rig.issue {
				if state.Revision != int64(wantIssueRevision) || len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.ClosePullRequestOpen.Name() {
					t.Fatalf("the caller reread %+v, want revision %d blocked by the reopened pull request", state, wantIssueRevision)
				}
				wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), int(state.Revision)), apicode.ClosePullRequestOpen)
				if rig.closeRecords(t) != 2 || rig.events(t, "issue.closed") != 0 {
					t.Fatalf("the fresh-revision refusal left %d records and %d close events, want two and none", rig.closeRecords(t), rig.events(t, "issue.closed"))
				}
			} else {
				if state.Revision != int64(wantIssueRevision) || len(state.Blockers) != 0 {
					t.Fatalf("the caller reread %+v, want revision %d with no blockers", state, wantIssueRevision)
				}
				wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), int(state.Revision)), closeOutcomeClosed)
				if rig.closeRecords(t) != 2 || rig.events(t, "issue.closed") != 1 {
					t.Fatalf("the fresh-revision close left %d records and %d close events, want two and one", rig.closeRecords(t), rig.events(t, "issue.closed"))
				}
			}
			for _, issue := range []string{rig.issue, rig.other} {
				if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 1 {
					t.Errorf("the fresh-revision retry left %d attribution events on %s, want one", got, issue)
				}
			}
		})
	}
}

func TestAVerifiedCloseTakesANeverStoredClosedOnlyAnswer(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEH", "", "closed", false, false, false)
	expected := rig.revision(t)
	record := wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), expected), closeOutcomeClosed)
	if record.ExpectedRevision != int64(expected) {
		t.Fatalf("the close used revision %d, want the caller's %d", record.ExpectedRevision, expected)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91`, rig.repo); got != 0 {
		t.Fatalf("the close stored %d irrelevant new closed rows, want none", got)
	}
	if got := rig.events(t, delivery.AttributionEventType); got != 0 {
		t.Errorf("the close appended %d attribution events to its own issue, want none", got)
	}
}

func closeEvidenceRow(t *testing.T, rig closeEvidenceRig) string {
	t.Helper()
	var row string
	if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text
		from pull_request_heads h where repo = $1 and number = 91`, rig.repo).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func countCloseEvidenceWrites(t *testing.T, rig closeEvidenceRig, fail bool) {
	t.Helper()
	body := "return new;"
	if fail {
		body = "raise exception 'this test refuses the closed credit write';"
	}
	for _, statement := range []string{
		`create sequence close_evidence_writes`,
		`create function count_close_evidence_write() returns trigger language plpgsql as $$
		begin
			perform nextval('close_evidence_writes');
			` + body + `
		end $$`,
		`create trigger count_close_evidence_write before insert on pull_request_heads
			for each row when (new.number = 91) execute function count_close_evidence_write()`,
	} {
		seedExec(t, rig.database, "count attempted closed credit writes", statement)
	}
}

func closeEvidenceWrites(t *testing.T, rig closeEvidenceRig) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end
		from close_evidence_writes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestAVerifiedCloseLeavesAnIrrelevantExistingClosedRowUnchanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, fetched string
		fail                   bool
	}{
		{name: "closed answer, ordinary write available", project: "VCEI", fetched: "closed"},
		{name: "closed answer, ordinary write would fail", project: "VCEJ", fetched: "closed", fail: true},
		{name: "reopened answer when storage passes alone, ordinary write would fail", project: "VCEO", fetched: "open", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "closed", tc.fetched, false, true, false)
			countCloseEvidenceWrites(t, rig, tc.fail)
			before := closeEvidenceRow(t, rig)
			expected := rig.revision(t)
			discovery := "/repos/" + closeRepo + "/commits/" + closeEvidenceHead + "/pulls"
			fetched := closeRequestGets(rig.github, discovery)
			record := wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), expected), closeOutcomeClosed)
			if after := closeEvidenceRow(t, rig); after != before {
				t.Fatalf("the irrelevant closed row changed:\nbefore %s\nafter  %s", before, after)
			}
			if got := closeEvidenceWrites(t, rig); got != 0 {
				t.Fatalf("the irrelevant closed fact attempted %d ordinary writes, want none", got)
			}
			if got := closeRequestGets(rig.github, discovery) - fetched; got != 1 {
				t.Fatalf("the close fetched the irrelevant closed answer %d times, want once", got)
			}
			if record.ExpectedRevision != int64(expected) || rig.closeRecords(t) != 1 {
				t.Fatalf("the first POST answered %+v with %d records, want a close at the caller's revision", record, rig.closeRecords(t))
			}
			for _, issue := range []string{rig.issue, rig.other} {
				if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 0 {
					t.Errorf("the irrelevant fact appended %d attribution events to %s, want none", got, issue)
				}
			}
		})
	}
}

func TestAVerifiedCloseReleasesEachFailedNeededClosedCreditWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		fail          bool
	}{
		{name: "write fails", project: "VCEK", fail: true},
		{name: "ordinary write accepts no row", project: "VCEL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "closed", "open", false, true, true)
			countCloseEvidenceWrites(t, rig, tc.fail)
			if !tc.fail {
				seedExec(t, rig.database, "reject the needed ordinary write without a database error", `
					create function reject_close_credit() returns trigger language plpgsql as $$
					begin
						return null;
					end $$`)
				seedExec(t, rig.database, "install the non-applying ordinary write", `
					create trigger reject_close_credit before insert on pull_request_heads
					for each row when (new.number = 91) execute function reject_close_credit()`)
			}
			before := closeEvidenceRow(t, rig)
			expected := rig.revision(t)
			discovery := "/repos/" + closeRepo + "/commits/" + closeEvidenceHead + "/pulls"
			for attempt := 1; attempt <= 2; attempt++ {
				fetched := closeRequestGets(rig.github, discovery)
				wantCloseError(t, rig.close(t, rig.daemon, uuid.NewString(), expected), apicode.IssueChecksChanged)
				if after := closeEvidenceRow(t, rig); after != before {
					t.Fatalf("failed attempt %d changed the closed row:\nbefore %s\nafter  %s", attempt, before, after)
				}
				if got := closeEvidenceWrites(t, rig); got != attempt {
					t.Fatalf("after request %d the ordinary write was attempted %d times, want once per request", attempt, got)
				}
				if got := closeRequestGets(rig.github, discovery) - fetched; got != 1 {
					t.Fatalf("failed request %d fetched the held answer %d times, want once", attempt, got)
				}
				if rig.served.commitPulls.Completions() != 0 || rig.served.commitPulls.Refuses(closeRepo, closeEvidenceHead, rig.served.resultsNow()) {
					t.Fatal("the failed needed write completed or retained its discovery claim")
				}
				if got := countRows(t, rig.database, `select count(*) from commit_pull_reads where repo = $1 and sha = $2`,
					closeRepo, closeEvidenceHead); got != 0 {
					t.Fatalf("the failed needed write left %d durable answered rows, want none", got)
				}
				if rig.status(t) == "done" || rig.revision(t) != expected || rig.closeRecords(t) != 0 {
					t.Fatalf("failed request %d changed the issue or recorded a close: status %s, revision %d, records %d",
						attempt, rig.status(t), rig.revision(t), rig.closeRecords(t))
				}
				for _, issue := range []string{rig.issue, rig.other} {
					if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 0 {
						t.Errorf("failed request %d appended %d attribution events to %s, want none", attempt, got, issue)
					}
				}
			}
		})
	}
}

func TestAVerifiedCloseStateDoesNotApplyNeededClosedCredit(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEN", "closed", "open", false, true, true)
	countCloseEvidenceWrites(t, rig, true)
	before := closeEvidenceRow(t, rig)
	expected := rig.revision(t)
	rig.closeState(t, rig.daemon)
	if after := closeEvidenceRow(t, rig); after != before {
		t.Fatalf("the dry-run close state changed the needed closed row:\nbefore %s\nafter  %s", before, after)
	}
	if got := closeEvidenceWrites(t, rig); got != 0 {
		t.Fatalf("the dry-run close state attempted %d closed credit writes, want none", got)
	}
	if rig.revision(t) != expected || rig.closeRecords(t) != 0 {
		t.Fatalf("the dry-run close state changed revision %d to %d or left %d close records", expected, rig.revision(t), rig.closeRecords(t))
	}
}

func closeEvidenceTimerPass(t *testing.T, rig closeEvidenceRig) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	delivery.NewReconcile(rig.database.Pool, rig.served.deps.resultsGitHub(), rig.served.deps.Events, rig.served.deps.Attributor).
		FirstPassAtStart().TickEvery(time.Millisecond).
		Run(ctx, &stopAfterSweep{Leases: storetest.Leases(t, rig.database.Pool), stop: stop})
}

func closeEvidenceWithoutReadTime(t *testing.T, rig closeEvidenceRig) string {
	t.Helper()
	var row string
	if err := rig.database.Pool.QueryRow(t.Context(), `select (to_jsonb(h) - 'checked_at' - 'unread_marks')::text
		from pull_request_heads h where repo = $1 and number = 91`, rig.repo).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func closeEvidenceMarksMade(t *testing.T, rig closeEvidenceRig) int64 {
	t.Helper()
	var made int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end
		from pull_request_unread_marks`).Scan(&made); err != nil {
		t.Fatal(err)
	}
	return made
}

func TestAVerifiedCloseRefusesAStoredOpenPullBeforeItsTimerRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		moves, parent bool
	}{
		{name: "credit stays", project: "VCEG"},
		{name: "credit moves", project: "VCEC", moves: true},
		{name: "fork parent", project: "VCEP", moves: true, parent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "open", "closed", tc.parent, tc.moves, false)
			seedExec(t, rig.database, "make the open row fully read before the close",
				`update pull_request_heads set base_sha = $2, base_sha_head = head_sha,
					base_sha_unordered = false, read_inputs_digest = 'fully-read'
					where repo = $1 and number = 91`, rig.repo, headCommit)
			before := closeEvidenceWithoutReadTime(t, rig)
			expected, otherRevision := rig.revision(t), readMarkedIssueState(t, rig.database, rig.other).lastSeq
			discovery := "/repos/" + closeRepo + "/commits/" + closeEvidenceHead + "/pulls"
			for range 2 {
				began := closeEvidenceMarksMade(t, rig)
				entered, release := make(chan struct{}), make(chan struct{})
				letGo := sync.OnceFunc(func() { close(release) })
				t.Cleanup(letGo)
				var first sync.Once
				handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					first.Do(func() {
						close(entered)
						<-release
					})
					w.WriteHeader(http.StatusNotFound)
				})
				rig.pullAnswer.Store(&handler)
				done := make(chan error, 1)
				go func() {
					done <- rig.served.deps.Attributor.RefreshPullRequestHead(t.Context(), rig.database.Pool,
						rig.served.deps.resultsGitHub(), rig.served.deps.Events, nil, rig.repo, 91, time.Now())
				}()
				testwait.Receive(t, "the older refresh at GitHub", entered)
				fetched := closeRequestGets(rig.github, discovery)
				refused := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), expected),
					apicode.ClosePullRequestOpen, rig.repo+"#91")
				if refused.Reason != rig.issue+" stays open: its pull requests "+rig.repo+"#91 are still open." {
					t.Fatalf("the refusal changed main's reason: %q", refused.Reason)
				}
				marked := closeEvidenceMarksMade(t, rig)
				letGo()
				if err := testwait.Receive(t, "the older refresh after the refusal mark", done); err != nil {
					t.Fatalf("the older refresh: %v", err)
				}
				rig.pullAnswer.Store(nil)
				if after := closeEvidenceMarksMade(t, rig); after != marked {
					t.Fatalf("the older refresh replaced mark %d with %d", marked, after)
				}
				if got := countRows(t, rig.database, `select count(*) from pull_request_heads
					where repo = $1 and number = 91 and state = 'open' and attribution_complete
					and checked_at is null and issue_key = $2`, rig.repo, rig.issue); got != 1 {
					t.Fatalf("the refusal retained %d complete open unread blockers, want one", got)
				}
				if marked <= began {
					t.Fatalf("the refusal left mark %d after read boundary %d, want a newer mark even on the second refusal", marked, began)
				}
				if after := closeEvidenceWithoutReadTime(t, rig); after != before {
					t.Fatalf("refusal changed evidence:\nbefore %s\nafter %s", before, after)
				}
				if got := closeRequestGets(rig.github, discovery) - fetched; got != 1 {
					t.Fatalf("the refusal fetched its discovery %d times, want once", got)
				}
				for issue, revision := range map[string]int{rig.issue: expected, rig.other: otherRevision} {
					if got := readMarkedIssueState(t, rig.database, issue).lastSeq; got != revision {
						t.Fatalf("the refusal moved %s's revision from %d to %d", issue, revision, got)
					}
					if got := rig.eventCount(t, issue, delivery.AttributionEventType) + rig.eventCount(t, issue, delivery.FinalizedEventType); got != 0 {
						t.Fatalf("the refusal wrote %d pull request events on %s, want none", got, issue)
					}
				}
				if rig.served.commitPulls.Completions() != 0 || rig.served.commitPulls.Refuses(closeRepo, closeEvidenceHead, rig.served.resultsNow()) {
					t.Fatal("the refusal completed or retained its discovery claim")
				}
			}
			refreshed := closeRequestGets(rig.github, "/repos/"+rig.repo+"/pulls/91")
			closeEvidenceTimerPass(t, rig)
			if got := closeRequestGets(rig.github, "/repos/"+rig.repo+"/pulls/91") - refreshed; got != 1 {
				t.Fatalf("one timer pass read the refused pull request %d times, want once", got)
			}
			credited := rig.issue
			if tc.moves {
				credited = rig.other
			}
			if got := countRows(t, rig.database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and state = 'closed' and attribution_complete
				and checked_at is not null and issue_key = $2`, rig.repo, credited); got != 1 {
				t.Fatalf("the timer stored %d checked closed rows credited to %s, want one", got, credited)
			}
			for _, issue := range []string{rig.issue, rig.other} {
				want := 0
				if tc.moves {
					want = 1
				}
				if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != want {
					t.Fatalf("the timer wrote %d attribution events on %s, want %d", got, issue, want)
				}
			}
			if got := rig.eventCount(t, credited, delivery.FinalizedEventType); got != 1 {
				t.Fatalf("the timer wrote %d finalization events on %s, want one", got, credited)
			}
			wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
		})
	}
}

func TestAVerifiedCloseKeepsANeededAnswerUnreadWhenMarkedDuringItsRead(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCUA", "open", "merged", false, true, true)
	seedExec(t, rig.database, "the fully read donor credit", `update pull_request_heads
		set base_sha = $2, base_sha_head = head_sha, base_sha_unordered = false, read_inputs_digest = 'fully-read'
		where repo = $1 and number = 91`, rig.repo, headCommit)
	before := closeEvidenceWithoutReadTime(t, rig)
	expected, otherRevision := rig.revision(t), readMarkedIssueState(t, rig.database, rig.other).lastSeq
	began := closeEvidenceMarksMade(t, rig)
	discovery := "/repos/" + closeRepo + "/commits/" + closeEvidenceHead + "/pulls"
	discovered := closeRequestGets(rig.github, discovery)
	entered, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var first sync.Once
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		first.Do(func() {
			close(entered)
			<-release
		})
		_, _ = w.Write(*rig.answer)
	})
	rig.discoveryAnswer.Store(&handler)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rig.close(t, rig.daemon, uuid.NewString(), expected) }()
	testwait.Receive(t, "the verified close's needed discovery at GitHub", entered)
	if err := rig.served.deps.Attributor.LeaveLinkedHeadsUnread(t.Context(), rig.database.Pool,
		[]string{"https://github.com/" + rig.repo + "/pull/91"}); err != nil {
		t.Fatal(err)
	}
	during := closeEvidenceMarksMade(t, rig)
	if during <= began {
		t.Fatalf("the mark during the GitHub read is %d, want newer than %d", during, began)
	}
	letGo()
	wantCloseError(t, testwait.Receive(t, "the close whose needed answer was marked", done), apicode.IssueChecksChanged)
	rig.discoveryAnswer.Store(nil)
	if after := closeEvidenceWithoutReadTime(t, rig); after != before {
		t.Fatalf("the marked close changed donor evidence:\nbefore %s\nafter %s", before, after)
	}
	if marked := closeEvidenceMarksMade(t, rig); marked <= during {
		t.Fatalf("deferring an already-unread needed answer left mark %d, want newer than %d", marked, during)
	}
	if err := delivery.MarkPullRequestHeadChecked(t.Context(), rig.database.Pool, rig.repo, 91, during, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'open' and issue_key = $2
			and attribution_complete and checked_at is null`, rig.repo, rig.other); got != 1 {
		t.Fatalf("the older read left %d complete unread donor rows, want one", got)
	}
	for issue, revision := range map[string]int{rig.issue: expected, rig.other: otherRevision} {
		if got := readMarkedIssueState(t, rig.database, issue).lastSeq; got != revision {
			t.Fatalf("the marked close changed %s's revision from %d to %d", issue, revision, got)
		}
		if got := rig.eventCount(t, issue, delivery.AttributionEventType) + rig.eventCount(t, issue, delivery.FinalizedEventType); got != 0 {
			t.Fatalf("the marked close wrote %d evidence events on %s, want none", got, issue)
		}
	}
	if rig.status(t) == "done" || rig.closeRecords(t) != 0 || rig.served.commitPulls.Completions() != 0 ||
		rig.served.commitPulls.Refuses(closeRepo, closeEvidenceHead, rig.served.resultsNow()) {
		t.Fatal("the unaccepted answer closed the issue, recorded a close, or completed or retained its discovery claim")
	}
	if got := closeRequestGets(rig.github, discovery) - discovered; got != 1 {
		t.Fatalf("the marked close fetched its needed answer %d times, want once", got)
	}
	fetched := closeRequestGets(rig.github, "/repos/"+rig.repo+"/pulls/91")
	closeEvidenceTimerPass(t, rig)
	if got := closeRequestGets(rig.github, "/repos/"+rig.repo+"/pulls/91") - fetched; got != 1 {
		t.Fatalf("the recovery timer made %d fresh authenticated pull reads, want one", got)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'merged' and issue_key = $2
			and head_sha = $3 and attribution_complete and checked_at is not null`,
		rig.repo, rig.issue, closeEvidenceHead); got != 1 {
		t.Fatalf("the healthy read stored %d checked needed merged facts, want one", got)
	}
	for _, issue := range []string{rig.issue, rig.other} {
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("the healthy read wrote %d attribution events on %s, want one", got, issue)
		}
	}
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

func TestARefusalMarkLeavesAConcurrentlyClosedRowChecked(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEQ", "open", "closed", false, true, false)
	gate := storetest.NewStatementGate()
	rig.served.deps.Store = storetest.TracedStore(t, rig.database, gate)
	var fired atomic.Bool
	var closed string
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update pull_request_heads h set checked_at = null")
	}, func(context.Context, *pgx.Conn) {
		seedExec(t, rig.database, "close immediately before the refusal mark",
			`update pull_request_heads set state = 'closed' where repo = $1 and number = 91`, rig.repo)
		closed = closeEvidenceRow(t, rig)
		fired.Store(true)
	})
	rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
	if !fired.Load() {
		t.Fatal("the refusal never reached its unread mark")
	}
	if got := closeEvidenceRow(t, rig); got != closed {
		t.Fatalf("the refusal mark changed a concurrently closed row:\nbefore %s\nafter %s", closed, got)
	}
}

func TestADeferredCreditMoveKeepsTheDonorIssuesOpenPullBlocker(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCER", "open", "open", false, true, true)
	donor := rig.verifiedCloseRig
	donor.issue = rig.other
	donor.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	donor.protectedMerge(t, 71)
	donor.record(t, "k1", "pass", headCommit)
	donor.record(t, "k1", "pass", nearHeadCommit)
	seedExec(t, rig.database, "fully read donor credit", `update pull_request_heads
		set base_sha = $2, base_sha_head = head_sha, base_sha_unordered = false, read_inputs_digest = 'fully-read'
		where repo = $1 and number = 91`, rig.repo, headCommit)
	before := closeEvidenceWithoutReadTime(t, rig)
	expected, donorRevision := rig.revision(t), donor.revision(t)
	wantCloseError(t, rig.close(t, rig.daemon, uuid.NewString(), expected), apicode.IssueChecksChanged)
	wantCloseRefused(t, donor.close(t, donor.daemon, uuid.NewString(), donorRevision),
		apicode.ClosePullRequestOpen, rig.repo+"#91")
	if after := closeEvidenceWithoutReadTime(t, rig); after != before {
		t.Fatalf("deferral changed the donor's evidence:\nbefore %s\nafter %s", before, after)
	}
	for issue, revision := range map[string]int{rig.issue: expected, rig.other: donorRevision} {
		if got := readMarkedIssueState(t, rig.database, issue).lastSeq; got != revision {
			t.Fatalf("deferral moved %s's revision from %d to %d", issue, revision, got)
		}
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 0 {
			t.Fatalf("deferral wrote %d attribution events on %s, want none", got, issue)
		}
	}
	closeEvidenceTimerPass(t, rig)
	for _, issue := range []string{rig.issue, rig.other} {
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("the timer wrote %d attribution events on %s, want one", got, issue)
		}
	}
}

func TestANeededMixedDiscoveryKeepsItsOrdinaryAndNeutralWritesSeparate(t *testing.T) {
	t.Parallel()
	for _, parent := range []bool{false, true} {
		name := "own_repository"
		if parent {
			name = "fork_parent_with_foreign_collisions"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testNeededMixedDiscovery(t, parent)
		})
	}
}

func testNeededMixedDiscovery(t *testing.T, parent bool) {
	t.Helper()
	project := "VCES"
	var branchChecks []string
	if parent {
		project = "VCEZ"
		branchChecks = []string{"k2"}
	}
	rig := newCloseEvidenceRig(t, project, "closed", "merged", parent, true, true, branchChecks...)
	var pulls []map[string]any
	if err := json.Unmarshal(*rig.answer, &pulls); err != nil {
		t.Fatal(err)
	}
	open := afterMergePull(rig.other, 92, nearHeadCommit, rig.other+"-work", "main", "", "")
	open["state"], open["merged"], open["updated_at"] = "open", false, "2026-11-21T07:15:08Z"
	delete(open, "merged_at")
	closed := afterMergePull(rig.issue, 93, closeEvidenceHead, "unused", "main", "", "")
	closed["merged"], closed["updated_at"] = false, "2026-11-21T07:15:08Z"
	delete(closed, "merged_at")
	irrelevant := afterMergePull(rig.other, 94, nearHeadCommit, rig.other+"-unused", "main", "", "")
	irrelevant["state"], irrelevant["merged"], irrelevant["updated_at"] = "open", false, "2026-11-21T07:15:08Z"
	delete(irrelevant, "merged_at")
	repositoryID, pullID := testPullIDs(closeRepo, 94)
	seedExec(t, rig.database, "an irrelevant stored closed row beside the needed one",
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_complete, checked_at, event_at, pull_repository_id, pull_request_id)
		values ($1, 94, $2, 'old-unused', 'main', 'closed', $3, 'title_body', true, now(),
			'2026-11-20T10:15:08Z', $4, $5)`, closeRepo, headCommit, rig.other, repositoryID, pullID)
	var foreignRows []struct {
		repo   string
		number int
		before string
	}
	if parent {
		for _, foreign := range []struct {
			repo, head, merge, readVia string
			number                     int
		}{
			{repo: closeRepo, number: 91, head: closeEvidenceHead, merge: "6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f"},
			{repo: parityParentRepo, number: 95, head: nearHeadCommit, merge: mergeCommit, readVia: closeRepo},
		} {
			repositoryID, pullID := testPullIDs(foreign.repo, foreign.number)
			pull := afterMergePull(rig.other, foreign.number, foreign.head, rig.other+"-foreign", "main",
				foreign.merge, "2026-11-21T07:10:00Z")
			pull["id"], pull["html_url"], pull["updated_at"] = pullID,
				fmt.Sprintf("https://github.com/%s/pull/%d", foreign.repo, foreign.number), "2026-11-21T07:15:08Z"
			pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"id": repositoryID, "full_name": foreign.repo}}
			pulls = append(pulls, pull)
			seedExec(t, rig.database, "a stored closed row whose commits belong to another repository's basis", `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
					attribution_source, attribution_complete, checked_at, event_at, read_via,
					pull_repository_id, pull_request_id)
				values ($1, $2, $3, 'old-foreign', 'main', 'closed', $4, 'title_body', true, now(),
					'2026-11-20T10:15:08Z', nullif($5::text, ''), $6, $7)`,
				foreign.repo, foreign.number, headCommit, rig.other, foreign.readVia, repositoryID, pullID)
			var row string
			if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
				where repo = $1 and number = $2`, foreign.repo, foreign.number).Scan(&row); err != nil {
				t.Fatal(err)
			}
			foreignRows = append(foreignRows, struct {
				repo   string
				number int
				before string
			}{foreign.repo, foreign.number, row})
		}
	}
	var before string
	if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
		where repo = $1 and number = 94`, closeRepo).Scan(&before); err != nil {
		t.Fatal(err)
	}
	answer, err := json.Marshal(append(pulls, open, closed, irrelevant))
	if err != nil {
		t.Fatal(err)
	}
	*rig.answer = answer
	expected := rig.revision(t)
	discovery := "/repos/" + closeRepo + "/commits/" + closeEvidenceHead + "/pulls"
	fetched := closeRequestGets(rig.github, discovery)
	response := rig.close(t, rig.daemon, uuid.NewString(), expected)
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1
		and number = 92 and state = 'open' and issue_key = $2 and attribution_complete and checked_at is not null`,
		closeRepo, rig.other); got != 1 {
		t.Fatalf("needed mixed discovery stored %d checked neutral open rows, want one", got)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1
		and number = 91 and state = 'merged' and issue_key = $2 and head_sha = $3
		and attribution_complete and checked_at is not null`, rig.repo, rig.issue, closeEvidenceHead); got != 1 {
		t.Fatalf("needed mixed discovery stored %d ordinary needed closed-row moves, want one", got)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 93`, closeRepo); got != 0 {
		t.Fatalf("needed mixed discovery inserted %d irrelevant new closed rows, want none", got)
	}
	var after string
	if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
		where repo = $1 and number = 94`, closeRepo).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("needed mixed discovery changed an irrelevant stored closed row:\nbefore %s\nafter %s", before, after)
	}
	for _, row := range foreignRows {
		var after string
		if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
			where repo = $1 and number = $2`, row.repo, row.number).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != row.before {
			t.Errorf("needed mixed discovery changed foreign %s#%d:\nbefore %s\nafter %s", row.repo, row.number, row.before, after)
		}
		if got := countRows(t, rig.database, `select count(*) from events where type = $1
			and payload->>'repo' = $2 and payload->>'number' = $3`, delivery.AttributionEventType, row.repo, fmt.Sprint(row.number)); got != 0 {
			t.Errorf("needed mixed discovery appended %d attribution events for foreign %s#%d, want none", got, row.repo, row.number)
		}
	}
	refused := wantCloseRefused(t, response, apicode.CloseRevisionStale)
	if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(rig.revision(t)) {
		t.Fatalf("the mixed write changed the caller's revision fence: %+v", refused)
	}
	if got := closeRequestGets(rig.github, discovery) - fetched; got != 1 {
		t.Fatalf("needed mixed discovery fetched %d times, want once", got)
	}
	for _, issue := range []string{rig.issue, rig.other} {
		if got := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = $2
			and payload->>'number' = '91'`, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("needed closed-row move wrote %d attribution events on %s, want one", got, issue)
		}
	}
	if got := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = $2
		and payload->>'number' = '92'`, rig.other, delivery.AttributionEventType); got != 1 {
		t.Fatalf("neutral open evidence wrote %d attribution events, want one", got)
	}
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

func TestAClosedPullApplicationRejectsANewerSameSHAWithAnotherBase(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCET", "closed", "closed", false, false, false)
	ctx := withCloseRequest(t.Context(), rig.issue)
	pulls, err := rig.served.deps.Attributor.ReadCommitPulls(ctx, rig.database.Pool,
		rig.served.deps.resultsGitHub(), nil, closeRepo, closeEvidenceHead, time.Now())
	if err != nil || len(pulls.Heads) != 1 {
		t.Fatalf("read the held closed answer: %+v, %v", pulls, err)
	}
	seedExec(t, rig.database, "a newer same-state same-SHA row rejects the held base",
		`update pull_request_heads set head_sha = $2, state = 'closed', base_ref = 'release',
			event_at = '2027-01-01T00:00:00Z', checked_at = now(), attribution_complete = true
			where repo = $1 and number = 91`, rig.repo, closeEvidenceHead)
	before := closeEvidenceRow(t, rig)
	facts := &liveFacts{server: rig.served, readOnly: true}
	for range 2 {
		if accepted, applied := facts.applyClosedPull(ctx, rig.issue, pulls, pulls.Heads[0]); accepted || applied {
			t.Fatalf("guard-rejected same-SHA row accepted=%t applied=%t; want neither", accepted, applied)
		}
	}
	if after := closeEvidenceRow(t, rig); after != before {
		t.Fatalf("the rejected answer changed the newer base:\nbefore %s\nafter %s", before, after)
	}
}

func (f foldRig) recordProvenResults(t *testing.T) {
	t.Helper()
	const worker = "ses-implementer"
	f.rig.publishRoles(t, f.child, issueRoleHolder{Role: "implementer", Session: worker})
	implementer := f.rig.provenSession(t, worker)
	for _, result := range []struct{ verdict, commit string }{{"pass", headCommit}, {"fail", closeEvidenceHead}} {
		requireTaken(t, "record a "+result.verdict+" of remaining-check at "+result.commit,
			implementer.send(t, http.MethodPost, "/api/v1/issues/"+f.child+"/results",
				resultBody("remaining-check", result.verdict, result.commit, nil)), http.StatusCreated)
	}
}

func TestAReasonedCloseKeepsMainCancellationBeforeStoredProof(t *testing.T) {
	t.Parallel()
	for _, failMark := range []bool{false, true} {
		name := "mark succeeds"
		if failMark {
			name = "mark fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFoldRig(t)
			seedExec(t, f.rig.database, "remove the child blocker from the reasoned-close fixture",
				`update issues set status = 'done' where parent_key = $1`, f.child)
			proof := verifiedCloseRig{routeTour: &routeTour{handler: f.rig.handler, database: f.rig.database, served: f.rig.served}, issue: f.child}
			f.recordProvenResults(t)
			source, fake := closeDiscoveryRig(t, closeRepo)
			fake.answers(func(repo, sha string) string {
				pull := afterMergePull(f.child, 91, sha, "work", "main", "", "")
				pull["merged"], pull["updated_at"] = false, "2026-11-21T07:15:08Z"
				delete(pull, "merged_at")
				body, err := json.Marshal([]map[string]any{pull})
				if err != nil {
					t.Error(err)
				}
				return string(body)
			})
			f.rig.served.deps.ResultsGitHub = source.served.deps.resultsGitHub()
			checked, at := time.Now(), time.Date(2026, 11, 20, 10, 15, 8, 0, time.UTC)
			if err := delivery.UpsertPullRequestHead(t.Context(), f.rig.database.Pool, nil, withTestPullIDs(delivery.PullRequestHead{
				Repo: closeRepo, Number: 91, HeadSHA: nearHeadCommit, HeadRef: "work", BaseRef: "main", State: "open",
				IssueKey: &f.child, AttributionSource: "title_body", AttributionComplete: true, EventAt: &at, CheckedAt: &checked,
			})); err != nil {
				t.Fatal(err)
			}
			if failMark {
				seedExec(t, f.rig.database, "refuse the reasoned close recovery mark", `
					create function refuse_close_unread_mark() returns trigger language plpgsql as $$
					begin
						if old.number = 91 and old.checked_at is not null and new.checked_at is null then
							raise exception 'this test refuses the timer mark';
						end if;
						return new;
					end $$`)
				seedExec(t, f.rig.database, "install the recovery-mark failure", `
					create trigger refuse_close_unread_mark before update on pull_request_heads
					for each row execute function refuse_close_unread_mark()`)
			}
			forgetCommitPullReads(t, f.rig.served)
			closeUnstoredPredicate(t, f.rig.database, closeRepo, closeEvidenceHead, f.child)
			wantClosed(t, f.reasonedClose(t), closeOutcomeClosed)
			if mark := proof.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseCancelled {
				t.Fatalf("the reasoned close recorded %+v, want cancelled", mark)
			}
		})
	}
}

func TestAReasonedCloseCancelsALiveHeldCheckRefusal(t *testing.T) {
	t.Parallel()
	for _, reasoned := range []bool{false, true} {
		name := "without reason"
		if reasoned {
			name = "with reason"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFoldRig(t)
			seedExec(t, f.rig.database, "remove children from the check-refusal case",
				`update issues set status = 'done' where parent_key = $1`, f.child)
			proof := verifiedCloseRig{routeTour: &routeTour{handler: f.rig.handler, database: f.rig.database, served: f.rig.served}, issue: f.child}
			f.recordProvenResults(t)
			source, fake := closeDiscoveryRig(t, closeRepo)
			fake.answers(openPullAt(91, f.child))
			f.rig.served.deps.ResultsGitHub = source.served.deps.resultsGitHub()
			forgetCommitPullReads(t, f.rig.served)
			closeUnstoredPredicate(t, f.rig.database, closeRepo, closeEvidenceHead, f.child)
			finish := closeCheckHoldDiscovery(t, f.rig.handler, f.rig.served, f.child, closeRepo, closeEvidenceHead)
			defer finish()
			if reasoned {
				wantClosed(t, f.reasonedClose(t), closeOutcomeClosed)
				if mark := proof.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseCancelled {
					t.Fatalf("the held live refusal recorded %+v, want cancelled", mark)
				}
			} else {
				response := f.rig.credential(t, legionDaemonToken).send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", map[string]any{
					"request_id": uuid.NewString(), "expected_revision": proof.revision(t),
				})
				wantCloseRefused(t, response, apicode.CloseCheckFailed, "remaining-check")
			}
		})
	}
}

func TestAFailedRefusalMarkDoesNotReplaceTheNamedRefusal(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEU", "open", "closed", false, true, false)
	seedExec(t, rig.database, "refuse only the timer recovery mark", `
		create function refuse_close_unread_mark() returns trigger language plpgsql as $$
		begin
			if old.number = 91 and old.checked_at is not null and new.checked_at is null then
				raise exception 'this test refuses the timer mark';
			end if;
			return new;
		end $$`)
	seedExec(t, rig.database, "install the recovery-mark failure", `
		create trigger refuse_close_unread_mark before update on pull_request_heads
		for each row execute function refuse_close_unread_mark()`)
	before := closeEvidenceRow(t, rig)
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)),
		apicode.ClosePullRequestOpen, closeRepo+"#91")
	if after := closeEvidenceRow(t, rig); after != before {
		t.Fatalf("the failed mark changed the stored blocker:\nbefore %s\nafter %s", before, after)
	}
}

func TestAStoredDecisionSeparatesAbsentAnswersFromExpiredRows(t *testing.T) {
	t.Parallel()
	now := time.Now()
	key := delivery.CloseBranchQuery{Repo: closeRepo, Branch: "main", Commit: closeEvidenceHead}
	for _, tc := range []struct {
		name   string
		before bool
	}{
		{name: "successful unstored branch answer"},
		{name: "existing expired negative row", before: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := &viewFacts{now: now, branches: map[delivery.CloseBranchQuery]delivery.CloseBranchFact{
				key: {Repo: key.Repo, Branch: key.Branch, Commit: key.Commit},
			}, remote: &closeRemote{storageOnly: true,
				observed:   map[delivery.CloseBranchQuery]delivery.BranchAnswer{key: delivery.BranchUnknown},
				branchRows: map[delivery.CloseBranchQuery]bool{key: tc.before}}}
			if tc.before {
				no, at := false, now.Add(-10*time.Minute)
				facts.branches[key] = delivery.CloseBranchFact{Repo: key.Repo, Branch: key.Branch, Commit: key.Commit,
					OnBranch: &no, CheckedAt: &at}
			}
			if got := facts.OnBranch(t.Context(), key.Repo, key.Branch, key.Commit); got != delivery.BranchUnknown {
				t.Fatalf("storage alone returned %v, want unknown", got)
			}
			if facts.misses.strict() != tc.before || (len(facts.unstored.branches) == 1) == tc.before {
				t.Fatalf("strict=%+v unstored=%+v, want strict only for an existing expired row", facts.misses, facts.unstored)
			}
		})
	}
}

func TestANeededHeldAncestryAnswerIsStoredWithoutAnotherComparison(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "stores"
		if fail {
			name = "write fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, map[bool]string{false: "VCEV", true: "VCEW"}[fail])
			if fail {
				closeCheckRefuseWrites(t, rig.database, "commit_holds", "true")
			}
			pair := [3]string{closeRepo, closeEvidenceHead, mergeCommit}
			live := &liveFacts{server: rig.served, readOnly: true}
			read := &closeCheckRead{
				authorize: func(context.Context) error { return nil },
				copies:    closeCopies{holds: map[[3]string]delivery.HoldAnswer{pair: delivery.Holds}},
				run:       &closeRun{live: live},
			}
			before := len(rig.github.Requests())
			misses := closeMisses{holds: []delivery.CloseHoldQuery{{Repo: pair[0], Commit: pair[1], Merge: pair[2]}}}
			_, restate, _, err := rig.served.fillCloseMisses(t.Context(), rig.issue, read, misses)
			if err != nil || restate == fail {
				t.Fatalf("held ancestry fill restate=%t error=%v, want restate=%t", restate, err, !fail)
			}
			if got := len(rig.github.Requests()) - before; got != 0 {
				t.Fatalf("held ancestry fill made %d GitHub requests, want none", got)
			}
			answer, err := delivery.StoredCommitHold(t.Context(), rig.database.Pool, pair[0], pair[1], pair[2])
			want := delivery.Holds
			if fail {
				want = delivery.HoldUnknown
			}
			if err != nil || answer != want {
				t.Fatalf("stored ancestry=%v error=%v, want %v", answer, err, want)
			}
		})
	}
}

func TestAFailedRefusalWholeReadDoesNotReplaceTheNamedRefusal(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEX", "open", "closed", false, true, false)
	seedExec(t, rig.database, "refuse only the pending CI repair", `
		create function refuse_close_ci_repair() returns trigger language plpgsql as $$
		begin
			if new.ci_read_whole_sha is distinct from old.ci_read_whole_sha then
				raise exception 'this test refuses the CI repair';
			end if;
			return new;
		end $$`)
	seedExec(t, rig.database, "install the CI-repair failure", `
		create trigger refuse_close_ci_repair before update on pull_request_heads
		for each row execute function refuse_close_ci_repair()`)
	gate := storetest.NewStatementGate()
	rig.served.deps.Store = storetest.TracedStore(t, rig.database, gate)
	var queued atomic.Bool
	var attempted atomic.Bool
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update pull_request_heads h set checked_at = null")
	}, func(ctx context.Context, _ *pgx.Conn) {
		closeRequestOf(ctx).wantWholeRead(delivery.CIWholeRead{Repo: rig.repo, Number: 91, SHA: nearHeadCommit})
		queued.Store(true)
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "update pull_request_heads h set ci_read_whole_sha")
		}, func(context.Context, *pgx.Conn) {
			attempted.Store(true)
		})
	})
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)),
		apicode.ClosePullRequestOpen, rig.repo+"#91")
	if !queued.Load() {
		t.Fatal("the refused close queued no pending CI repair")
	}
	if !attempted.Load() {
		t.Fatal("the refused close did not try its queued CI repair")
	}
	if got := ciReadWholeSHA(t, rig.database, rig.repo, 91); got != "" {
		t.Fatalf("the refused CI repair stored %q, want none", got)
	}
}

func TestARefusalMarkMatchesRepositorySpellings(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEY", "open", "closed", false, true, false)
	ctx := withCloseRequest(t.Context(), rig.issue)
	closeRequestOf(ctx).keepPulls(strings.ToUpper(rig.repo), closeEvidenceHead, commitPullsAnswer{
		pulls: delivery.CommitPulls{Heads: []delivery.PullRequestHead{{
			Repo: strings.ToUpper(rig.repo), Number: 91, State: "closed", IssueKey: &rig.other,
		}}},
	})
	facts := &liveFacts{server: rig.served, readOnly: true}
	facts.markRefusedPullsUnread(ctx, rig.issue, []closeBlock{{
		code: apicode.ClosePullRequestOpen, keys: []string{rig.repo + "#91"},
	}})
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'open' and attribution_complete
			and checked_at is null and issue_key = $2`, rig.repo, rig.issue); got != 1 {
		t.Fatalf("the differently spelled held answer left %d unread open blockers, want one", got)
	}
}

func TestABranchFillConfirmsTheAnswerItStored(t *testing.T) {
	t.Parallel()
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind([2]string{"main", closeEvidenceHead}))
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", closeEvidenceHead, false)
	seedExec(t, rig.database, "expire the branch answer before the live read", `
		update branch_commits set checked_at = now() - interval '10 minutes'
		where repo = lower($1) and branch = 'main' and sha = $2`, closeCheckRepo, closeEvidenceHead)
	ctx := withCloseRequest(t.Context())
	live := &liveFacts{server: rig.served, readOnly: true}
	if answer := live.OnBranch(ctx, closeCheckRepo, "main", closeEvidenceHead); answer != delivery.BranchCarries {
		t.Fatalf("the live branch answer = %v, want carries", answer)
	}
	if answer, stored := live.fillOnBranch(ctx, closeCheckRepo, "main", closeEvidenceHead); answer != delivery.BranchCarries || !stored {
		t.Fatalf("the branch fill = %v, stored %t; want carries and stored", answer, stored)
	}
	key := delivery.CloseBranchQuery{Repo: strings.ToLower(closeCheckRepo), Branch: "main", Commit: closeEvidenceHead}
	row := delivery.CloseBranchFact{Repo: key.Repo, Branch: key.Branch, Commit: key.Commit}
	if err := rig.database.Pool.QueryRow(ctx, `
		select on_branch, checked_at from branch_commits where repo = $1 and branch = $2 and sha = $3`,
		key.Repo, key.Branch, key.Commit).Scan(&row.OnBranch, &row.CheckedAt); err != nil {
		t.Fatal(err)
	}
	facts := &viewFacts{now: rig.served.resultsNow(), branches: map[delivery.CloseBranchQuery]delivery.CloseBranchFact{key: row},
		remote: &closeRemote{storageOnly: true, observed: live.observed, branchRows: live.branchRows}}
	if answer := facts.OnBranch(ctx, key.Repo, key.Branch, key.Commit); answer != delivery.BranchCarries || facts.misses.any() {
		t.Fatalf("the stored branch decision = %v, misses %+v; want carries with no miss", answer, facts.misses)
	}
}
