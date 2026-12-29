package api

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
			{Number: 9, Head: "visible-left-head", Check: "visible check citing #7007 and PRIV-7010", Reason: mergebot.LeftOutCheckNotPassed,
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
	for login, want := range map[string]struct {
		at      time.Time
		entries int
	}{"bob": {day, 2}, "alice": {day.Add(time.Minute), 3}} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/merge-window/repos/acme/widgets/tail", nil, login)
		var tail delivery.WindowTail
		if err := json.Unmarshal(response.Body.Bytes(), &tail); err != nil || response.Code != http.StatusOK {
			t.Fatalf("read the queue's tail as %s: %d %s (%v)", login, response.Code, response.Body, err)
		}
		if tail.QueueReadAt == nil || !tail.QueueReadAt.Equal(want.at) || tail.QueueEntries != want.entries {
			t.Errorf("%s reads the queue of %v with %d entries, want the one of %v with %d", login, tail.QueueReadAt, tail.QueueEntries, want.at, want.entries)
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
	everyone, outside := map[string]int{"alice": 2, "bob": 2}, map[string]int{"alice": 2, "bob": 1}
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
	requireNoKey("with every project public")
	seedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	requireNoKey("with PRIV private")
}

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
	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	storetest.StoreWholeRead(t, database.Pool, repo, number)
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
	if run := shadowRunOf(t, outsider, 2); run.Members != nil || run.MembersReadAt != nil {
		t.Errorf("the outsider's run of the hidden read has the members %v read at %v, want them unknown, as where no read holds its group", run.Members, run.MembersReadAt)
	}
	if run := shadowRunOf(t, member, 2); len(run.Members) != 2 {
		t.Errorf("the member's run of the second read has the members %v, want 2", run.Members)
	}
}

func TestTheShadowReportGivesTheNamesItCopiesOnlyToAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	report := func(named bool) mergeBotShadowV2 {
		outcome := mergeBotOutcomeV2{Number: 8, Head: "h8", Kind: mergebot.OutcomeLeftOwnFailure}
		run := mergeBotShadowRunV2{Cause: &mergeBotShadowCauseV2{Known: true, Verdict: "leaves", Named: []int{8}, Tests: []string{}}}
		bot := mergeBotRunV2{ID: 2}
		if named {
			outcome.Test = new("//pkg:pr-#7007_test")
			run.HeadBranch, run.Cause.Tests = "gh-readonly-queue/release-#7007/pr-8-base", []string{"//pkg:pr-#7007_test"}
			bot.HeadBranch = mergeBotStagingBranches + "pr-#7007"
		}
		member := outcome
		run.Members = []mergeBotShadowMemberV2{{Number: 8, Head: "h8", Outcome: &member}}
		return mergeBotShadowV2{Outcomes: []mergeBotOutcomeV2{outcome}, Runs: []mergeBotShadowRunV2{run}, BotRuns: []mergeBotRunV2{bot}}
	}
	for reader, tc := range map[string]struct {
		visible mergeBotVisibility
		named   bool
	}{
		"every project": {mergeBotVisibility{all: true}, true},
		"some projects": {mergeBotVisibility{numbers: map[int]bool{8: true}, observed: map[int]bool{8: true}}, false},
	} {
		answer := report(true)
		tc.visible.shadow(&answer)
		got, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(report(tc.named))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("a reader of %s reads\n%s\nwant\n%s", reader, got, want)
		}
	}
}
