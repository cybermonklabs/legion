package api

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestAMergeBotAnswerListsNoHiddenPullRequest(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{mergeWindowRepos: []string{"acme/widgets"}})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	createPlainIssue(t, handler, "OPEN")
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

	readLog := func(login string) (batches, ofOpen int) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/events", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("read the event log as %s: %d %s", login, response.Code, response.Body)
		}
		var page struct {
			Limit int `json:"limit"`
			Items []struct {
				Type    string `json:"type"`
				Project string `json:"project"`
			} `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) >= page.Limit {
			t.Fatalf("%s's page of the log is full with %d events, so a batch can stand behind it", login, len(page.Items))
		}
		for _, event := range page.Items {
			switch {
			case event.Type == mergebotstore.GroupRecordedEventType:
				batches++
			case event.Project == "OPEN":
				ofOpen++
			}
		}
		return batches, ofOpen
	}
	// An open transaction holds back the events after it from every reader, so the outsider reads the log once the member
	// was given both batches.
	var member int
	horizontest.PollInProcess(t, "the event of each batch in the log of the member of every project", database, func() bool {
		member, _ = readLog("alice")
		return member >= 2
	})
	if outsider, ofOpen := readLog("bob"); outsider != 0 || ofOpen == 0 || member != 2 {
		t.Errorf("the log gives the outsider %d events of batches beside %d others of OPEN, and the member of every project %d of batches; want none, also of the batch that the outsider reads whole, beside at least one, and 2",
			outsider, ofOpen, member)
	}

	for minute, entries := range []string{
		`[{"number":8,"head":"visible-member-head","position":1,"state":"QUEUED"},{"number":9,"head":"visible-left-head","position":2,"state":"QUEUED"}]`,
		`[{"number":8,"head":"visible-member-head","position":1,"state":"QUEUED"},{"number":9,"head":"visible-left-head","position":2,"state":"QUEUED"},{"number":7007,"head":"hidden-member-head","position":3,"state":"QUEUED"}]`,
	} {
		seedExec(t, database, "a read of the merge queue", `insert into merge_bot_queue_reads (repo, read_at, groups, entries)
			values ('acme/widgets', $1, public.merge_window_queue_groups($2::jsonb), $2::jsonb)`, day.Add(time.Duration(minute)*time.Minute), entries)
	}
	for login, want := range map[string]int{"bob": 0, "alice": 3} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/merge-window/repos/acme/widgets/tail", nil, login)
		var tail delivery.WindowTail
		if err := json.Unmarshal(response.Body.Bytes(), &tail); err != nil || response.Code != http.StatusOK {
			t.Fatalf("read the queue's tail as %s: %d %s (%v)", login, response.Code, response.Body, err)
		}
		if tail.QueueEntries != want || login == "bob" && tail.QueueReadAt != nil ||
			login == "alice" && (tail.QueueReadAt == nil || !tail.QueueReadAt.Equal(day.Add(time.Minute))) {
			t.Errorf("%s reads queue time %v with %d entries, want %d and no hidden queue residual", login, tail.QueueReadAt, tail.QueueEntries, want)
		}
		if login == "bob" && strings.Contains(response.Body.String(), "7007") {
			t.Errorf("the outsider's tail names a hidden pull request: %s", response.Body)
		}
	}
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

// TestTheMergeQueuesTailAnswersTheSameOnceItsServerTablesClose asks the route, so each statement goes through the request
// pool with the rules that the route declares. The control gives requests the closed tables back.
func TestTheMergeQueuesTailAnswersTheSameOnceItsServerTablesClose(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	handler, database, _ := newTestServer(t, testServerOptions{mergeWindowRepos: []string{"acme/widgets"}, clock: clocktest.New(at)})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV", "OPEN")
	seedExec(t, database, "a visible project that holds the repository", `update projects set default_repo='acme/widgets' where key='OPEN'`)
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-head", "PRIV-7007")
	seedReadPullRequest(t, database, "acme/widgets", 8, "visible-head")
	for minute, entries := range []string{
		`[{"number":8,"head":"visible-head","position":1,"state":"QUEUED"}]`,
		`[{"number":8,"head":"visible-head","position":1,"state":"QUEUED"},{"number":7007,"head":"hidden-head","position":2,"state":"QUEUED"}]`,
	} {
		seedExec(t, database, "a read of the merge queue", `insert into merge_bot_queue_reads (repo, read_at, groups, entries)
			values ('acme/widgets', $1, public.merge_window_queue_groups($2::jsonb), $2::jsonb)`, at.Add(time.Duration(minute-60)*time.Minute), entries)
	}
	tails := func(state string, entries map[string]int) map[string]string {
		t.Helper()
		bodies := map[string]string{}
		for login, want := range entries {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/merge-window/repos/acme/widgets/tail", nil, login)
			requireTaken(t, "read the queue's tail as "+login+", "+state, response, http.StatusOK)
			if tail := decodeBody[delivery.WindowTail](t, response); tail.QueueEntries != want {
				t.Errorf("%s, %s reads a queue of %d entries, want %d", state, login, tail.QueueEntries, want)
			}
			bodies[login] = response.Body.String()
		}
		return bodies
	}
	everyone, outside := map[string]int{"alice": 2, "bob": 2}, map[string]int{"alice": 2, "bob": 0}
	turn := func(visibility string) {
		t.Helper()
		seedExec(t, database, "the project's visibility", `update projects set owner = 'alice', visibility = $1 where key = 'PRIV'`, visibility)
	}
	public := tails("with every project public", everyone)
	turn("private")
	private := tails("with PRIV private", outside)
	for _, table := range []string{"merge_bot_groups", "merge_bot_queue_reads", "ci_head_evidence", "ci_lane_covers", "ci_receipt_debts", "merge_window_base_force_pushes"} {
		seedExec(t, database, "open "+table, `alter table `+table+` disable row level security`)
		seedExec(t, database, "grant "+table, `grant select on `+table+` to dispatch_app`)
	}
	if got := tails("with PRIV private and the tables open", outside); !maps.Equal(got, private) {
		t.Errorf("with PRIV private the tails are\n%v\nand with the tables open\n%v", private, got)
	}
	turn("public")
	if got := tails("with every project public and the tables open", everyone); !maps.Equal(got, public) {
		t.Errorf("with every project public the tails are\n%v\nand with the tables open\n%v", public, got)
	}
}

func TestARankThatNamesAnIssueAndNoProjectIsRedactedWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	seedReadPullRequest(t, database, "acme/widgets", 8, "head-eight")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 8, Head: "head-eight", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-8"}}}
	if recorded, err := mergebotstore.New(database.Pool).RecordGroup(t.Context(), mergebot.Group{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(time.Hour), Judgement: storetest.Judgement(t, database.Pool, day.Add(time.Hour)),
		BaseSHA: "base", Size: 1, Mode: mergebot.ModePrint, Members: members,
	}); err != nil || !recorded {
		t.Fatalf("record the batch: %t, %v", recorded, err)
	}
	stagingDayRow(t, database, "acme/widgets", day, members)
	requireNoKey := func(state string) {
		t.Helper()
		for route, rows := range map[string]string{"groups": "groups", "staging": "stagings"} {
			found := botDayJSON(t, handler, route, "bob", "repo=acme/widgets&day=2026-12-07")[rows].([]any)
			if len(found) != 1 || len(found[0].(map[string]any)["members"].([]any)) != 1 {
				t.Fatalf("%s, bob reads the %s %v, want one with its one member", state, rows, found)
			}
			rank := found[0].(map[string]any)["members"].([]any)[0].(map[string]any)["rank"].(map[string]any)
			if rank["issue_key"] != "" || rank["has_issue"] != true {
				t.Errorf("%s, bob reads the rank %v of %s, want an issue without its key", state, rank, route)
			}
		}
	}
	// A rank is judged by its project alone, so one that holds none gives its key to nobody, whatever is public.
	requireNoKey("with every project public")
	seedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	requireNoKey("with PRIV private")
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
	// A repository that a hidden project names shows a pull request only once its claims are settled, which the server's
	// worker does after the write commits.
	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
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

func TestTheShadowReportHoldsNoQueueReadOfAHiddenPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := shadowServer(t, &shadowRecords{reads: []mergebot.QueueRead{
		shadowQueueRead(shadowAt(8, 0), "group-readable", 8),
		shadowQueueRead(shadowAt(9, 0), "group-hidden", 8, 7007),
	}}, []shadowRun{
		{id: 1, sha: "group-readable", created: shadowAt(8, 1), conclusion: "success"},
		{id: 2, sha: "group-hidden", created: shadowAt(9, 1), conclusion: "success"},
	}, nil)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	createTestProject(t, handler, "OPEN")
	seedExec(t, database, "a visible project that holds the repository", `update projects set default_repo = $1 where key = 'OPEN'`, shadowRepo)
	seedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedRelationshipHead(t, database, shadowRepo, 7007, "h7007", "PRIV-7007")
	seedReadPullRequest(t, database, shadowRepo, 8, "h8")
	numbersOf := func(report mergeBotShadowV2) (reads [][]int) {
		for _, read := range report.QueueReads {
			var numbers []int
			for _, group := range read.Groups {
				for _, entry := range group.Entries {
					numbers = append(numbers, entry.Number)
				}
			}
			reads = append(reads, numbers)
		}
		return reads
	}
	outsider, member := shadowOf(t, handler, "bob"), shadowOf(t, handler, "alice")
	if got, want := numbersOf(outsider), [][]int{{8}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outsider's report holds the queue reads %v, want %v", got, want)
	}
	if got, want := numbersOf(member), [][]int{{8}, {8, 7007}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the member's report holds the queue reads %v, want %v", got, want)
	}
	if len(outsider.Runs) != 1 || outsider.Runs[0].ID != 1 {
		t.Errorf("the outsider's runs are %+v; want only the run of the readable queue", outsider.Runs)
	}
	if run := shadowRunOf(t, member, 2); len(run.Members) != 2 {
		t.Errorf("the member's run of the second read has the members %v, want 2", run.Members)
	}
}

func TestAQueueBranchNamesItsPullRequestInEachFormThatGitHubGives(t *testing.T) {
	t.Parallel()
	for branch, want := range map[string]int{
		"gh-readonly-queue/main/pr-14413-2e5cc830ca047193073b0fc0d6cacd3f490c4c23":             14413,
		"refs/heads/gh-readonly-queue/main/pr-14413-2e5cc830ca047193073b0fc0d6cacd3f490c4c23":  14413,
		"refs/heads/gh-readonly-queue/release/2/pr-7-2e5cc830ca047193073b0fc0d6cacd3f490c4c23": 7,
		"refs/heads/main": 0,
		"refs/heads/work/gh-readonly-queue/main/pr-7-a": 0,
		"": 0,
	} {
		if got := mergeBotBranchNumber(branch); got != want {
			t.Errorf("the branch %q names pull request %d, want %d", branch, got, want)
		}
	}
}

func TestTheSevenMergeReportsOmitHiddenBatchesAndCounts(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	now := day.Add(12 * time.Hour)
	github := http.NewServeMux()
	github.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"actions":"read"}}`)
	})
	github.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	var available []shadowRun
	github.HandleFunc("GET /repos/{owner}/{repo}/actions/workflows/.github%2Fworkflows%2Fci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("repo") != "widgets" {
			t.Errorf("a repository not admitted by the report reached GitHub: %s", r.URL)
		}
		items := []map[string]any{}
		total := 0
		for _, run := range available {
			if r.URL.Query().Get("event") == run.event && strings.HasPrefix(r.URL.Query().Get("created"), run.created.Format(time.DateOnly)) {
				total++
				if r.URL.Query().Get("page") == "1" {
					items = append(items, run.item())
				}
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"total_count": total, "workflow_runs": items}); err != nil {
			t.Error(err)
		}
	})
	github.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) })
	caps, err := mergewindow.ParseQueueCaps("acme/widgets=2,acme/secret=2", []string{"acme/widgets", "acme/secret"})
	if err != nil {
		t.Fatal(err)
	}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		app:                  &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase:        githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP}),
		mergeWindowRepos:     []string{"acme/widgets", "acme/secret"},
		mergeWindowQueueCaps: caps,
		clock:                clocktest.New(now),
	})
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("merge-report fixture does not serve through the request pool")
	}
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PUB")
	createTestProject(t, handler, "PRIV")
	seedExec(t, database, "repository admission", `update projects set default_repo='acme/widgets' where key='PUB';
		update projects set owner='alice', visibility='private', default_repo='acme/secret' where key='PRIV'`)
	seedMember(t, database, deps, "limited-aggregates@example.com", "restricted", "PUB")
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-member-head", "PRIV-7007")
	seedRelationshipHead(t, database, "acme/widgets", 7010, "hidden-left-head", "PRIV-7010")
	seedReadPullRequest(t, database, "acme/widgets", 8, "visible-member-head")
	seedReadPullRequest(t, database, "acme/widgets", 9, "visible-left-head")
	seedReadPullRequest(t, database, "acme/secret", 8, "secret-head")
	bot := mergebotstore.New(database.Pool)
	mixed := mergebot.Group{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(time.Hour),
		Judgement: storetest.Judgement(t, database.Pool, day.Add(time.Hour)), BaseSHA: "mixed-base", Size: 4, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{
			{Number: 7007, Head: "hidden-member-head", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7007", Project: "PRIV"}},
			{Number: 8, Head: "visible-member-head", Rank: mergewindow.DeliveryRank{Known: true}},
		},
		LeftOut: []mergebot.LeftOut{
			{Number: 7010, Head: "hidden-left-head", Check: "hidden-check-title", Reason: mergebot.LeftOutCheckNotPassed,
				Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7010", Project: "PRIV"}},
			{Number: 9, Head: "visible-left-head", Check: "visible check citing PRIV-7010", Behind: 7007, Reason: mergebot.LeftOutCheckNotPassed, Rank: mergewindow.DeliveryRank{Known: true}},
		},
	}
	public := mergebot.Group{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(2 * time.Hour),
		Judgement: storetest.Judgement(t, database.Pool, day.Add(2*time.Hour)), BaseSHA: "visible-base", Size: 2, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{{Number: 8, Head: "visible-member-head", Rank: mergewindow.DeliveryRank{Known: true, Unread: "waiting on dispatch://PRIV-7007/spec"}}},
		LeftOut: []mergebot.LeftOut{{Number: 9, Head: "visible-left-head", Check: "visible check citing PRIV-7010", Reason: mergebot.LeftOutCheckNotPassed, Rank: mergewindow.DeliveryRank{Known: true}}},
	}
	for _, group := range []mergebot.Group{mixed, public} {
		if recorded, err := bot.RecordGroup(t.Context(), group); err != nil || !recorded {
			t.Fatalf("record group: %t, %v", recorded, err)
		}
	}
	if err := bot.RecordOutcomes(t.Context(), []mergebot.Outcome{
		{Repo: "acme/widgets", Number: 8, Head: "visible-member-head", Kind: mergebot.OutcomeLanded, At: day.Add(10 * time.Hour),
			GroupID: mixed.ID, GroupSHA: "hidden-queue-sha", Run: 700703},
		{Repo: "acme/widgets", Number: 9, Head: "visible-left-head", Kind: mergebot.OutcomeLanded, At: day.Add(10 * time.Hour),
			GroupID: public.ID, GroupSHA: "visible-queue-sha", Run: 803},
	}); err != nil {
		t.Fatal(err)
	}
	mixedStaging := stagingDayRow(t, database, "acme/widgets", day.Add(time.Hour), mixed.Members)
	publicStaging := stagingDayRow(t, database, "acme/widgets", day.Add(2*time.Hour), public.Members)
	seedExec(t, database, "matching mixed staging group", `update merge_bot_stagings set group_id=$2 where id=$1`, mixedStaging, mixed.ID)
	seedExec(t, database, "matching visible staging group", `update merge_bot_stagings set group_id=$2 where id=$1`, publicStaging, public.ID)
	seedExec(t, database, "staging pushes", `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,intended_at,sent_at,run) values
		('acme/widgets',$1,1,$3,'first',$5,$5,700701),('acme/widgets',$2,1,$4,'first',$5,$5,801)`,
		mixedStaging, publicStaging, "automation/merge-bot/"+mixedStaging.String()+"/1", "automation/merge-bot/"+publicStaging.String()+"/1", day.Add(3*time.Hour))
	available = []shadowRun{
		{id: 700701, sha: "hidden-run-sha", branch: "automation/merge-bot/" + mixedStaging.String() + "/1", created: day.Add(3 * time.Hour), event: "push"},
		{id: 801, sha: "visible-run-sha", branch: "automation/merge-bot/" + publicStaging.String() + "/1", created: day.Add(3 * time.Hour), event: "push"},
		{id: 802, sha: "visible-run-sha", branch: "automation/merge-bot/" + publicStaging.String() + "/1", created: day.Add(3*time.Hour + time.Minute), event: "push"},
		{id: 700702, sha: "unassociated-run-sha", branch: "automation/merge-bot/unassociated/1", created: day.Add(3 * time.Hour), event: "push"},
		{id: 700703, sha: "hidden-queue-sha", branch: "gh-readonly-queue/main/pr-7007-hidden", created: day.Add(9 * time.Hour), event: "merge_group", conclusion: "failure"},
		{id: 700704, sha: "unassociated-group-sha", branch: "gh-readonly-queue/main/pr-7010-unassociated", created: day.Add(9 * time.Hour), event: "merge_group", conclusion: "failure"},
		{id: 803, sha: "visible-queue-sha", branch: "gh-readonly-queue/main/pr-8-visible", created: day.Add(9 * time.Hour), event: "merge_group", conclusion: "success"},
	}
	seedExec(t, database, "staging cancellation count", `insert into merge_bot_staging_cancels (repo,staging,n,run,work) values
		('acme/widgets',$1,1,700701,'hidden-cancel-work'),('acme/widgets',$2,1,801,'visible-cancel-work')`, mixedStaging, publicStaging)
	seedExec(t, database, "journal batches", `insert into merge_bot_merges(repo,staging,action,main_before,intended_at,refused_kind,refused_reason,stack_request,layers) values
		('acme/widgets',$1,'merge','mixed-main',$3,'github_refused','hidden-check-title PRIV-7007','','[{"number":7007,"head":"hidden-member-head","commit":"hidden-commit"},{"number":8,"head":"visible-member-head","commit":"visible-commit"}]'),
		('acme/widgets',$2,'merge','visible-main',$3,'github_refused','visible reason PRIV-7010','','[{"number":8,"head":"visible-member-head","commit":"visible-commit"}]')`, mixedStaging, publicStaging, day.Add(4*time.Hour))
	seedExec(t, database, "tree check batches", `insert into merge_bot_tree_checks
		(repo,id,kind,head_sha,head_ref,base_sha,members,state,ci_sends,intended_at) values
		('acme/widgets',$1,'merge_group','hidden-tree','gh-readonly-queue/main/pr-8-mixed','mixed-base','[{"number":7007,"head":"hidden-member-head","position":1},{"number":8,"head":"visible-member-head","position":2}]','ci_running',17,$3),
		('acme/widgets',$2,'merge_group','visible-tree','gh-readonly-queue/main/pr-8-visible','visible-base','[{"number":8,"head":"visible-member-head","position":1}]','ci_running',2,$3),
		('acme/widgets',$4,'head','default-branch-tree','main','visible-base',null,'ci_running',1,$3)`, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), day.Add(5*time.Hour), uuid.Must(uuid.NewV7()))
	seedExec(t, database, "retained tree check's hidden staging pointer", `update merge_bot_tree_checks set staging=$1 where repo='acme/widgets' and head_sha='visible-tree'`, mixedStaging)
	seedExec(t, database, "retained tree check's readable staging pointer", `update merge_bot_tree_checks set staging=$1 where repo='acme/widgets' and head_sha='default-branch-tree'`, publicStaging)
	absentStaging := uuid.Must(uuid.NewV7())
	seedExec(t, database, "retained tree check's missing staging pointer", `insert into merge_bot_tree_checks
		(repo,id,kind,head_sha,head_ref,base_sha,staging,state,ci_sends,intended_at) values
		('acme/widgets',$1,'head','missing-staging-tree','main','visible-base',$2,'ci_running',1,$3)`, uuid.Must(uuid.NewV7()), absentStaging, day.Add(5*time.Hour))
	seedExec(t, database, "label entries", `insert into merge_window_label_writes(repo,number,head,action,written_at,outcome) values
		('acme/widgets',7007,'hidden-member-head','add',$1,'written'),('acme/widgets',8,'visible-member-head','remove',$1,'written'),
		('acme/secret',8,'secret-head','add',$1,'written')`, day.Add(6*time.Hour))
	seedExec(t, database, "shadow queues", `insert into merge_bot_queue_reads(repo,read_at,groups) values
		('acme/widgets',$1,'[{"group_sha":"hidden-queue-sha","entries":[{"number":7007,"head":"hidden-member-head","position":1},{"number":8,"head":"visible-member-head","position":2}]}]'),
		('acme/widgets',$2,'[{"group_sha":"visible-queue-sha","entries":[{"number":8,"head":"visible-member-head","position":1}]}]')`, day.Add(7*time.Hour), day.Add(8*time.Hour))
	seedExec(t, database, "tail repository facts", `insert into merge_window_repositories (repo,default_branch,base_sha,required_checks,read_at) values
		('acme/widgets','main','visible-base','{merge-window}',$1),('acme/secret','main','secret-base','{merge-window}',$1)`, now)
	seedExec(t, database, "complete tail queues", `insert into merge_bot_queue_reads(repo,read_at,groups,entries)
		select 'acme/widgets',$1::timestamptz,public.merge_window_queue_groups($2::jsonb),$2::jsonb`,
		now.Add(-time.Minute), `[{"number":8,"head":"visible-member-head","position":1,"state":"QUEUED"}]`)
	seedExec(t, database, "complete mixed tail queue", `insert into merge_bot_queue_reads(repo,read_at,groups,entries)
		select 'acme/widgets',$1::timestamptz,public.merge_window_queue_groups($2::jsonb),$2::jsonb`,
		now, `[{"number":8,"head":"visible-member-head","position":1,"state":"QUEUED"},{"number":7007,"head":"hidden-member-head","position":2,"state":"QUEUED"}]`)
	for _, viewer := range []struct {
		value store.Viewer
		count int
	}{
		{store.Viewer{Sees: []string{"PUB"}, Person: "bob", Open: true}, 1},
		{store.Viewer{Sees: []string{"PUB", "PRIV"}, Person: "alice", Open: true, EveryProject: true}, 2},
	} {
		var role string
		var stagings, pushes int
		ctx := store.WithViewer(t.Context(), viewer.value)
		err := served.deps.Store.Pool.QueryRow(ctx, `select current_user,
			(select count(*) from merge_bot_stagings where repo='acme/widgets'),
			(select count(*) from merge_bot_staging_pushes where repo='acme/widgets')`).Scan(&role, &stagings, &pushes)
		if err != nil || role != store.RequestRole || stagings != viewer.count || pushes != viewer.count {
			t.Fatalf("staging membership policies for %s: role=%s stagings=%d pushes=%d, %v; want %s and %d of each",
				viewer.value.Person, role, stagings, pushes, err, store.RequestRole, viewer.count)
		}
	}
	mounted := httptest.NewServer(handler)
	t.Cleanup(mounted.Close)
	read := func(t *testing.T, login, target string, status int) []byte {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, mounted.URL+target, nil)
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
			t.Fatalf("read %s as %s: %d %s; want %d", target, login, response.StatusCode, body, status)
		}
		return body
	}
	const query = "?repo=acme/widgets&day=2026-12-07"
	t.Run("shadow zero visible upstream groups", func(t *testing.T) {
		otherDay := day.Add(-72 * time.Hour)
		available = append(available,
			shadowRun{id: 700705, sha: "hidden-other-sha", branch: "gh-readonly-queue/main/pr-7007-hidden", created: otherDay.Add(time.Hour), event: "merge_group", conclusion: "failure"},
			shadowRun{id: 700706, sha: "unassociated-other-sha", branch: "gh-readonly-queue/main/pr-7010-unassociated", created: otherDay.Add(time.Hour), event: "merge_group", conclusion: "failure"})
		target := "/api/v2/merge-bot/shadow?repo=acme/widgets&day=" + otherDay.Format(time.DateOnly)
		var report mergeBotShadowV2
		body := read(t, "bob", target, http.StatusOK)
		if err := json.Unmarshal(body, &report); err != nil {
			t.Fatal(err)
		}
		expectedFailures, expectedDiagnostics := shadowDayStatus("acme/widgets", otherDay, otherDay.Add(24*time.Hour-time.Second), now, nil, nil, nil)
		if !slices.ContainsFunc(report.Failures, func(failure mergeBotShadowFailureV2) bool { return failure.Kind == shadowNoRun }) ||
			slices.ContainsFunc(report.Diagnostics, func(diagnostic mergeBotShadowDiagnosticV2) bool { return diagnostic.Kind == shadowGroupsNotTested }) {
			t.Fatalf("the excluded-only day retained upstream coverage: %s", body)
		}
		if len(report.Runs) != 0 || !reflect.DeepEqual(report.Failures, expectedFailures) {
			t.Fatalf("excluded upstream groups changed failures: %s; want %+v", body, expectedFailures)
		}
		if !reflect.DeepEqual(report.Diagnostics, expectedDiagnostics) {
			t.Fatalf("excluded upstream groups changed diagnostics: %s; want %+v", body, expectedDiagnostics)
		}
		body = read(t, "alice", target, http.StatusOK)
		if err := json.Unmarshal(body, &report); err != nil || len(report.Runs) != 2 {
			t.Fatalf("all-project reader lost the other day's groups: %s, %v", body, err)
		}
		if !slices.ContainsFunc(report.Failures, func(failure mergeBotShadowFailureV2) bool { return failure.Kind == shadowMembershipsUnknown }) ||
			!slices.ContainsFunc(report.Diagnostics, func(diagnostic mergeBotShadowDiagnosticV2) bool {
				return diagnostic.Kind == shadowGroupsNotTested && strings.Contains(diagnostic.Detail, "2 merge-group runs")
			}) {
			t.Fatalf("the all-project control does not distinguish both status projections: %s", body)
		}
	})
	for _, tc := range []struct {
		path, field, positive string
		count                 int
	}{
		{"/api/v2/merge-bot/groups", "groups", "visible-base", 1},
		{"/api/v2/merge-bot/journal", "entries", "visible-main", 1},
		{"/api/v2/merge-bot/shadow", "groups", "visible-queue-sha", 1},
		{"/api/v2/merge-bot/staging", "stagings", "visible-cancel-work", 1},
		{"/api/v2/merge-bot/tree-checks", "tree_checks", "default-branch-tree", 3},
		{"/api/v2/merge-window/labels", "writes", "visible-member-head", 1},
	} {
		t.Run(tc.field+tc.path, func(t *testing.T) {
			body := read(t, "bob", tc.path+query, http.StatusOK)
			withoutPublicIDs := strings.NewReplacer(public.ID.String(), "", publicStaging.String(), "").Replace(string(body))
			for _, hidden := range []string{"7007", "7010", "hidden-", "mixed-", "PRIV", mixed.ID.String(), mixedStaging.String(), `"size":4`, `"ci_sends":17`} {
				if strings.Contains(withoutPublicIDs, hidden) {
					t.Errorf("hidden batch, count or nested text %q in %s", hidden, body)
				}
			}
			var report map[string]json.RawMessage
			if err := json.Unmarshal(body, &report); err != nil {
				t.Fatal(err)
			}
			var rows []json.RawMessage
			if err := json.Unmarshal(report[tc.field], &rows); err != nil || len(rows) != tc.count || !strings.Contains(string(body), tc.positive) {
				t.Fatalf("visible rows were lost: %s, %v", body, err)
			}
			if strings.HasSuffix(tc.path, "/shadow") {
				var shadow mergeBotShadowV2
				if err := json.Unmarshal(body, &shadow); err != nil {
					t.Fatal(err)
				}
				if len(shadow.BotRuns) != 2 || shadow.BotRuns[0].ID != 801 || shadow.BotRuns[1].ID != 802 {
					t.Fatalf("shadow bot_runs did not retain exactly both runs of the visible ref: %s", body)
				}
				if len(shadow.Runs) != 1 || shadow.Runs[0].ID != 803 || shadow.Runs[0].MembersReadAt == nil || len(shadow.Runs[0].Members) != 1 {
					t.Fatalf("shadow runs did not retain exactly the readable queue group: %s", body)
				}
				if len(shadow.Outcomes) != 2 || shadow.Outcomes[0].GroupID != nil || shadow.Outcomes[0].GroupSHA != nil || shadow.Outcomes[0].Run != nil ||
					shadow.Outcomes[1].GroupID == nil || *shadow.Outcomes[1].GroupID != public.ID.String() ||
					shadow.Outcomes[1].GroupSHA == nil || *shadow.Outcomes[1].GroupSHA != "visible-queue-sha" ||
					shadow.Outcomes[1].Run == nil || *shadow.Outcomes[1].Run != 803 {
					t.Fatalf("retained outcomes did not project batch identities: %s", body)
				}
				for _, outcome := range shadow.Outcomes {
					if outcome.Kind != string(mergebot.OutcomeLanded) || !outcome.EndedAt.Equal(day.Add(10*time.Hour)) || outcome.Test != nil {
						t.Errorf("pointer projection changed the readable outcome: %+v", outcome)
					}
				}
				if !strings.Contains(string(body), "started 2 CI runs") || strings.Contains(string(body), "70070") || strings.Contains(string(body), "unassociated") {
					t.Fatalf("shadow diagnostics retained hidden or unassociated runs: %s", body)
				}
			}
			all := read(t, "alice", tc.path+query, http.StatusOK)
			if !strings.Contains(string(all), "7007") || tc.field == "groups" && !strings.Contains(string(all), `"size":4`) {
				t.Fatalf("all-project reader lost the original batch: %s", all)
			}
			if strings.HasSuffix(tc.path, "/shadow") {
				var shadow mergeBotShadowV2
				if err := json.Unmarshal(all, &shadow); err != nil || len(shadow.BotRuns) != 4 || len(shadow.Runs) != 3 {
					t.Fatalf("all-project reader lost raw GitHub runs: %s, %v", all, err)
				}
			}
			if strings.HasSuffix(tc.path, "/tree-checks") {
				for _, reader := range []struct {
					login    string
					body     []byte
					stagings map[string]*string
				}{
					{"bob", body, map[string]*string{"visible-tree": nil, "missing-staging-tree": nil, "default-branch-tree": new(publicStaging.String())}},
					{"alice", all, map[string]*string{"hidden-tree": nil, "visible-tree": new(mixedStaging.String()),
						"missing-staging-tree": new(absentStaging.String()), "default-branch-tree": new(publicStaging.String())}},
				} {
					var checks mergeBotTreeChecksV2
					if err := json.Unmarshal(reader.body, &checks); err != nil {
						t.Fatal(err)
					}
					stagings := make(map[string]*string, len(checks.TreeChecks))
					for _, check := range checks.TreeChecks {
						stagings[check.HeadSHA] = check.Staging
					}
					if !reflect.DeepEqual(stagings, reader.stagings) {
						t.Errorf("%s's tree checks disclosed a hidden staging or lost a stored one: %s", reader.login, reader.body)
					}
				}
			}
			read(t, "limited-aggregates@example.com", tc.path+query, http.StatusForbidden)
			read(t, "bob", tc.path+"?repo=acme/widgets&day=not-a-day", http.StatusBadRequest)
			repositoryStatus := http.StatusOK
			if strings.HasSuffix(tc.path, "/shadow") {
				repositoryStatus = http.StatusNotFound
			}
			hidden := read(t, "bob", tc.path+"?repo=acme/secret&day=2026-12-07", repositoryStatus)
			missing := read(t, "bob", tc.path+"?repo=acme/missing&day=2026-12-07", repositoryStatus)
			if strings.ReplaceAll(string(hidden), "acme/secret", "acme/missing") != string(missing) {
				t.Fatalf("hidden repository differs from an unknown repository: %s / %s", hidden, missing)
			}
		})
	}
	const tailPath = "/api/v1/merge-window/repos/acme/widgets/tail"
	body := read(t, "bob", tailPath, http.StatusOK)
	var tail delivery.WindowTail
	if err := json.Unmarshal(body, &tail); err != nil {
		t.Fatal(err)
	}
	if tail.QueueReadAt != nil || tail.QueueEntries != 0 || len(tail.Building) != 0 || len(tail.Remove) != 0 || tail.QueueCap != 2 || tail.Refused != "the merge queue of acme/widgets not read" || tail.GitHubReadAt == nil {
		t.Fatalf("mixed queue did not answer as never read: %s", body)
	}
	all := read(t, "alice", tailPath, http.StatusOK)
	if err := json.Unmarshal(all, &tail); err != nil || tail.QueueEntries != 2 || len(tail.Remove) != 2 || tail.Remove[0].Number != 7007 {
		t.Fatalf("all-project tail lost the complete plan: %s, %v", all, err)
	}
	read(t, "limited-aggregates@example.com", tailPath, http.StatusForbidden)
	read(t, "bob", "/api/v1/merge-window/repos/acme/secret/tail", http.StatusNotFound)
	read(t, "bob", "/api/v1/merge-window/repos/acme/missing/tail", http.StatusNotFound)
	seedExec(t, database, "fully visible tail queue", `update merge_bot_queue_reads set groups='[{"entries":[{"number":8,"head":"visible-member-head","position":1}]}]',
		entries='[{"number":8,"head":"visible-member-head","position":1,"state":"QUEUED"}]' where repo='acme/widgets' and entries is not null`)
	body = read(t, "bob", tailPath, http.StatusOK)
	if err := json.Unmarshal(body, &tail); err != nil || tail.QueueEntries != 1 || len(tail.Remove) != 1 || tail.Remove[0].Number != 8 || tail.Refused != "" {
		t.Fatalf("fully visible queue lost its plan: %s, %v", body, err)
	}
	t.Run("readable staging keeps only readable pointers", func(t *testing.T) {
		leftHidden := public
		leftHidden.ID = uuid.Must(uuid.NewV7())
		leftHidden.PassAt = day.Add(3 * time.Hour)
		leftHidden.Judgement = storetest.Judgement(t, database.Pool, leftHidden.PassAt)
		leftHidden.LeftOut = mixed.LeftOut
		if recorded, err := bot.RecordGroup(t.Context(), leftHidden); err != nil || !recorded {
			t.Fatalf("record a group with a hidden left-out pull request: %t, %v", recorded, err)
		}
		hiddenPointers := stagingDayRow(t, database, "acme/widgets", day.Add(3*time.Hour), public.Members)
		readablePointers := stagingDayRow(t, database, "acme/widgets", day.Add(4*time.Hour), public.Members)
		missingPointers := stagingDayRow(t, database, "acme/widgets", day.Add(5*time.Hour), public.Members)
		missingGroup, missingParent := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
		for _, pointers := range []struct{ staging, group, parent uuid.UUID }{
			{hiddenPointers, leftHidden.ID, mixedStaging},
			{readablePointers, public.ID, publicStaging},
			{missingPointers, missingGroup, missingParent},
		} {
			seedExec(t, database, "record staging references", `update merge_bot_stagings set group_id=$2, half_of=$3 where id=$1`,
				pointers.staging, pointers.group, pointers.parent)
		}
		for _, login := range []string{"bob", "alice"} {
			body := read(t, login, "/api/v2/merge-bot/staging"+query, http.StatusOK)
			var answer mergeBotStagingsV2
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			rows := make(map[string]mergeBotStagingV2, len(answer.Stagings))
			for _, staging := range answer.Stagings {
				rows[staging.ID] = staging
			}
			for _, pointers := range []struct{ staging, group, parent uuid.UUID }{
				{hiddenPointers, leftHidden.ID, mixedStaging},
				{readablePointers, public.ID, publicStaging},
				{missingPointers, missingGroup, missingParent},
			} {
				got, found := rows[pointers.staging.String()]
				if !found || len(got.Members) != 1 || got.Members[0].Number != 8 {
					t.Fatalf("%s lost a readable staging %s: %s", login, pointers.staging, body)
				}
				if login == "bob" && pointers.staging != readablePointers {
					if got.GroupID != "" || got.HalfOf != nil {
						t.Errorf("hidden and missing staging pointers must be empty alike: %+v", got)
					}
				} else if got.GroupID != pointers.group.String() || got.HalfOf == nil || *got.HalfOf != pointers.parent.String() {
					t.Errorf("%s lost admitted staging pointers: %+v; want group %s and parent %s", login, got, pointers.group, pointers.parent)
				}
			}
		}
	})
}
