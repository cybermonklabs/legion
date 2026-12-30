package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var eventStoreCases = filepath.Join("..", "..", "internal", "dispatch", "telemetry", "testdata", "one-record")

const eventStoreAppliedLine = "dispatch: the ClickHouse event store is at its newest migration"

const eventStoreCIReadDeadline = 3 * time.Minute

const eventStoreQuietAfter = 10 * time.Second

// eventStoreDaemonOrigin is the Dispatch origin (DISPATCH_SERVER_URL) the daemon's proofs name: the
// verifier takes a proof only for that origin, so a fixed one serves whatever port the process holds.
const eventStoreDaemonOrigin = "http://127.0.0.1:6902"

func noEventStoreMigrationApplied() lineWant {
	return logLine(eventStoreAppliedLine).where(`applied="[]" or "null"`, func(line dispatchlog.Line) bool {
		got, found := line.Field("applied")
		return found && (got == "[]" || got == "null")
	})
}

func TestNoEventStoreMigrationAppliedIsReadInEachForm(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"slog's text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"slog's JSON", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
		{"logging.NewCloudHandler's JSON", logging.NewCloudHandler},
	} {
		for _, applied := range []struct {
			name     string
			versions []int
			want     bool
		}{
			{"no version applied", nil, true},
			{"no version applied, as an empty list", []int{}, true},
			{"two versions applied", []int{1, 2}, false},
		} {
			var written strings.Builder
			slog.New(form.handler(&written)).Info(eventStoreAppliedLine, "applied", applied.versions)
			lines := dispatchlog.ServerLines(written.String())
			if got := slices.ContainsFunc(lines, noEventStoreMigrationApplied().holds); got != applied.want {
				t.Errorf("%s, %s: the second boot's read holds the line %q = %t, want %t", form.name, applied.name, written.String(), got, applied.want)
			}
		}
	}
}

func openEventStorePostgres(t *testing.T) *store.Store {
	t.Helper()
	// PostgreSQL supplies the fixture; the boot migration proof is for ClickHouse.
	if os.Getenv(storetest.DatabaseURLEnv) != "" {
		return storetest.Open(t)
	}
	database, err := store.Open(t.Context(), telemetrytest.DispatchDatabaseURL(t))
	if err != nil {
		t.Fatalf("open Dispatch's database: %v", err)
	}
	storetest.WithTestDeadline(t, database)
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("apply Dispatch's migrations: %v", err)
	}
	return database
}

// TestDispatchAppliesTheEventStoreAtBoot boots Dispatch on a store that holds every migration but the
// record of the newest one. The runner records a version after the last statement of its file, so a
// boot that ended before that leaves the store like this, and the next one applies the file again.
// One pending migration keeps the boot's time apart from their number;
// TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes covers a pass that applies several.
func TestDispatchAppliesTheEventStoreAtBoot(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	databaseURL := openEventStorePostgres(t).Pool.Config().ConnString()
	newest := forgetNewestMigration(t, store)
	prepared := recordedVersions(t, store)
	const versionsQuery = "SELECT version, checksum, applied_at FROM events.legion_schema_versions FINAL"
	prior := " WHERE version < " + newest + " ORDER BY version"
	before := store.Query(t, telemetrytest.Admin, versionsQuery+prior)
	if before == "" {
		t.Fatal("step 1: the built store has no version records before " + newest)
	}
	if pending := store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.legion_schema_versions FINAL WHERE version >= "+newest); pending != "0" {
		t.Fatalf("step 1: the built store already records %s versions at or after %s", pending, newest)
	}
	began := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	first := bootEventStoreDispatch(t, databaseURL, store, nil)
	first.awaitLoggedLine(t, logLine(eventStoreAppliedLine))
	versions := recordedVersions(t, store)
	pending := slices.DeleteFunc(slices.Clone(versions), func(version string) bool { return slices.Contains(prepared, version) })
	applied := "[" + strings.Join(pending, " ") + "]"
	if !slices.Equal(pending, []string{newest}) || !first.loggedLine(logLine(eventStoreAppliedLine, "applied", applied)) {
		t.Fatalf("step 1: want the first boot to apply %s alone; the store had %v and records new versions %v; Dispatch logged:\n%s", newest, prepared, pending, first.Output)
	}
	if after := store.Query(t, telemetrytest.Admin, versionsQuery+prior); after != before {
		t.Errorf("step 1: the first boot changed the existing version records from\n%s\nto\n%s", before, after)
	}
	if early := store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.legion_schema_versions FINAL WHERE version >= "+newest+" AND applied_at < toDateTime64('"+began+"', 3, 'UTC')"); early != "0" {
		t.Errorf("step 1: %s of the pending versions record an applied_at before the boot began at %s", early, began)
	}
	if early := store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.legion_schema_versions FINAL WHERE applied_at < toDateTime64('"+began+"', 3, 'UTC')"); early != strconv.Itoa(len(prepared)) {
		t.Errorf("step 1: %s of the versions record an applied_at before the boot began at %s, want the %d the store held before it", early, began, len(prepared))
	}
	requireAPIAnswers(t, first, "step 1")
	t.Logf("step 1: the first boot kept the %d existing version records and applied %s after %s; GET /api/v1 answers 200", len(prepared), applied, began)
	store.StartReader(t)
	store.GrantReaders(t)
	database := connectEventStoreDatabase(t, databaseURL)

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
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	testwait.Until(t, "ClickHouse to end each write of a project's visibility that the first Dispatch sent it (the writes last counted)", func() (int, bool) {
		running := storeCount(t, store, "SELECT count() FROM system.processes WHERE user = '"+telemetrytest.Schema.User+"' AND position(query, 'project_visibility') > 0")
		return running, running == 0
	})
	if _, err := database.Exec(context.Background(), "update projects set visibility = 'private' where key = $1", stale); err != nil {
		t.Fatalf("step 4: make %s private in Postgres: %v", stale, err)
	}
	for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+table+" DELETE WHERE project_key = '"+unstated+"' SETTINGS mutations_sync = 2"); err != nil {
			t.Fatalf("step 4: remove %s's visibility rows from events.%s: %v", unstated, table, err)
		}
	}
	unstatedRows := storeCount(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_events WHERE project_key = '"+unstated+"'")
	unstatedBefore, staleBefore := publicRows(t, store, unstated), publicRows(t, store, stale)
	t.Logf("step 4: before the second boot, %s is %d events of events.dispatch_events and %d of the public views, the store holding no visibility of it; %s, made private in Postgres alone, is %d events of the public views", unstated, unstatedRows, unstatedBefore, stale, staleBefore)
	if unstatedRows == 0 || unstatedBefore != 0 {
		t.Errorf("step 4: before the snapshot %s is %d events of events.dispatch_events and %d of the public views, want some and none: a project the store holds no visibility of is no reader's", unstated, unstatedRows, unstatedBefore)
	}
	if staleBefore == 0 {
		t.Errorf("step 4: before the snapshot %s is no event of the public views, so the second boot's snapshot is not what takes it out of them", stale)
	}
	for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM STOP MERGES events."+table); err != nil {
			t.Fatalf("step 4: stop events.%s's merges: %v", table, err)
		}
	}
	recorded := store.Query(t, telemetrytest.Admin, versionsQuery+" ORDER BY version")
	second := bootEventStoreDispatch(t, databaseURL, store, nil)
	second.awaitLoggedLine(t, noEventStoreMigrationApplied())
	if again := store.Query(t, telemetrytest.Admin, versionsQuery+" ORDER BY version"); again != recorded {
		t.Errorf("step 4: the second boot changed the version rows from\n%s\nto\n%s", recorded, again)
	}
	t.Logf("step 4: the second boot logged %s with no version applied, and the version rows are as they were:\n%s", eventStoreAppliedLine, recorded)
	snapshotLine := logLine(telemetry.SnapshotLine)
	second.awaitLoggedLine(t, snapshotLine)
	t.Logf("step 4: the second boot logged %s; events.project_visibility holds, unmerged (project, visibility, event id, snapshot, written at):\n%s", second.linesMatching(snapshotLine)[0].Raw,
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

	second.Terminate(t)
	second.WaitExit(t, "SIGTERM")
	requireNoNATSError(t, store)
}

func TestDispatchSendsTheEventStoreLateCIAndEachEventOnce(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.WithoutCI = true
	store := telemetrytest.Start(t, options)
	databaseURL := openEventStorePostgres(t).Pool.Config().ConnString()
	broker := ciphertokentest.NewStubBroker(t)
	first := bootEventStoreDispatch(t, databaseURL, store, map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "event-store-account", "fixture-account"),
		"DISPATCH_SERVER_URL":                       eventStoreDaemonOrigin,
	})
	first.awaitLoggedLine(t, logLine(eventStoreAppliedLine))
	store.StartReader(t)
	store.GrantReaders(t)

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
	testwait.Until(t, "the reader to fail to connect its CI input while the stream is absent", func() (int, bool) {
		absent, _ := failedCIConnects(t, store.ReaderLog(t), time.Now().UTC())
		return absent, absent > 0
	})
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
	recordRun(t, first, broker, project, issue)
	awaitEveryEventPublished(t, database)
	store.Settle(t)
	requireRecordRows(t, store, database, project, issue)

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
	requireNoNATSError(t, store)

	t.Logf("step 7: step 2 returned %d owners and %d content keys", step2.owners, step2.content)
	if step2.owners != 2 || step2.content == 0 || step2.content >= step2.owners {
		t.Errorf("step 7: step 2 returned %d owners and %d content keys, want two owners and more than none and fewer content keys than owners: two in_progress events of one content under two event ids", step2.owners, step2.content)
	}
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
}

func TestDispatchBootsWhileItsEventStoreRefuses(t *testing.T) {
	_, natsURL := testnats.Start(t)
	third := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, Env: eventStoreSettings("http://" + testport.Refused(t)),
	})
	third.waitHealthy(t)
	failedLine := logLine(telemetry.FailedLine).at("ERROR")
	third.awaitLoggedLine(t, failedLine)
	requireAPIAnswers(t, third, "step 5")
	third.awaitLinesQueuedSoFar(t)
	if failed := third.linesMatching(failedLine); len(failed) != 1 {
		t.Errorf("step 5: the boot whose ClickHouse refuses wrote %d ERROR lines %q, want one: it tries again after %s:\n%s", len(failed), telemetry.FailedLine, telemetry.RetryInterval, rawLines(failed))
	}
	t.Logf("step 5: the boot with DISPATCH_CLICKHOUSE_URL on a refusing port wrote one ERROR line %q, and GET /api/v1 answers 200", telemetry.FailedLine)
}

func eventStoreSettings(clickHouseURL string) map[string]string {
	return map[string]string{
		"DISPATCH_CLICKHOUSE_URL":             clickHouseURL,
		"DISPATCH_CLICKHOUSE_SCHEMA_USER":     telemetrytest.Schema.User,
		"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": telemetrytest.Schema.Password,
	}
}

// bootEventStoreDispatch starts Dispatch on the event store; more adds to, or replaces, its settings.
func bootEventStoreDispatch(t *testing.T, databaseURL string, store *telemetrytest.Store, more map[string]string) *dispatchProcess {
	t.Helper()
	settings := eventStoreSettings(store.URL)
	maps.Copy(settings, more)
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: store.NATSURL, SkipProvision: true, Env: settings})
	process.waitHealthy(t)
	return process
}

func requireNoNATSError(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	errorsByCode := store.Query(t, telemetrytest.Admin, "SELECT name, code, value FROM system.errors ORDER BY code")
	t.Logf("step 6: ClickHouse's system.errors (name, code, count):\n%s", errorsByCode)
	if nats := store.Query(t, telemetrytest.Admin, "SELECT name, value FROM system.errors WHERE name ILIKE '%NATS%'"); nats != "" {
		t.Errorf("step 6: ClickHouse's system.errors holds a NATS error, though no table of the store reads NATS:\n%s", nats)
	}
}

func forgetNewestMigration(t *testing.T, store *telemetrytest.Store) string {
	t.Helper()
	versions := recordedVersions(t, store)
	if len(versions) == 0 {
		t.Fatal("the built store has no version records")
	}
	newest := versions[len(versions)-1]
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events.legion_schema_versions DELETE WHERE version = "+newest+" SETTINGS mutations_sync = 2"); err != nil {
		t.Fatalf("remove the record of migration %s, as a boot that ended before it wrote one leaves the store: %v", newest, err)
	}
	return newest
}

func recordedVersions(t *testing.T, store *telemetrytest.Store) []string {
	t.Helper()
	if store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'legion_schema_versions'") == "0" {
		return nil
	}
	return strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT version FROM events.legion_schema_versions FINAL ORDER BY version"))
}

func publicRows(t *testing.T, store *telemetrytest.Store, project string) int {
	t.Helper()
	return storeCountAs(t, store, telemetrytest.Reader, "SELECT (SELECT uniqExact(event_id) FROM events.dispatch_events_public WHERE project_key = '"+project+"') + (SELECT uniqExact(event_id) FROM events.dispatch_records_public WHERE project_key = '"+project+"')")
}

type sameContent struct {
	owners, content int
}

func requireAPIAnswers(t *testing.T, process *dispatchProcess, step string) {
	t.Helper()
	if answer := process.send(t, http.MethodGet, "/api/v1", "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("%s: GET /api/v1 answered %s, want 200", step, answer)
	}
}

func inProgressEvents(project, issue string) string {
	return "project = '" + project + "' AND issue_key = '" + issue + "' AND type = 'issue.updated' AND JSONExtractString(payload, 'status') = 'in_progress'"
}

func connectEventStoreDatabase(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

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
			if len(subjects) == 1 && strings.HasPrefix(subjects[0], envoybustest.DispatchTopicPrefix+"document."+project+".") {
				want = subjects
			}
		default:
			want = []string{envoybustest.DispatchTopicPrefix + "project." + project + "." + e.kind}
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

const (
	eventStorePlanID = "3b2a1c0d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"
	eventStoreRunID  = "7a1c0d2e-3b4f-4a5b-8c6d-7e8f9a0b1c2d"
)

// recordRun writes a run's plan and its step's start and end as the daemon of project, with the
// broker token that proves its session (legion-daemon:<project>): Dispatch takes a daemon's records
// from no other credential.
func recordRun(t *testing.T, process *dispatchProcess, broker *ciphertokentest.StubBroker, project, issue string) {
	t.Helper()
	session := ciphertoken.LegionDaemonSessionPrefix + project
	daemon := map[string]string{"kind": "session", "id": session}
	caller := ciphertokentest.NewCaller(t)
	token := "event-store-daemon-" + caller.JKT()
	broker.Says(token, ciphertoken.Introspection{
		Active: true, ClientID: ciphertoken.ExchangeClientID, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
		Person: dispatchTestLogin, Session: session, Scope: ciphertoken.ScopeLegionStatus,
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project}, Thumbprint: caller.JKT(),
	})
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
		path := "/api/v1/issues/" + issue + write.path
		answer := process.send(t, http.MethodPut, path, string(body), caller.Signed(t, http.MethodPut, eventStoreDaemonOrigin+path, token).Header)
		if answer.status != http.StatusOK {
			t.Fatalf("step 2: the daemon of %s writes %s of %s: %s, want 200", project, write.what, issue, answer)
		}
	}
}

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
		copies := []string{subject}
		if kinds[i] == model.PlanRecordedEventType {
			// A plan's record also wakes the plan's own issue, whose daemon follows no record subject:
			// one workflow.task.dependency_changed on the issue's subject carries the record's event id.
			copies = append(copies, contracts.DispatchIssueSubject(project, issue, "workflow.task.dependency_changed"))
		}
		slices.Sort(copies)
		if subjects := store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(arraySort(groupUniqArray(subject)), ' ') FROM events.bus WHERE stream = 'ENVOY_NOTIFICATIONS' AND JSONExtractString(body, 'source') = 'dispatch' AND JSONExtractString(body, 'source_event_id') = '"+strconv.FormatInt(id, 10)+"'"); subjects != strings.Join(copies, " ") {
			t.Errorf("step 2: record event %d (%s) has copies in events.bus on %q, want one on each of %v", id, kinds[i], subjects, copies)
		}
	}
	if got != strings.Join(want, "\n") {
		t.Fatalf("step 2: events.dispatch_records holds of %s (event_id, type, project, issue_key, subject, id, role, step, generation):\n%s\nwant one row for each record row of Dispatch's event log:\n%s", project, got, strings.Join(want, "\n"))
	}
	t.Logf("step 2: the daemon's plan and step start and end of %s are Dispatch's events %v, each one row of events.dispatch_records FINAL from its copy on the record family alone:\n%s", issue, ids, got)
}

type dispatchSender struct {
	process  *dispatchProcess
	database *pgx.Conn
	issue    string
	status   map[string]string
	sent     map[string][]telemetrytest.Message
	ids      map[string][]string
}

func (d *dispatchSender) statusCase(t *testing.T, project string, statuses ...string) telemetrytest.Case {
	t.Helper()
	moves := telemetrytest.Case{Dir: "dispatch-status-moves"}
	d.status = map[string]string{}
	inProgress := 0
	for i, status := range statuses {
		if status == "in_progress" {
			inProgress++
		}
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
		stored, err := s.JS.GetLastMsg(testnatsstream.NotificationsStream, subject)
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

func subjectCounts(t testing.TB, js natsgo.JetStreamContext, subjects []string) map[string]uint64 {
	t.Helper()
	counts := map[string]uint64{}
	for _, subject := range subjects {
		info, err := js.StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read %s's messages on %s: %v", testnatsstream.NotificationsStream, subject, err)
		}
		counts[subject] = info.State.Subjects[subject]
	}
	return counts
}

func gained(before, after map[string]uint64) int {
	n := 0
	for subject, count := range after {
		n += int(count - before[subject])
	}
	return n
}

var readerConnectTime = regexp.MustCompile(`\btime="?([0-9T:.\-+Z]+)"?`)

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

func storeCount(t testing.TB, store *telemetrytest.Store, query string) int {
	t.Helper()
	return storeCountAs(t, store, telemetrytest.Admin, query)
}

func storeCountAs(t testing.TB, store *telemetrytest.Store, login telemetry.Login, query string) int {
	t.Helper()
	answer := store.Query(t, login, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q as %s, not a count", query, answer, login.User)
	}
	return n
}
