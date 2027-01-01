package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func runTail(env map[string]string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), append([]string{"merge-window-tail"}, args...), envGetter(env), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func seedTailQueue(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	read := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, github_readiness_complete_at)
		values ('acme/widgets', 'main', 'base', $2, $1, $1);
		`, read, []string{checknames.MergeWindowCheck}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into merge_window_queues (repo, read_at, entries) values ('acme/widgets', $1,
			'[{"number": 7, "head": "head-7", "group": "group-7", "position": 1, "state": "AWAITING_CHECKS"}, {"number": 8, "head": "head-8", "position": 2, "state": "QUEUED"},
			  {"position": 3, "state": "QUEUED"}, {"number": 9, "head": "head-9", "position": 4, "state": "QUEUED", "against_held": true}]')`, read); err != nil {
		t.Fatal(err)
	}
	return read
}

func TestMergeWindowTailRefusesBadArguments(t *testing.T) {
	t.Parallel()
	const marker = "tail-5d1e-marker"
	dsn := url.URL{Scheme: "postgres", User: url.UserPassword("tail", marker), Host: "127.0.0.1:1", Path: "/none", RawQuery: "sslmode=disable&connect_timeout=1"}
	env := map[string]string{"DATABASE_URL": dsn.String(), "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3"}
	for _, refusal := range []struct {
		args   []string
		naming string
	}{
		{nil, "merge-window-tail: name one repository, as owner/name"},
		{[]string{"acme/widgets", "acme/gadgets"}, "merge-window-tail: name one repository, as owner/name"},
		{[]string{"acme/other"}, "merge-window-tail: acme/other is not a repository DISPATCH_MERGE_WINDOW_REPOS names"},
	} {
		code, stdout, stderr := runTail(env, refusal.args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, refusal.naming) {
			t.Errorf("merge-window-tail %v: exit %d, stdout %q, stderr %q; want exit 2 naming %q", refusal.args, code, stdout, stderr, refusal.naming)
		}
	}
	badCaps := map[string]string{"DATABASE_URL": dsn.String(), "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=0"}
	if code, stdout, stderr := runTail(badCaps, "acme/widgets"); code != 1 || stdout != "" || !strings.Contains(stderr, "merge-window-tail: DISPATCH_MERGE_WINDOW_QUEUE_CAPS: entry") {
		t.Errorf("merge-window-tail with a cap of 0: exit %d, stdout %q, stderr %q; want exit 1 naming the setting", code, stdout, stderr)
	}
	for _, missing := range []string{"", " "} {
		noDatabase := map[string]string{"DATABASE_URL": missing, "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets"}
		if code, stdout, stderr := runTail(noDatabase, "acme/widgets"); code != 1 || stdout != "" || !strings.Contains(stderr, "merge-window-tail: DATABASE_URL is required") {
			t.Errorf("merge-window-tail with DATABASE_URL %q: exit %d, stdout %q, stderr %q; want exit 1 naming DATABASE_URL", missing, code, stdout, stderr)
		}
	}
	code, stdout, stderr := runTail(env, "Acme/Widgets")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "merge-window-tail: connect to Postgres at 127.0.0.1:1") || strings.Contains(stdout+stderr, marker) {
		t.Errorf("merge-window-tail on an unreachable database: exit %d, stdout %q, stderr %q; want exit 1, a connect failure and no password", code, stdout, stderr)
	}
}

func TestMergeWindowTailPrintsThePlanFromTheDatabase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	read := seedTailQueue(t, database)
	env := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3"}
	code, stdout, stderr := runTail(env, "acme/widgets")
	if code != 0 || stderr != "" {
		t.Fatalf("merge-window-tail acme/widgets: exit %d, stderr %q, stdout %q", code, stderr, stdout)
	}
	for _, want := range []string{
		"merge-window-tail acme/widgets: the merge queue as read at " + read.Format(time.RFC3339) + ", GitHub last read completely at " + read.Format(time.RFC3339),
		"the queue holds 4 entries and its cap is 3",
		"merge groups being built, front first:\n  place 1: #7 at head-7 (AWAITING_CHECKS), merge group group-7\n",
		"remove, tail first:\n  place 4: #9 at head-9 (QUEUED), put in against a held verdict\n  place 3: an entry GitHub names no pull request for (QUEUED)\n  place 2: #8 at head-8 (QUEUED)\n",
		"before each dequeue, read that entry again: dequeue it only while it is still QUEUED and behind every entry being built; else stop, and run merge-window-tail again",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("merge-window-tail acme/widgets printed\n%s\nwhich lacks %q", stdout, want)
		}
	}
	var entries string
	if err := database.Pool.QueryRow(t.Context(), `select entries::text from merge_window_queues where repo = 'acme/widgets'`).Scan(&entries); err != nil || !strings.Contains(entries, `"head-9"`) {
		t.Fatalf("the queue after the command = %s, %v; want it as it was", entries, err)
	}

	noCap := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets"}
	code, stdout, stderr = runTail(noCap, "acme/widgets")
	if code != 1 || !strings.Contains(stdout, "lists nothing: acme/widgets has no queue cap") || strings.Contains(stdout, "place") {
		t.Fatalf("merge-window-tail with no cap: exit %d, stdout %q, stderr %q; want exit 1 listing nothing, saying why", code, stdout, stderr)
	}

	if _, err := database.Pool.Exec(t.Context(), `update merge_window_queues set entries = '[{"number": 7, "head": "head-7", "position": 1}]' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runTail(env, "acme/widgets")
	if code != 1 || !strings.Contains(stdout, "lists nothing: the state of the merge queue entry at place 1 was not recorded") {
		t.Fatalf("merge-window-tail with no state recorded: exit %d, stdout %q, stderr %q; want exit 1 listing nothing, saying why", code, stdout, stderr)
	}

	if _, err := database.Pool.Exec(t.Context(), `update merge_window_queues set entries = '[{"number": 7, "head": "head-7", "position": 1, "state": "QUEUED"}]' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr = runTail(env, "acme/widgets"); code != 0 || !strings.Contains(stdout, "the queue holds 1 entry and its cap is 3\n") {
		t.Fatalf("merge-window-tail with one entry: exit %d, stdout %q, stderr %q; want it to say 1 entry", code, stdout, stderr)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from merge_window_queues where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr = runTail(env, "acme/widgets"); code != 1 || !strings.Contains(stdout, "lists nothing: the merge queue of acme/widgets not read") {
		t.Fatalf("merge-window-tail with the queue not read: exit %d, stdout %q, stderr %q; want exit 1 saying the queue was not read", code, stdout, stderr)
	}
}

func TestMergeWindowTailRouteDescribesTheStoredPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	read := seedTailQueue(t, database)
	settings := map[string]string{
		"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets,acme/gadgets",
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3",
	}
	boot := resolveWith(t, settings)
	handler := routerFor(t, boot, routes.AppContextOptions{Store: database, MergeWindowRepos: boot.MergeWindowRepos, MergeWindowQueueCaps: boot.MergeWindowQueueCaps})

	for _, row := range []struct {
		name, repo, path string
		cap              int
	}{
		{name: "capped", repo: "acme/widgets", path: "Acme/Widgets", cap: 3},
		{name: "uncapped", repo: "acme/gadgets", path: "acme/gadgets"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			response := getTail(t, handler, row.path)
			if response.Code != http.StatusOK {
				t.Fatalf("GET the tail of %s: %d %s, want 200", row.path, response.Code, response.Body.String())
			}
			var tail delivery.WindowTail
			if err := json.Unmarshal(response.Body.Bytes(), &tail); err != nil {
				t.Fatalf("decode the tail of %s: %v: %s", row.path, err, response.Body.String())
			}
			if tail.Repo != row.repo || tail.QueueCap != row.cap {
				t.Errorf("tail repo and cap = %q, %d; want %q, %d", tail.Repo, tail.QueueCap, row.repo, row.cap)
			}
			if row.cap == 0 {
				if tail.Refused == "" || tail.Building == nil || tail.Remove == nil || len(tail.Building)+len(tail.Remove) != 0 {
					t.Errorf("uncapped tail = %+v, want a refusal and two empty arrays", tail)
				}
				return
			}
			if tail.QueueEntries != 4 || tail.QueueReadAt == nil || !tail.QueueReadAt.Equal(read) || tail.Refused != "" {
				t.Errorf("capped tail metadata = %+v, want four recorded entries read at %s", tail, read)
			}
			building := []delivery.TailEntry{{Place: 1, Number: 7, Head: "head-7", Group: "group-7", State: "AWAITING_CHECKS"}}
			remove := []delivery.TailEntry{
				{Place: 4, Number: 9, Head: "head-9", State: "QUEUED", AgainstHeld: true},
				{Place: 3, State: "QUEUED"},
				{Place: 2, Number: 8, Head: "head-8", State: "QUEUED"},
			}
			if !slices.Equal(tail.Building, building) || !slices.Equal(tail.Remove, remove) {
				t.Errorf("tail lists building=%+v remove=%+v, want building=%+v remove=%+v", tail.Building, tail.Remove, building, remove)
			}
		})
	}

	for _, target := range tailTargets("acme/other") {
		response := getAsAgent(handler, target)
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != http.StatusNotFound || refusal.Code != "NOT_FOUND" || !strings.Contains(refusal.Error, "acme/other") {
			t.Errorf("GET %s, a repository the window does not serve: %d %s (%v); want 404 NOT_FOUND naming acme/other", target, response.Code, response.Body.String(), err)
		}
	}
}

func tailTargets(repo string) []string {
	return []string{"/api/v1/merge-window/repos/" + repo + "/tail", "/api/v2/merge-window/tail?repo=" + url.QueryEscape(repo)}
}

var tailMadeAt = regexp.MustCompile(`"made_at":"[^"]*"`)

func getTail(t *testing.T, handler http.Handler, repo string) *httptest.ResponseRecorder {
	t.Helper()
	var answers []*httptest.ResponseRecorder
	var plans []string
	for _, target := range tailTargets(repo) {
		answer := getAsAgent(handler, target)
		answers = append(answers, answer)
		plans = append(plans, tailMadeAt.ReplaceAllString(answer.Body.String(), `"made_at":"now"`))
	}
	if answers[0].Code != answers[1].Code || plans[0] != plans[1] {
		t.Errorf("the tail of %s is %d %s at /api/v1, and %d %s at /api/v2; want one answer", repo, answers[0].Code, plans[0], answers[1].Code, plans[1])
	}
	return answers[1]
}

func getAsAgent(handler http.Handler, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestMergeWindowTailRequiresTheWindowCheck(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedTailQueue(t, database)
	settings := map[string]string{
		"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3",
	}
	env := maps.Clone(settings)
	env["DATABASE_URL"] = database.Pool.Config().ConnString()
	boot := resolveWith(t, settings)
	handler := routerFor(t, boot, routes.AppContextOptions{Store: database, MergeWindowRepos: boot.MergeWindowRepos, MergeWindowQueueCaps: boot.MergeWindowQueueCaps})
	for _, row := range []struct {
		name     string
		required []string
		cap      int
		remove   []int
	}{
		{name: "no required checks", required: []string{}},
		{name: "an unrelated required check", required: []string{"ci-ok"}},
		{name: "the exact check among other requirements", required: []string{"ci-ok", checknames.MergeWindowCheck, "pr-title"}, cap: 3, remove: []int{9, 0, 8}},
		{name: "removing the requirement clears the cap", required: []string{"ci-ok"}},
		{name: "requiring it again restores the removal plan", required: []string{checknames.MergeWindowCheck}, cap: 3, remove: []int{9, 0, 8}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(t.Context(), `update merge_window_repositories set required_checks = $1 where repo = 'acme/widgets'`, row.required); err != nil {
				t.Fatal(err)
			}
			exit := 1
			if row.cap > 0 {
				exit = 0
			}
			code, stdout, stderr := runTail(env, "acme/widgets")
			if code != exit || stderr != "" {
				t.Fatalf("merge-window-tail: exit %d, stdout %q, stderr %q; want exit %d and nothing on stderr", code, stdout, stderr, exit)
			}
			response := getTail(t, handler, "acme/widgets")
			if response.Code != http.StatusOK {
				t.Fatalf("GET the tail: %d %s, want 200", response.Code, response.Body.String())
			}
			var tail delivery.WindowTail
			if err := json.Unmarshal(response.Body.Bytes(), &tail); err != nil {
				t.Fatal(err)
			}
			if tail.QueueCap != row.cap || tail.QueueEntries != 4 {
				t.Errorf("the plan has cap %d and %d queue entries, want cap %d and 4 entries", tail.QueueCap, tail.QueueEntries, row.cap)
			}
			var removed []int
			for _, entry := range tail.Remove {
				removed = append(removed, entry.Number)
			}
			if !slices.Equal(removed, row.remove) {
				t.Errorf("the plan removes %v, want %v", removed, row.remove)
			}
			if row.cap == 0 {
				if tail.Refused == "" || tail.Building == nil || tail.Remove == nil || len(tail.Building) != 0 {
					t.Errorf("the uncapped plan = %s, want a refusal and empty lists", response.Body.String())
				}
			} else if tail.Refused != "" || len(tail.Building) != 1 || tail.Building[0].Number != 7 {
				t.Errorf("the capped plan = %+v, want #7 being built and no refusal", tail)
			}
		})
	}
}
