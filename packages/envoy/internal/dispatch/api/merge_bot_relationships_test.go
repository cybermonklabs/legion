package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAMergeBotAnswerListsNoHiddenPullRequest(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	createTestProject(t, handler, "OPEN")
	seedExec(t, database, "a visible project that holds the repository", `update projects set default_repo='acme/widgets' where key='OPEN'`)
	seedExec(t, database, "private member snapshot", `update projects set owner='alice', visibility='private' where key='PRIV'`)
	seedMember(t, database, deps, "limited-aggregates@example.com", "restricted", "PRIV")
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-member-head", "PRIV-7007")
	seedRelationshipHead(t, database, "acme/widgets", 7010, "hidden-left-head", "PRIV-7010")
	seedReadPullRequest(t, database, "acme/widgets", 8, "visible-member-head")
	seedReadPullRequest(t, database, "acme/widgets", 9, "visible-left-head")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	group := mergebot.Group{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(time.Hour),
		Judgement: storetest.Judgement(t, database.Pool, day.Add(time.Hour)),
		BaseSHA:   "base", Size: 4, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{
			{Number: 7007, Head: "hidden-member-head", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7007", Project: "PRIV"}},
			{Number: 8, Head: "visible-member-head", Rank: mergewindow.DeliveryRank{Known: true, Unread: "waiting on dispatch://PRIV-7007/spec"}},
		},
		LeftOut: []mergebot.LeftOut{
			{Number: 7010, Head: "hidden-left-head", Check: "hidden-check-title", Reason: mergebot.LeftOutCheckNotPassed,
				Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7010", Project: "PRIV"}},
			{Number: 9, Head: "visible-left-head", Check: "visible check citing PRIV-7010", Behind: 7007, Reason: mergebot.LeftOutCheckNotPassed,
				Rank: mergewindow.DeliveryRank{Known: true}},
		},
	}
	readable := mergebot.Group{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(2 * time.Hour),
		Judgement: storetest.Judgement(t, database.Pool, day.Add(2*time.Hour)),
		BaseSHA:   "base", Size: 2, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{
			{Number: 8, Head: "visible-member-head", Rank: mergewindow.DeliveryRank{Known: true, Unread: "waiting on dispatch://PRIV-7007/spec"}},
		},
		LeftOut: []mergebot.LeftOut{
			{Number: 9, Head: "visible-left-head", Check: "visible check citing PRIV-7010", Reason: mergebot.LeftOutCheckNotPassed,
				Rank: mergewindow.DeliveryRank{Known: true}},
		},
	}
	for _, snapshot := range []mergebot.Group{group, readable} {
		if recorded, err := mergebotstore.New(database.Pool).RecordGroup(t.Context(), snapshot); err != nil || !recorded {
			t.Fatalf("record snapshot: %t, %v", recorded, err)
		}
	}
	mounted := httptest.NewServer(handler)
	t.Cleanup(mounted.Close)
	read := func(login, query string, status int) []byte {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, mounted.URL+"/api/v2/merge-bot/groups?"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", login)
		response, err := mounted.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != status {
			t.Fatalf("read as %s: %d %s; want %d", login, response.StatusCode, body, status)
		}
		return body
	}
	const query = "repo=acme/widgets&day=2026-12-07"
	body := read("bob", query, http.StatusOK)
	for _, hidden := range []string{"7007", "7010", "hidden-member-head", "hidden-left-head", "hidden-check-title", "PRIV"} {
		if strings.Contains(string(body), hidden) {
			t.Errorf("hidden pull request identity %q in mounted answer: %s", hidden, body)
		}
	}
	var answer mergeBotGroupsV2
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Groups) != 1 || answer.Groups[0].Size != 2 || len(answer.Groups[0].Members) != 1 || answer.Groups[0].Members[0].Number != 8 ||
		len(answer.Groups[0].LeftOut) != 1 || answer.Groups[0].LeftOut[0].Number != 9 {
		t.Fatalf("an outsider reads the batch of readable pull requests alone, whole: %s", body)
	}
	if body := read("alice", query, http.StatusOK); !strings.Contains(string(body), "7007") || !strings.Contains(string(body), "hidden-check-title") || !strings.Contains(string(body), "PRIV-7010") {
		t.Fatalf("authorized reader lost snapshot members or nested text: %s", body)
	}
	read("bob", "repo=acme/widgets&day=not-a-day", http.StatusBadRequest)
	for _, path := range []string{
		"/api/v2/merge-bot/groups",
		"/api/v2/merge-bot/journal",
		"/api/v2/merge-bot/shadow",
		"/api/v2/merge-bot/staging",
		"/api/v2/merge-bot/tree-checks",
		"/api/v2/merge-window/labels",
		"/api/v2/merge-window/decisions",
		"/api/v1/merge-window/repos/acme/widgets/tail",
	} {
		t.Run("limited member "+path, func(t *testing.T) {
			target := path
			if !strings.HasSuffix(path, "/tail") {
				target += "?" + query
			}
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "limited-aggregates@example.com")
			assertRankRouteRefusal(t, response, http.StatusForbidden, "RESTRICTED_MEMBER")
		})
	}
}

// Every input of the delivery row is set and names nothing, so the pull request counts as read and claims no issue.
func seedReadPullRequest(t *testing.T, database *store.Store, repo string, number int, head string) {
	t.Helper()
	seedExec(t, database, "the head of a pull request read whole", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, url, state, merged_at,
			attribution_source, commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version)
		values ($1::text, $2::integer, $3::text, 'work', 'main', 'https://github.com/' || $1::text || '/pull/' || ($2::integer)::text, 'merged', now(),
			'none', $3::text, 'main', '{}', '{}', $4)`, repo, number, head, attributiontext.Version)
	seedExec(t, database, "its delivery row", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, attribution_head_repo,
			attribution_title_keys, attribution_title_only_keys, attribution_body_trailer_keys, attribution_commit_keys, attribution_commit_trailer_keys,
			attribution_branch_keys, attribution_cited_issues)
		values ($1::text, $2::integer, 'Merged', 'https://github.com/' || $1::text || '/pull/' || ($2::integer)::text, 'alice', now(), $1::text,
			'{}', '{}', '{}', '{}', '{}', '{}', '{}')`, repo, number)
}

func seedRelationshipHead(t *testing.T, database *store.Store, repo string, number int, head, issue string) {
	t.Helper()
	if issue != "" {
		seedExec(t, database, "member issue", `insert into issues(key,project_key,number,title,created_by,rank)
			values($1,split_part($1,'-',1),split_part($1,'-',2)::integer,$1,'{"kind":"user","id":"alice"}','a')
			on conflict(key) do nothing`, issue)
	}
	writeHead(t, database, repo, number, head, "open", issue)
}
