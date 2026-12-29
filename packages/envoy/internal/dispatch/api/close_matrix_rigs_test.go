package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	closeTools   = "acme/tools"
	closeGadgets = "acme/gadgets"
	closeHidden  = "acme/hidden"
)

func closeDiscoveryRig(t *testing.T, repos ...string) (closeRig, *commitPullsFake) {
	t.Helper()
	handler, database, served, fake := readThroughGitHub(t, repos...)
	return closeRig{handler: handler, database: database, served: served, sent: fake.sent}, fake
}

func closeCompareRig(t *testing.T, repos map[string]bool, answer func(base, head string) (int, string), routes ...gitHubRoute) closeRig {
	t.Helper()
	options, counter := resultsGitHubCountedOptions(t, repos, nil, "main", answer, routes...)
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.repositoryReads = func(repo string) int {
		reads := 0
		for _, request := range counter.Requests() {
			if request.Method == http.MethodGet && strings.EqualFold(request.Path, "/repos/"+repo) {
				reads++
			}
		}
		return reads
	}
	return rig
}

func (rig closeRig) readsRepositoryAtMostOnce(repo string) closeRig {
	before := rig.repositoryReads(repo)
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if got := rig.repositoryReads(repo) - before; got > 1 {
			t.Errorf("the close on the %s read %s from GitHub %d times, want at most once", path, repo, got)
		}
	}
	return rig
}

func closeServedRig(t *testing.T, options testServerOptions, sent func() int) closeRig {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, options)
	if options.store != nil {
		database = options.store
	}
	return closeRig{handler: handler, database: database, served: served, sent: sent}
}

func closeBehind(pairs ...[2]string) func(base, head string) (int, string) {
	return func(base, head string) (int, string) {
		for _, pair := range pairs {
			if pair[0] == base && pair[1] == head {
				return http.StatusOK, "behind"
			}
		}
		return http.StatusOK, "diverged"
	}
}

func (rig *closeRig) open(t *testing.T, title, document string) {
	t.Helper()
	rig.issue = issueInRepository(t, rig.handler, "CLOSE", closeCheckRepo, title).Key
	closeCheckDocument(t, rig.handler, rig.issue, document)
}

func (rig closeRig) record(t *testing.T, check, verdict, commit, repo string) {
	t.Helper()
	response := recordResult(t, rig.handler, rig.issue, resultBody(check, verdict, commit, nil))
	requireTaken(t, "record "+verdict+" of "+check, response, http.StatusCreated)
	id := decodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, response).Result.ID
	var named any = repo
	if repo == "-" {
		named = nil
	}
	seedExec(t, rig.database, "name the repository of the result's commit", `
		update check_results set commit_repo = $1 where id::text = $2
	`, named, id)
}

func (rig closeRig) expect(t *testing.T, want map[string]string) {
	t.Helper()
	read := readResults(t, rig.handler, rig.issue)
	for id, answer := range want {
		if stands := checkOf(t, read, id).PassStands; stands.Answer != answer {
			t.Fatalf("before the close %s stands %+v, want %s", id, stands, answer)
		}
	}
}

func (rig closeRig) expectEvery(t *testing.T, answer string) {
	t.Helper()
	for _, check := range readResults(t, rig.handler, rig.issue).Checks {
		if check.PassStands.Answer != answer {
			t.Fatalf("before the close %s stands %+v, want %s", check.BlockID, check.PassStands, answer)
		}
	}
}

func closeUnstoredPredicate(t *testing.T, database *store.Store, repo, sha, issue string) {
	t.Helper()
	if stored, unattributed, err := delivery.HeadStoredAt(t.Context(), database.Pool, repo, sha, issue, delivery.HeadAnswers{}); err != nil || stored || unattributed {
		t.Fatalf("durable discovery predicate at %s = %t, %t, %v; want false, false, nil", sha, stored, unattributed, err)
	}
}

func (rig closeRig) eachConfirmation(change func(n int)) {
	rig.aroundEachConfirmation(func(n int) func() {
		change(n)
		return nil
	})
}

func (rig closeRig) aroundEachConfirmation(change func(n int) (after func())) {
	var mu sync.Mutex
	n := 0
	issue := rig.issue
	rig.served.closeConfirming = func(_ context.Context, key string) func() {
		if key != issue {
			return nil
		}
		mu.Lock()
		n++
		at := n
		mu.Unlock()
		return change(at)
	}
}

func (rig closeRig) atFirstConfirmation(change func()) {
	rig.eachConfirmation(func(n int) {
		if n == 1 {
			change()
		}
	})
}

func (rig closeRig) beforeEachClose(change func()) {
	issue := rig.issue
	rig.served.deps.Docs = closeCheckBeforeSettlementDocs{API: rig.served.deps.Docs, before: func(key string) {
		if key == issue {
			change()
		}
	}}
}

func closeMergedPull(repo string, number int, title, headRef, head, merge, mergedAt string) string {
	repositoryID, pullID := testPullIDs(repo, number)
	return fmt.Sprintf(`[{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"closed","merged":true,"merged_at":%q,"merge_commit_sha":%q,"updated_at":%q,
		"head":{"ref":%q,"sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
		pullID, number, title, repo, number, mergedAt, merge, mergedAt, headRef, head, repositoryID, repo, repositoryID, repo)
}

func closeAnswerAt(sha, body string) func(repo, at string) string {
	return func(_, at string) string {
		if at == sha {
			return body
		}
		return "[]"
	}
}

func closeRouteAnswer(armed *atomic.Bool, sha string, body func() string) gitHubRoute {
	return gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && r.PathValue("sha") == sha {
			fmt.Fprint(w, body())
			return
		}
		fmt.Fprint(w, `[]`)
	}}
}

var closeCommitList = gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, `[]`)
}}

func closeHolds(t *testing.T, database *store.Store, repo, commit, merge string, holds bool) {
	t.Helper()
	seedExec(t, database, "store whether a commit holds a merge", `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, $4, now())
	`, repo, commit, merge, holds)
}

func closeCreditedHead(t *testing.T, database *store.Store) string {
	t.Helper()
	var credited string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(issue_key, '') from pull_request_heads where repo = $1 and number = 91
	`, closeCheckRepo).Scan(&credited); err != nil {
		t.Fatal(err)
	}
	return credited
}

func closeRequiredHeadsCase(name string, storeFails, heldClaim, namesMoved bool, want map[closePath]closeWant) closeCase {
	return closeCase{name: name, want: want, build: func(t *testing.T, _ closePath) closeRig {
		const oldPass = "abababababababababababababababababababab"
		rig, fake := closeDiscoveryRig(t, closeCheckRepo)
		rig.open(t, "An unstored answer moves a required head", ciCheckBlock("k1", ciCheckOrdinary))
		other := createOutcomeIssue(t, rig.handler, "CLOSE", "Another issue the answer credits")
		merged := closeCheckStoredMerge(t, rig.database, rig.issue)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
		writeHead(t, rig.database, closeCheckRepo, 91, headCommit, "open", rig.issue)
		seedExec(t, rig.database, "allow the fetched pull request answer to overlay the stored head", `
			update pull_request_heads set event_at = null where repo = $1 and number = 91
		`, closeCheckRepo)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", headCommit)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", oldPass)
		fake.answers(func(repo, sha string) string {
			if !namesMoved || sha != oldPass {
				return "[]"
			}
			return openPullAt(91, other)(repo, headCommit)
		})
		forgetCommitPullReads(t, rig.served)
		if storeFails {
			refuseHeadWrites(t, rig.database, 91)
		}
		if heldClaim {
			rig.finish = closeCheckHoldDiscovery(t, rig.handler, rig.served, rig.issue, closeCheckRepo, oldPass)
		}
		wantRead := model.PassStandsYes
		if !namesMoved {
			wantRead = "no"
		}
		rig.expect(t, map[string]string{"k1": wantRead})
		closeUnstoredPredicate(t, rig.database, closeCheckRepo, oldPass, rig.issue)
		if !heldClaim {
			forgetCommitPullReads(t, rig.served)
		}
		if storeFails || heldClaim || !namesMoved {
			rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
				if got := closeCreditedHead(t, rig.database); got != rig.issue {
					t.Errorf("storage credits pull request 91 to %q, want %s", got, rig.issue)
				}
			}
		}
		return rig
	}}
}

func closeBranchFromAnswerRig(t *testing.T, _ closePath) closeRig {
	const (
		discovery = "9191919191919191919191919191919191919191"
		fetched   = "9292929292929292929292929292929292929292"
		passed    = "9393939393939393939393939393939393939393"
	)
	rig, fake := closeDiscoveryRig(t, closeCheckRepo)
	rig.open(t, "An unstored merge supplies branch membership",
		ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k2", ciCheckOrdinary+` when="after_merge"`))
	other := createOutcomeIssue(t, rig.handler, "CLOSE", "Another issue owns the discovered merge")
	merged := closeCheckStoredMerge(t, rig.database, rig.issue)
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, merged, rig.issue, "main", merged)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", discovery)
	closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", passed)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", passed, false)
	closeHolds(t, rig.database, closeCheckRepo, passed, merged, true)
	pull := afterMergePull(other, 91, fetched, "legion/other", "main", passed, "2026-11-21T12:00:00Z")
	pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": closeCheckRepo}}
	body, err := json.Marshal([]map[string]any{pull})
	if err != nil {
		t.Fatal(err)
	}
	fake.answers(closeAnswerAt(discovery, string(body)))
	refuseHeadWrites(t, rig.database, 91)
	forgetCommitPullReads(t, rig.served)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	closeUnstoredPredicate(t, rig.database, closeCheckRepo, discovery, rig.issue)
	if got := countRows(t, rig.database, `select count(*) from branch_commits where repo = $1 and branch = 'main' and sha = $2 and not on_branch`, closeCheckRepo, passed); got != 1 {
		t.Fatalf("durable branch membership of %s holds %d negative rows, want one", passed, got)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, closeCheckRepo); got != 0 {
		t.Fatalf("the ordinary read stored %d discovered merges, want none", got)
	}
	forgetCommitPullReads(t, rig.served)
	return rig
}

type closeHeadMove struct {
	armed         atomic.Bool
	fired         atomic.Int32
	first, second string
	before, after func(string)
}

type closeHeadMoveKey struct{}

func (m *closeHeadMove) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !m.armed.Load() {
		return ctx
	}
	var sha string
	for _, arg := range data.Args {
		switch value := arg.(type) {
		case string:
			if value == m.first || value == m.second {
				sha = value
			}
		case []string:
			for _, commit := range value {
				if commit == m.first || commit == m.second {
					sha = commit
					break
				}
			}
		}
		if sha != "" {
			break
		}
	}
	if sha == "" || !m.armed.CompareAndSwap(true, false) {
		return ctx
	}
	m.fired.Add(1)
	m.before(sha)
	return context.WithValue(ctx, closeHeadMoveKey{}, sha)
}

func (m *closeHeadMove) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sha, held := ctx.Value(closeHeadMoveKey{}).(string); held && data.Err == nil {
		m.after(sha)
	}
}

func closeOneSnapshotRig(t *testing.T, _ closePath) closeRig {
	const (
		first  = "9494949494949494949494949494949494949494"
		second = "9595959595959595959595959595959595959595"
	)
	database := storetest.Open(t)
	moving := &closeHeadMove{first: first, second: second}
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind())
	options.store, options.tracer = database, moving
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "An unresolved head moves between excluded commits", ciCheckBlock("k1", ciCheckOrdinary))
	merged := closeCheckStoredMerge(t, rig.database, rig.issue)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", first)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", second)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	forgetCommitPullReads(t, rig.served)
	move := func(sha string) {
		seedExec(t, rig.database, "move the unresolved head", `
			update pull_request_heads set head_sha = $1 where repo = $2 and number = 91
		`, sha, closeCheckRepo)
	}
	moving.before = func(sha string) {
		if sha == first {
			move(second)
		} else {
			move(first)
		}
	}
	moving.after = move
	var armings atomic.Int32
	rig.aroundEachConfirmation(func(int) func() {
		armings.Add(1)
		writeHead(t, rig.database, closeCheckRepo, 91, first, "open", "")
		seedExec(t, rig.database, "leave the concurrent head unresolved", `
			update pull_request_heads set attribution_complete = false, event_at = null where repo = $1 and number = 91
		`, closeCheckRepo)
		moving.armed.Store(true)
		return func() {
			moving.armed.Store(false)
			if got := countRows(t, rig.database, `
				select count(*) from pull_request_heads
				where repo = $1 and number = 91 and head_sha in ($2, $3)
					and state = 'open' and not attribution_complete and issue_key is null
			`, closeCheckRepo, first, second); got != 1 {
				t.Errorf("concurrent unresolved heads = %d, want one at one of the excluded commits", got)
			}
			seedExec(t, rig.database, "the concurrent head is gone before the next attempt reads", `
				delete from pull_request_heads where repo = $1 and number = 91
			`, closeCheckRepo)
		}
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if fired, armed := moving.fired.Load(), armings.Load(); path != closeByDryRun && (armed == 0 || fired != armed) {
			t.Errorf("the move hook fired in %d of the %s's %d confirmations, want each: a statement of each confirmation reads the excluded commits", fired, path, armed)
		}
	}
	return rig
}

func closeRefreshedLandingRig(t *testing.T, _ closePath) closeRig {
	const (
		integration = "integration/work"
		side        = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
		landingHead = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
		passed      = "a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3"
		refreshed   = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
		unrelated   = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
	)
	github := &afterMergeGitHub{pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{}}
	var database *store.Store
	var inserted atomic.Bool
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true},
		closeBehind([2]string{"main", passed}, [2]string{"main", refreshed}, [2]string{landingHead, side}),
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("number") == "7" && inserted.CompareAndSwap(false, true) {
				if _, err := database.Pool.Exec(r.Context(), `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
						merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
					values ($1, 6, $2, $3, 'main', 'merged', $4, '2026-11-21T12:00:00Z', $5, now(), now())
				`, closeCheckRepo, landingHead, integration, refreshed, delivery.AttributionRuleVersion); err != nil {
					t.Errorf("store the newer landing during the later check's refresh: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
			github.pull(w, r)
		}},
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	database = rig.database
	rig.open(t, "A later check refreshes an earlier check's selected landing",
		ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`)+"\n"+ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
	writeKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, passed)
	writeKnownBranchLanding(t, rig.database, 7, integration, "main", unrelated, unrelated)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", passed)
	closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", refreshed)
	github.setPull(7, afterMergePull("", 7, unrelated, integration, "main", unrelated, "2026-11-19T12:00:00Z"), 0)
	seedExec(t, rig.database, "only the later check orders the unrelated landing's unread time", `
		update pull_request_heads set merged_at = null, attribution_rule = 0, event_at = null where repo = $1 and number = 7
	`, closeCheckRepo)
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if !inserted.Load() || github.pullReadsOf(7) == 0 {
			t.Errorf("the later check did not refresh and discover the newer landing: inserted=%t, refreshes=%d", inserted.Load(), github.pullReadsOf(7))
		}
		fresh := readResults(t, rig.handler, rig.issue)
		if stands := checkOf(t, fresh, "k1").PassStands; stands.Answer != "no" {
			t.Errorf("fresh first check stands %+v, want no at the refreshed landing", stands)
		}
		if stands := checkOf(t, fresh, "k2").PassStands; stands.Answer != model.PassStandsYes {
			t.Errorf("fresh later check stands %+v, want yes at the refreshed landing", stands)
		}
	}
	return rig
}

func closeLinkedNewerMerge(t *testing.T, oldMerge, newMerge string, routes ...gitHubRoute) closeRig {
	t.Helper()
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true},
		closeBehind([2]string{"main", oldMerge}, [2]string{"main", newMerge}), routes...)
	rig.issue = issueInRepository(t, rig.handler, "CLOSE", closeCheckRepo, "A closing write adds a newer read-via merge").Key
	closeCheckStoredMerge(t, rig.database, rig.issue)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	closeCheckDocument(t, rig.handler, rig.issue, ciCheckBlock("k9", ciCheckOrdinary+` when="after_merge" ci_repo="`+closeTools+`"`))
	writeKnownMergeOnBase(t, rig.database, closeTools, 70, oldMerge, "", "main", oldMerge)
	writeKnownMergeOnBase(t, rig.database, closeTools, 71, newMerge, "", "main", newMerge)
	seedExec(t, rig.database, "the unlinked merge is newer and read through the issue's repository", `
		update pull_request_heads set read_via = $1, merged_at = merged_at + interval '1 hour' where repo = $2 and number = 71
	`, closeCheckRepo, closeTools)
	closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
	rig.expect(t, map[string]string{"k9": model.PassStandsYes})
	rig.fields = map[string]any{"external_links": []map[string]string{
		{"url": "https://github.com/acme/tools/pull/70"}, {"url": "https://github.com/acme/tools/pull/71"},
	}}
	return rig
}

func closeNoNewLink(rig closeRig, url string) func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
	return func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if got := countRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1 and url = $2`, rig.issue, url); got != 0 {
			t.Errorf("the refused close stored %d copies of %s, want none", got, url)
		}
	}
}

func closeOwnPatchLinkRig(t *testing.T, _ closePath) closeRig {
	const newURL = "https://github.com/acme/tools/pull/71"
	rig := closeLinkedNewerMerge(t, "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1", "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	noLink := closeNoNewLink(rig, newURL)
	rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
		noLink(t, path, answer)
		linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", newURL)
		if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
			t.Errorf("fresh comparison after saving the link stands %+v, want no", stands)
		}
	}
	return rig
}

func closeSameLinksRig(newUnread bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, path closePath) closeRig {
		const (
			oldMerge = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
			newMerge = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
			oldURL   = "https://github.com/acme/tools/pull/70"
			newURL   = "https://github.com/acme/tools/pull/71"
		)
		github := &afterMergeGitHub{pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{}}
		rig := closeLinkedNewerMerge(t, oldMerge, newMerge,
			gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: github.pull},
			gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `[]`)
			}})
		pull := afterMergePull("", 70, oldMerge, "legion/work", "main", oldMerge, "2026-11-20T12:00:00Z")
		pull["html_url"] = oldURL
		pull["head"] = map[string]any{"ref": "legion/work", "sha": oldMerge, "repo": map[string]any{"full_name": closeTools}}
		pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": closeTools}}
		github.setPull(70, pull, 0)
		seedExec(t, rig.database, "pull request 70's merge commit is unread in storage", `
			update pull_request_heads set merge_commit_sha = default where repo = $1 and number = 70
		`, closeTools)
		if newUnread {
			newer := afterMergePull("", 71, newMerge, "legion/next", "main", newMerge, "2026-11-20T13:00:00Z")
			newer["html_url"] = newURL
			newer["head"] = map[string]any{"ref": "legion/next", "sha": newMerge, "repo": map[string]any{"full_name": closeTools}}
			newer["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": closeTools}}
			github.setPull(71, newer, 0)
			seedExec(t, rig.database, "the newly linked pull request's merge commit is unread in storage", `
				update pull_request_heads set merge_commit_sha = default where repo = $1 and number = 71
			`, closeTools)
		}
		before, beforeNewer := github.pullReadsOf(70), github.pullReadsOf(71)
		noLink := closeNoNewLink(rig, newURL)
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			if path == closeByStatusChange {
				return
			}
			noLink(t, path, answer)
			if github.pullReadsOf(70) == before {
				t.Errorf("the request read %s#70 from GitHub no time; the fixture does not reach the unread merge", closeTools)
			}
			if got := github.pullReadsOf(71) - beforeNewer; got != 0 {
				t.Errorf("the request read %s#71 from GitHub %d times, want none: the proposed run reads storage", closeTools, got)
			}
			held := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 70 and merge_commit_sha = $2`, closeTools, oldMerge)
			if path == closeByDryRun && held != 0 {
				t.Errorf("the dry run stored %s#70's merge commit in %d rows, want nothing stored", closeTools, held)
			}
			if path == closeByPatch && held != 1 {
				t.Errorf("the close stored the merge commit it read in %d rows, want 1", held)
			}
		}
		return rig
	}
}

func closeHeldOutsideScopeRig(t *testing.T, _ closePath) closeRig {
	rig, fake := closeDiscoveryRig(t, closeCheckRepo, closeTools)
	rig.open(t, "An unused repository's discovery changes no check", ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`))
	other := issueInRepository(t, rig.handler, "TOOLS", closeTools, "Another issue owns the unrelated pull request").Key
	merged := closeCheckStoredMerge(t, rig.database, rig.issue)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", headCommit)
	seedExec(t, rig.database, "the old result belongs to the other repository", `
		update check_results set commit_repo = $1 where commit_sha = $2
	`, closeTools, headCommit)
	closeCheckDocument(t, rig.handler, other, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckResult(t, rig.handler, other, "k1", "pass", headCommit)
	fake.answers(func(repo, sha string) string {
		if repo == closeTools && sha == headCommit {
			return openPullAt(91, other)(repo, sha)
		}
		return "[]"
	})
	forgetCommitPullReads(t, rig.served)
	rig.finish = closeCheckHoldDiscovery(t, rig.handler, rig.served, other, closeTools, headCommit)
	closeUnstoredPredicate(t, rig.database, closeTools, headCommit, rig.issue)
	if check := checkOf(t, readResults(t, rig.handler, rig.issue), "k1"); check.PassStands.Answer != model.PassStandsYes ||
		len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.Commit != merged {
		t.Fatalf("the scoped check consumed the unrelated head: %+v", check)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, closeTools); got != 0 {
		t.Fatalf("held discovery stored %d unrelated heads, want none", got)
	}
	return rig
}

func closeSpelledLandingRig(t *testing.T, _ closePath) closeRig {
	const (
		spelled     = "Acme/Tools"
		integration = "integration/work"
		current     = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		side        = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		landingHead = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
		passed      = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
		unrelated   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true, spelled: true},
		closeBehind([2]string{"main", passed}, [2]string{landingHead, side}))
	rig.open(t, "A carried repository spelling survives a linked landing recheck",
		ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+ciCheckBlock("k2", ciCheckOrdinary+` when="after_merge"`))
	merged := closeCheckStoredMerge(t, rig.database, rig.issue)
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, merged, rig.issue, "main", merged)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/tools/pull/71")
	writeHead(t, rig.database, spelled, 70, current, "open", "")
	writeKnownMergeOnBase(t, rig.database, spelled, 71, side, "", integration, side)
	writeKnownMergeOnBase(t, rig.database, spelled, 5, landingHead, "", "main", passed)
	seedExec(t, rig.database, "the linked merge landed from the integration branch", `
		update pull_request_heads set head_ref = $1 where repo = $2 and number = 5
	`, integration, spelled)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", current)
	closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", passed)
	seedExec(t, rig.database, "the stored results preserve the repository spelling that a carry reads", `
		update check_results set commit_repo = $1 where commit_sha in ($2, $3)
	`, spelled, current, passed)
	forgetCommitPullReads(t, rig.served)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	var landings atomic.Int32
	rig.eachConfirmation(func(n int) {
		landings.Add(1)
		writeKnownMergeOnBase(t, rig.database, spelled, 100+n, unrelated, "", "main", unrelated)
		seedExec(t, rig.database, "an unrelated landing changes no selected merge", `
			update pull_request_heads set head_ref = $1, merged_at = merged_at + interval '1 hour' where repo = $2 and number = $3
		`, integration, spelled, 100+n)
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if landings.Load() == 0 && path != closeByDryRun {
			t.Error("the close did not reach the unrelated landing")
		}
		fresh := readResults(t, rig.handler, rig.issue)
		for _, id := range []string{"k1", "k2"} {
			if stands := checkOf(t, fresh, id).PassStands; stands.Answer != model.PassStandsYes {
				t.Errorf("comparison after the unrelated landing of %s stands %+v, want yes", id, stands)
			}
		}
	}
	return rig
}

const closeParentHead = "e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6"

type closeParityRig struct {
	closeRig
	armed      *atomic.Bool
	asked      *atomic.Int32
	discovered string
}

func closeParity(t *testing.T, answer func(issue string) string, repos map[string]bool, compare func(base, head string) (int, string), routes ...gitHubRoute) closeParityRig {
	t.Helper()
	const discovered = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	var armed atomic.Bool
	var asked atomic.Int32
	var issue string
	rig := closeCompareRig(t, repos, compare, append([]gitHubRoute{
		{pattern: "GET /repos/" + closeCheckRepo, handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main","fork":true,"parent":{"full_name":%q}}`,
				testRepositoryIDOf(closeCheckRepo), closeCheckRepo, parityParentRepo)
		}},
		{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("owner")+"/"+r.PathValue("repo") != closeCheckRepo || r.PathValue("sha") != discovered {
				fmt.Fprint(w, `[]`)
				return
			}
			asked.Add(1)
			if !armed.Load() {
				fmt.Fprint(w, `[]`)
				return
			}
			fmt.Fprint(w, answer(issue))
		}},
		{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}},
	}, routes...)...)
	rig.issue = issueInRepository(t, rig.handler, "CLOSE", closeCheckRepo, "A result placed through a fork parent's pull request").Key
	issue = rig.issue
	return closeParityRig{closeRig: rig, armed: &armed, asked: &asked, discovered: discovered}
}

func (p closeParityRig) arm(t *testing.T, storeFails bool, want map[string]string) closeRig {
	t.Helper()
	p.armed.Store(true)
	p.finish = closeCheckArmOverlay(t, p.handler, p.database, p.served, storeFails, p.issue, closeCheckRepo, p.discovered, 91)
	if want == nil {
		return p.closeRig
	}
	p.expect(t, want)
	if got := countRows(t, p.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, parityParentRepo); got != 0 {
		t.Fatalf("storage holds %d rows of %s#91, want none", got, parityParentRepo)
	}
	if storeFails {
		forgetCommitPullReads(t, p.served)
	}
	return p.closeRig
}

func closeParentTrigger() string {
	return "\n" + ciCheckBlock("k3", ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`" branches="feat/a"`)
}

func (p closeParityRig) recordParentTrigger(t *testing.T, ownHead string) {
	t.Helper()
	seedExec(t, p.database, "the merged pull request is on the trigger's branch", `
		update pull_request_heads set head_ref = 'feat/a' where repo = $1 and number = 12
	`, closeCheckRepo)
	for _, commit := range []string{p.discovered, ownHead} {
		p.record(t, "k3", "pass", commit, "-")
	}
}

func closePlacedThroughParent(t *testing.T, when string) closeParityRig {
	t.Helper()
	const (
		ownHead     = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		ownMerge    = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
		linkedHead  = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		linkedMerge = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"
	)
	p := closeParity(t, func(issue string) string { return parityParentPull(91, closeParentHead, issue) },
		map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", ownMerge}))
	closeCheckDocument(t, p.handler, p.issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
		ciCheckBlock("k2", ciCheckOrdinary+` when="`+when+`"`)+closeParentTrigger())
	writeKnownMergeOnBase(t, p.database, closeCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
	writeKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
	linkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
	p.record(t, "k1", "pass", p.discovered, "-")
	p.record(t, "k1", "pass", linkedHead, closeTools)
	p.record(t, "k2", "pass", ownMerge, parityParentRepo)
	p.recordParentTrigger(t, ownHead)
	if stands := checkOf(t, readResults(t, p.handler, p.issue), "k2").PassStands; stands.Answer == model.PassStandsYes {
		t.Fatalf("from stored rows alone k2 stands %+v, want it placed in %s and not passing", stands, parityParentRepo)
	}
	return p
}

func closeStoredPlacementCases() []closeCase {
	var cases []closeCase
	for _, when := range []string{checkWhenAfterMerge, checkWhenDefaultBranch} {
		for _, mode := range closeCheckOverlays {
			cases = append(cases, closeCase{
				name: when + "/" + strings.ReplaceAll(mode.name, " ", "_"),
				want: byPath(closeChanged, closeChanged, closeTaken),
				build: func(t *testing.T, _ closePath) closeRig {
					p := closePlacedThroughParent(t, when)
					return p.arm(t, mode.storeFails, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
				},
			})
		}
		cases = append(cases, closeCase{
			name: when + "/stored",
			want: onEveryPath(closeTaken),
			build: func(t *testing.T, _ closePath) closeRig {
				p := closePlacedThroughParent(t, when)
				p.armed.Store(true)
				forgetCommitPullReads(t, p.served)
				p.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
				if got := countRows(t, p.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, parityParentRepo); got != 1 {
					t.Fatalf("storage holds %d rows of %s#91, want the read to have stored it", got, parityParentRepo)
				}
				return p.closeRig
			},
		})
	}
	return cases
}

func closeRemoveOnlyMergeRig(t *testing.T, _ closePath) closeRig {
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "Unlink the only merged pull request and close", ciCheckBlock("k1", ciCheckOrdinary))
	writePullRequestHeads(t, rig.database, pullRequestHead{repo: closeGadgets, number: 5, state: "merged", mergedAt: &mergedHeadsAt})
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/gadgets/pull/5")
	head := fmt.Sprintf("%040d", 5)
	rig.record(t, "k1", "pass", head, closeGadgets)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	rig.fields = map[string]any{"external_links": []map[string]string{}}
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		want := int64(1)
		if path == closeByPatch {
			want = 0
		}
		if got := countRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1`, rig.issue); got != want {
			t.Errorf("the issue keeps %d links after the %s, want %d", got, path, want)
		}
	}
	return rig
}

type closeLocalHeadShape struct {
	name  string
	repos []string
	arm   func(t *testing.T, rig closeRig, fake *commitPullsFake) (leader, repo string, number int)
}

const (
	closeOlder      = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	closeMergedHead = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
	closeMerge      = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
)

func closeLocalHeadShapes() []closeLocalHeadShape {
	const (
		openHead    = "f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4"
		movedHead   = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		toolsHead   = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
		toolsMerge  = "f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7"
		gadgetsHead = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
	)
	return []closeLocalHeadShape{
		{
			name: "branch_filtered_head", repos: []string{closeCheckRepo},
			arm: func(t *testing.T, rig closeRig, fake *commitPullsFake) (string, string, int) {
				closeCheckDocument(t, rig.handler, rig.issue, ciCheckBlock("k1", ciCheckOrdinary+` branches="feat/a"`))
				writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, closeMergedHead, rig.issue, "main", closeMerge)
				writeHead(t, rig.database, closeCheckRepo, 12, openHead, "open", rig.issue)
				seedExec(t, rig.database, "the merged pull request is on the check's branch", `
					update pull_request_heads set head_ref = 'feat/a' where repo = $1 and number = 10
				`, closeCheckRepo)
				seedExec(t, rig.database, "the read may lay its answer on the open pull request outside the check's branch", `
					update pull_request_heads set event_at = null where repo = $1 and number = 12
				`, closeCheckRepo)
				closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", closeMergedHead)
				closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
				issue := rig.issue
				fake.answers(func(repo, sha string) string {
					if repo != closeCheckRepo || sha != closeOlder {
						return "[]"
					}
					return openPullAt(12, issue)(repo, movedHead)
				})
				return rig.issue, closeCheckRepo, 12
			},
		},
		{
			name: "older_attribution_rule", repos: []string{closeCheckRepo},
			arm: func(t *testing.T, rig closeRig, fake *commitPullsFake) (string, string, int) {
				closeCheckDocument(t, rig.handler, rig.issue, ciCheckBlock("k1", ciCheckOrdinary))
				writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, closeMergedHead, rig.issue, "main", closeMerge)
				seedExec(t, rig.database, "an older rule judged the merged pull request, and the read may lay its answer on it", `
					update pull_request_heads set attribution_rule = 0, event_at = null where repo = $1 and number = 10
				`, closeCheckRepo)
				closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", closeMergedHead)
				closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
				fake.answers(closeAnswerAt(closeOlder, closeMergedPull(closeCheckRepo, 10, rig.issue+" the work", "legion/work",
					closeMergedHead, closeMerge, "2026-11-20T12:00:00Z")))
				return rig.issue, closeCheckRepo, 10
			},
		},
		{
			name: "another_linked_merge", repos: []string{closeCheckRepo, closeTools, closeGadgets},
			arm: func(t *testing.T, rig closeRig, fake *commitPullsFake) (string, string, int) {
				other := issueInRepository(t, rig.handler, "GADGETS", closeGadgets, "Another issue owns the linked pull request").Key
				closeCheckDocument(t, rig.handler, rig.issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`)+"\n"+
					ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch" ci_repo="`+closeTools+`"`))
				own := closeCheckStoredMerge(t, rig.database, rig.issue)
				writeKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
				writeHead(t, rig.database, closeGadgets, 5, gadgetsHead, "open", other)
				seedExec(t, rig.database, "the read may lay its answer on the linked open pull request", `
					update pull_request_heads set event_at = null where repo = $1 and number = 5
				`, closeGadgets)
				writeBranchAnswer(t, rig.database, closeTools, "main", toolsMerge, true)
				closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", own)
				closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
				closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", toolsMerge)
				linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/gadgets/pull/5")
				seedExec(t, rig.database, "k1's older result is of the linked open pull request's repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, closeGadgets, closeOlder)
				seedExec(t, rig.database, "k2's pass is of the linked merge's repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, closeTools, toolsMerge)
				closeCheckDocument(t, rig.handler, other, ciCheckBlock("k1", ciCheckOrdinary))
				closeCheckResult(t, rig.handler, other, "k1", "fail", closeOlder)
				fake.answers(func(repo, sha string) string {
					if repo != closeGadgets || sha != closeOlder {
						return "[]"
					}
					return closeMergedPull(repo, 5, other+" the work", "legion/x", closeOlder, closeMerge, "2026-11-21T12:00:00Z")
				})
				return other, closeGadgets, 5
			},
		},
	}
}

func closeRequestLocalHeadCases() []closeCase {
	var cases []closeCase
	for _, shape := range closeLocalHeadShapes() {
		for _, mode := range closeCheckOverlays {
			cases = append(cases, closeCase{
				name: shape.name + "/" + strings.ReplaceAll(mode.name, " ", "_"),
				want: onEveryPath(closeTaken.atOnce()),
				build: func(t *testing.T, _ closePath) closeRig {
					rig, fake := closeDiscoveryRig(t, shape.repos...)
					rig.issue = issueInRepository(t, rig.handler, "CLOSE", closeCheckRepo, "A request-local head fact that no passing check uses").Key
					leader, repo, number := shape.arm(t, rig, fake)
					rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, mode.storeFails, leader, repo, closeOlder, number)
					if mode.storeFails && leader != rig.issue {
						asked := fake.asks(repo)
						readResults(t, rig.handler, leader)
						if fake.asks(repo) == asked {
							t.Fatalf("the read of %s asked GitHub nothing about %s at %s, want it to reach the discovery whose store fails", leader, repo, closeOlder)
						}
					}
					rig.expectEvery(t, model.PassStandsYes)
					closeUnstoredPredicate(t, rig.database, repo, closeOlder, rig.issue)
					if mode.storeFails {
						forgetCommitPullReads(t, rig.served)
					}
					if leader != rig.issue {
						before := fake.asks(repo)
						rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
							if got := fake.asks(repo) - before; got != 0 {
								t.Errorf("the %s asked GitHub %d times which pull requests hold commits of %s, want none: no check of %s reads %s", path, got, repo, rig.issue, closeOlder)
							}
							if !mode.storeFails {
								if held := rig.served.commitPulls.Held(repo, closeOlder, rig.served.resultsNow()); held != delivery.CommitPullInFlight {
									t.Errorf("the discovery claim of %s = %s, want in flight", leader, held)
								}
							}
							closeUnstoredPredicate(t, rig.database, repo, closeOlder, rig.issue)
							if got := countRows(t, rig.database, `
								select count(*) from pull_request_heads where repo = $1 and number = $2 and state = 'open'
							`, repo, number); got != 1 {
								t.Errorf("storage holds %d open rows of %s#%d, want the discovery the close ignores to leave it open", got, repo, number)
							}
						}
					}
					return rig
				},
			})
		}
	}
	return cases
}

func closeUnusedLinkedBasisRig(t *testing.T, _ closePath) closeRig {
	const (
		integration = "integration/work"
		side        = "8181818181818181818181818181818181818181"
		landingHead = "8282828282828282828282828282828282828282"
		otherHead   = "8383838383838383838383838383838383838383"
		passed      = "8484848484848484848484848484848484848484"
		otherMerge  = "8686868686868686868686868686868686868686"
		linkedMerge = "8787878787878787878787878787878787878787"
		linkedURL   = "https://github.com/acme/tools/pull/71"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true},
		closeBehind([2]string{"main", passed}, [2]string{landingHead, side}))
	rig.open(t, "A proposed link adds a linked basis no result rests on", ciCheckBlock("k9", `when="default_branch"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
	closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
	writeKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, passed)
	writeKnownBranchLanding(t, rig.database, 6, integration, "main", otherHead, otherMerge)
	writeKnownMergeOnBase(t, rig.database, closeTools, 71, linkedMerge, "", "main", linkedMerge)
	seedExec(t, rig.database, "the linked merge is read through the issue's repository, so it adds no head", `
		update pull_request_heads set read_via = $1 where repo = $2 and number = 71
	`, closeCheckRepo, closeTools)
	branchRows := func() int64 {
		return countRows(t, rig.database, `
			select count(*) from branch_commits where repo = lower($1) and branch = 'main' and sha = $2
		`, closeCheckRepo, passed)
	}
	if got := branchRows(); got != 0 {
		t.Fatalf("storage holds %d answers of whether %s is on main before the request, want none", got, passed)
	}
	rig.fields = map[string]any{"external_links": []map[string]string{{"url": linkedURL}}}
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if path == closeByPatch {
			if got := countRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1 and url = $2`, rig.issue, linkedURL); got != 1 {
				t.Errorf("the close stored %d copies of %s, want one", got, linkedURL)
			}
			return
		}
		if path != closeByDryRun {
			return
		}
		if got := branchRows(); got != 0 {
			t.Errorf("the dry run stored %d answers of whether %s is on main, want the read to hold it in memory", got, passed)
		}
	}
	return rig
}

func closeSoleMergeTimeRig(t *testing.T, _ closePath) closeRig {
	rig, fake := closeDiscoveryRig(t, closeCheckRepo)
	rig.open(t, "A held answer carries the merge time of the only merged pull request", ciCheckBlock("k1", ciCheckOrdinary))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, closeMergedHead, rig.issue, "main", closeMerge)
	seedExec(t, rig.database, "storage holds no time of the only merge, and the read may lay its answer on it", `
		update pull_request_heads set merged_at = null, event_at = null where repo = $1 and number = 10
	`, closeCheckRepo)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", closeMergedHead)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
	fake.answers(closeAnswerAt(closeOlder, closeMergedPull(closeCheckRepo, 10, rig.issue+" the work", "legion/work",
		closeMergedHead, closeMerge, "2026-11-20T12:00:00Z")))
	rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, closeOlder, 10)
	rig.expectEvery(t, model.PassStandsYes)
	return rig
}

func closeParentPlacedFailRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead     = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		ownMerge    = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		linkedHead  = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
		linkedMerge = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	)
	p := closeParity(t, func(issue string) string {
		return strings.Replace(parityParentPull(91, closeParentHead, issue), `"state":"open"`, `"state":"closed"`, 1)
	}, map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", ownMerge}))
	closeCheckDocument(t, p.handler, p.issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
		ciCheckBlock("k2", ciCheckOrdinary+` when="after_merge" ci_repo="`+closeCheckRepo+`"`)+closeParentTrigger())
	writeKnownMergeOnBase(t, p.database, closeCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
	writeKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
	linkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
	seedExec(t, p.database, "the parent's open pull request is stored, credited through the fork", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
			attribution_rule, checked_at)
		values ($1, 91, $2, 'legion/fix', 'main', 'open', $3, $4, $5, now())
	`, parityParentRepo, closeParentHead, p.issue, closeCheckRepo, delivery.AttributionRuleVersion)
	p.record(t, "k1", "pass", p.discovered, "-")
	p.record(t, "k1", "pass", linkedHead, closeTools)
	p.record(t, "k2", "fail", ownMerge, parityParentRepo)
	p.record(t, "k2", "pass", ownMerge, closeCheckRepo)
	p.recordParentTrigger(t, ownHead)
	return p.arm(t, false, nil)
}

func closeLinkedBranchTurnsRig(storedHold bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead    = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
			ownMerge   = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
			toolsHead  = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
			toolsMerge = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
			shared     = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
		)
		answer := closeBehind()
		if !storedHold {
			answer = closeBehind([2]string{shared, toolsMerge})
		}
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true}, answer)
		rig.open(t, "A linked repository's branch takes a failed commit after the read", ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
		writeKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
		linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
		rig.record(t, "k1", "fail", shared, closeTools)
		rig.record(t, "k1", "pass", shared, closeCheckRepo)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", shared, true)
		closeHolds(t, rig.database, closeCheckRepo, shared, ownMerge, true)
		writeBranchAnswer(t, rig.database, closeTools, "main", shared, false)
		if storedHold {
			closeHolds(t, rig.database, closeTools, shared, toolsMerge, true)
		}
		rig.atFirstConfirmation(func() { writeBranchAnswer(t, rig.database, closeTools, "main", shared, true) })
		return rig
	}
}

func closeScopedRoutingRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead     = "da1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		ownMerge    = "da2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
		linkedHead  = "da3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
		linkedMerge = "da4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
		failed      = "da5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
	)
	p := closeParity(t, func(issue string) string { return parityParentPull(91, closeParentHead, issue) },
		map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", linkedMerge}))
	closeCheckDocument(t, p.handler, p.issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
		ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch" ci_repo="`+closeTools+`"`))
	writeKnownMergeOnBase(t, p.database, closeCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
	writeKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
	linkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
	p.record(t, "k1", "pass", p.discovered, "-")
	p.record(t, "k1", "pass", linkedHead, closeTools)
	p.record(t, "k2", "pass", linkedMerge, closeTools)
	p.record(t, "k1", "fail", failed, parityParentRepo)
	p.record(t, "k2", "fail", failed, parityParentRepo)
	leader := createOutcomeIssue(t, p.handler, "CLOSE", "Another issue of the fork reads the parent's pull request")
	closeCheckDocument(t, p.handler, leader, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckResult(t, p.handler, leader, "k1", "pass", p.discovered)
	p.armed.Store(true)
	p.finish = closeCheckArmOverlay(t, p.handler, p.database, p.served, false, leader, closeCheckRepo, p.discovered, 91)
	closeUnstoredPredicate(t, p.database, closeCheckRepo, p.discovered, p.issue)
	p.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	before := p.asked.Load()
	rig := p.closeRig
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if got := p.asked.Load() - before; got != 0 {
			t.Errorf("the %s asked GitHub %d times which pull requests hold %s, want none: no check of %s reads it", path, got, p.discovered, rig.issue)
		}
		if held := rig.served.commitPulls.Held(closeCheckRepo, p.discovered, rig.served.resultsNow()); held != delivery.CommitPullInFlight {
			t.Errorf("the discovery claim of %s = %s, want in flight", leader, held)
		}
		closeUnstoredPredicate(t, rig.database, closeCheckRepo, p.discovered, rig.issue)
		if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, parityParentRepo); got != 0 {
			t.Errorf("the held discovery stored %d rows of %s#91, want none", got, parityParentRepo)
		}
	}
	return rig
}

func closeRecordDeploy(t *testing.T, database *store.Store, commit string, at time.Time) {
	t.Helper()
	if _, created, err := delivery.RecordDeploy(t.Context(), database.Pool, events.NewBroker(), displaymodel.Deploy{
		Repo: closeCheckRepo, Program: "worker", Commit: commit, DeployedAt: at,
		Source: "route", RecordedBy: model.Actor{Kind: "user", ID: "alice"},
	}); err != nil || !created {
		t.Fatalf("record a deploy of the worker at %s: %v, created %t", commit, err, created)
	}
}

const closeLiveCheck = ciCheckOrdinary + ` when="after_merge" subject="production" program="worker"`

func closeLiveParentPlacementRig(storeFails bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead     = "db1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
			ownMerge    = "db2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
			linkedHead  = "db3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
			linkedMerge = "db4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
		)
		p := closeParity(t, func(issue string) string { return parityParentPull(91, closeParentHead, issue) },
			map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", ownMerge}))
		closeCheckDocument(t, p.handler, p.issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
			ciCheckBlock("k2", closeLiveCheck)+closeParentTrigger())
		writeKnownMergeOnBase(t, p.database, closeCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
		writeKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
		linkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
		closeRecordDeploy(t, p.database, ownMerge, time.Now().Add(-time.Hour))
		p.record(t, "k1", "pass", p.discovered, "-")
		p.record(t, "k1", "pass", linkedHead, closeTools)
		p.record(t, "k2", "pass", ownMerge, parityParentRepo)
		p.record(t, "k2", "pass", ownMerge, closeHidden)
		p.recordParentTrigger(t, ownHead)
		return p.arm(t, storeFails, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	}
}

func closeLiveUnseenBranchRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead    = "dc1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		ownMerge   = "dc2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
		toolsHead  = "dc3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c"
		toolsMerge = "dc4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c"
		deployed   = "dc5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true}, func(base, head string) (int, string) {
		if base == "main" && head == deployed {
			return http.StatusNotFound, ""
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "A linked result's branch is unseen", ciCheckBlock("k1", closeLiveCheck))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
	writeKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	closeRecordDeploy(t, rig.database, deployed, time.Now().Add(-time.Hour))
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", deployed, true)
	closeHolds(t, rig.database, closeCheckRepo, deployed, ownMerge, true)
	rig.record(t, "k1", "pass", deployed, "-")
	rig.record(t, "k1", "pass", deployed, closeTools)
	return rig
}

type closeRepositoryMove struct {
	armed  atomic.Bool
	move   func()
	back   func()
	stays  bool
	reaped atomic.Bool
}

type closeRepositoryMoveKey struct{}

func (m *closeRepositoryMove) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "issue_repo (own, resolved, too_deep)") || !m.armed.CompareAndSwap(true, false) {
		return ctx
	}
	m.move()
	return context.WithValue(ctx, closeRepositoryMoveKey{}, true)
}

func (m *closeRepositoryMove) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if moved, _ := ctx.Value(closeRepositoryMoveKey{}).(bool); moved && !m.stays {
		m.back()
		m.reaped.Store(true)
	}
}

func closeRepositoryMovesRig(stays bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			parentHead  = "dd1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
			parentMerge = "dd2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
			passed      = "dd3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
		)
		database := storetest.Open(t)
		moving := &closeRepositoryMove{stays: stays}
		options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true, closeGadgets: true, parityParentRepo: true},
			nil, "main", closeBehind())
		options.store, options.tracer = database, moving
		rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
		rig.open(t, "The issue's repository moves while the close reads", ciCheckBlock("k1", ciCheckOrdinary+` when="default_branch"`))
		seedExec(t, rig.database, "the issue's only merged pull request is its fork parent's, read through the issue's repository", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
				merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
			values ($1, 12, $2, 'legion/work', 'main', 'merged', $3, $4, $5, '2026-11-20T12:00:00Z', $6, now(), now())
		`, parityParentRepo, parentHead, rig.issue, closeCheckRepo, parentMerge, delivery.AttributionRuleVersion)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", passed)
		seedExec(t, rig.database, "the pass names no repository", `update check_results set commit_repo = null where commit_sha = $1`, passed)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", passed, false)
		writeBranchAnswer(t, rig.database, closeGadgets, "main", passed, true)
		moving.move = func() {
			seedExec(t, rig.database, "move the project's default repository", `update projects set default_repo = $1 where key = 'CLOSE'`, closeGadgets)
		}
		moving.back = func() {
			seedExec(t, rig.database, "move the project's default repository back", `update projects set default_repo = $1 where key = 'CLOSE'`, closeCheckRepo)
		}
		moving.armed.Store(true)
		return rig
	}
}

func closeHeldLinkProposedRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead   = "de1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		merge     = "de2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
		elsewhere = "de3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
		gadgetHd  = "de4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e"
		gadgetMrg = "de5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
		linkedURL = "https://github.com/acme/gadgets/pull/91"
	)
	rig, fake := closeDiscoveryRig(t, closeCheckRepo, closeGadgets)
	rig.open(t, "A held answer names the pull request the close would link",
		ciCheckBlock("k1", ciCheckOrdinary+` when="default_branch"`)+"\n"+ciCheckBlock("k2", ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`))
	other := issueInRepository(t, rig.handler, "GADGETS", closeGadgets, "Another issue owns the linked merge").Key
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, ownHead, rig.issue, "main", merge)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", merge, true)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merge)
	closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", ownHead)
	rig.record(t, "k2", "fail", elsewhere, closeGadgets)
	closeCheckDocument(t, rig.handler, other, ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckResult(t, rig.handler, other, "k1", "pass", elsewhere)
	fake.answers(func(repo, sha string) string {
		if repo != closeGadgets || sha != elsewhere {
			return "[]"
		}
		return closeMergedPull(repo, 91, other+" the work", "legion/y", gadgetHd, gadgetMrg, "2026-11-21T12:00:00Z")
	})
	forgetCommitPullReads(t, rig.served)
	rig.finish = closeCheckHoldDiscovery(t, rig.handler, rig.served, other, closeGadgets, elsewhere)
	closeUnstoredPredicate(t, rig.database, closeGadgets, elsewhere, rig.issue)
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if held := rig.served.commitPulls.Held(closeGadgets, elsewhere, rig.served.resultsNow()); held != delivery.CommitPullInFlight {
			t.Errorf("gadgets discovery claim = %s, want in flight", held)
		}
		closeUnstoredPredicate(t, rig.database, closeGadgets, elsewhere, rig.issue)
		if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, closeGadgets); got != 0 {
			t.Errorf("held discovery stored %d linked heads, want none", got)
		}
	}
	rig.fields = map[string]any{"external_links": []map[string]string{{"url": linkedURL}}}
	return rig
}

func closeLinkedHeldRig(t *testing.T, path closePath) closeRig {
	const (
		ownHead    = "e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7"
		ownMerge   = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
		toolsHead  = "e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9"
		toolsMerge = "eaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaea"
		shared     = "ebebebebebebebebebebebebebebebebebebebeb"
		discovered = "ecececececececececececececececececececec"
	)
	rig, fake := closeDiscoveryRig(t, closeCheckRepo, closeTools)
	rig.open(t, "A held answer merges a linked pull request in the request alone",
		ciCheckBlock("k0", ciCheckOrdinary)+"\n"+ciCheckBlock("k1", ciCheckOrdinary+` when="default_branch"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
	writeHead(t, rig.database, closeTools, 5, toolsHead, "open", "")
	seedExec(t, rig.database, "the read may lay its answer on the linked merge", `
		update pull_request_heads set event_at = null where repo = $1 and number = 5
	`, closeTools)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/5")
	rig.record(t, "k0", "pass", ownHead, closeCheckRepo)
	rig.record(t, "k0", "pass", toolsHead, closeTools)
	rig.record(t, "k0", "fail", discovered, closeTools)
	rig.record(t, "k1", "pass", shared, closeTools)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", shared, true)
	closeHolds(t, rig.database, closeCheckRepo, shared, ownMerge, true)
	writeBranchAnswer(t, rig.database, closeTools, "main", shared, true)
	closeHolds(t, rig.database, closeTools, shared, toolsMerge, true)
	fake.answers(closeAnswerAt(discovered, closeMergedPull(closeTools, 5, "Tools work", "legion/tools", toolsHead, toolsMerge, "2026-11-22T12:00:00Z")))
	forgetCommitPullReads(t, rig.served)
	rig.finish = closeCheckHoldDiscovery(t, rig.handler, rig.served, rig.issue, closeTools, discovered)
	rig.expectEvery(t, model.PassStandsYes)
	if path == closeByDryRun {
		rig.fields = map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/tools/pull/5"}}}
	}
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if held := rig.served.commitPulls.Held(closeTools, discovered, rig.served.resultsNow()); held != delivery.CommitPullInFlight {
			t.Errorf("linked discovery claim = %s, want in flight", held)
		}
		closeUnstoredPredicate(t, rig.database, closeTools, discovered, rig.issue)
		if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 5 and state = 'open'`, closeTools); got != 1 {
			t.Errorf("the held answer changed the stored linked pull request: %d open rows, want 1", got)
		}
	}
	return rig
}

func closeConsumedRefreshRig(when string, proposedRepository bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, path closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "8181818181818181818181818181818181818181"
			landingHead = "8282828282828282828282828282828282828282"
			otherHead   = "8383838383838383838383838383838383838383"
			passed      = "8484848484848484848484848484848484848484"
			restored    = "8585858585858585858585858585858585858585"
			otherMerge  = "8686868686868686868686868686868686868686"
		)
		github := &afterMergeGitHub{pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{}}
		github.setPull(5, afterMergePull("", 5, landingHead, integration, "main", passed, "2026-11-21T12:00:00Z"), 0)
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true},
			closeBehind([2]string{"main", passed}, [2]string{landingHead, side}),
			gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: github.pull},
			gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `[]`)
			}})
		rig.open(t, "Close confirms the landing read after its refresh", ciCheckBlock("k9", `when="`+when+`"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
		closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
		writeKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, "")
		writeKnownBranchLanding(t, rig.database, 6, integration, "main", otherHead, otherMerge)
		unreadLanding := func() {
			seedExec(t, rig.database, "leave the landing's merge unread in storage", `
				update pull_request_heads set merge_commit_sha = '', merged_at = null, attribution_rule = 0, event_at = null
				where repo = $1 and number = 5
			`, closeCheckRepo)
		}
		unreadLanding()
		if proposedRepository {
			rig.fields = map[string]any{"repo": closeCheckRepo}
		}
		var raced atomic.Bool
		rig.atFirstConfirmation(func() {
			var commit string
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select merge_commit_sha from pull_request_heads where repo = $1 and number = 5
			`, closeCheckRepo).Scan(&commit); err != nil {
				t.Error(err)
			} else if commit != passed || github.pullReadsOf(5) == 0 {
				t.Errorf("the %s's read left merge %q stored after %d detail reads, want %q from its own refresh", path, commit, github.pullReadsOf(5), passed)
			}
			unreadLanding()
			github.setPull(5, afterMergePull("", 5, landingHead, integration, "main", restored, "2026-11-21T12:00:00Z"), 0)
			raced.Store(true)
		})
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			switch {
			case proposedRepository && path == closeByStatusChange:
				return
			case path == closeByDryRun:
				var commit string
				var rule int
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select merge_commit_sha, attribution_rule from pull_request_heads where repo = $1 and number = 5
				`, closeCheckRepo).Scan(&commit, &rule); err != nil {
					t.Fatal(err)
				}
				if commit != "" || rule != 0 {
					t.Errorf("the dry run stored merge %q under rule %d for pull request 5, want it unread", commit, rule)
				}
				return
			}
			if !raced.Load() {
				t.Errorf("the %s confirmed no read: the landing never changed after its refresh", path)
			}
			if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
				t.Errorf("fresh comparison stands %+v, want no at the restored landing", stands)
			}
		}
		return rig
	}
}

type closeLandings struct {
	side, preSeed, older, noAncestry bool
	landings, cached                 int
}

func closeLandingCases(spec closeLandings, want map[closePath]closeWant) []closeCase {
	var cases []closeCase
	for _, when := range []string{checkWhenAfterMerge, checkWhenDefaultBranch} {
		cases = append(cases, closeCase{name: when, want: want, build: closeLandingRig(when, spec)})
	}
	return cases
}

func closeLandingRig(when string, spec closeLandings) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "1111111111111111111111111111111111111111"
			oldHead     = "2222222222222222222222222222222222222222"
			oldMerge    = "3333333333333333333333333333333333333333"
		)
		landingHead := func(n int) string { return fmt.Sprintf("8%039x", n) }
		landingMerge := func(n int) string { return fmt.Sprintf("9%039x", n) }
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, head string) (int, string) {
			if base == "main" && (head == oldMerge || strings.HasPrefix(head, "9")) || head == side && (base == oldHead || base == oldMerge) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		rig.open(t, "Close beside concurrent landings", ciCheckBlock("k9", `when="`+when+`"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
		writeKnownBranchLanding(t, rig.database, 5, integration, "main", oldHead, oldMerge)
		closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
		rig.expect(t, map[string]string{"k9": model.PassStandsYes})
		if spec.preSeed {
			for n := 1; n <= spec.landings; n++ {
				closeHolds(t, rig.database, closeCheckRepo, landingHead(n), side, false)
			}
		}
		from := integration
		if spec.side {
			from = "side/work"
		}
		var landings atomic.Int32
		rig.eachConfirmation(func(int) {
			if int(landings.Load()) >= spec.landings {
				return
			}
			n := int(landings.Add(1))
			writeKnownBranchLanding(t, rig.database, 100+n, from, "main", landingHead(n), landingMerge(n))
			statement := `update pull_request_heads set merged_at = merged_at + make_interval(hours => $3) where repo = $1 and number = $2`
			if spec.older {
				statement = `update pull_request_heads set merged_at = merged_at - make_interval(hours => $3) where repo = $1 and number = $2`
			}
			seedExec(t, rig.database, "move the landing's time of merge", statement, closeCheckRepo, 100+n, n)
		})
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if spec.landings > 0 && landings.Load() == 0 && path != closeByDryRun {
				t.Error("the close did not reach a concurrent landing")
			}
			for n := 1; n <= spec.cached && path != closeByDryRun; n++ {
				if got := countRows(t, rig.database, `
					select count(*) from commit_holds where repo = $1 and commit_sha = $2 and merge_sha = $3 and not holds
				`, closeCheckRepo, landingHead(n), side); got != 1 {
					t.Errorf("stored ancestry rows for landing %d = %d, want one", n, got)
				}
			}
			if spec.noAncestry {
				if got := countRows(t, rig.database, `
					select count(*) from commit_holds where repo = $1 and commit_sha = $2 and merge_sha = $3
				`, closeCheckRepo, landingHead(1), side); got != 0 {
					t.Errorf("ancestry rows stored for a landing needing none = %d, want none", got)
				}
			}
			if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != model.PassStandsYes {
				t.Errorf("fresh comparison stands %+v, want yes", stands)
			}
		}
		return rig
	}
}

func closeHeadExclusionCase(mode string, want map[closePath]closeWant) closeCase {
	return closeCase{name: mode, want: want, build: func(t *testing.T, _ closePath) closeRig {
		absent := strings.HasPrefix(mode, "absent_")
		storeFails := strings.HasSuffix(mode, "store_fails")
		rig, fake := closeDiscoveryRig(t, closeCheckRepo)
		rig.open(t, "Close needs a durable exclusion", ciCheckBlock("k1", ciCheckOrdinary))
		other := createOutcomeIssue(t, rig.handler, "CLOSE", "Another issue owns the discovered head")
		merged := closeCheckStoredMerge(t, rig.database, rig.issue)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", headCommit)
		state := "open"
		if mode == "unrelated_held_claim" {
			state = "closed"
		}
		if !absent {
			writeHead(t, rig.database, closeCheckRepo, 91, headCommit, state, "")
			seedExec(t, rig.database, "leave the stored head unresolved", `
				update pull_request_heads set attribution_complete = false, event_at = null where repo = $1 and number = 91
			`, closeCheckRepo)
		}
		fake.answers(func(repo, sha string) string {
			if mode == "absent_empty_answer" {
				return "[]"
			}
			return strings.Replace(openPullAt(91, other)(repo, sha), `"state":"open"`, `"state":"`+state+`"`, 1)
		})
		forgetCommitPullReads(t, rig.served)
		if storeFails {
			refuseHeadWrites(t, rig.database, 91)
		}
		if strings.HasSuffix(mode, "held_claim") {
			rig.finish = closeCheckHoldDiscovery(t, rig.handler, rig.served, rig.issue, closeCheckRepo, headCommit)
		}
		if !storeFails && mode != "held_claim" && mode != "absent_held_claim" {
			return rig
		}
		stored := parityStored(t, rig.database)
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if path == closeByDryRun {
				if got := parityStored(t, rig.database); got != stored {
					t.Errorf("the dry run changed storage:\n%s\nwant:\n%s", got, stored)
				}
				return
			}
			wantStored := int64(1)
			if absent {
				wantStored = 0
			}
			if got := countRows(t, rig.database, `
				select count(*) from pull_request_heads
				where repo = $1 and number = 91 and not attribution_complete and issue_key is null
			`, closeCheckRepo); got != wantStored {
				t.Errorf("stored unresolved heads = %d, want %d", got, wantStored)
			}
		}
		return rig
	}}
}

type closeHoldCause int

const (
	closeHeld closeHoldCause = iota
	closeStoreFails
)

type closeYHolds int

const (
	closeHoldsYes closeYHolds = iota
	closeHoldsNo
	closeHoldsUnstoredYes
	closeHoldsUnstoredNo
)

func closeOptionBRig(cause closeHoldCause, holds closeYHolds) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, path closePath) closeRig {
		const (
			older  = "0b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
			headY  = "0b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
			mergeY = "0b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
			headX  = "0b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
			mergeX = "0b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b"
			placed = "0b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b"
		)
		var issue string
		var armed atomic.Bool
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, head string) (int, string) {
			if base == placed && head == mergeY && holds == closeHoldsUnstoredYes {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}, closeRouteAnswer(&armed, older, func() string {
			return closeMergedPull(closeCheckRepo, 11, issue+" the work", "legion/work-2", headX, mergeX, "2026-11-21T12:00:00Z")
		}), closeCommitList)
		rig.open(t, "The live read follows a merge storage does not hold",
			ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`))
		issue = rig.issue
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, headY, rig.issue, "main", mergeY)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", older)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headY)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headX)
		closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", placed)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", placed, true)
		closeHolds(t, rig.database, closeCheckRepo, placed, mergeX, true)
		switch holds {
		case closeHoldsYes:
			closeHolds(t, rig.database, closeCheckRepo, placed, mergeY, true)
		case closeHoldsNo:
			closeHolds(t, rig.database, closeCheckRepo, placed, mergeY, false)
		}
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, cause == closeStoreFails, rig.issue, closeCheckRepo, older, 11)
		if holds == closeHoldsUnstoredYes || holds == closeHoldsUnstoredNo {
			rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
				want := int64(1)
				if path == closeByDryRun {
					want = 0
				}
				if got := countRows(t, rig.database, `
					select count(*) from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
				`, closeCheckRepo, placed, mergeY); got != want {
					t.Errorf("the %s stored %d answers of whether %s holds %s, want %d", path, got, placed, mergeY, want)
				}
			}
		}
		return rig
	}
}

func closeCIFillRig(conclusion string) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			headY = "0c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
			headX = "0c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
		)
		merged := fmt.Sprintf("%040d", 12)
		runs := newCheckRunsFake()
		runs.record = newListenerCIRig(t)
		runs.set(merged, completedRun(20, ciCheckRun, "success"))
		runs.set(headX, completedRun(21, ciCheckRun, "success"))
		runs.set(headY, completedRun(22, ciCheckRun, conclusion))
		var armed atomic.Bool
		var issue string
		options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind(),
			gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: runs.serve},
			closeRouteAnswer(&armed, headX, func() string { return openPullAt(13, issue)(closeCheckRepo, headX) }), closeCommitList)
		options.stagedCI, options.ciRecords = true, runs.record.reader
		rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
		rig.open(t, "A held answer moves the head CI is read at", ciCheckBlock("k0", ciCheckOrdinary)+"\n"+ciCheckBlock("k1", ciCheckKept))
		issue = rig.issue
		closeCheckStoredMerge(t, rig.database, rig.issue)
		writeHead(t, rig.database, closeCheckRepo, 13, headY, "open", rig.issue)
		seedExec(t, rig.database, "the read may lay its answer on the open pull request", `
			update pull_request_heads set event_at = null where repo = $1 and number = 13
		`, closeCheckRepo)
		closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", merged)
		closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", headY)
		closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", headX)
		runs.deliver(t, 13, headY)
		runs.deliver(t, 13, headX)
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, headX, 13)
		rig.expectEvery(t, model.PassStandsYes)
		return rig
	}
}

func closeParentDefaultBranchFillRig(yPasses bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead     = "0d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
			ownMerge    = "0d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
			linkedHead  = "0d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
			linkedMerge = "0d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
			parentPass  = "0d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
		)
		repos := map[string]bool{closeCheckRepo: true, closeTools: true, parityParentRepo: yPasses}
		p := closeParity(t, func(issue string) string { return parityParentPull(91, closeParentHead, issue) },
			repos, closeBehind([2]string{"main", ownMerge}))
		closeCheckDocument(t, p.handler, p.issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
			ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`)+closeParentTrigger())
		writeKnownMergeOnBase(t, p.database, closeCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
		writeKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
		linkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
		p.record(t, "k1", "pass", p.discovered, "-")
		p.record(t, "k1", "pass", linkedHead, closeTools)
		p.record(t, "k2", "pass", parentPass, parityParentRepo)
		p.recordParentTrigger(t, ownHead)
		if yPasses {
			p.record(t, "k2", "pass", ownMerge, "-")
			return p.arm(t, false, nil).readsRepositoryAtMostOnce(parityParentRepo)
		}
		p.record(t, "k2", "pass", ownMerge, parityParentRepo)
		return p.arm(t, false, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	}
}

func closeColdDefaultBranchRig(t *testing.T, _ closePath) closeRig {
	const head = "0e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind([2]string{"main", head}))
	rig.open(t, "A default-branch check the process has not read the repository of", ciCheckBlock("k9", `when="default_branch"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, head, rig.issue, "main", head)
	closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", head)
	return rig.readsRepositoryAtMostOnce(closeCheckRepo)
}

func closeLiveRefusesRig(t *testing.T, _ closePath) closeRig {
	rig, fake := closeDiscoveryRig(t, closeCheckRepo)
	rig.open(t, "A held answer opens a pull request at a failed commit", ciCheckBlock("k1", ciCheckOrdinary))
	merged := closeCheckStoredMerge(t, rig.database, rig.issue)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", headCommit)
	fake.answers(openPullAt(13, rig.issue))
	forgetCommitPullReads(t, rig.served)
	rig.finish = closeCheckHoldDiscovery(t, rig.handler, rig.served, rig.issue, closeCheckRepo, headCommit)
	return rig
}

func closeStoredMergePresenceRig(t *testing.T, _ closePath) closeRig {
	const (
		head   = "0f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
		merge  = "0f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
		placed = "0f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind())
	rig.open(t, "A stored own merge decides a default-branch check", ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, head, rig.issue, "main", merge)
	closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", placed)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", placed, true)
	closeHolds(t, rig.database, closeCheckRepo, placed, merge, true)
	return rig
}

func closeLinkedMergeLandsRig(t *testing.T, _ closePath) closeRig {
	const (
		parentHead  = "a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6"
		parentMerge = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
		toolsHead   = "a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8"
		toolsMerge  = "a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9"
		passed      = "abababababababababababababababababababab"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind())
	rig.open(t, "A linked merge lands while the close reads no merge", ciCheckBlock("k1", ciCheckOrdinary+` when="default_branch"`))
	seedExec(t, rig.database, "the issue's only merged pull request is its fork parent's, read through the issue's repository", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
			merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
		values ($1, 12, $2, 'legion/work', 'main', 'merged', $3, $4, $5, '2026-11-20T12:00:00Z', $6, now(), now())
	`, parityParentRepo, parentHead, rig.issue, closeCheckRepo, parentMerge, delivery.AttributionRuleVersion)
	writeHead(t, rig.database, closeTools, 71, toolsHead, "closed", "")
	seedExec(t, rig.database, "the linked pull request is read through the issue's repository", `
		update pull_request_heads set read_via = $1 where repo = $2 and number = 71
	`, closeCheckRepo, closeTools)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/71")
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", passed)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", passed, true)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	rig.atFirstConfirmation(func() {
		seedExec(t, rig.database, "merge the linked pull request while the close reads", `
			update pull_request_heads set state = 'merged', base_ref = 'main', merge_commit_sha = $1,
				merged_at = '2026-11-21T12:00:00Z', attribution_rule = $2
			where repo = $3 and number = 71
		`, toolsMerge, delivery.AttributionRuleVersion, closeTools)
	})
	return rig
}

func closeNoMergeCases() []closeCase {
	var cases []closeCase
	for _, row := range []struct{ name, state string }{{"no_pull_request", ""}, {"open_pull_request", "open"}, {"closed_unmerged_pull_request", "closed"}} {
		cases = append(cases, closeCase{name: row.name, want: onEveryPath(closeTaken), build: func(t *testing.T, _ closePath) closeRig {
			rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind())
			rig.open(t, "No merged pull request", ciCheckBlock("k1", ciCheckOrdinary))
			if row.state != "" {
				writePullRequestHeads(t, rig.database, pullRequestHead{repo: closeCheckRepo, number: 12, state: row.state, issue: rig.issue})
			}
			closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", fmt.Sprintf("%040d", 12))
			return rig
		}})
	}
	return cases
}

func closeStoredLinkedRig(t *testing.T, _ closePath) closeRig {
	const (
		toolsHead  = "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		toolsMerge = "1a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", toolsMerge}))
	rig.open(t, "A linked merge alone decides an after-merge check", ciCheckBlock("k9", ciCheckOrdinary+` when="after_merge"`))
	writeKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	rig.record(t, "k9", "pass", toolsMerge, closeTools)
	return rig
}

func closeLinkAddedRig(t *testing.T, path closePath) closeRig {
	const (
		ownHead   = "1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
		ownMerge  = "1b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
		openHead  = "1b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
		linkedURL = "https://github.com/acme/gadgets/pull/5"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "Another request links an open pull request a scoped check fails at", ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeGadgets+`"`))
	writeKnownMergeOnBase(t, rig.database, closeGadgets, 4, ownHead, rig.issue, "main", ownMerge)
	writeHead(t, rig.database, closeGadgets, 5, openHead, "open", "")
	rig.record(t, "k1", "pass", ownHead, closeGadgets)
	rig.record(t, "k1", "fail", openHead, closeGadgets)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	if path == closeByDryRun {
		return rig
	}
	if got := countRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1`, rig.issue); got != 0 {
		t.Fatalf("the issue links %d pull requests before the close, want none", got)
	}
	var once sync.Once
	issue := rig.issue
	rig.beforeEachClose(func() {
		once.Do(func() {
			seedExec(t, rig.database, "another request links the open gadgets pull request", `
				insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
			`, issue, linkedURL)
		})
	})
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k1").PassStands; stands.Answer != "no" {
			t.Errorf("fresh comparison after the link stands %+v, want no at the linked open head", stands)
		}
	}
	return rig
}

func closeLinkedMergeWithoutHeadRig(t *testing.T, path closePath) closeRig {
	const (
		parentHead  = "1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
		parentMerge = "1b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
		gadgetHead  = "1b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
		gadgetMerge = "1b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
		passed      = "1b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b"
		linkedURL   = "https://github.com/acme/gadgets/pull/5"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "Another request links a merge that ends a check", ciCheckBlock("k1", ciCheckOrdinary+` when="default_branch" ci_repo="`+closeGadgets+`"`))
	seedExec(t, rig.database, "the issue's only merged pull request is its fork parent's, read through the issue's repository", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
			merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
		values ($1, 12, $2, 'legion/work', 'main', 'merged', $3, $4, $5, '2026-11-20T12:00:00Z', $6, now(), now())
	`, parityParentRepo, parentHead, rig.issue, closeCheckRepo, parentMerge, delivery.AttributionRuleVersion)
	writeKnownMergeOnBase(t, rig.database, closeGadgets, 5, gadgetHead, "", "main", gadgetMerge)
	seedExec(t, rig.database, "the gadgets merge is read through the issue's repository", `
		update pull_request_heads set read_via = $1 where repo = $2 and number = 5
	`, closeCheckRepo, closeGadgets)
	rig.record(t, "k1", "pass", passed, closeGadgets)
	writeBranchAnswer(t, rig.database, closeGadgets, "main", passed, true)
	closeHolds(t, rig.database, closeGadgets, passed, gadgetMerge, false)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	if path == closeByDryRun {
		return rig
	}
	headsOf := func(t *testing.T) []delivery.AttributedHead {
		t.Helper()
		heads, err := rig.served.deps.Attributor.HeadsAttributedTo(t.Context(), rig.database.Pool, rig.issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return heads
	}
	before := len(headsOf(t))
	var once sync.Once
	issue := rig.issue
	rig.beforeEachClose(func() {
		once.Do(func() {
			seedExec(t, rig.database, "another request links the gadgets merge", `
				insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
			`, issue, linkedURL)
		})
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		after := headsOf(t)
		if len(after) != before || slices.ContainsFunc(after, func(head delivery.AttributedHead) bool { return head.LinkedRepo != "" }) {
			t.Errorf("after the %s the issue holds heads %+v, want the %d it held before the link and none linked", path, after, before)
		}
		if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k1").PassStands; stands.Answer != "no" {
			t.Errorf("fresh comparison after the link stands %+v, want no at the linked merge", stands)
		}
	}
	return rig
}

func closeAbsentLinkRig(t *testing.T, _ closePath) closeRig {
	const (
		head  = "1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		merge = "1c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "A linked pull request storage does not hold", ciCheckBlock("k1", ciCheckOrdinary+` when="default_branch"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, head, rig.issue, "main", merge)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", merge, true)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/gadgets/pull/91")
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merge)
	return rig
}

func closeOwnChildParentRig(t *testing.T, _ closePath) closeRig {
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind())
	rig.issue = issueInRepository(t, rig.handler, "CLOSE", closeCheckRepo, "Preview a close under the issue's own child").Key
	childAnswer := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CLOSE", "title": "The issue's child", "parent": rig.issue}, "alice")
	requireTaken(t, "create the issue's child", childAnswer, http.StatusCreated)
	child := decodeBody[model.Issue](t, childAnswer).Key
	requireTaken(t, "close the child", closeCheckPatch(t, rig.handler, child, "done"), http.StatusOK)
	closeCheckDocument(t, rig.handler, rig.issue, ciCheckBlock("k1", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, rig.database, rig.issue)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", head)
	rig.fields = map[string]any{"parent": child}
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if got := countRows(t, rig.database, `
			select count(*) from issues where key = $1 and parent_key is null and closed_at is null
		`, rig.issue); got != 1 {
			t.Error("the request changed the issue's parent or closed it")
		}
	}
	return rig
}

func closeLiveDeployRig(changed bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			head     = "1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
			merge    = "1d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
			deployed = "1d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
			newer    = "1d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
		)
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind())
		rig.open(t, "A live check reads the current deploy", ciCheckBlock("k1", closeLiveCheck))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, head, rig.issue, "main", merge)
		closeRecordDeploy(t, rig.database, deployed, time.Now().Add(-time.Hour))
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", deployed, true)
		closeHolds(t, rig.database, closeCheckRepo, deployed, merge, true)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", deployed)
		if changed {
			rig.atFirstConfirmation(func() { closeRecordDeploy(t, rig.database, newer, time.Now()) })
		}
		return rig
	}
}

func closeUnorderedHeldRig(t *testing.T, _ closePath) closeRig {
	const (
		headY  = "1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		mergeY = "1e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
		headX  = "1e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
		mergeX = "1e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e"
	)
	rig, fake := closeDiscoveryRig(t, closeCheckRepo)
	rig.open(t, "A held answer carries the time that orders two merges", ciCheckBlock("k1", ciCheckOrdinary))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, headY, rig.issue, "main", mergeY)
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 11, headX, rig.issue, "main", mergeX)
	seedExec(t, rig.database, "storage holds no time of the second merge, under the current rule", `
		update pull_request_heads set merged_at = null, event_at = null where repo = $1 and number = 11
	`, closeCheckRepo)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headX)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
	fake.answers(closeAnswerAt(closeOlder, closeMergedPull(closeCheckRepo, 11, rig.issue+" the work", "legion/work", headX, mergeX, "2026-11-21T12:00:00Z")))
	rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, closeOlder, 11)
	return rig
}

func closeMergeTimeMovesRig(passes bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			headOld = "1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
			headNew = "1f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
		)
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind())
		rig.open(t, "Another writer stores the time that makes a merge the newest", ciCheckBlock("k1", ciCheckOrdinary))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, headOld, rig.issue, "main", headOld)
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 11, headNew, rig.issue, "main", headNew)
		seedExec(t, rig.database, "the second merge is older at first", `
			update pull_request_heads set merged_at = merged_at - interval '1 day' where repo = $1 and number = 11
		`, closeCheckRepo)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headOld)
		verdict := "fail"
		if passes {
			verdict = "pass"
		}
		closeCheckResult(t, rig.handler, rig.issue, "k1", verdict, headNew)
		rig.atFirstConfirmation(func() {
			seedExec(t, rig.database, "another writer stores the second merge's later time", `
				update pull_request_heads set merged_at = merged_at + interval '2 days' where repo = $1 and number = 11
			`, closeCheckRepo)
		})
		return rig
	}
}

func closeHeldLandingRig(storedPasses bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "2a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
			landingHead = "2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
			passed      = "2a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
			newHead     = "2a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
			newMerge    = "2a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
		)
		answer := fmt.Sprintf(`[{"number":6,"title":"An integration landing","body":"","html_url":"https://github.com/%s/pull/6",
			"state":"closed","merged":true,"merged_at":"2026-11-22T12:00:00Z","merge_commit_sha":%q,"updated_at":"2026-11-22T12:00:00Z",
			"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
			closeCheckRepo, newMerge, integration, newHead, closeCheckRepo, closeCheckRepo)
		var armed atomic.Bool
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true},
			closeBehind([2]string{newHead, side}, [2]string{landingHead, side}, [2]string{"main", newMerge}, [2]string{"main", passed}),
			closeRouteAnswer(&armed, closeOlder, func() string { return answer }), closeCommitList)
		rig.open(t, "A held answer seeds a newer landing", ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k9", `when="after_merge"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
		writeKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, passed)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", side)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
		closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", newMerge)
		if storedPasses {
			closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
			writeBranchAnswer(t, rig.database, closeCheckRepo, "main", passed, true)
		}
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, closeOlder, 6)
		return rig
	}
}

func closeStoredCIRig(t *testing.T, _ closePath) closeRig {
	runs := newCheckRunsFake()
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind(),
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: runs.serve})
	options.stagedCI = true
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "A CI check passes at the stored head", ciCheckBlock("k1", ciCheckKept))
	head := closeCheckStoredMerge(t, rig.database, rig.issue)
	runs.set(head, completedRun(12, ciCheckRun, "success"))
	return rig
}

func closeCIRefusalRig(otherRunFails bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		unreadHead, otherHead := fmt.Sprintf("%040d", 13), fmt.Sprintf("%040d", 14)
		unread, other := newCheckRunsFake(), newCheckRunsFake()
		unread.failWith(http.StatusBadGateway)
		var records *listenerCIRig
		if otherRunFails {
			failed := completedRun(14, ciCheckRun, "failure")
			other.set(otherHead, failed)
			records = newListenerCIRig(t)
			deliverListenerCIRuns(t, records, closeCheckRepo, 14, otherHead, []map[string]any{failed})
		} else {
			other.failWith(http.StatusBadGateway)
		}
		options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind(),
			gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: func(w http.ResponseWriter, r *http.Request) {
				switch r.PathValue("sha") {
				case unreadHead:
					unread.serve(w, r)
				case otherHead:
					other.serve(w, r)
				default:
					http.NotFound(w, r)
				}
			}})
		options.stagedCI = true
		if records != nil {
			options.ciRecords = records.reader
		}
		rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
		rig.open(t, "A CI check whose unpassed heads give it no common reason", ciCheckBlock("k1", ciCheckKept))
		closeCheckStoredMerge(t, rig.database, rig.issue)
		writePullRequestHeads(t, rig.database,
			pullRequestHead{repo: closeCheckRepo, number: 13, state: "open", issue: rig.issue},
			pullRequestHead{repo: closeCheckRepo, number: 14, state: "open", issue: rig.issue},
		)
		otherAnswer, otherReason := "unknown", model.PassStandsReasonReadFailed
		if otherRunFails {
			otherAnswer, otherReason = "no", "fail"
		}
		stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k1").PassStands
		if stands.Answer != otherAnswer || stands.Reason != "" || len(stands.Subjects) != 2 {
			t.Fatalf("before the close k1 stands %+v, want %s with two subjects and no aggregate reason", stands, otherAnswer)
		}
		for _, want := range []struct{ head, answer, reason string }{
			{unreadHead, "unknown", model.PassStandsReasonReadFailed},
			{otherHead, otherAnswer, otherReason},
		} {
			if !slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
				return subject.Basis.Commit == want.head && subject.Answer == want.answer && subject.Reason == want.reason
			}) {
				t.Fatalf("before the close k1's subjects %+v do not include %s (%s, %s)", stands.Subjects, want.head, want.answer, want.reason)
			}
		}
		if otherRunFails {
			rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
				if message := decodeBody[refusalAnswer](t, answer).Error; strings.Contains(message, "k1 (no,") {
					t.Errorf("the %s's refusal %q gives k1 a reason its two subjects do not share", path, message)
				}
			}
		}
		return rig
	}
}

const closeEveryWindow = math.MaxInt

func closeExcludedHeadRig(changedWindows int) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		rig, fake := closeDiscoveryRig(t, closeCheckRepo)
		rig.open(t, "Excluded head changes during close", ciCheckBlock("k1", ciCheckOrdinary))
		other := createOutcomeIssue(t, rig.handler, "CLOSE", "Another issue owns the head")
		merged := closeCheckStoredMerge(t, rig.database, rig.issue)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", headCommit)
		writeHead(t, rig.database, closeCheckRepo, 91, headCommit, "open", "")
		fake.answers(openPullAt(91, other))
		forgetCommitPullReads(t, rig.served)
		if changedWindows > 0 {
			rig.aroundEachConfirmation(func(n int) func() {
				if n > changedWindows {
					return nil
				}
				var issue *string
				var complete bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select issue_key, attribution_complete from pull_request_heads where repo = $1 and number = 91
				`, closeCheckRepo).Scan(&issue, &complete); err != nil {
					t.Errorf("read the excluded head before it turns unresolved: %v", err)
					return nil
				}
				seedExec(t, rig.database, "the excluded head turns unresolved", `
					update pull_request_heads set attribution_complete = false, issue_key = null where repo = $1 and number = 91
				`, closeCheckRepo)
				return func() {
					seedExec(t, rig.database, "the excluded head is resolved again before the next attempt reads", `
						update pull_request_heads set attribution_complete = $1, issue_key = $2 where repo = $3 and number = 91
					`, complete, issue, closeCheckRepo)
				}
			})
		}
		return rig
	}
}

func closeRequiredLandingRig(when string) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "1111111111111111111111111111111111111111"
			oldHead     = "2222222222222222222222222222222222222222"
			oldMerge    = "3333333333333333333333333333333333333333"
			newHead     = "4444444444444444444444444444444444444444"
			newMerge    = "5555555555555555555555555555555555555555"
		)
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind(
			[2]string{"main", oldMerge}, [2]string{"main", newMerge}, [2]string{oldHead, side}, [2]string{oldMerge, side}, [2]string{newHead, side}))
		rig.open(t, "Close follows the selected landing", ciCheckBlock("k9", `when="`+when+`"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
		writeKnownBranchLanding(t, rig.database, 5, integration, "main", oldHead, oldMerge)
		closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
		rig.expect(t, map[string]string{"k9": model.PassStandsYes})
		rig.atFirstConfirmation(func() {
			writeKnownBranchLanding(t, rig.database, 101, integration, "main", newHead, newMerge)
			seedExec(t, rig.database, "the new landing merged last", `
				update pull_request_heads set merged_at = merged_at + interval '1 hour' where repo = $1 and number = 101
			`, closeCheckRepo)
		})
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if path == closeByDryRun {
				return
			}
			if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
				t.Errorf("fresh comparison stands %+v, want no after the required landing", stands)
			}
		}
		return rig
	}
}

func closeReadViaSelectionCases() []closeCase {
	var cases []closeCase
	for _, when := range []string{"after_merge", "default_branch"} {
		for _, changed := range []bool{false, true} {
			want := onEveryPath(closeTaken.atOnce())
			if changed {
				want = byPath(closeNotPassing("k9 (no, no_result)"), closeNotPassing("k9 (no, no_result)"), closeTaken)
			}
			cases = append(cases, closeCase{name: fmt.Sprintf("%s/changed=%t", when, changed), want: want, build: func(t *testing.T, _ closePath) closeRig {
				const (
					oldMerge = "6666666666666666666666666666666666666666"
					newMerge = "7777777777777777777777777777777777777777"
				)
				rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", oldMerge}, [2]string{"main", newMerge}))
				rig.issue = issueInRepository(t, rig.handler, "CLOSE", closeCheckRepo, "Linked merge selection changes during close").Key
				closeCheckStoredMerge(t, rig.database, rig.issue)
				linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/tools/pull/71")
				closeCheckDocument(t, rig.handler, rig.issue, ciCheckBlock("k9", `when="`+when+`" ci_repo="`+closeTools+`"`))
				writeKnownMergeOnBase(t, rig.database, closeTools, 70, oldMerge, "", "main", oldMerge)
				writeHead(t, rig.database, closeTools, 71, newMerge, "closed", "")
				seedExec(t, rig.database, "the second linked pull request is read through the issue's repository", `
					update pull_request_heads set read_via = $1 where repo = $2 and number = 71
				`, closeCheckRepo, closeTools)
				closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
				rig.expect(t, map[string]string{"k9": model.PassStandsYes})
				if changed {
					rig.atFirstConfirmation(func() {
						seedExec(t, rig.database, "the read-via pull request merges while the close reads", `
							update pull_request_heads set state = 'merged', base_ref = 'main', merge_commit_sha = $1,
								merged_at = '2026-11-21T12:00:00Z', attribution_rule = (
									select attribution_rule from pull_request_heads where repo = $2 and number = 70
								)
							where repo = $2 and number = 71
						`, newMerge, closeTools)
					})
					rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
						if path == closeByDryRun {
							return
						}
						if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
							t.Errorf("fresh comparison stands %+v, want no at the newer read_via merge", stands)
						}
					}
				}
				return rig
			}})
		}
	}
	return cases
}

func closeChangedBranchRig(t *testing.T, _ closePath) closeRig {
	const (
		merge      = "1111111111111111111111111111111111111111"
		descendant = "2222222222222222222222222222222222222222"
		later      = "3333333333333333333333333333333333333333"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, head string) (int, string) {
		if ((base == descendant || base == later) && head == merge) || (base == "main" && (head == merge || head == descendant)) {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "Close using stored branch membership", ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, merge, rig.issue, "main", merge)
	recordAfterMerge(t, rig.handler, rig.issue, "k9", "tester", "pass", descendant)
	recordAfterMerge(t, rig.handler, rig.issue, "k9", "tester", "fail", later)
	rig.expect(t, map[string]string{"k9": model.PassStandsYes})
	rig.atFirstConfirmation(func() {
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", later, true)
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if path == closeByDryRun {
			return
		}
		if stands := checkOf(t, readResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
			t.Errorf("after main advanced the check stands %+v, want no", stands)
		}
	}
	return rig
}

func closeLearnedBranchRig(t *testing.T, _ closePath) closeRig {
	const (
		merge      = "1111111111111111111111111111111111111111"
		descendant = "2222222222222222222222222222222222222222"
	)
	var branchReads atomic.Int32
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, head string) (int, string) {
		if base == "main" && head == descendant {
			branchReads.Add(1)
			return http.StatusOK, "behind"
		}
		if base == descendant && head == merge {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "Close can learn that the branch carries a pass", ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, merge, rig.issue, "main", merge)
	recordAfterMerge(t, rig.handler, rig.issue, "k9", "tester", "pass", descendant)
	seedExec(t, rig.database, "forget the branch answer the record learned", `
		delete from branch_commits where repo = $1 and branch = 'main' and sha = $2
	`, closeCheckRepo, descendant)
	before := branchReads.Load()
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if got := branchReads.Load() - before; got != 1 {
			t.Errorf("the %s read the branch membership %d times, want once", path, got)
		}
		want := int64(1)
		if path == closeByDryRun {
			want = 0
		}
		if got := countRows(t, rig.database, `
			select count(*) from branch_commits where repo = $1 and branch = 'main' and sha = $2 and on_branch
		`, closeCheckRepo, descendant); got != want {
			t.Errorf("the %s stored %d branch answers, want %d", path, got, want)
		}
	}
	return rig
}

func closeUnstoredAncestryRig(when string) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
			landingHead = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
			landed      = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
		)
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind([2]string{"main", landed}, [2]string{landingHead, side}))
		rig.open(t, "A landing whose ancestry the read learns but cannot store", ciCheckBlock("k9", `when="`+when+`"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
		writeKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, landed)
		closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", landed)
		closeCheckRefuseWrites(t, rig.database, "commit_holds", "true")
		rig.expect(t, map[string]string{"k9": model.PassStandsYes})
		rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
			if got := countRows(t, rig.database, `select count(*) from commit_holds`); got != 0 {
				t.Errorf("storage holds %d ancestry rows, want none", got)
			}
		}
		return rig
	}
}

func closeUnusedRequestFactRig(storeFails, storedPass bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			head  = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
			merge = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
			older = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		)
		var compares atomic.Int32
		behind := closeBehind([2]string{"main", merge}, [2]string{"main", older})
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, compared string) (int, string) {
			if base == "main" && compared == older {
				compares.Add(1)
			}
			return behind(base, compared)
		})
		rig.open(t, "An older pass learns its branch only in the request", ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, head, rig.issue, "main", merge)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", merge, true)
		closeHolds(t, rig.database, closeCheckRepo, older, merge, true)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", older)
		if storedPass {
			closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merge)
		}
		if storeFails {
			closeCheckRefuseWrites(t, rig.database, "branch_commits", "new.sha = '"+older+"'")
		}
		rig.expect(t, map[string]string{"k1": model.PassStandsYes})
		if !storeFails {
			seedExec(t, rig.database, "forget the branch answer the read stored", `
				delete from branch_commits where repo = $1 and branch = 'main' and sha = $2
			`, closeCheckRepo, older)
		}
		if got := countRows(t, rig.database, `select count(*) from branch_commits where sha = $1`, older); got != 0 {
			t.Fatalf("storage holds %d branch answers for the older pass, want none", got)
		}
		before := compares.Load()
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if got := compares.Load() - before; got != 1 {
				t.Errorf("the %s compared main with %s %d times, want once", path, older, got)
			}
			want := int64(0)
			if !storeFails && path != closeByDryRun {
				want = 1
			}
			if got := countRows(t, rig.database, `
				select count(*) from branch_commits where repo = $1 and branch = 'main' and sha = $2 and on_branch
			`, closeCheckRepo, older); got != want {
				t.Errorf("the %s stored %d branch answers for the older pass, want %d", path, got, want)
			}
		}
		return rig
	}
}

func closeInputsMoveRig(t *testing.T, path closePath) closeRig {
	rig, fake := closeDiscoveryRig(t, closeCheckRepo)
	rig.open(t, "Replayed close with moving inputs", ciCheckBlock("k1", ciCheckOrdinary))
	closeCheckStoredMerge(t, rig.database, rig.issue)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headCommit)
	fake.answers(openPullAt(91, rig.issue))
	forgetCommitPullReads(t, rig.served)
	if path == closeByDryRun {
		return rig
	}
	var attempts atomic.Int32
	handler, issue := rig.handler, rig.issue
	if path == closeByPatch {
		rig.beforeEachClose(func() {
			attempts.Add(1)
			closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
		})
		rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
			if got := attempts.Load(); got != 3 {
				t.Errorf("the close made %d attempts with changing inputs, want 3", got)
			}
		}
		return rig
	}
	for range closeCheckAttempts + 1 {
		closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
	}
	rig.eachConfirmation(func(int) {
		attempts.Add(1)
		seedExec(t, rig.database, "another request retracts one of the passes", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
			from check_results
			where issue_key = $1 and id not in (select result_id from check_result_retractions)
				and id <> (select id from check_results where issue_key = $1 order by created_at desc, id desc limit 1)
			order by created_at, id
			limit 1
		`, issue)
	})
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if got := attempts.Load(); got < closeCheckAttempts {
			t.Errorf("the close confirmed %d reads with changing inputs, want at least %d", got, closeCheckAttempts)
		}
	}
	return rig
}
