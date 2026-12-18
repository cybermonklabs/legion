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

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// runTail runs `envoy-dispatch merge-window-tail args...` with env, and answers its exit code and
// what it wrote to stdout and stderr.
func runTail(env map[string]string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), append([]string{"merge-window-tail"}, args...), envGetter(env), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// seedTailQueue writes acme/widgets into database as a complete read and a queue read left it a
// minute ago: #7 at place 1, whose merge group GitHub builds, #8 queued at place 2, an entry GitHub
// names no pull request for at place 3, and #9 at place 4, put in against a held verdict. The recorded
// base-branch required checks include the exact name merge-window, so a configured cap applies.
// It answers when both reads began, to the second.
func seedTailQueue(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	read := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/widgets', 'main', 'base', $2, $1);
		`, read, []string{mergewindow.CheckRunName}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into merge_bot_queue_reads (repo, read_at, groups) values ('acme/widgets', $1,
			'[{"group_sha": "group-7", "entries": [{"number": 7, "head": "head-7", "position": 1, "state": "AWAITING_CHECKS", "place": 1}]},
			  {"entries": [{"number": 8, "head": "head-8", "position": 2, "state": "QUEUED", "place": 2}, {"position": 3, "state": "QUEUED", "place": 3},
			    {"number": 9, "head": "head-9", "position": 4, "state": "QUEUED", "against_held": true, "place": 4}]}]')`, read); err != nil {
		t.Fatal(err)
	}
	return read
}

// `envoy-dispatch merge-window-tail` takes one repository the merge window serves, refusing
// anything else with exit 2 before it reads DATABASE_URL, and a setting the server would refuse
// with exit 1, naming it. No database is needed.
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

// `envoy-dispatch merge-window-tail` prints the one tail removal of a repository's queue from the
// database: when the queue and GitHub were read and when it read them, the queue's length and its
// cap, the entries GitHub builds a merge group for, front first, each entry to take out, tail
// first, by its place, its pull request and its state, and how to dequeue them: each read again
// first, and the removal stopped at the first that is no longer QUEUED behind every entry being
// built. It writes nothing. A repository with no cap lists nothing, and exits 1 saying why, as do a
// queue whose entries' states were not recorded and a queue not read.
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
	if err := database.Pool.QueryRow(t.Context(), `select groups::text from merge_bot_queue_reads where repo = 'acme/widgets'`).Scan(&entries); err != nil || !strings.Contains(entries, `"head-9"`) {
		t.Fatalf("the queue after the command = %s, %v; want it as it was", entries, err)
	}

	noCap := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets"}
	code, stdout, stderr = runTail(noCap, "acme/widgets")
	if code != 1 || !strings.Contains(stdout, "lists nothing: acme/widgets has no queue cap") || strings.Contains(stdout, "place") {
		t.Fatalf("merge-window-tail with no cap: exit %d, stdout %q, stderr %q; want exit 1 listing nothing, saying why", code, stdout, stderr)
	}

	if _, err := database.Pool.Exec(t.Context(), `update merge_bot_queue_reads set groups = '[{"entries": [{"number": 7, "head": "head-7", "position": 1, "place": 1}]}]' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runTail(env, "acme/widgets")
	if code != 1 || !strings.Contains(stdout, "lists nothing: the state of the merge queue entry at place 1 was not recorded") {
		t.Fatalf("merge-window-tail with no state recorded: exit %d, stdout %q, stderr %q; want exit 1 listing nothing, saying why", code, stdout, stderr)
	}

	if _, err := database.Pool.Exec(t.Context(), `update merge_bot_queue_reads set groups = '[{"entries": [{"number": 7, "head": "head-7", "position": 1, "state": "QUEUED", "place": 1}]}]' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr = runTail(env, "acme/widgets"); code != 0 || !strings.Contains(stdout, "the queue holds 1 entry and its cap is 3\n") {
		t.Fatalf("merge-window-tail with one entry: exit %d, stdout %q, stderr %q; want it to say 1 entry", code, stdout, stderr)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from merge_bot_queue_reads where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr = runTail(env, "acme/widgets"); code != 1 || !strings.Contains(stdout, "lists nothing: the merge queue of acme/widgets not read") {
		t.Fatalf("merge-window-tail with the queue not read: exit %d, stdout %q, stderr %q; want exit 1 saying the queue was not read", code, stdout, stderr)
	}
}

// GET /api/v1/merge-window/repos/{owner}/{name}/tail serves the plan `envoy-dispatch
// merge-window-tail` prints. One database is seeded as TestMergeWindowTailPrintsThePlanFromTheDatabase
// seeds it, and the command and the router main builds read it under the same repository settings,
// the router given the window's repositories and their caps as main gives them. The command's own
// writer renders the route's answer into the command's output, line for line, but the moment each
// made its plan: for a plan that lists, with an entry being built and entries to remove, one that
// GitHub names no pull request for and one put in against a held verdict among them, and for a
// repository with no cap, whose plan lists nothing, saying why as the command does, with [] for both
// lists. A repository the window does not serve is 404 NOT_FOUND, naming it.
func TestMergeWindowTailRouteAndCommandPrintTheSamePlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedTailQueue(t, database)
	settings := map[string]string{
		"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets,acme/gadgets",
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3",
	}
	env := maps.Clone(settings)
	env["DATABASE_URL"] = database.Pool.Config().ConnString()
	boot := resolveWith(t, settings)
	handler := routerFor(t, boot, routes.AppContextOptions{Store: database, MergeWindowRepos: boot.MergeWindowRepos, MergeWindowQueueCaps: boot.MergeWindowQueueCaps})

	for _, row := range []struct {
		name, repo, path string
		exit             int
		lists            bool
	}{
		{name: "a plan that lists", repo: "acme/widgets", path: "Acme/Widgets", exit: 0, lists: true},
		{name: "a plan that lists nothing", repo: "acme/gadgets", path: "acme/gadgets", exit: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := runTail(env, row.repo)
			if code != row.exit || stderr != "" {
				t.Fatalf("merge-window-tail %s: exit %d, stdout %q, stderr %q; want exit %d and nothing on stderr", row.repo, code, stdout, stderr, row.exit)
			}
			response := getTail(handler, row.path)
			if response.Code != http.StatusOK {
				t.Fatalf("GET the tail of %s: %d %s, want 200", row.path, response.Code, response.Body.String())
			}
			var tail delivery.WindowTail
			if err := json.Unmarshal(response.Body.Bytes(), &tail); err != nil {
				t.Fatalf("decode the tail of %s: %v: %s", row.path, err, response.Body.String())
			}
			if lists := tail.Refused == "" && len(tail.Building) > 0 && len(tail.Remove) > 0; lists != row.lists {
				t.Errorf("the tail of %s = %+v; want a plan that lists both entries being built and entries to remove: %t", row.path, tail, row.lists)
			}
			if body := response.Body.String(); !row.lists && (!strings.Contains(body, `"building":[]`) || !strings.Contains(body, `"remove":[]`)) {
				t.Errorf("the tail of %s, which lists nothing, answered %s; want [] for building and remove", row.path, response.Body.String())
			}
			var rendered bytes.Buffer
			writeWindowTail(&rendered, tail)
			requireSamePlan(t, stdout, rendered.String())
		})
	}

	response := getTail(handler, "acme/other")
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != http.StatusNotFound || refusal.Code != "NOT_FOUND" || !strings.Contains(refusal.Error, "acme/other") {
		t.Errorf("GET the tail of acme/other, which the window does not serve: %d %s (%v); want 404 NOT_FOUND naming acme/other", response.Code, response.Body.String(), err)
	}
}

// getTail is GET /api/v1/merge-window/repos/<repo>/tail on handler with the shared agent token.
func getTail(handler http.Handler, repo string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/merge-window/repos/"+repo+"/tail", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// planMadeAt is the moment a plan's first line says it was made, which the command and the route
// each take from a clock of their own.
var planMadeAt = regexp.MustCompile(`this plan made at \S+$`)

// requireSamePlan fails t for each line where route, the text the command's writer renders from
// the route's answer, differs from command, the command's output, but the moment the first line
// says the plan was made.
func requireSamePlan(t *testing.T, command, route string) {
	t.Helper()
	commandLines, routeLines := strings.Split(command, "\n"), strings.Split(route, "\n")
	for _, lines := range [][]string{commandLines, routeLines} {
		lines[0] = planMadeAt.ReplaceAllLiteralString(lines[0], "this plan made at <its own clock>")
	}
	for k := range max(len(commandLines), len(routeLines)) {
		var printed, served string
		if k < len(commandLines) {
			printed = commandLines[k]
		}
		if k < len(routeLines) {
			served = routeLines[k]
		}
		if printed != served {
			t.Errorf("line %d: the command printed %q, and the route's plan renders %q", k+1, printed, served)
		}
	}
}

// Neither the command nor the API plans a removal in shadow mode, even above the configured cap.
// Requiring the check later makes the next read plan the first removal; removing the requirement
// clears the effective cap again without changing the queue or the setting.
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
		{name: "the exact check among other requirements", required: []string{"ci-ok", mergewindow.CheckRunName, "pr-title"}, cap: 3, remove: []int{9, 0, 8}},
		{name: "removing the requirement clears the cap", required: []string{"ci-ok"}},
		{name: "requiring it again restores the removal plan", required: []string{mergewindow.CheckRunName}, cap: 3, remove: []int{9, 0, 8}},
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
			response := getTail(handler, "acme/widgets")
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
				if tail.Refused != "acme/widgets has no queue cap" || len(tail.Building) != 0 ||
					!strings.Contains(response.Body.String(), `"building":[]`) || !strings.Contains(response.Body.String(), `"remove":[]`) {
					t.Errorf("the uncapped plan = %s, want a refusal and empty lists", response.Body.String())
				}
			} else if tail.Refused != "" || len(tail.Building) != 1 || tail.Building[0].Number != 7 {
				t.Errorf("the capped plan = %+v, want #7 being built and no refusal", tail)
			}
			var rendered bytes.Buffer
			writeWindowTail(&rendered, tail)
			requireSamePlan(t, stdout, rendered.String())
		})
	}
}
