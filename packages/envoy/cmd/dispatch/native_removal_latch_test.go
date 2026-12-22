package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// latchTestCommit is the commit the turn-on records these rows write name.
const latchTestCommit = "0123456789abcdef0123456789abcdef01234567"

// The native removal step's turn-on record decides a process's start and its /healthz, whatever
// its setting says. Each row runs real Dispatch processes on a database of its own, with a test
// NATS server on which nothing answers catch-up, unless the row turns NATS off.
func TestARecordedProcessStartsReportsAndRefuses(t *testing.T) {
	t.Parallel()

	// A process whose setting is on and that finds no record serves with the step off and writes
	// no record. Once the record exists, a restart with the setting off warns that the step is on,
	// naming the record's time and commit, and reports the step on.
	t.Run("row_06", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, natsURL := testnats.Start(t)
		databaseURL := database.Pool.Config().ConnString()

		on := startLatchProcess(t, databaseURL, "on", natsURL, false, nil)
		on.waitHealthy(t)
		on.requireNativeRemoval(t, true, nil, "absent", false)
		if recorded := readTurnOnRecord(t, database); recorded != nil {
			t.Fatalf("a start with the setting on wrote the turn-on record %+v; only the turn-on's write writes it", *recorded)
		}

		recorded := writeTurnOnRecord(t, database)
		on.Terminate(t)
		on.WaitExit(t, "SIGTERM")
		off := startLatchProcess(t, databaseURL, "off", natsURL, true, nil)
		off.waitHealthy(t)
		off.WaitForOutput(t, `msg="`+recordedStepLine+`" turned_on_at=`+recorded.TurnedOnAt.UTC().Format(time.RFC3339Nano)+" commit="+latchTestCommit)
		off.requireNativeRemoval(t, false, &recorded.TurnedOnAt, "present", true)
	})

	// /healthz reports the setting as the process read it, and the record and the step from its
	// read of the record: with no record the step is off at either setting, and with the record it
	// is on at either setting. Every fact of the turn-on holds but DISPATCH_INBOX_PREFIX, which no
	// process of this tree sets, so with the setting on and no record the tick lists that one fact
	// pending; and once the test writes the record into its table, the next answer, with no tick
	// between, reports the step on and nothing pending, never the step on and a pending fact.
	t.Run("row_07", func(t *testing.T) {
		t.Parallel()
		for _, recordedRow := range []bool{false, true} {
			database := storetest.Open(t)
			seedTurnOnFactsButThePrefix(t, database)
			_, natsURL := testnats.Start(t)
			var turnedOnAt *time.Time
			record := "absent"
			if recordedRow {
				recorded := writeTurnOnRecord(t, database)
				turnedOnAt, record = &recorded.TurnedOnAt, "present"
			}
			for i, setting := range []string{"off", "on"} {
				process := startLatchProcess(t, database.Pool.Config().ConnString(), setting, natsURL, i > 0, nil)
				process.waitHealthy(t)
				process.requireNativeRemoval(t, setting == "on", turnedOnAt, record, recordedRow)
				if setting == "on" && !recordedRow {
					process.tickLatch(t)
					process.readNativeRemoval(t).requirePending(t, true, nil, "absent", false, "inbox_prefix")
					if recorded := readTurnOnRecord(t, database); recorded != nil {
						t.Fatalf("a tick with DISPATCH_INBOX_PREFIX unset wrote the turn-on record %+v", *recorded)
					}
					recorded := writeTurnOnRecord(t, database)
					process.requireNativeRemoval(t, true, &recorded.TurnedOnAt, "present", true)
				}
				process.Terminate(t)
				process.WaitExit(t, "SIGTERM")
			}
		}
	})

	// Where the record exists, a process with NATS turned off refuses to start, naming
	// DISPATCH_NATS_DISABLED, at either setting, and writes nothing; with no record, a process with
	// NATS turned off and the setting off starts.
	t.Run("row_08", func(t *testing.T) {
		t.Parallel()
		recordedDatabase := storetest.Open(t)
		recorded := writeTurnOnRecord(t, recordedDatabase)
		for _, setting := range []string{"off", "on"} {
			process := startLatchProcess(t, recordedDatabase.Pool.Config().ConnString(), setting, "", false, nil)
			process.WaitExit(t, "its start beside the turn-on record with NATS off")
			output := process.Output.String()
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 || strings.Contains(output, process.listeningLine()) ||
				!strings.Contains(output, `level=ERROR msg="dispatch: refuse to start"`) || !strings.Contains(output, "DISPATCH_NATS_DISABLED") {
				t.Fatalf("the setting %s, the record present and NATS off: exit %d, want a refusal naming DISPATCH_NATS_DISABLED before it serves:\n%s", setting, code, output)
			}
			if after := readTurnOnRecord(t, recordedDatabase); after == nil || !after.TurnedOnAt.Equal(recorded.TurnedOnAt) || after.Commit != recorded.Commit {
				t.Fatalf("after the refused start the record reads %+v, want %+v", after, recorded)
			}
		}

		process := startLatchProcess(t, storetest.Open(t).Pool.Config().ConnString(), "off", "", false, nil)
		process.waitHealthy(t)
		process.requireNativeRemoval(t, false, nil, "absent", false)
	})

	// Two processes of one database, A with the setting off and B with it on, report the step on
	// at their next /healthz answer once the record is written, with no tick of either between:
	// /healthz reads the record in its database probe.
	t.Run("row_09", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, natsURL := testnats.Start(t)
		databaseURL := database.Pool.Config().ConnString()
		dispatchSlots.reserve(t, 2)
		a := startLatchProcess(t, databaseURL, "off", natsURL, false, nil)
		b := startLatchProcess(t, databaseURL, "on", natsURL, true, nil)
		a.waitHealthy(t)
		b.waitHealthy(t)
		a.requireNativeRemoval(t, false, nil, "absent", false)
		b.requireNativeRemoval(t, true, nil, "absent", false)

		recorded := writeTurnOnRecord(t, database)
		a.requireNativeRemoval(t, false, &recorded.TurnedOnAt, "present", true)
		b.requireNativeRemoval(t, true, &recorded.TurnedOnAt, "present", true)
	})

	// A process whose database user may not read the record's table starts and serves: /healthz
	// answers 200 with ok and db as its schema read decided them, the step not on and the read
	// named failed, with no text of the database's error, which the log holds; and a person's
	// subscriber DELETE of a session's legacy follow answers 503 ENVOY_UNAVAILABLE from its own
	// failed read, asking the listener nothing.
	t.Run("row_14", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, natsURL := testnats.Start(t)
		databaseURL, role := latchTestRole(t, database)
		revokeFromLatchTestRole(t, database, "select on native_removal_latch", role)
		listener := startLegacyFollowListener(t)
		process := startLatchProcess(t, databaseURL, "off", natsURL, false, map[string]string{"ENVOY_URL": listener.URL})
		process.waitHealthy(t)

		answer := process.readNativeRemoval(t)
		if answer.status != http.StatusOK || !answer.OK || !answer.DB {
			t.Fatalf("/healthz with the record unreadable: %d %s, want 200 with ok and db true", answer.status, answer.body)
		}
		answer.require(t, false, nil, "read_failed", false)
		if strings.Contains(answer.body, "permission denied") {
			t.Fatalf("/healthz carries the database's error: %s", answer.body)
		}
		process.WaitForOutput(t, "permission denied for table native_removal_latch")

		key, _ := process.createIssue(t)
		listener.follow(legacyFollowSession, "notifications.dispatch.issue."+key+".>")
		removal := process.send(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/"+legacyFollowSession, "", asUser(dispatchTestLogin))
		if removal.status != http.StatusServiceUnavailable || removal.code() != "ENVOY_UNAVAILABLE" {
			t.Fatalf("subscriber DELETE with the record unreadable: %s, want 503 ENVOY_UNAVAILABLE", removal)
		}
		if removals := listener.removals.Load(); removals != 0 {
			t.Fatalf("the listener was asked for %d removals, want none", removals)
		}
	})

	// A probe whose schema read fails reads no record: once the process serves, its database user
	// loses the read of schema_migrations, and /healthz answers 503 with db false, the read of the
	// record named failed, the step not on and no time, never a record absent that it did not read.
	t.Run("probe_failed", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, natsURL := testnats.Start(t)
		databaseURL, role := latchTestRole(t, database)
		process := startLatchProcess(t, databaseURL, "off", natsURL, false, nil)
		process.waitHealthy(t)
		revokeFromLatchTestRole(t, database, "select on schema_migrations", role)

		answer := process.readNativeRemoval(t)
		if answer.status != http.StatusServiceUnavailable || answer.OK || answer.DB {
			t.Fatalf("/healthz with schema_migrations unreadable: %d %s, want 503 with ok and db false", answer.status, answer.body)
		}
		answer.require(t, false, nil, "read_failed", false)
	})

	// Each process reports its configured value in its server_processes row: a process at the
	// setting off and one at on, each the only process of a database of its own, once healthy.
	t.Run("reports_its_configured_value", func(t *testing.T) {
		t.Parallel()
		_, natsURL := testnats.Start(t)
		for i, setting := range []string{"off", "on"} {
			database := storetest.Open(t)
			process := startLatchProcess(t, database.Pool.Config().ConnString(), setting, natsURL, i > 0, nil)
			process.waitHealthy(t)
			rows, err := database.Pool.Query(t.Context(), `select coalesce(native_removal_setting, 'null') from server_processes`)
			if err != nil {
				t.Fatalf("read the registry: %v", err)
			}
			reported, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the registry: %v", err)
			}
			if !slices.Equal(reported, []string{setting}) {
				t.Fatalf("the registry of a process at the setting %s reports %q, want its one row reporting %s", setting, reported, setting)
			}
			process.Terminate(t)
			process.WaitExit(t, "SIGTERM")
		}
	})

	// A process whose setting is on and that finds no record reads catch-up's served key at its
	// start, before it serves, and /healthz reports the read's answer: absent, from a bucket
	// envoy_context_records made before the process starts and holding no served key.
	t.Run("reports_its_served_read", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, natsURL := testnats.Start(t)
		testnats.CreateKeyValueOn(t, testnats.Connect(t, natsURL), &natsgo.KeyValueConfig{Bucket: native.ContextRecordsBucket})
		process := startLatchProcess(t, database.Pool.Config().ConnString(), "on", natsURL, false, nil)
		process.waitHealthy(t)
		answer := process.readNativeRemoval(t)
		answer.require(t, true, nil, "absent", false)
		var served *struct {
			Answer string     `json:"answer"`
			At     *time.Time `json:"at"`
		}
		if err := json.Unmarshal(answer.NativeRemoval["served_read"], &served); err != nil || served == nil || served.Answer != "absent" || served.At == nil {
			t.Fatalf("/healthz native_removal.served_read = %s (%v), want the answer absent with its time:\n%s", answer.NativeRemoval["served_read"], err, answer.body)
		}
	})
}

// recordedTurnOn is the native removal step's turn-on record as its table holds it.
type recordedTurnOn struct {
	TurnedOnAt time.Time
	Commit     string
}

// writeTurnOnRecord writes the turn-on record through api.WriteTurnOnRecord, as the turn-on's write
// writes it, in a transaction of its own, and answers it as its table then holds it.
func writeTurnOnRecord(t *testing.T, database *store.Store) recordedTurnOn {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the turn-on record's write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := api.WriteTurnOnRecord(ctx, tx, latchTestCommit); err != nil {
		t.Fatalf("write the turn-on record: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the turn-on record: %v", err)
	}
	written := readTurnOnRecord(t, database)
	if written == nil {
		t.Fatal("the turn-on record's table is empty after its write")
	}
	return *written
}

// readTurnOnRecord answers the turn-on record, or nil where its table is empty.
func readTurnOnRecord(t *testing.T, database *store.Store) *recordedTurnOn {
	t.Helper()
	var record recordedTurnOn
	err := database.Pool.QueryRow(t.Context(), `select turned_on_at, build_commit from native_removal_latch`).Scan(&record.TurnedOnAt, &record.Commit)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the turn-on record: %v", err)
	}
	return &record
}

// seedTurnOnFactsButThePrefix makes every fact of the turn-on hold on database but
// DISPATCH_INBOX_PREFIX, which no process of this tree sets: the record of unproven session
// removals started 2 days ago, its span too, so both at or before 00:00 UTC of the last complete
// UTC day, its newest heartbeat a minute ago, so a tick's heartbeat keeps the span, every age on
// the database's clock, and no unproven removal of any kind. A process that starts on it keeps the
// start row, which it writes only where none is there.
func seedTurnOnFactsButThePrefix(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into unproven_session_removals_since (started_at, span_started_at, heartbeat_at)
		values (now() - interval '2 days', now() - interval '2 days', now() - interval '1 minute')`); err != nil {
		t.Fatalf("seed the record of unproven session removals 2 days old: %v", err)
	}
}

// startLatchProcess starts Dispatch on databaseURL with DISPATCH_NATIVE_REMOVAL_STEP at setting and
// NATS at natsURL, or NATS turned off where it is empty, with env added. provisioned is that an
// earlier process of the row has already provisioned that NATS's stream. Every process of these
// rows carries one signing key, so two of them serve one database.
func startLatchProcess(t *testing.T, databaseURL, setting, natsURL string, provisioned bool, env map[string]string) *dispatchProcess {
	t.Helper()
	settings := map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": setting}
	maps.Copy(settings, env)
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{
		NATSURL: natsURL, SkipProvision: provisioned, SigningKey: multiprocessSigningKey, Env: settings,
	})
}

// nativeRemovalAnswer is one /healthz answer as these rows read it: its status and body as written,
// which every failure prints, ok, db, and the native_removal object's members as written.
type nativeRemovalAnswer struct {
	status        int
	body          string
	OK            bool                       `json:"ok"`
	DB            bool                       `json:"db"`
	NativeRemoval map[string]json.RawMessage `json:"native_removal"`
}

// readNativeRemoval reads the process's /healthz once.
func (p *dispatchProcess) readNativeRemoval(t *testing.T) nativeRemovalAnswer {
	t.Helper()
	read := p.send(t, http.MethodGet, "/healthz", "", nil)
	answer := nativeRemovalAnswer{status: read.status, body: string(read.body)}
	if err := json.Unmarshal(read.body, &answer); err != nil {
		t.Fatalf("decode /healthz %s: %v", read, err)
	}
	return answer
}

// requireNativeRemoval reads the process's /healthz once and requires it to answer 200 with the
// native_removal object require names.
func (p *dispatchProcess) requireNativeRemoval(t *testing.T, setting bool, turnedOnAt *time.Time, record string, step bool) {
	t.Helper()
	answer := p.readNativeRemoval(t)
	if answer.status != http.StatusOK {
		t.Fatalf("/healthz: %d %s, want 200", answer.status, answer.body)
	}
	answer.require(t, setting, turnedOnAt, record, step)
}

// require requires the answer's native_removal object to hold exactly setting, turned_on_at at
// turnedOnAt, or null where it is nil, record, step and an empty pending list, beside the record of
// unproven session removals, which unproven_removals_test.go reads, and turn_off_record and
// served_read, whose values differ by row and which the api package's tests and
// reports_its_served_read read.
func (a nativeRemovalAnswer) require(t *testing.T, setting bool, turnedOnAt *time.Time, record string, step bool) {
	t.Helper()
	a.requirePending(t, setting, turnedOnAt, record, step)
}

// requirePending is require with pending listing exactly the facts pending names, by each entry's
// fact, in that order.
func (a nativeRemovalAnswer) requirePending(t *testing.T, setting bool, turnedOnAt *time.Time, record string, step bool, pending ...string) {
	t.Helper()
	var got struct {
		Setting    bool       `json:"setting"`
		TurnedOnAt *time.Time `json:"turned_on_at"`
		Record     string     `json:"record"`
		Step       bool       `json:"step"`
		Pending    []struct {
			Fact string `json:"fact"`
		} `json:"pending"`
	}
	encoded, err := json.Marshal(a.NativeRemoval)
	if err != nil {
		t.Fatalf("encode native_removal: %v", err)
	}
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("decode native_removal of %s: %v", a.body, err)
	}
	sameTime := (got.TurnedOnAt == nil) == (turnedOnAt == nil) && (turnedOnAt == nil || got.TurnedOnAt.Equal(*turnedOnAt))
	_, unproven := a.NativeRemoval["unproven_session_removals"]
	_, turnOff := a.NativeRemoval["turn_off_record"]
	_, served := a.NativeRemoval["served_read"]
	listed, hasPending := a.NativeRemoval["pending"]
	facts := make([]string, 0, len(got.Pending))
	for _, entry := range got.Pending {
		facts = append(facts, entry.Fact)
	}
	if len(a.NativeRemoval) != 8 || !unproven || !turnOff || !served || !hasPending || string(listed) == "null" ||
		got.Setting != setting || !sameTime || got.Record != record || got.Step != step || !slices.Equal(facts, pending) {
		t.Fatalf("/healthz native_removal = %s, want setting %t, turned_on_at %v, record %s, step %t and pending %q:\n%s",
			encoded, setting, turnedOnAt, record, step, pending, a.body)
	}
}

// latchTestRole is a login role of the test's own on database's own database, no superuser, since a
// revoke does not bind a superuser, and the URL a process logs in with as it. A database that
// refuses to create it fails the test. The role may use and create in schema public, as a process's
// migration needs, take every privilege on every table and read every sequence. Its cleanup,
// registered as soon as it exists, runs after the processes the test starts later have stopped and
// before the database's own drop: on the login that made the grants it revokes each of them, which
// a drop of the role needs, and drops the role.
func latchTestRole(t *testing.T, database *store.Store) (databaseURL, role string) {
	t.Helper()
	ctx := t.Context()
	role = "native_removal_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create role %s: the database refused it (%v); this test needs a login that may create roles (CREATEROLE) or a superuser", role, err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{
			"revoke all on all tables in schema public from " + role,
			"revoke all on all sequences in schema public from " + role,
			"revoke all on schema public from " + role,
			"drop role " + role,
		} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	for _, statement := range []string{
		"grant usage, create on schema public to " + role,
		"grant all on all tables in schema public to " + role,
		"grant usage, select on all sequences in schema public to " + role,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	login, err := url.Parse(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	login.User = url.UserPassword(role, password)
	return login.String(), role
}

// revokeFromLatchTestRole revokes privilege, a grant latchTestRole made, from role.
func revokeFromLatchTestRole(t *testing.T, database *store.Store, privilege, role string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), "revoke "+privilege+" from "+role); err != nil {
		t.Fatalf("revoke %s from %s: %v", privilege, role, err)
	}
}

// legacyFollowSession is the session whose legacy follow the row's listener holds.
const legacyFollowSession = "planner"

// legacyFollowListener stands in for the listener's interests surface (cmd/listener/api.go): it
// answers each session's legacy follow, its interest's topics, and removes topics as the listener
// does, counting each removal Dispatch asks it for.
type legacyFollowListener struct {
	*httptest.Server
	topics   atomic.Pointer[map[string][]string]
	removals atomic.Int32
}

// startLegacyFollowListener serves the listener's interests on loopback until the test ends, with
// no session following anything until follow.
func startLegacyFollowListener(t *testing.T) *legacyFollowListener {
	t.Helper()
	listener := &legacyFollowListener{}
	listener.topics.Store(&map[string][]string{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		listener.removals.Add(1)
		var body struct {
			Topics []string `json:"topics"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string][]string{"removed": body.Topics})
	})
	mux.HandleFunc("GET /v1/interests/{session}", func(w http.ResponseWriter, r *http.Request) {
		session := r.PathValue("session")
		topics, ok := (*listener.topics.Load())[session]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": session, "topics": topics, "updated_at": 1700000000000})
	})
	listener.Server = httptest.NewServer(mux)
	t.Cleanup(listener.Close)
	return listener
}

// follow makes session's legacy follow topics.
func (l *legacyFollowListener) follow(session string, topics ...string) {
	l.topics.Store(&map[string][]string{session: topics})
}
