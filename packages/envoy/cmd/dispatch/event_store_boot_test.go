package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// eventStoreCases is where the event store's cases are, from this package's directory.
var eventStoreCases = filepath.Join("..", "..", "internal", "dispatch", "telemetry", "testdata", "one-record")

// eventStoreAppliedLine is the line a run of the event store's migrations writes once the store
// is at the newest version (telemetry.Run), with the versions the run applied.
const eventStoreAppliedLine = `msg="dispatch: the ClickHouse event store is at its newest migration"`

// eventStoreCIReadDeadline bounds the wait for the reader to read the CI stream that appeared
// after it started: its CI input tries its connect again at a pause that grows to 1 s
// (telemetry/reader/redpanda-connect.yaml), so three minutes is a reader that needs a restart.
const eventStoreCIReadDeadline = 3 * time.Minute

// eventStoreQuietAfter is how long after the CI stream appeared the reader may still log a failed
// connect of its CI input: one pause of its retry, and the slack of a loaded runner.
const eventStoreQuietAfter = 10 * time.Second

func TestDispatchEventStore(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.WithoutCI = true
	store := telemetrytest.Start(t, options)
	t.Run("TestDispatchAppliesTheEventStoreAtBoot", func(t *testing.T) {
		dispatchAppliesTheEventStoreAtBoot(t, store)
	})
	t.Run("TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository", func(t *testing.T) {
		testPrivateRepositoryReads(t, store)
	})
}

// Dispatch applies the event store's migrations at boot, and the events its real outbox publishes
// reach the store through the reader, on an event store whose NATS has no CI stream yet, as a
// deployment's is until its CI lane is switched on. Seven steps, each logged as it passes:
//
//  1. The first boot applies every version and logs it; each version is recorded with an
//     applied_at from the boot, and the API answers.
//  2. API writes make a project's and an issue's events, each of which is one row, from its copy
//     on each of its owner subjects. The issue goes to in_progress, to triage and back to
//     in_progress through the shared harness (telemetrytest.Case.DeliverTwice) with Dispatch's own
//     outbox as the route (dispatchSender): each write's event is held so the stream delivers it
//     again, and its stored copy published again under its own Nats-Msg-Id is a duplicate. The
//     two in_progress events are two rows under two event ids, and a copy of the table with no key,
//     keyed on their content (type, issue and status), counts them once. The project's Legion
//     daemon then records a run of the issue through the API, its plan and its step's start and
//     end: each is a row of Dispatch's event log that no issue owns, which the outbox publishes on
//     the record family alone, and one row of events.dispatch_records under its event id, with the
//     issue and the project its envelope carries and the record's id, role, step and generation.
//  3. A CI publish before the CI stream exists is refused; once the stream and its durable appear,
//     the reader reads the CI case's messages with no restart of ClickHouse or Dispatch.
//  4. A second boot on the same store applies nothing and changes no version row, and writes each
//     project's visibility as Postgres holds it into the store (telemetry.SnapshotLine): a project
//     whose stored event says public and that was made private with no event reaching the store
//     is then in no public view, read as the rows stand, with no merge; a project the store holds
//     no visibility of is in no public view before the snapshot and in them after it.
//  5. A boot whose ClickHouse refuses every connection writes one ERROR line and serves.
//  6. The reader's failed connects of its CI input while the stream was absent are counted, and
//     none is later than eventStoreQuietAfter past the stream's appearance; ClickHouse records no
//     NATS error, since it reads no NATS itself.
//  7. Step 2's counts: two owners, and fewer content keys than owners; a count of none fails.
func dispatchAppliesTheEventStoreAtBoot(t *testing.T, store *telemetrytest.Store) {
	databaseURL := telemetrytest.DispatchDatabaseURL(t)
	settings := map[string]string{
		"DISPATCH_CLICKHOUSE_URL":             store.URL,
		"DISPATCH_CLICKHOUSE_SCHEMA_USER":     telemetrytest.Schema.User,
		"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": telemetrytest.Schema.Password,
		// Where the run gives no TELEMETRY_CLICKHOUSE_URL or no TELEMETRY_NATS_URL, the store's
		// servers run in containers and its NATS is dialled at its address on the store's Docker
		// network, which publishes no port (internal/eventstoreimage), and Dispatch's bus refuses a
		// NATS off this machine's loopback without this.
		bus.AllowRemoteEnvVar: "1",
	}
	boot := func(env map[string]string) *dispatchProcess {
		t.Helper()
		process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: store.NATSURL, SkipProvision: true, Env: env})
		process.waitHealthy(t)
		return process
	}

	// Step 1.
	began := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	first := boot(settings)
	first.awaitLog(t, eventStoreAppliedLine)
	versions := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT version FROM events.legion_schema_versions FINAL ORDER BY version"))
	applied := "[" + strings.Join(versions, " ") + "]"
	if strings.Contains(applied, " ") {
		applied = strconv.Quote(applied)
	}
	applied = "applied=" + applied
	if len(versions) == 0 || !first.logged(eventStoreAppliedLine, applied) {
		t.Fatalf("step 1: the store records versions %v, and the first boot logged no line %s %s:\n%s", versions, eventStoreAppliedLine, applied, first.Output)
	}
	if early := store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.legion_schema_versions FINAL WHERE applied_at < toDateTime64('"+began+"', 3, 'UTC')"); early != "0" {
		t.Errorf("step 1: %s of the versions record an applied_at before the boot began at %s", early, began)
	}
	requireAPIAnswers(t, first, "step 1")
	t.Logf("step 1: the first boot logged %s %s; each version is recorded with an applied_at after %s, and GET /api/v1 answers 200", eventStoreAppliedLine, applied, began)
	store.StartReader(t)
	store.GrantReaders(t)

	// Step 2.
	project := uniqueProjectKey(t, "ES")
	first.createProject(t, project, "Event store")
	issue, _ := first.createIssueIn(t, project, "The event store at boot", "Dispatch's events reach the event store.")
	database := connectEventStoreDatabase(t, databaseURL)
	awaitEveryEventPublished(t, database)
	store.Settle(t)
	requireOneRowPerEvent(t, store, database, project)
	sender := &dispatchSender{process: first, database: database, issue: issue, sent: map[string][]telemetrytest.Message{}, ids: map[string][]string{}}
	moves := sender.statusCase(t, project, "in_progress", model.IssueStatusTriage, "in_progress")
	moves.DeliverTwice(t, store, sender.send)
	inProgress := "FROM events.dispatch_events FINAL WHERE " + inProgressEvents(project, issue)
	owners := storeCount(t, store, "SELECT count() "+inProgress)
	ids := store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(arraySort(groupArray(toString(event_id))), ' ') "+inProgress)
	content := storeCount(t, store, "SELECT uniqExact(type, issue_key, JSONExtractString(payload, 'status')) FROM ("+store.TypedView(t, "dispatch_events")+") WHERE "+inProgressEvents(project, issue))
	step2 := sameContent{owners: owners, content: content}
	t.Logf("step 2: %s's two moves to in_progress are %d rows FINAL under event ids %s; the copy of events.dispatch_events with no key, keyed on the content (type, issue_key, status), counts %d against %d owners", issue, owners, ids, content, owners)
	recordRun(t, first, project, issue)
	awaitEveryEventPublished(t, database)
	store.Settle(t)
	requireRecordRows(t, store, database, project, issue)

	// Step 3.
	jobs, err := telemetrytest.LoadCase(filepath.Join(eventStoreCases, "ci-job"))
	if err != nil {
		t.Fatal(err)
	}
	early, err := jobs.Publishes[0].Messages()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.JS.Publish(early[0].Subject, early[0].Data); !errors.Is(err, natsgo.ErrNoStreamResponse) && !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("step 3: a CI publish on %s before its stream exists answered %v, want no stream response", early[0].Subject, err)
	}
	uptime := storeCount(t, store, "SELECT uptime()")
	pid := first.Cmd.Process.Pid
	store.ProvisionCI(t)
	appeared := time.Now().UTC()
	jobs.PublishOnce(t, store, telemetrytest.Direct)
	const ciRows = "SELECT count() FROM events.ci_jobs FINAL WHERE repository = 'acme/gadgets'"
	testwait.Until(t, fmt.Sprintf("the reader to read the CI stream within %s of its appearing", eventStoreCIReadDeadline), func() (int, bool) {
		if time.Since(appeared) > eventStoreCIReadDeadline {
			t.Fatalf("step 3: events.ci_jobs holds none of the CI case's rows %s after the CI stream and its durable appeared: the reader needs a restart to read them\nthe reader's log:\n%s", eventStoreCIReadDeadline, store.ReaderLog(t))
		}
		n := storeCount(t, store, ciRows)
		return n, n > 0
	})
	read := time.Since(appeared).Round(time.Second)
	store.Settle(t)
	jobs.Check(t, store)
	// uptime() counts whole seconds, so a read within the second it was taken answers the same
	// count; a server that restarted answers fewer.
	later := storeCount(t, store, "SELECT uptime()")
	if later < uptime {
		t.Errorf("step 3: ClickHouse's uptime went from %d s to %d s: the server restarted", uptime, later)
	}
	select {
	case <-first.Exited:
		t.Fatalf("step 3: Dispatch exited (%s) while the CI stream appeared:\n%s", first.Cmd.ProcessState, first.Output)
	default:
	}
	t.Logf("step 3: a CI publish before the stream existed got no stream response; the reader read the CI case %s after the stream appeared, ClickHouse's uptime went from %d s to %d s and Dispatch kept pid %d", read, uptime, later, pid)

	// Step 4. Two projects the second boot's snapshot of each project's visibility must set right:
	// one whose project.created says public in the store and that is made private in Postgres
	// alone, as a write that reached no reader leaves it, and one public project whose visibility
	// the store does not hold, as a project made before the store or whose event the stream no
	// longer holds: the test removes its visibility rows from the store to stand for that.
	stale := uniqueProjectKey(t, "PV")
	first.createProject(t, stale, "Made private with no event")
	unstated := uniqueProjectKey(t, "NV")
	first.createProject(t, unstated, "No visibility in the store")
	first.createIssueIn(t, unstated, "A row of a project whose visibility the store lacks", "A row of a project whose visibility the store lacks.")
	awaitEveryEventPublished(t, database)
	store.Settle(t)
	if n := publicRows(t, store, stale); n == 0 {
		t.Fatalf("step 4: legion_reader reads no row of %s while its project.created says public in the store, so its leaving the public views would say nothing", stale)
	}
	if _, err := database.Exec(context.Background(), "update projects set visibility = 'private' where key = $1", stale); err != nil {
		t.Fatalf("step 4: make %s private in Postgres: %v", stale, err)
	}
	// The store keeps each visibility row twice: in events.project_visibility and in its ranked copy,
	// which events.public_projects reads (the timeline migration's), so a store that holds no
	// visibility of a project holds none in either.
	for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+table+" DELETE WHERE project_key = '"+unstated+"' SETTINGS mutations_sync = 2"); err != nil {
			t.Fatalf("step 4: remove %s's visibility rows from events.%s: %v", unstated, table, err)
		}
	}
	unstatedRows := storeCount(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_events WHERE project_key = '"+unstated+"'")
	unstatedBefore := publicRows(t, store, unstated)
	t.Logf("step 4: before the second boot, %s is %d events of events.dispatch_events and %d of the public views, the store holding no visibility of it; %s, made private in Postgres alone, is %d events of the public views", unstated, unstatedRows, unstatedBefore, stale, publicRows(t, store, stale))
	if unstatedRows == 0 || unstatedBefore != 0 {
		t.Errorf("step 4: before the snapshot %s is %d events of events.dispatch_events and %d of the public views, want some and none: a project the store holds no visibility of is no reader's", unstated, unstatedRows, unstatedBefore)
	}
	// The views must read the snapshot right as the rows stand: no merge runs between its insert
	// and the reads below, so a view that needs one to pick the newest row fails here. Both tables
	// hold the rows: events.public_projects reads the ranked copy.
	for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM STOP MERGES events."+table); err != nil {
			t.Fatalf("step 4: stop events.%s's merges: %v", table, err)
		}
	}
	recorded := store.Query(t, telemetrytest.Admin, "SELECT version, checksum, applied_at FROM events.legion_schema_versions FINAL ORDER BY version")
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	second := boot(settings)
	second.awaitLog(t, eventStoreAppliedLine, "applied=[]")
	if again := store.Query(t, telemetrytest.Admin, "SELECT version, checksum, applied_at FROM events.legion_schema_versions FINAL ORDER BY version"); again != recorded {
		t.Errorf("step 4: the second boot changed the version rows from\n%s\nto\n%s", recorded, again)
	}
	t.Logf("step 4: the second boot logged %s applied=[], and the version rows are as they were:\n%s", eventStoreAppliedLine, recorded)
	snapshotLine := "msg=" + strconv.Quote(telemetry.SnapshotLine)
	second.awaitLog(t, snapshotLine)
	t.Logf("step 4: the second boot logged %s; events.project_visibility holds, unmerged (project, visibility, event id, snapshot, written at):\n%s", second.logLines(snapshotLine)[0],
		store.Query(t, telemetrytest.Admin, "SELECT project_key, visibility, event_id, is_snapshot, written_at FROM events.project_visibility WHERE project_key IN ('"+stale+"', '"+unstated+"') ORDER BY project_key, event_id, is_snapshot, written_at"))
	staleAfter, unstatedAfter := publicRows(t, store, stale), publicRows(t, store, unstated)
	t.Logf("step 4: after the snapshot legion_reader reads %d events of %s and %d of %s in the public views", staleAfter, stale, unstatedAfter, unstated)
	if staleAfter != 0 {
		t.Errorf("step 4: legion_reader reads %d events of %s in the public views after the boot's snapshot, want none: Postgres holds it private, though the store's newest event of it says public", staleAfter, stale)
	}
	if unstatedAfter != unstatedRows {
		t.Errorf("step 4: legion_reader reads %d events of %s in the public views after the boot's snapshot, want its %d events: Postgres holds it public", unstatedAfter, unstated, unstatedRows)
	}
	for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM START MERGES events."+table); err != nil {
			t.Fatalf("step 4: start events.%s's merges again: %v", table, err)
		}
	}

	// Step 5.
	second.Terminate(t)
	second.WaitExit(t, "SIGTERM")
	refused := maps.Clone(settings)
	refused["DISPATCH_CLICKHOUSE_URL"] = "http://" + testport.Refused(t)
	third := boot(refused)
	third.awaitLog(t, "level=ERROR", telemetry.FailedLine)
	requireAPIAnswers(t, third, "step 5")
	if failed := third.logLines("level=ERROR", telemetry.FailedLine); len(failed) != 1 {
		t.Errorf("step 5: the boot whose ClickHouse refuses wrote %d ERROR lines %q, want one: it tries again after %s:\n%s", len(failed), telemetry.FailedLine, telemetry.RetryInterval, strings.Join(failed, "\n"))
	}
	t.Logf("step 5: the boot with DISPATCH_CLICKHOUSE_URL on a refusing port wrote one ERROR line %q, and GET /api/v1 answers 200", telemetry.FailedLine)

	// Step 6.
	if wait := time.Until(appeared.Add(eventStoreQuietAfter + time.Second)); wait > 0 {
		testwait.Span(t, wait, "the reader retries its CI input's connect in Redpanda Connect's own process, which no state of this test reaches: a failed connect later than eventStoreQuietAfter past the CI stream's appearance reaches the reader's log only within this span")
	}
	absent, late := failedCIConnects(t, store.ReaderLog(t), appeared)
	t.Logf("step 6: the reader logged %d failed connects of its CI input while the CI stream was absent", absent)
	if late != "" {
		t.Errorf("step 6: the reader logged a failed connect of its CI input later than %s after the CI stream appeared at %s: %s", eventStoreQuietAfter, appeared.Format(time.RFC3339Nano), late)
	}
	if absent == 0 {
		t.Errorf("step 6: the reader logged no failed connect of its CI input while the CI stream was absent, so its log was not read: a reader started with no CI durable fails that input's connect at each try\nthe reader's log:\n%s", store.ReaderLog(t))
	}
	errorsByCode := store.Query(t, telemetrytest.Admin, "SELECT name, code, value FROM system.errors ORDER BY code")
	t.Logf("step 6: ClickHouse's system.errors (name, code, count):\n%s", errorsByCode)
	if nats := store.Query(t, telemetrytest.Admin, "SELECT name, value FROM system.errors WHERE name ILIKE '%NATS%'"); nats != "" {
		t.Errorf("step 6: ClickHouse's system.errors holds a NATS error, though no table of the store reads NATS:\n%s", nats)
	}

	// Step 7.
	t.Logf("step 7: step 2 returned %d owners and %d content keys", step2.owners, step2.content)
	if step2.owners != 2 || step2.content == 0 || step2.content >= step2.owners {
		t.Errorf("step 7: step 2 returned %d owners and %d content keys, want two owners and more than none and fewer content keys than owners: two in_progress events of one content under two event ids", step2.owners, step2.content)
	}
}

// publicRows is how many of project's events legion_reader reads in the views of Dispatch's rows
// it may read, events.dispatch_events_public and events.dispatch_records_public: each event once,
// by its id, as the tables' keys count it, since a copy the bus delivered again stands as a row of
// its own until a merge folds it, and a delivery made again after a count would add a row to the
// view the count never saw (a loaded box's insert past the durable's acknowledgement wait).
func publicRows(t *testing.T, store *telemetrytest.Store, project string) int {
	t.Helper()
	return storeCountAs(t, store, telemetrytest.Reader, "SELECT (SELECT uniqExact(event_id) FROM events.dispatch_events_public WHERE project_key = '"+project+"') + (SELECT uniqExact(event_id) FROM events.dispatch_records_public WHERE project_key = '"+project+"')")
}

// sameContent is what step 2 returns to step 7: how many rows Dispatch's two in_progress events
// are, read with FINAL, and how many keys a copy of the table with no key holds of them, keyed on
// their content.
type sameContent struct {
	owners, content int
}

// requireAPIAnswers requires GET /api/v1 of process to answer 200.
func requireAPIAnswers(t *testing.T, process *dispatchProcess, step string) {
	t.Helper()
	if answer := process.send(t, http.MethodGet, "/api/v1", "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("%s: GET /api/v1 answered %s, want 200", step, answer)
	}
}

// inProgressEvents is the condition on events.dispatch_events of the issue's issue.updated events
// whose status is in_progress.
func inProgressEvents(project, issue string) string {
	return "project = '" + project + "' AND issue_key = '" + issue + "' AND type = 'issue.updated' AND JSONExtractString(payload, 'status') = 'in_progress'"
}

// connectEventStoreDatabase is a connection to the database the test gave Dispatch, closed when the
// test ends.
func connectEventStoreDatabase(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// awaitEveryEventPublished waits for every event the outbox publishes to carry published_at
// (unpublishedEventPredicate).
func awaitEveryEventPublished(t testing.TB, database *pgx.Conn) {
	t.Helper()
	testwait.Until(t, "every event the outbox publishes to carry published_at (the unpublished events last counted)", func() (int, bool) {
		var unpublished int
		if err := database.QueryRow(context.Background(), "select count(*) from events where "+unpublishedEventPredicate).Scan(&unpublished); err != nil {
			t.Fatalf("count unpublished events: %v", err)
		}
		return unpublished, unpublished == 0
	})
}

// requireOneRowPerEvent requires each event the outbox published, all of them project's, the one
// project of the test's own database, to be one row of events.dispatch_events, read with FINAL,
// from a copy on each of its owner subjects in events.bus: an issue's event on its legacy subject
// and on its project's form of it, and every other event on its own topic.
func requireOneRowPerEvent(t *testing.T, store *telemetrytest.Store, database *pgx.Conn, project string) {
	t.Helper()
	rows, err := database.Query(context.Background(), `
		select id, type, coalesce(issue_key, ''), artifact_id is not null
		from events where published_at is not null order by id`)
	if err != nil {
		t.Fatalf("read the published events: %v", err)
	}
	type event struct {
		id          int64
		kind, issue string
		document    bool
	}
	var events []event
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.id, &e.kind, &e.issue, &e.document); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, e := range events {
		kinds[e.kind] = true
		id := strconv.FormatInt(e.id, 10)
		subjects := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(arraySort(groupUniqArray(subject)), ' ') FROM events.bus WHERE stream = 'ENVOY_NOTIFICATIONS' AND startsWith(subject, 'notifications.dispatch.') AND JSONExtractString(body, 'source') = 'dispatch' AND JSONExtractString(body, 'source_event_id') = '"+id+"'"))
		var want []string
		switch {
		case e.issue != "" && !e.document:
			want = []string{contracts.LegacyDispatchIssueSubject(e.issue, e.kind), contracts.DispatchIssueSubject(project, e.issue, e.kind)}
		case e.document:
			if len(subjects) == 1 && strings.HasPrefix(subjects[0], bus.DispatchTopicPrefix+"document."+project+".") {
				want = subjects
			}
		default:
			want = []string{bus.DispatchTopicPrefix + "project." + project + "." + e.kind}
		}
		slices.Sort(want)
		final := storeCount(t, store, "SELECT count() FROM events.dispatch_events FINAL WHERE event_id = "+id)
		t.Logf("step 2: event %d (%s): one row FINAL from its copies on %v", e.id, e.kind, subjects)
		if !slices.Equal(subjects, want) || final != 1 {
			t.Errorf("step 2: event %d (%s %s) is %d rows FINAL, from copies on %v; want one row from a copy on each of %v", e.id, e.kind, e.issue, final, subjects, want)
		}
	}
	for _, kind := range []string{"project.created", "issue.created"} {
		if !kinds[kind] {
			t.Errorf("step 2: project %s's published events hold no %s: the writes made no such event to read", project, kind)
		}
	}
}

// The ids recordRun writes under: the plan of the issue's first run and the run of its implementer
// step, as the daemon derives a uuid for each. The test's database is its own, so no other record
// holds either.
const (
	eventStorePlanID = "3b2a1c0d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"
	eventStoreRunID  = "7a1c0d2e-3b4f-4a5b-8c6d-7e8f9a0b1c2d"
)

// recordRun records a run of issue as the Legion daemon of project writes it, on the shared agent
// token naming the daemon's session: the plan of the issue's first run, the default steps
// (PUT /api/v1/issues/{key}/plans/{id}), then the start and the end of that run's implementer step
// (PUT /api/v1/issues/{key}/steps/{id}), each answered 200.
func recordRun(t *testing.T, process *dispatchProcess, project, issue string) {
	t.Helper()
	daemon := map[string]string{"kind": "session", "id": "legion-daemon:" + project}
	identity := func(more map[string]any) map[string]any {
		body := map[string]any{"actor": daemon, "task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation", "generation": 1}
		maps.Copy(body, more)
		return body
	}
	started := time.Now().UTC().Truncate(time.Second)
	for _, write := range []struct {
		what, path string
		body       map[string]any
	}{
		{"the run's plan", "/plans/" + eventStorePlanID, map[string]any{
			"actor": daemon, "generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}}},
		}},
		{"the step's start", "/steps/" + eventStoreRunID, identity(map[string]any{"agent": "legion-implementer", "started_at": started})},
		{"the step's end", "/steps/" + eventStoreRunID, identity(map[string]any{"result": "passed", "ended_at": started.Add(time.Minute), "model": "anthropic/claude-opus-5"})},
	} {
		body, err := json.Marshal(write.body)
		if err != nil {
			t.Fatal(err)
		}
		answer := process.send(t, http.MethodPut, "/api/v1/issues/"+issue+write.path, string(body), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
		if answer.status != http.StatusOK {
			t.Fatalf("step 2: the daemon of %s writes %s of %s: %s, want 200", project, write.what, issue, answer)
		}
	}
}

// requireRecordRows requires the run recordRun wrote of issue to be three rows of Dispatch's event
// log that no issue owns, the plan's plan.recorded and the step's two step.recorded, and each to
// be one row of events.dispatch_records, read with FINAL, from a copy on its record subject alone,
// notifications.dispatch.record.<PROJECT>.<KEY>.<type>: Dispatch's event id, the type, the project
// and the issue the envelope carries, and the payload's record id, role, step and generation as
// the writes sent them. The types and the subject are spelled as the wire carries them, not read
// from the code under test, so a change of either fails here.
func requireRecordRows(t *testing.T, store *telemetrytest.Store, database *pgx.Conn, project, issue string) {
	t.Helper()
	got := store.Query(t, telemetrytest.Admin, "SELECT event_id, type, project, issue_key, subject, JSONExtractString(payload, 'id'), JSONExtractString(payload, 'role'), JSONExtractRaw(payload, 'step'), JSONExtractRaw(payload, 'generation') FROM events.dispatch_records FINAL WHERE project = '"+project+"' ORDER BY event_id")
	rows, err := database.Query(context.Background(), `
		select id, type from events
		where issue_key is null and type in ('plan.recorded', 'step.recorded') and payload ->> 'issue' = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("step 2: read the record rows of %s: %v", issue, err)
	}
	var ids []int64
	var kinds []string
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		ids, kinds = append(ids, id), append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"plan.recorded", "step.recorded", "step.recorded"}; !slices.Equal(kinds, want) {
		t.Fatalf("step 2: Dispatch's event log holds the record rows %v of %s, types %v, want %v: the run's plan, and its step's start and end; events.dispatch_records holds of %s (event_id, type, project, issue_key, subject, id, role, step, generation):\n%s", ids, issue, kinds, want, project, got)
	}
	records := []struct{ id, role, step string }{{eventStorePlanID, "", ""}, {eventStoreRunID, "implementer", "2"}, {eventStoreRunID, "implementer", "2"}}
	want := make([]string, len(ids))
	for i, id := range ids {
		subject := "notifications.dispatch.record." + project + "." + issue + "." + kinds[i]
		want[i] = strings.Join([]string{strconv.FormatInt(id, 10), kinds[i], project, issue, subject, records[i].id, records[i].role, records[i].step, "1"}, "\t")
		if subjects := store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(arraySort(groupUniqArray(subject)), ' ') FROM events.bus WHERE stream = 'ENVOY_NOTIFICATIONS' AND JSONExtractString(body, 'source') = 'dispatch' AND JSONExtractString(body, 'source_event_id') = '"+strconv.FormatInt(id, 10)+"'"); subjects != subject {
			t.Errorf("step 2: record event %d (%s) has copies in events.bus on %q, want one on %s alone", id, kinds[i], subjects, subject)
		}
	}
	if got != strings.Join(want, "\n") {
		t.Fatalf("step 2: events.dispatch_records holds of %s (event_id, type, project, issue_key, subject, id, role, step, generation):\n%s\nwant one row for each record row of Dispatch's event log:\n%s", project, got, strings.Join(want, "\n"))
	}
	t.Logf("step 2: the daemon's plan and step start and end of %s are Dispatch's events %v, each one row of events.dispatch_records FINAL from its copy on the record family alone:\n%s", issue, ids, got)
}

// dispatchSender is Dispatch's outbox as a telemetrytest.Sender (send): a publish of its case is
// an issue status move written through Dispatch's API, which the real outbox publishes.
type dispatchSender struct {
	process  *dispatchProcess
	database *pgx.Conn
	issue    string
	// status is the status each publish of the case moves the issue to, by its path.
	status map[string]string
	// sent is the copies the outbox published for each publish, which its second send publishes
	// again, and ids the message id the stream stored each of them under, in the same order: read
	// at the first send, since a later move's copy is then the last message on the same subject.
	sent map[string][]telemetrytest.Message
	ids  map[string][]string
}

// statusCase is a case of the issue's moves to each of statuses in turn, each a publish of
// Dispatch's outbox whose event is the issue's issue.updated, and two checks: the moves are
// that many rows of the issue's issue.updated events, with those statuses in turn, and the
// in_progress ones are a row under each of their event ids.
func (d *dispatchSender) statusCase(t *testing.T, project string, statuses ...string) telemetrytest.Case {
	t.Helper()
	moves := telemetrytest.Case{Dir: "dispatch-status-moves"}
	d.status = map[string]string{}
	inProgress := 0
	for i, status := range statuses {
		if status == "in_progress" {
			inProgress++
		}
		// The event the harness asks the route function (outbox.Envelope)
		// for its subjects: the issue's issue.updated. The outbox's own event, with its id, is the
		// one send reads back from the stream.
		event, err := json.Marshal(model.Event{IssueKey: &d.issue, Project: project, Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: dispatchTestLogin}, CreatedAt: time.Now().UTC(), Payload: json.RawMessage(`{"status":"` + status + `"}`)})
		if err != nil {
			t.Fatal(err)
		}
		path := fmt.Sprintf("%02d-%s.json", i+1, strings.ReplaceAll(status, "_", "-"))
		d.status[path] = status
		moves.Publishes = append(moves.Publishes, telemetrytest.Publish{Route: "dispatch-outbox", Event: event, Path: filepath.Join(moves.Dir, path)})
	}
	updated := "FROM events.dispatch_events FINAL WHERE project = '" + project + "' AND issue_key = '" + d.issue + "' AND type = 'issue.updated'"
	moves.Checks = []telemetrytest.Check{
		{Name: "statuses", SQL: "SELECT JSONExtractString(payload, 'status') " + updated + " ORDER BY event_id", Want: strings.Join(statuses, "\n")},
		{Name: "in-progress", SQL: "SELECT count(), uniqExact(event_id) " + updated + " AND JSONExtractString(payload, 'status') = 'in_progress'", Want: strconv.Itoa(inProgress) + "\t" + strconv.Itoa(inProgress)},
	}
	return moves
}

// send is one publish of the outbox. The first send of a publish moves the issue to its status
// through PATCH /api/v1/issues/<key>, waits for the outbox to publish the write's event, and reads
// back the copy of it the stream holds on each owner subject. The second publishes each of those
// copies again under its own Nats-Msg-Id, as the outbox does after a crash between its publish and
// its mark: the stream answers each a duplicate and stores nothing.
func (d *dispatchSender) send(t testing.TB, s *telemetrytest.Store, publish telemetrytest.Publish) telemetrytest.Sent {
	t.Helper()
	planned, err := publish.Messages()
	if err != nil {
		t.Fatalf("%s: %v", publish.Path, err)
	}
	var subjects []string
	for _, message := range planned {
		subjects = append(subjects, message.Subject)
	}
	before := subjectCounts(t, s.JS, subjects)
	if copies, again := d.sent[publish.Path]; again {
		duplicates := 0
		for i, copy := range copies {
			msgID := d.ids[publish.Path][i]
			if msgID == "" {
				t.Fatalf("%s: the outbox's copy on %s carries no Nats-Msg-Id", publish.Path, copy.Subject)
			}
			// The outbox republishes a copy, after a crash between its publish and its mark, under
			// the copy's own message id: its event's dedupe key, dispatch-<event id>, and the subject
			// it is stored on (bus.ForwardMsgID). A copy sent under another event's id would be a
			// new message to the stream, and this send would check nothing of it.
			var own contracts.Envelope
			if err := json.Unmarshal(copy.Data, &own); err != nil {
				t.Fatalf("%s: read the copy on %s: %v", publish.Path, copy.Subject, err)
			}
			if want := "dispatch-" + own.SourceEventID + ":" + copy.Subject; msgID != want {
				t.Errorf("%s: the copy on %s is event %s, and the second send publishes it under Nats-Msg-Id %s, not its own %s", publish.Path, copy.Subject, own.SourceEventID, msgID, want)
			}
			ack, err := s.JS.PublishMsg(&natsgo.Msg{Subject: copy.Subject, Data: copy.Data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{msgID}}})
			if err != nil {
				t.Fatalf("%s: publish the copy on %s again under %s: %v", publish.Path, copy.Subject, msgID, err)
			}
			if ack.Duplicate {
				duplicates++
			}
			t.Logf("%s: the copy on %s published again under its Nats-Msg-Id %s: the stream answered duplicate %t", publish.Path, copy.Subject, msgID, ack.Duplicate)
		}
		after := subjectCounts(t, s.JS, subjects)
		return telemetrytest.Sent{Messages: copies, Stored: gained(before, after), Duplicate: duplicates == len(copies)}
	}
	var last int64
	if err := d.database.QueryRow(context.Background(), "select coalesce(max(id), 0) from events").Scan(&last); err != nil {
		t.Fatalf("%s: read the last event: %v", publish.Path, err)
	}
	status := d.status[filepath.Base(publish.Path)]
	if _, err := d.process.tryCall(http.MethodPatch, "/api/v1/issues/"+d.issue, `{"status":"`+status+`"}`, http.StatusOK); err != nil {
		t.Fatalf("%s: %v", publish.Path, err)
	}
	awaitEveryEventPublished(t, d.database)
	var made int
	var id int64
	if err := d.database.QueryRow(context.Background(), "select count(*), coalesce(max(id), 0) from events where id > $1 and issue_key = $2 and type = 'issue.updated'", last, d.issue).Scan(&made, &id); err != nil || made != 1 {
		t.Fatalf("%s: the move to %s made %d issue.updated events (%v), want one", publish.Path, status, made, err)
	}
	var copies []telemetrytest.Message
	var ids []string
	for _, subject := range subjects {
		stored, err := s.JS.GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("%s: read back the outbox's copy on %s: %v", publish.Path, subject, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(stored.Data, &envelope); err != nil || envelope.SourceEventID != strconv.FormatInt(id, 10) {
			t.Fatalf("%s: the last message on %s is event %q (%v), want the move's event %d", publish.Path, subject, envelope.SourceEventID, err, id)
		}
		copies = append(copies, telemetrytest.Message{Subject: subject, Data: stored.Data})
		ids = append(ids, stored.Header.Get(natsgo.MsgIdHdr))
	}
	d.sent[publish.Path], d.ids[publish.Path] = copies, ids
	after := subjectCounts(t, s.JS, subjects)
	t.Logf("%s: the move to %s is event %d, which the outbox published on %v", publish.Path, status, id, subjects)
	return telemetrytest.Sent{Messages: copies, Stored: gained(before, after)}
}

// subjectCounts is how many messages the notification stream holds on each of subjects.
func subjectCounts(t testing.TB, js natsgo.JetStreamContext, subjects []string) map[string]uint64 {
	t.Helper()
	counts := map[string]uint64{}
	for _, subject := range subjects {
		info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read %s's messages on %s: %v", bus.Stream, subject, err)
		}
		counts[subject] = info.State.Subjects[subject]
	}
	return counts
}

// gained is how many messages after holds beyond before, over every subject.
func gained(before, after map[string]uint64) int {
	n := 0
	for subject, count := range after {
		n += int(count - before[subject])
	}
	return n
}

// readerConnectTime is the time= of a logfmt line of the reader, quoted or bare.
var readerConnectTime = regexp.MustCompile(`\btime="?([0-9T:.\-+Z]+)"?`)

// failedCIConnects reads the reader's log for its CI input's failed connects (Redpanda Connect's
// "Failed to connect to" line, labelled clickhouse_ci): how many it wrote before appeared, the
// moment the CI stream and its durable appeared, and the first it wrote later than
// eventStoreQuietAfter past it, or "".
func failedCIConnects(t *testing.T, log string, appeared time.Time) (absent int, late string) {
	t.Helper()
	for line := range strings.Lines(log) {
		if !strings.Contains(line, "Failed to connect to") || !strings.Contains(line, "clickhouse_ci") {
			continue
		}
		match := readerConnectTime.FindStringSubmatch(line)
		if match == nil {
			t.Fatalf("step 6: the reader's line has no time: %s", line)
		}
		at, err := time.Parse(time.RFC3339Nano, match[1])
		if err != nil {
			t.Fatalf("step 6: read the time of the reader's line %q: %v", line, err)
		}
		if !at.After(appeared) {
			absent++
		} else if at.After(appeared.Add(eventStoreQuietAfter)) && late == "" {
			late = strings.TrimSpace(line)
		}
	}
	return absent, late
}

// storeCount answers query, one count, as the store's administrator.
func storeCount(t testing.TB, store *telemetrytest.Store, query string) int {
	t.Helper()
	return storeCountAs(t, store, telemetrytest.Admin, query)
}

// storeCountAs answers query, one count, as login.
func storeCountAs(t testing.TB, store *telemetrytest.Store, login telemetry.Login, query string) int {
	t.Helper()
	answer := store.Query(t, login, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q as %s, not a count", query, answer, login.User)
	}
	return n
}
