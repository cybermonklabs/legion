package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// accessDeniedCode is ClickHouse's exception code for a statement its login may not run.
const accessDeniedCode = 497

// repositoryLanes are the event store's GitHub and CI tables, whose rows name a repository and no
// project, each with the view legion_reader reads it through and the stream and lane of
// events.bus_freshness its rows count in.
var repositoryLanes = []struct{ table, view, stream, lane string }{
	{"github_deliveries", "github_deliveries_public", "ENVOY_NOTIFICATIONS", "github"},
	{"ci_jobs", "ci_jobs_public", "ENVOY_CI_EVENTS", "ci"},
	{"ci_runs", "ci_runs_public", "ENVOY_CI_EVENTS", "ci"},
	{"ci_markers", "ci_markers_public", "ENVOY_CI_EVENTS", "ci"},
}

// repositoryEnvelopeRows are, for repository (owner/name as GitHub writes it), the rows of
// events.bus_in the reader inserts for: a pull request review, as the listener's webhook route
// builds it (contracts.GithubEnvelopes); and a workflow_job, a marker of one and a workflow_run, as
// its CI lane builds them (GithubCIEnvelope, GithubCIMarkerEnvelope).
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

// repositoriesSeen is the repositories the rows of events.<table> name as login reads them.
func repositoriesSeen(t *testing.T, eventStore *telemetrytest.Store, login telemetry.Login, table string) string {
	t.Helper()
	return eventStore.Query(t, login, "SELECT arraySort(groupUniqArray(repository)) FROM events."+table)
}

// freshRepositoryRows is how many rows events.bus_freshness counts for stream and lane as
// legion_reader reads it, and how many rows of repositories (a SQL list) the lane's tables hold.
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

// legion_reader reads no GitHub or CI row of a private project's repository, with the repositories
// set through the writers Dispatch has: PRIV, private, has its default repository (acme/priv-default,
// set by the statement PUT /api/v1/projects/{key}/default-repository runs) and an issue naming
// another (acme/priv-issue, by the issue create's insert); PUB, public, has the same two kinds.
// Dispatch's boot snapshot (projectVisibilities, then telemetry.StoreSnapshot) is read from those
// rows. legion_reader reads GitHub's and the CI lane's rows only through their views (repositoryLanes),
// is refused each table, and reads in each view no row before any snapshot; after the snapshot,
// the rows of PUB's repositories and of a repository no project names (acme/loose-repo), and none of
// PRIV's, its default matched whatever case GitHub writes it in (Acme/Priv-Default). bus_freshness
// counts each lane through the views. Later visibility events, which name no repository, keep the
// snapshot's repositories, so PUB made private by one hides its repositories too. Every row is a
// real producer's envelope, inserted as the reader inserts. Controls: a later boot's snapshot of the
// same projects without their repositories, which is what a read of repo_projects alone gives,
// since nothing writes that table now, shows legion_reader PRIV's rows; and the views as they were
// before the repository filter (the GitHub view keeping a row of no project, the CI tables read
// whole) show them too.
func testPrivateRepositoryReads(t *testing.T, eventStore *telemetrytest.Store) {
	ctx := t.Context()
	eventStore.MigrateSchema(t)
	admin := eventStore.Client(telemetrytest.Admin)
	for _, table := range []string{"bus", "project_visibility", "project_visibility_ranked", "github_deliveries", "ci_jobs", "ci_runs", "ci_markers"} {
		if err := admin.Exec(ctx, "TRUNCATE TABLE events."+table+" SYNC"); err != nil {
			t.Fatalf("clear events.%s: %v", table, err)
		}
	}
	if err := admin.Exec(ctx, "DROP USER IF EXISTS "+telemetrytest.Reader.User+", "+telemetrytest.DispatchReader.User); err != nil {
		t.Fatalf("clear the reader logins: %v", err)
	}
	eventStore.GrantReaders(t)
	eventStore.StartReader(t)
	database, err := store.Open(ctx, telemetrytest.DispatchDatabaseURL(t))
	if err != nil {
		t.Fatalf("open Dispatch's database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply Dispatch's migrations: %v", err)
	}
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
	createIssueNaming(t, database.Pool, "PUB-1", "PUB", 1, "acme/pub-issue")
	snapshot, err := projectVisibilities(database.Pool)(ctx)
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
	for _, repository := range []string{"Acme/Priv-Default", "acme/priv-issue", "acme/pub-default", "acme/pub-issue", "acme/loose-repo"} {
		rows = append(rows, repositoryEnvelopeRows(t, repository)...)
	}
	if err := eventStore.Client(telemetrytest.Connect).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+strings.Join(rows, "\n")+"\n"); err != nil {
		t.Fatalf("insert the GitHub and CI rows as the reader: %v", err)
	}
	all := "['acme/loose-repo','acme/priv-default','acme/priv-issue','acme/pub-default','acme/pub-issue']"
	public := "['acme/loose-repo','acme/pub-default','acme/pub-issue']"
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
		if fresh, held := freshRepositoryRows(t, eventStore, lane.stream, lane.lane, "'acme/loose-repo', 'acme/pub-default', 'acme/pub-issue'"); fresh != held || held == 0 {
			t.Errorf("events.bus_freshness counts %d rows for lane %s, want %d, its rows of acme/loose-repo and PUB's repositories", fresh, lane.lane, held)
		}
	}

	// Control: a later boot's snapshot that reads no repository, then the boot after it, which reads
	// them again. A snapshot row's written_at counts milliseconds, and the later row decides, so each
	// insert waits until ClickHouse's clock has passed the rows before it.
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
	storeLater(withoutRepositories)
	for _, lane := range repositoryLanes {
		got := repositoriesSeen(t, eventStore, telemetrytest.Reader, lane.view)
		if !strings.Contains(got, "'acme/priv-default'") || !strings.Contains(got, "'acme/priv-issue'") {
			t.Errorf("control: after a snapshot that reads no repository, legion_reader reads rows of %s in events.%s, not PRIV's, so the check cannot fail", got, lane.view)
		} else {
			t.Logf("control: after a snapshot that reads no repository, legion_reader reads rows of %s in events.%s", got, lane.view)
		}
	}
	storeLater(snapshot)
	seen("after the next boot's snapshot reads the repositories again", public)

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
	seen("after PRIV and PUB are made private by events that name no repository", "['acme/loose-repo']")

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
