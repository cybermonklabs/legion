package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const accessDeniedCode = 497

var repositoryLanes = []struct{ table, view, stream, lane string }{
	{"github_deliveries", "github_deliveries_public", "ENVOY_NOTIFICATIONS", "github"},
	{"ci_jobs", "ci_jobs_public", "ENVOY_CI_EVENTS", "ci"},
	{"ci_runs", "ci_runs_public", "ENVOY_CI_EVENTS", "ci"},
	{"ci_markers", "ci_markers_public", "ENVOY_CI_EVENTS", "ci"},
}

func repositoryEnvelopeRows(t *testing.T, repository string) []string {
	t.Helper()
	owner, name, _ := strings.Cut(repository, "/")
	tag := strings.ToLower(name)
	repo := map[string]any{"full_name": repository, "name": name, "owner": map[string]any{"login": owner}}
	sha := "0123456789abcdef0123456789abcdef01234567"
	review := map[string]any{
		"action":     "submitted",
		"repository": repo,
		"pull_request": map[string]any{"number": 7, "title": "the title of a pull request of " + repository, "user": map[string]any{"login": "olga"},
			"head": map[string]any{"sha": sha}, "html_url": "https://github.com/" + repository + "/pull/7"},
		"review": map[string]any{"id": 99, "body": "the body of a review on " + repository, "state": "commented",
			"user": map[string]any{"login": "olga"}, "html_url": "https://github.com/" + repository + "/pull/7#r99",
			"submitted_at": "2026-12-18T10:00:00Z", "commit_id": sha},
	}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "pull_request_review", Delivery: "guid-review-" + tag, EventID: "evt-review-" + tag, Body: review}, "@legion")
	if len(envelopes) == 0 {
		t.Fatalf("contracts.GithubEnvelopes built nothing for a review on %s", repository)
	}
	job := map[string]any{"action": "completed", "repository": repo,
		"workflow_job": map[string]any{"id": 501, "run_id": 77, "run_attempt": 1, "name": "the job of " + repository, "workflow_name": "CI",
			"head_branch": "a branch of " + repository, "head_sha": sha, "status": "completed", "conclusion": "success"}}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	jobInput := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: "guid-job-" + tag, EventID: "evt-job-" + tag, Body: job}
	markerInput := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: "guid-marker-" + tag, EventID: "evt-marker-" + tag, Body: job}
	run := map[string]any{"action": "completed", "repository": repo,
		"workflow_run": map[string]any{"id": 6600, "run_attempt": 1, "workflow_id": 901, "name": "CI", "path": ".github/workflows/ci.yaml",
			"event": "push", "status": "completed", "conclusion": "success", "head_branch": "a branch of " + repository, "head_sha": sha}}
	rawRun, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	runInput := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowRun, Delivery: "guid-run-" + tag, EventID: "evt-run-" + tag, Body: run}
	var rows []string
	add := func(stream string, envelope contracts.Envelope) {
		body, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": stream, "subject": envelope.Topic, "body": string(body)})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, string(row))
	}
	for _, envelope := range envelopes {
		add("ENVOY_NOTIFICATIONS", envelope)
	}
	add("ENVOY_CI_EVENTS", contracts.GithubCIEnvelope(jobInput, raw))
	add("ENVOY_CI_EVENTS", contracts.GithubCIMarkerEnvelope(markerInput, 1100000, "too large to publish whole"))
	add("ENVOY_CI_EVENTS", contracts.GithubCIEnvelope(runInput, rawRun))
	return rows
}

func repositoriesSeen(t *testing.T, eventStore *telemetrytest.Store, login telemetry.Login, table string) string {
	t.Helper()
	return eventStore.Query(t, login, "SELECT arraySort(groupUniqArray(repository)) FROM events."+table)
}

func freshRepositoryRows(t *testing.T, eventStore *telemetrytest.Store, stream, lane, repositories string) (fresh, held int) {
	t.Helper()
	number := func(login telemetry.Login, query string) int {
		answer := eventStore.Query(t, login, query)
		n, err := strconv.Atoi(answer)
		if err != nil {
			t.Fatalf("%s answered %q, not a count", query, answer)
		}
		return n
	}
	fresh = number(telemetrytest.Reader, "SELECT sum(row_count) FROM events.bus_freshness WHERE stream = '"+stream+"' AND lane = '"+lane+"'")
	for _, each := range repositoryLanes {
		if each.lane == lane {
			held += number(telemetrytest.Admin, "SELECT count() FROM events."+each.table+" WHERE repository IN ("+repositories+")")
		}
	}
	return fresh, held
}

func TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository(t *testing.T) {
	eventStore := telemetrytest.Start(t, telemetrytest.EnvOptions())
	eventStore.MigrateSchema(t)
	eventStore.GrantReaders(t)
	eventStore.StartReader(t)
	ctx := t.Context()
	admin := eventStore.Client(telemetrytest.Admin)
	database := openEventStorePostgres(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner, visibility) values
			('PRIV', 'Private', 'olga@example.com', 'olga@example.com', 'private'),
			('PUB', 'Public', 'olga@example.com', 'olga@example.com', 'public');
	`); err != nil {
		t.Fatalf("seed a private and a public project: %v", err)
	}
	setDefaultRepository(t, database.Pool, "PRIV", "acme/priv-default")
	setDefaultRepository(t, database.Pool, "PUB", "acme/pub-default")
	createIssueNaming(t, database.Pool, "PRIV-1", "PRIV", 1, "acme/priv-issue")
	createIssueNaming(t, database.Pool, "PRIV-2", "PRIV", 2, "acme/shared")
	createIssueNaming(t, database.Pool, "PUB-1", "PUB", 1, "acme/pub-issue")
	everybodys := []string{"acme/shared"}
	snapshot, err := projectVisibilities(database.Pool, everybodys)(ctx)
	if err != nil {
		t.Fatalf("read the boot snapshot: %v", err)
	}
	read := map[string]telemetry.Visibility{}
	for _, project := range snapshot {
		read[project.Project] = project
	}
	if priv := read["PRIV"]; priv.Visibility != model.ProjectPrivate || !slices.Equal(priv.Repositories, []string{"acme/priv-default", "acme/priv-issue"}) {
		t.Errorf("the snapshot reads PRIV as %q with repositories %q, want private with acme/priv-default and acme/priv-issue", priv.Visibility, priv.Repositories)
	}

	var rows []string
	for _, repository := range []string{"Acme/Priv-Default", "acme/priv-issue", "acme/pub-default", "acme/pub-issue", "acme/loose-repo", "acme/shared"} {
		rows = append(rows, repositoryEnvelopeRows(t, repository)...)
	}
	if err := eventStore.Client(telemetrytest.Connect).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+strings.Join(rows, "\n")+"\n"); err != nil {
		t.Fatalf("insert the GitHub and CI rows as the reader: %v", err)
	}
	all := "['acme/loose-repo','acme/priv-default','acme/priv-issue','acme/pub-default','acme/pub-issue','acme/shared']"
	public := "['acme/loose-repo','acme/pub-default','acme/pub-issue','acme/shared']"
	for _, lane := range repositoryLanes {
		if stored := repositoriesSeen(t, eventStore, telemetrytest.Admin, lane.table); stored != all {
			t.Fatalf("events.%s holds rows of %s, want a row of each of %s, so a view's want of a row is its filter's doing", lane.table, stored, all)
		}
		if _, err := eventStore.Client(telemetrytest.Reader).Query(ctx, "SELECT count() FROM events."+lane.table); !telemetry.IsCode(err, accessDeniedCode) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", lane.table, err)
		}
	}
	seen := func(when, want string) {
		t.Helper()
		for _, lane := range repositoryLanes {
			if got := repositoriesSeen(t, eventStore, telemetrytest.Reader, lane.view); got != want {
				t.Errorf("%s, legion_reader reads rows of %s in events.%s, want %s", when, got, lane.view, want)
			}
		}
	}
	seen("before any snapshot", "[]")

	schema := eventStore.Client(telemetrytest.Schema)
	if err := telemetry.StoreSnapshot(ctx, schema, snapshot); err != nil {
		t.Fatalf("store the boot snapshot: %v", err)
	}
	seen("after Dispatch's boot snapshot", public)
	for _, lane := range []struct{ stream, lane string }{{"ENVOY_NOTIFICATIONS", "github"}, {"ENVOY_CI_EVENTS", "ci"}} {
		if fresh, held := freshRepositoryRows(t, eventStore, lane.stream, lane.lane, "'acme/loose-repo', 'acme/pub-default', 'acme/pub-issue', 'acme/shared'"); fresh != held || held == 0 {
			t.Errorf("events.bus_freshness counts %d rows for lane %s, want %d, its rows of acme/loose-repo, acme/shared and PUB's repositories", fresh, lane.lane, held)
		}
	}

	withoutRepositories := slices.Clone(snapshot)
	for index := range withoutRepositories {
		withoutRepositories[index].Repositories = nil
	}
	storeLater := func(projects []telemetry.Visibility) {
		t.Helper()
		eventStore.AwaitLaterVisibilityWrite(t)
		if err := telemetry.StoreSnapshot(ctx, schema, projects); err != nil {
			t.Fatalf("store a later boot's snapshot: %v", err)
		}
	}
	withPrivatePublic := slices.Clone(snapshot)
	for index := range withPrivatePublic {
		withPrivatePublic[index].Visibility = model.ProjectPublic
	}
	worker := func() *telemetry.Snapshot {
		t.Helper()
		cfg := telemetry.Config{URL: eventStore.URL, Schema: telemetrytest.Schema}
		if !telemetry.Run(ctx, cfg, telemetry.Unlocked, clock.Real(), time.Hour) {
			t.Fatal("a worker's boot did not end its migrations")
		}
		return telemetry.NewSnapshot(cfg)
	}
	pass := func(of string, stored *telemetry.Snapshot, want int) {
		t.Helper()
		eventStore.AwaitLaterVisibilityWrite(t)
		if changed, err := stored.Update(ctx, projectVisibilities(database.Pool, everybodys), true); err != nil || changed != want {
			t.Errorf("%s stored %d projects, %v; want %d", of, changed, err, want)
		}
	}
	running, another := worker(), worker()
	for _, late := range []struct {
		read      string
		snapshot  []telemetry.Visibility
		corrected int
	}{
		{"no repository", withoutRepositories, 2},
		{"PRIV public", withPrivatePublic, 1},
	} {
		storeLater(late.snapshot)
		for _, lane := range repositoryLanes {
			got := repositoriesSeen(t, eventStore, telemetrytest.Reader, lane.view)
			if !strings.Contains(got, "'acme/priv-default'") || !strings.Contains(got, "'acme/priv-issue'") {
				t.Errorf("control: after a late snapshot that read %s, legion_reader reads rows of %s in events.%s, not PRIV's, so the check cannot fail", late.read, got, lane.view)
			}
		}
		pass("a running worker's pass after a stopped worker's late snapshot that read "+late.read, running, late.corrected)
		seen("after a running worker corrects a late snapshot that read "+late.read, public)
		for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
			if err := admin.Exec(ctx, "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
				t.Fatalf("merge the rows of events.%s: %v", table, err)
			}
		}
		seen("once ClickHouse merged the corrected rows", public)
		pass("another worker's pass after the correction", another, 0)
		pass("the first worker's next pass", running, 0)
	}

	for _, project := range []string{"PRIV", "PUB"} {
		data, err := json.Marshal(model.Event{ID: 2, Project: project, Type: "project.access_changed",
			Actor: model.Actor{Kind: "session", ID: "ses_repositories"}, CreatedAt: time.Now().UTC(),
			Payload: model.ProjectAccessEventPayload{Project: project, Change: model.AccessVisibilityChanged, Visibility: model.ProjectPrivate}})
		if err != nil {
			t.Fatal(err)
		}
		telemetrytest.Direct(t, eventStore, telemetrytest.Publish{Route: "dispatch-outbox", Event: data})
	}
	eventStore.Settle(t)
	seen("after PRIV and PUB are made private by events that name no repository", "['acme/loose-repo','acme/shared']")

	for _, lane := range repositoryLanes {
		before := "SELECT * FROM events." + lane.table
		if lane.table == "github_deliveries" {
			before += " WHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects)"
		}
		if err := admin.Exec(ctx, "CREATE OR REPLACE VIEW events."+lane.view+" DEFINER = CURRENT_USER SQL SECURITY DEFINER AS "+before); err != nil {
			t.Fatalf("control: events.%s as it was before the repository filter: %v", lane.view, err)
		}
		if got := repositoriesSeen(t, eventStore, telemetrytest.Reader, lane.view); !strings.Contains(got, "'acme/priv-default'") {
			t.Errorf("control: events.%s as it was before the repository filter shows legion_reader rows of %s, none of acme/priv-default, so the check cannot fail", lane.view, got)
		} else {
			t.Logf("control: events.%s as it was before the repository filter shows legion_reader rows of %s", lane.view, got)
		}
	}
}

const repositoryNamedAfterBootHiddenWithin = 15 * time.Second

func seedProjectBeforeBoot(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx, booted := t.Context(), uniqueProjectKey(t, "PB")
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ('olga@example.com', 'full') on conflict do nothing`); err != nil {
		t.Fatalf("seed a person before Dispatch boots: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, owner, visibility) values ($1, 'At boot', 'olga@example.com', 'olga@example.com', 'public')`, booted); err != nil {
		t.Fatalf("seed a project before Dispatch boots: %v", err)
	}
	return booted
}

func TestLegionReaderReadsNoRowOfARepositoryAPrivateProjectNamesAfterBoot(t *testing.T) {
	eventStore := telemetrytest.Start(t, telemetrytest.EnvOptions())
	database := openEventStorePostgres(t)
	booted := seedProjectBeforeBoot(t, database)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: eventStore.NATSURL, SkipProvision: true, Env: map[string]string{
		"DISPATCH_CLICKHOUSE_URL":             eventStore.URL,
		"DISPATCH_CLICKHOUSE_SCHEMA_USER":     telemetrytest.Schema.User,
		"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": telemetrytest.Schema.Password,
	}})
	process.waitHealthy(t)
	process.awaitLoggedLine(t, logLine(eventStoreProjectsBootLine))
	if snapshot := eventStore.Query(t, telemetrytest.Admin, "SELECT count() FROM events.project_visibility WHERE is_snapshot = 1 AND project_key = '"+booted+"'"); snapshot == "0" {
		t.Fatalf("the boot stored no snapshot row of %s, so the public views read no repository at all", booted)
	}
	requireARepositoryNamedAfterBootIsHidden(t, eventStore, database, process)
}

const oldestWaitingMigration = "20261227063300"

// A worker that keeps the list alone leaves a store's waiting migrations alone, and the list it
// keeps hides a repository a private project names later.
// Control: a worker that runs the migrations in spite of the login records the versions that wait.
func TestAWorkerThatKeepsTheListAloneHidesARepositoryNamedLater(t *testing.T) {
	eventStore := telemetrytest.Start(t, telemetrytest.EnvOptions())
	database := openEventStorePostgres(t)
	booted := seedProjectBeforeBoot(t, database)
	held := recordedVersions(t, eventStore)
	if len(held) == 0 || slices.ContainsFunc(held, func(version string) bool { return version >= oldestWaitingMigration }) {
		t.Fatalf("the store records the versions %v, want some and none from %s on, so that a worker has migrations to leave alone", held, oldestWaitingMigration)
	}
	first := telemetry.NewSnapshot(telemetry.Config{URL: eventStore.URL, Schema: telemetrytest.Schema})
	if stored, err := first.Update(t.Context(), projectVisibilities(database.Pool, nil), true); err != nil || stored == 0 {
		t.Fatalf("the first list stored %d projects, %v; want %s", stored, err, booted)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: eventStore.NATSURL, SkipProvision: true, Env: map[string]string{
		"DISPATCH_CLICKHOUSE_URL":               eventStore.URL,
		"DISPATCH_CLICKHOUSE_PROJECTS_USER":     telemetrytest.Schema.User,
		"DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD": telemetrytest.Schema.Password,
	}})
	process.waitHealthy(t)
	process.awaitLoggedLine(t, logLine(eventStoreProjectsBootLine))
	requireARepositoryNamedAfterBootIsHidden(t, eventStore, database, process)
	if after := recordedVersions(t, eventStore); !slices.Equal(after, held) {
		t.Errorf("a worker that keeps the list alone left the store with the versions %v, want the %d it held before: %v", after, len(held), held)
	}
	if process.loggedLine(eventStoreStartLine) {
		t.Errorf("a worker that keeps the list alone logged %s:\n%s", eventStoreStartLine, process.Output)
	}
}

func requireARepositoryNamedAfterBootIsHidden(t *testing.T, eventStore *telemetrytest.Store, database *store.Store, process *dispatchProcess) {
	t.Helper()
	ctx := t.Context()
	eventStore.GrantReaders(t)

	tag := strings.ToLower(uniqueProjectKey(t, ""))
	added, public := "acme/added-"+tag, "acme/public-"+tag
	other, private := uniqueProjectKey(t, "PO"), uniqueProjectKey(t, "PV")
	for _, project := range []string{other, private} {
		process.createProject(t, project, "A project made after Dispatch started")
	}
	if _, err := database.Pool.Exec(ctx, "update projects set visibility = 'private' where key = $1", private); err != nil {
		t.Fatalf("make %s private: %v", private, err)
	}
	name := func(project, repository string) {
		t.Helper()
		if _, err := process.tryCall(http.MethodPut, "/api/v1/projects/"+project+"/default-repository", fmt.Sprintf(`{"repo":%q}`, repository), http.StatusOK); err != nil {
			t.Fatalf("name %s %s's default repository: %v", repository, project, err)
		}
	}
	name(other, public)

	var rows []string
	for _, repository := range []string{added, public} {
		rows = append(rows, repositoryEnvelopeRows(t, repository)...)
	}
	if err := eventStore.Client(telemetrytest.Admin).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+strings.Join(rows, "\n")+"\n"); err != nil {
		t.Fatalf("insert the GitHub and CI rows: %v", err)
	}
	named := "'" + added + "', '" + public + "'"
	seen := func(login telemetry.Login, view string) string {
		t.Helper()
		return repositoriesSeen(t, eventStore, login, view+" WHERE repository IN ("+named+")")
	}
	both := "['" + added + "','" + public + "']"
	for _, lane := range repositoryLanes {
		if stored := seen(telemetrytest.Admin, lane.table); stored != both {
			t.Fatalf("events.%s holds rows of %s, want a row of each of %s", lane.table, stored, named)
		}
		if got := seen(telemetrytest.Reader, lane.view); got != both {
			t.Fatalf("before %s names %s, legion_reader reads rows of %s in events.%s, want %s: no project names %s yet", private, added, got, lane.view, both, added)
		}
	}
	t.Logf("before %s, private, names %s, legion_reader reads rows of %s in each lane's view", private, added, both)

	namedAt := time.Now()
	name(private, added)
	deadline := namedAt.Add(repositoryNamedAfterBootHiddenWithin)
	views := make([]string, 0, len(repositoryLanes))
	for _, lane := range repositoryLanes {
		views = append(views, lane.view)
	}
	got := both
	poll := func(check func() bool) {
		testwait.Until(t, "each lane's view to leave out "+added+" or the bound to pass", func() (string, bool) { return got, check() })
	}
	if view, hidden := hiddenBy(deadline, time.Now, poll, views, func(view string) bool {
		got = seen(telemetrytest.Reader, view)
		return got == "['"+public+"']"
	}); !hidden {
		t.Fatalf("%s after the private project %s named %s, legion_reader still reads rows of %s in events.%s, want of %s alone\nevents.project_visibility holds (project, visibility, event id, snapshot, repositories):\n%s",
			repositoryNamedAfterBootHiddenWithin, private, added, got, view, public,
			eventStore.Query(t, telemetrytest.Admin, "SELECT project_key, visibility, event_id, is_snapshot, repositories FROM events.project_visibility WHERE project_key IN ('"+other+"', '"+private+"') ORDER BY project_key, event_id, is_snapshot, written_at"))
	}
	t.Logf("%s after the private project %s named %s, legion_reader reads rows of %s alone in each lane's view", time.Since(namedAt).Round(100*time.Millisecond), private, added, public)
}

func hiddenBy(deadline time.Time, now func() time.Time, poll func(check func() bool), views []string, hidden func(view string) bool) (string, bool) {
	for _, view := range views {
		late := false
		poll(func() bool {
			ok := hidden(view)
			late = now().After(deadline)
			return ok || late
		})
		if late {
			return view, false
		}
	}
	return "", true
}

func TestARepositoryCountsHiddenOnlyWhenEveryCheckEndsByTheDeadline(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	deadline := start.Add(repositoryNamedAfterBootHiddenWithin)
	views := []string{"github_deliveries_public", "ci_jobs_public", "ci_runs_public", "ci_markers_public"}
	run := func(lastCheck time.Duration, hiddenAfter int) (string, bool, int, time.Duration) {
		at, calls := start, 0
		view, hidden := hiddenBy(deadline, func() time.Time { return at }, func(check func() bool) {
			for !check() {
				at = at.Add(100 * time.Millisecond)
			}
		}, views, func(view string) bool {
			calls++
			if view == views[len(views)-1] {
				at = at.Add(lastCheck)
			}
			return calls > hiddenAfter
		})
		return view, hidden, calls, at.Sub(start)
	}
	if view, hidden, calls, elapsed := run(16*time.Second, 0); hidden || view != "ci_markers_public" || calls != 4 {
		t.Errorf("three immediate successes and a last check that succeeds after %s: hidden=%t view=%q calls=%d, want not hidden at ci_markers_public after 4 calls", elapsed, hidden, view, calls)
	}
	if view, hidden, calls, elapsed := run(14*time.Second, 0); !hidden || calls != 4 {
		t.Errorf("control: three immediate successes and a last check that succeeds after %s: hidden=%t view=%q calls=%d, want hidden after 4 calls", elapsed, hidden, view, calls)
	}
	if view, hidden, calls, elapsed := run(0, 1<<30); hidden || view != "github_deliveries_public" {
		t.Errorf("a repository that never leaves: hidden=%t view=%q calls=%d elapsed=%s, want not hidden at github_deliveries_public", hidden, view, calls, elapsed)
	}
}

// A worker that starts while a replica is silent waits for it in the migrations' first statement,
// and tries again without end. That replica joins after the first migrations: each statement waits
// for every replica, and with two of them the migrations take most of a case's time limit.
// Control: a worker that keeps the projects only once the migrations end shows legion_reader the
// rows of a repository a private project names here.
func TestARepositoryNamedWhileAReplicaIsSilentIsHiddenFromPublicReaders(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.Replicas = 2
	eventStore := telemetrytest.Start(t, options)
	ctx, database := t.Context(), openEventStorePostgres(t)
	private := uniqueProjectKey(t, "PV")
	added := "acme/added-" + strings.ToLower(uniqueProjectKey(t, ""))
	change := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	change("seed a person", `insert into people (email, member_kind) values ('olga@example.com', 'full') on conflict do nothing`)
	change("seed a project", `insert into projects (key, name, default_assignee, owner) values ($1, 'Private', 'olga@example.com', 'olga@example.com')`, private)
	change("make it private", `update projects set visibility = 'private' where key = $1`, private)

	cfg := telemetry.Config{URL: eventStore.URL, Schema: telemetrytest.Schema}
	silent := eventStore.Servers()[1]
	onSilent := func(statement string) {
		t.Helper()
		if err := eventStore.ServerClient(t, silent, telemetrytest.Admin).Exec(ctx, statement); err != nil {
			t.Fatalf("%s on %s: %v", statement, silent, err)
		}
	}
	engine, err := eventStore.Client(telemetrytest.Admin).Query(ctx, "SELECT engine_full FROM system.databases WHERE name = 'events' FORMAT TabSeparatedRaw")
	if err != nil {
		t.Fatalf("read the engine of the events database: %v", err)
	}
	onSilent("DROP DATABASE events SYNC")
	if !telemetry.Run(ctx, cfg, database.WithClickHouseMigrationKey, clock.Real(), time.Hour) {
		t.Fatal("the first worker's boot did not end its migrations")
	}
	if stored, err := telemetry.NewSnapshot(cfg).Update(ctx, projectVisibilities(database.Pool, nil), true); err != nil || stored == 0 {
		t.Fatalf("the first worker's pass stored %d projects, %v; want its snapshot", stored, err)
	}
	onSilent("CREATE DATABASE events ENGINE = " + strings.TrimSpace(engine))
	eventStore.GrantReaders(t)

	rows := strings.Join(repositoryEnvelopeRows(t, added), "\n") + "\n"
	if err := eventStore.Client(telemetrytest.Admin).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+rows); err != nil {
		t.Fatalf("insert the GitHub and CI rows: %v", err)
	}
	seen := func(view string) string {
		t.Helper()
		return repositoriesSeen(t, eventStore, telemetrytest.Reader, view+" WHERE repository = '"+added+"'")
	}
	views := make([]string, 0, len(repositoryLanes))
	for _, lane := range repositoryLanes {
		if got := seen(lane.view); got != "['"+added+"']" {
			t.Fatalf("before %s names %s, legion_reader reads rows of %s in events.%s, want of %s", private, added, got, lane.view, added)
		}
		views = append(views, lane.view)
	}

	eventStore.KillServer(t, silent)
	running, stop := context.WithCancel(ctx)
	wake := make(chan struct{}, 1)
	var worker sync.WaitGroup
	defer worker.Wait()
	defer stop()
	worker.Go(func() { runEventStore(running, cfg, database, nil, wake) })
	waiting := func() string {
		t.Helper()
		answer, err := eventStore.Client(telemetrytest.Admin).Query(ctx, "SELECT count() FROM system.processes WHERE query LIKE 'CREATE TABLE IF NOT EXISTS events.legion_schema_versions%' FORMAT TabSeparatedRaw")
		if err != nil {
			t.Fatalf("read the running statements: %v", err)
		}
		return strings.TrimSpace(answer)
	}
	testwait.Until(t, "the migrations' first statement to wait for the silent replica", func() (string, bool) {
		statements := waiting()
		return statements, statements == "1"
	})
	change("name the repository", `update projects set default_repo = $2 where key = $1`, private, added)
	wake <- struct{}{}
	namedAt, got := time.Now(), ""
	poll := func(check func() bool) {
		testwait.Until(t, "each lane's view to leave out "+added+" or the bound to pass", func() (string, bool) { return got, check() })
	}
	if view, hidden := hiddenBy(namedAt.Add(repositoryNamedAfterBootHiddenWithin), time.Now, poll, views, func(view string) bool {
		got = seen(view)
		return got == "[]"
	}); !hidden {
		t.Fatalf("%s after the private project %s named %s with a replica silent, legion_reader still reads rows of %s in events.%s", repositoryNamedAfterBootHiddenWithin, private, added, got, view)
	}
	took := time.Since(namedAt).Round(100 * time.Millisecond)
	if statements := waiting(); statements != "1" {
		t.Fatalf("%s migration statements wait for the silent replica once legion_reader reads no row of %s, want 1: the repository may have reached the store after the migrations", statements, added)
	}
	t.Logf("%s after the private project %s named %s with a replica silent, legion_reader reads no row of it", took, private, added)
}
