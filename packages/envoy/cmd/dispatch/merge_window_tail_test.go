package main

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestMergeWindowTailRequiresTheWindowCheck(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedTailQueue(t, database)
	env := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3"}
	for _, row := range []struct {
		name     string
		required []string
		capped   bool
	}{
		{name: "no required checks", required: []string{}},
		{name: "an unrelated required check", required: []string{"ci-ok"}},
		{name: "the exact check among other requirements", required: []string{"ci-ok", checknames.MergeWindowCheck, "pr-title"}, capped: true},
		{name: "removing the requirement clears the cap", required: []string{"ci-ok"}},
		{name: "requiring it again restores the removal plan", required: []string{checknames.MergeWindowCheck}, capped: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(t.Context(), `update merge_window_repositories set required_checks = $1 where repo = 'acme/widgets'`, row.required); err != nil {
				t.Fatal(err)
			}
			exit, want := 1, "lists nothing: "
			if row.capped {
				exit, want = 0, "remove, tail first:\n  place 4: #9 at head-9 (QUEUED), put in against a held verdict\n  place 3: an entry GitHub names no pull request for (QUEUED)\n  place 2: #8 at head-8 (QUEUED)\n"
			}
			code, stdout, stderr := runTail(env, "acme/widgets")
			if code != exit || stderr != "" || !strings.Contains(stdout, want) || !row.capped && strings.Contains(stdout, "place") {
				t.Errorf("merge-window-tail: exit %d, stdout %q, stderr %q; want exit %d, nothing on stderr and %q", code, stdout, stderr, exit, want)
			}
		})
	}
}
