package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var repairBootIssues = []struct{ key, status, parent string }{
	{"ACME-1", "done", ""},
	{"ACME-2", "backlog", "ACME-1"},
	{"ACME-3", "backlog", ""},
	{"ACME-4", "in_progress", "ACME-3"},
}

var repairBootListed = map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME"}

var repairBootAsked = []string{"/healthz", "/api/v1/issues/ACME-1"}

const (
	repairBootAskBound = 250 * time.Millisecond
	repairBootAskPause = 50 * time.Millisecond
)

<<<<<<< ours
||||||| base
// Hold the parent's owner lock so the test can distinguish a repair that blocks startup from
// one that happens to finish before the first request reaches the server.
func TestTheServerAnswersOnlyAfterTheParentStatusRepair(t *testing.T) {
	t.Parallel()
	database := closeOverAnOpenIssue(t)
	holder := lockIssue(t, database, "ACME-1")
	process := startRepairBoot(t, database, repairBootListed)
	asker := askDuringRepairBoot(t, process)
	testwait.Eventually(t, "the boot repair to wait for ACME-1's owner lock", func() bool {
		requireRepairBootRunning(t, process)
		_, answers := asker.state()
		if len(answers) > 0 {
			var status string
			if err := holder.QueryRow(t.Context(), `select status from issues where key = 'ACME-1'`).Scan(&status); err != nil {
				t.Fatalf("read ACME-1: %v", err)
			}
			t.Fatalf("GET %s answered %d before the repair acquired ACME-1's owner lock; ACME-1 is %s, want in_progress before serving",
				answers[0].path, answers[0].status, status)
		}
		waiting, err := storetest.SessionsBehind(t.Context(), database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return len(waiting) > 0
	})
	asker.waitUnanswered(t, process, "requests sent while the repair waits for the owner lock")

	released := time.Now()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release ACME-1's owner lock: %v", err)
	}
	answers := asker.untilAnswered(t, process)
	for _, answer := range answers {
		if answer.at.Before(released) {
			t.Errorf("GET %s was answered %s before the repair could store its reopen: %d %s",
				answer.path, released.Sub(answer.at), answer.status, answer.body)
		}
	}
	read := answers[slices.IndexFunc(answers, func(answer repairBootAnswer) bool { return answer.path == repairBootAsked[1] })]
	var issue struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(read.body, &issue); err != nil || read.status != http.StatusOK || issue.Status != "in_progress" {
		t.Errorf("the first answer of GET %s is %d %s (%v), want ACME-1 in_progress", read.path, read.status, read.body, err)
	}
	requireRepairBootIssues(t, database, repairBootRepaired())
	requireRepairBootComments(t, database, "ACME-1")
	if !strings.Contains(process.Output.String(), "reopened=1") {
		t.Errorf("the boot logged no count of one reopened issue:\n%s", process.Output.String())
	}
	requireRepairRule(t, process, true)
	stopRepairBoot(t, process)

	before := repairBootIssueRecord(t, database)
	restarted := startRepairBoot(t, database, repairBootListed)
	restarted.waitHealthy(t)
	if after := repairBootIssueRecord(t, database); after != before {
		t.Errorf("the second boot changed the repaired tree:\nbefore %s\nafter  %s", before, after)
	}
	stopRepairBoot(t, restarted)
}

func TestAStopDuringParentStatusRepairExitsCleanly(t *testing.T) {
	t.Parallel()
	database := closeOverAnOpenIssue(t)
	holder := lockIssue(t, database, "ACME-1")
	process := startRepairBoot(t, database, repairBootListed)
	testwait.Eventually(t, "the boot repair to wait for ACME-1's owner lock", func() bool {
		requireRepairBootRunning(t, process)
		waiting, err := storetest.SessionsBehind(t.Context(), database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return len(waiting) > 0
	})
	stopRepairBoot(t, process)
	requireRepairBootIssues(t, database, repairBootLoaded())
}

=======
func TestTheServerAnswersOnlyAfterTheParentStatusRepair(t *testing.T) {
	t.Parallel()
	database := closeOverAnOpenIssue(t)
	holder := lockIssue(t, database, "ACME-1")
	process := startRepairBoot(t, database, repairBootListed)
	asker := askDuringRepairBoot(t, process)
	testwait.Eventually(t, "the boot repair to wait for ACME-1's owner lock", func() bool {
		requireRepairBootRunning(t, process)
		_, answers := asker.state()
		if len(answers) > 0 {
			var status string
			if err := holder.QueryRow(t.Context(), `select status from issues where key = 'ACME-1'`).Scan(&status); err != nil {
				t.Fatalf("read ACME-1: %v", err)
			}
			t.Fatalf("GET %s answered %d before the repair acquired ACME-1's owner lock; ACME-1 is %s, want in_progress before serving",
				answers[0].path, answers[0].status, status)
		}
		waiting, err := storetest.SessionsBehind(t.Context(), database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return len(waiting) > 0
	})
	asker.waitUnanswered(t, process, "requests sent while the repair waits for the owner lock")

	released := time.Now()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release ACME-1's owner lock: %v", err)
	}
	answers := asker.untilAnswered(t, process)
	for _, answer := range answers {
		if answer.at.Before(released) {
			t.Errorf("GET %s was answered %s before the repair could store its reopen: %d %s",
				answer.path, released.Sub(answer.at), answer.status, answer.body)
		}
	}
	read := answers[slices.IndexFunc(answers, func(answer repairBootAnswer) bool { return answer.path == repairBootAsked[1] })]
	var issue struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(read.body, &issue); err != nil || read.status != http.StatusOK || issue.Status != "in_progress" {
		t.Errorf("the first answer of GET %s is %d %s (%v), want ACME-1 in_progress", read.path, read.status, read.body, err)
	}
	requireRepairBootIssues(t, database, repairBootRepaired())
	requireRepairBootComments(t, database, "ACME-1")
	if !strings.Contains(process.Output.String(), "reopened=1") {
		t.Errorf("the boot logged no count of one reopened issue:\n%s", process.Output.String())
	}
	requireRepairRule(t, process, true)
	stopRepairBoot(t, process)

	before := repairBootIssueRecord(t, database)
	restarted := startRepairBoot(t, database, repairBootListed)
	restarted.waitHealthy(t)
	if after := repairBootIssueRecord(t, database); after != before {
		t.Errorf("the second boot changed the repaired tree:\nbefore %s\nafter  %s", before, after)
	}
	stopRepairBoot(t, restarted)
}

func TestAStopDuringParentStatusRepairExitsCleanly(t *testing.T) {
	t.Parallel()
	database := closeOverAnOpenIssue(t)
	holder := lockIssue(t, database, "ACME-1")
	process := startRepairBoot(t, database, repairBootListed)
	testwait.Eventually(t, "the boot repair to wait for ACME-1's owner lock", func() bool {
		requireRepairBootRunning(t, process)
		waiting, err := storetest.SessionsBehind(t.Context(), database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return len(waiting) > 0
	})
	stopRepairBoot(t, process)
	requireRepairBootIssues(t, database, repairBootLoaded())
}

>>>>>>> theirs
func TestTheParentStatusRepairValidatesTheProjectList(t *testing.T) {
	t.Parallel()

	t.Run("no project listed", func(t *testing.T) {
		database := closeOverAnOpenIssue(t)
		before := repairBootIssueRecord(t, database)
		process := startRepairBoot(t, database, nil)
		process.waitHealthy(t)
		if after := repairBootIssueRecord(t, database); after != before {
			t.Errorf("the boot with no project listed changed the issues, their comments or their events:\nbefore %s\nafter  %s", before, after)
		}
		requireRepairBootIssues(t, database, repairBootLoaded())
		requireRepairRule(t, process, false)
		stopRepairBoot(t, process)
	})

	t.Run("a project that no row has", func(t *testing.T) {
		database := closeOverAnOpenIssue(t)
		before := repairBootIssueRecord(t, database)
		process := startRepairBoot(t, database, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME,NOPE"})
		process.WaitExit(t, "the refusal of a project that no row has")
		if code := process.Cmd.ProcessState.ExitCode(); code == 0 || !strings.Contains(process.Output.String(), "NOPE") {
			t.Errorf("Dispatch with DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME,NOPE exited %d, want a refusal that names NOPE:\n%s", code, process.Output.String())
		}
		if after := repairBootIssueRecord(t, database); after != before {
			t.Errorf("the refused boot changed the issues, their comments or their events:\nbefore %s\nafter  %s", before, after)
		}
	})
}

func closeOverAnOpenIssue(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ('ACME', 'Acme', 'alice', $1)`,
		len(repairBootIssues)+1); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	for index, issue := range repairBootIssues {
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank, closed_at)
			values ($1, 'ACME', $2, $3, $4::text, nullif($5::text, ''), '{"kind":"user","id":"alice"}', $6,
			        case when $4::text = 'done' then now() end)
		`, issue.key, index+1, "Issue "+issue.key, issue.status, issue.parent, fmt.Sprintf("U%06d", index+1)); err != nil {
			t.Fatalf("load %s: %v", issue.key, err)
		}
	}
	return database
}

func repairBootLoaded() map[string]string {
	loaded := make(map[string]string, len(repairBootIssues))
	for _, issue := range repairBootIssues {
		loaded[issue.key] = issue.status + " " + cmp.Or(issue.parent, "-")
	}
	return loaded
}

func repairBootRepaired() map[string]string {
	repaired := repairBootLoaded()
	repaired["ACME-1"] = "in_progress -"
	return repaired
}

func requireRepairBootIssues(t *testing.T, database *store.Store, want map[string]string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select key, status || ' ' || coalesce(parent_key, '-') from issues`)
	if err != nil {
		t.Fatalf("read the issues: %v", err)
	}
	got := map[string]string{}
	var key, issue string
	if _, err := pgx.ForEachRow(rows, []any{&key, &issue}, func() error {
		got[key] = issue
		return nil
	}); err != nil {
		t.Fatalf("read the issues: %v", err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("the issues are %v, want %v", got, want)
	}
}

func requireRepairBootComments(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	var commented []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(issue_key order by issue_key), '{}') from comments
		where author ->> 'kind' = 'system' and author ->> 'id' = 'parent-status-rule'
	`).Scan(&commented); err != nil {
		t.Fatalf("read the repair's comments: %v", err)
	}
	if !slices.Equal(commented, keys) {
		t.Errorf("Dispatch's system actor commented on %q, want one comment on each of %q", commented, keys)
	}
}

func repairBootIssueRecord(t *testing.T, database *store.Store) string {
	t.Helper()
	var record string
	if err := database.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
			'issues', (select coalesce(jsonb_agg(jsonb_build_array(key, status, parent_key, last_seq) order by key), '[]') from issues),
			'comments', (select coalesce(jsonb_agg(to_jsonb(c) order by c.id), '[]') from comments c),
			'events', (select coalesce(jsonb_agg(to_jsonb(e) order by e.id), '[]') from events e)
		)::text
	`).Scan(&record); err != nil {
		t.Fatalf("read the issues, their comments and their events: %v", err)
	}
	return record
}

func startRepairBoot(t *testing.T, database *store.Store, env map[string]string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: env})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	return process
}

func requireRepairBootRunning(t *testing.T, process *dispatchProcess) {
	t.Helper()
	select {
	case <-process.Exited:
		t.Fatalf("Dispatch exited during its boot. %s", process.exitCause())
	default:
	}
}

func requireRepairRule(t *testing.T, process *dispatchProcess, on bool) {
	t.Helper()
	answer := process.send(t, http.MethodPatch, "/api/v1/issues/ACME-3", `{"status":"done"}`, asUser(dispatchTestLogin))
	switch {
	case on && (answer.status != http.StatusConflict || answer.code() != "PARENT_STATUS_CONFLICT"):
		t.Errorf("with the rule in ACME, a close of ACME-3 over ACME-4 in work answered %s, want 409 PARENT_STATUS_CONFLICT", answer)
	case !on && answer.status != http.StatusOK:
		t.Errorf("with the rule in no project, a close of ACME-3 over ACME-4 in work answered %s, want 200", answer)
	}
}

func stopRepairBoot(t *testing.T, process *dispatchProcess) {
	t.Helper()
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
}

type repairBootAnswer struct {
	path   string
	at     time.Time
	status int
	body   []byte
}

type repairBootAsker struct {
	stop    context.CancelFunc
	running sync.WaitGroup

	mu         sync.Mutex
	unanswered map[string]int
	answers    []repairBootAnswer
}

func askDuringRepairBoot(t *testing.T, process *dispatchProcess) *repairBootAsker {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	asker := &repairBootAsker{stop: cancel, unanswered: map[string]int{}}
	t.Cleanup(asker.halt)
	for _, path := range repairBootAsked {
		request, err := http.NewRequest(http.MethodGet, process.url(path), nil)
		if err != nil {
			t.Fatalf("build GET %s: %v", path, err)
		}
		request.Header = asUser(dispatchTestLogin)
		asker.running.Go(func() {
			for ctx.Err() == nil {
				asker.ask(ctx, request, path)
			}
		})
	}
	return asker
}

func (a *repairBootAsker) ask(ctx context.Context, request *http.Request, path string) {
	bounded, cancel := context.WithTimeout(ctx, repairBootAskBound)
	defer cancel()
	response, err := dispatchTestClient.Do(request.Clone(bounded))
	if err != nil {
		if ctx.Err() == nil {
			a.mu.Lock()
			a.unanswered[path]++
			a.mu.Unlock()
		}
		return
	}
	at := time.Now()
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	a.mu.Lock()
	a.answers = append(a.answers, repairBootAnswer{path: path, at: at, status: response.StatusCode, body: body})
	a.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(repairBootAskPause):
	}
}

func (a *repairBootAsker) state() (map[string]int, []repairBootAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.unanswered), slices.Clone(a.answers)
}

func (a *repairBootAsker) halt() {
	a.stop()
	a.running.Wait()
}

func (a *repairBootAsker) waitUnanswered(t *testing.T, process *dispatchProcess, what string) {
	t.Helper()
	before, _ := a.state()
	testwait.Eventually(t, what, func() bool {
		requireRepairBootRunning(t, process)
		unanswered, answers := a.state()
		if len(answers) > 0 {
			t.Fatalf("GET %s was answered while the test held the repair: %d %s", answers[0].path, answers[0].status, answers[0].body)
		}
		for _, path := range repairBootAsked {
			if unanswered[path] < before[path]+2 {
				return false
			}
		}
		return true
	})
}

func (a *repairBootAsker) untilAnswered(t *testing.T, process *dispatchProcess) []repairBootAnswer {
	t.Helper()
	testwait.Eventually(t, "an answer of 200 to each request, once the process has joined the registry", func() bool {
		requireRepairBootRunning(t, process)
		if !strings.Contains(process.Output.String(), registeredLine) {
			return false
		}
		_, answers := a.state()
		for _, path := range repairBootAsked {
			if !slices.ContainsFunc(answers, func(answer repairBootAnswer) bool { return answer.path == path && answer.status == http.StatusOK }) {
				return false
			}
		}
		return true
	})
	a.halt()
	_, answers := a.state()
	slices.SortFunc(answers, func(x, y repairBootAnswer) int { return x.at.Compare(y.at) })
	return answers
}
