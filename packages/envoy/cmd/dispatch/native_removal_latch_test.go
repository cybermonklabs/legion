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

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const latchTestCommit = "0123456789abcdef0123456789abcdef01234567"

// The native removal step's turn-on record decides a process's start and its /healthz, whatever
// its setting says. Each row runs real Dispatch processes on a database of its own, with a test
// NATS server on which nothing answers catch-up, unless the row turns NATS off.
func TestARecordedProcessStartsReportsAndRefuses(t *testing.T) {
	t.Parallel()

	t.Run("row_06", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedTurnOnFactsButThePrefix(t, database)
		_, natsURL := testnats.Start(t)
		databaseURL := database.Pool.Config().ConnString()

		on := startLatchProcessOf(t, cmdtest.BuildStamped(t, "envoy-dispatch-nats-down", natsDownCommit, serverTag), databaseURL, "on", natsURL, false, underDispatchsPrefix)
		on.waitHealthy(t)
		on.requireNativeRemoval(t, true, nil, "absent", false)
		if recorded := readTurnOnRecord(t, database); recorded != nil {
			t.Fatalf("a start with the setting on wrote the turn-on record %+v; only the turn-on's write writes it", *recorded)
		}

		on.tickLatch(t)
		recorded := readTurnOnRecord(t, database)
		if recorded == nil || recorded.Commit != natsDownCommit {
			t.Fatalf("after a tick with every fact of the turn-on held the record reads %+v, want one of commit %s:\n%s", recorded, natsDownCommit, on.readNativeRemoval(t).body)
		}
		on.requireNativeRemoval(t, true, &recorded.TurnedOnAt, "present", true)
		on.Terminate(t)
		on.WaitExit(t, "SIGTERM")
		off := startLatchProcess(t, databaseURL, "off", natsURL, true, underDispatchsPrefix)
		off.waitHealthy(t)
		off.WaitForOutput(t, `msg="`+recordedStepLine+`" turned_on_at=`+recorded.TurnedOnAt.UTC().Format(time.RFC3339Nano)+" commit="+natsDownCommit)
		off.requireNativeRemoval(t, false, &recorded.TurnedOnAt, "present", true)
	})

	t.Run("row_07", func(t *testing.T) {
		t.Parallel()
		for _, recordedRow := range []bool{false, true} {
			database := storetest.Open(t)
			seedTurnOnFactsButThePrefix(t, database)
			_, natsURL := testnats.Start(t)
			var turnedOnAt *time.Time
			var env map[string]string
			record := "absent"
			if recordedRow {
				recorded := writeTurnOnRecord(t, database)
				turnedOnAt, record, env = &recorded.TurnedOnAt, "present", underDispatchsPrefix
			}
			for i, setting := range []string{"off", "on"} {
				process := startLatchProcess(t, database.Pool.Config().ConnString(), setting, natsURL, i > 0, env)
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

	t.Run("row_08", func(t *testing.T) {
		t.Parallel()
		recordedDatabase := storetest.Open(t)
		recorded := writeTurnOnRecord(t, recordedDatabase)
		_, natsURL := testnats.Start(t)
		for _, refused := range []struct {
			names, natsURL string
			env            map[string]string
		}{
			{names: "DISPATCH_NATS_DISABLED", env: underDispatchsPrefix},
			{names: "DISPATCH_INBOX_PREFIX", natsURL: natsURL},
		} {
			for _, setting := range []string{"off", "on"} {
				process := startLatchProcess(t, recordedDatabase.Pool.Config().ConnString(), setting, refused.natsURL, setting == "on", refused.env)
				process.WaitExit(t, "its start beside the turn-on record")
				output := process.Output.String()
				if code := process.Cmd.ProcessState.ExitCode(); code != 1 || strings.Contains(output, process.listeningLine()) ||
					!process.logged(`level=ERROR msg="dispatch: refuse to start"`, refused.names) {
					t.Fatalf("the setting %s beside the record: exit %d, want a refusal naming %s before it serves:\n%s", setting, code, refused.names, output)
				}
				if after := readTurnOnRecord(t, recordedDatabase); after == nil || !after.TurnedOnAt.Equal(recorded.TurnedOnAt) || after.Commit != recorded.Commit {
					t.Fatalf("after the refused start the record reads %+v, want %+v", after, recorded)
				}
			}
		}

		for _, starts := range []struct {
			setting, natsURL, unprobed string
			pending                    []string
		}{
			{setting: "off", unprobed: "nats_disabled"},
			{setting: "off", natsURL: natsURL, unprobed: "inbox_prefix_unset"},
			{setting: "on", natsURL: natsURL, unprobed: "inbox_prefix_unset", pending: []string{"inbox_prefix"}},
		} {
			database := storetest.Open(t)
			seedTurnOnFactsButThePrefix(t, database)
			process := startLatchProcess(t, database.Pool.Config().ConnString(), starts.setting, starts.natsURL, true, nil)
			process.waitHealthy(t)
			process.tickLatch(t)
			answer := process.readNativeRemoval(t)
			answer.requirePending(t, starts.setting == "on", nil, "absent", false, starts.pending...)
			answer.probes(t).requireUnsent(t, starts.unprobed)
			if written := readTurnOnRecord(t, database); written != nil {
				t.Fatalf("the setting %s with no record and no prefix wrote the turn-on record %+v", starts.setting, *written)
			}
			stop(t, process)
		}
	})

	t.Run("row_09", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedTurnOnFactsButThePrefix(t, database)
		_, natsURL := testnats.Start(t)
		databaseURL := database.Pool.Config().ConnString()
		listener := startLegacyFollowListener(t)
		withListener := maps.Clone(underDispatchsPrefix)
		withListener["ENVOY_URL"] = listener.URL
		dispatchSlots.reserve(t, 2)
		a := startLatchProcess(t, databaseURL, "off", natsURL, false, withListener)
		b := startLatchProcess(t, databaseURL, "on", natsURL, true, underDispatchsPrefix)
		a.waitHealthy(t)
		b.waitHealthy(t)
		a.requireNativeRemoval(t, false, nil, "absent", false)
		b.requireNativeRemoval(t, true, nil, "absent", false)
		key, _ := a.createIssue(t)
		listener.follow(legacyFollowSession, "notifications.dispatch.issue."+key+".>")

		b.tickLatch(t)
		recorded := readTurnOnRecord(t, database)
		if recorded == nil {
			t.Fatalf("B's tick with every fact of the turn-on held wrote no record: %s", b.readNativeRemoval(t).body)
		}
		a.requireNativeRemoval(t, false, &recorded.TurnedOnAt, "present", true)
		b.requireNativeRemoval(t, true, &recorded.TurnedOnAt, "present", true)
		removal := a.send(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/"+legacyFollowSession, "", asUser(dispatchTestLogin))
		if removal.status != http.StatusServiceUnavailable || removal.code() != "ENVOY_UNAVAILABLE" || !strings.Contains(string(removal.body), "no_responders") {
			t.Fatalf("subscriber DELETE at A after B's write: %s, want 503 ENVOY_UNAVAILABLE for no responders on catch-up's subject", removal)
		}
		var requested, ended int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) filter (where type = 'subscription.remove_requested'),
				count(*) filter (where type in ('subscription.removed', 'subscription.remove_refused'))
			from events where issue_key = $1`, key).Scan(&requested, &ended); err != nil {
			t.Fatalf("read the removal's events: %v", err)
		}
		if requested != 1 || ended != 0 {
			t.Fatalf("after A's 503 the store holds %d requested and %d ended removals, want the one pending", requested, ended)
		}
	})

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

	t.Run("row_15", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		server, natsURL := testnats.Start(t)
		process := startLatchProcess(t, database.Pool.Config().ConnString(), "off", natsURL, false, underDispatchsPrefix)
		process.waitHealthy(t)
		healthz := func() reportedProbes { return process.readNativeRemoval(t).probes(t) }
		first := requireProbesWithin(t, healthz, "permitted", "permitted")
		server.Stop(t)
		server.Start(t)
		testwait.WithinPolling(t, probesReadWithin, 20*time.Millisecond, "/healthz to report both probes at a newer time after the reconnect", func() bool {
			again := healthz()
			return again.read("permitted", "permitted") && again.Unfollow.At.After(*first.Unfollow.At) && again.TransferRead.At.After(*first.TransferRead.At)
		})
	})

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

type recordedTurnOn struct {
	TurnedOnAt time.Time
	Commit     string
}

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

func seedTurnOnFactsButThePrefix(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into unproven_session_removals_since (started_at, span_started_at, heartbeat_at)
		values (now() - interval '2 days', now() - interval '2 days', now() - interval '1 minute')`); err != nil {
		t.Fatalf("seed the record of unproven session removals 2 days old: %v", err)
	}
}

func startLatchProcess(t *testing.T, databaseURL, setting, natsURL string, provisioned bool, env map[string]string) *dispatchProcess {
	t.Helper()
	return startLatchProcessOf(t, "", databaseURL, setting, natsURL, provisioned, env)
}

func startLatchProcessOf(t *testing.T, binary, databaseURL, setting, natsURL string, provisioned bool, env map[string]string) *dispatchProcess {
	t.Helper()
	settings := map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": setting}
	maps.Copy(settings, env)
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{
		NATSURL: natsURL, SkipProvision: provisioned, SigningKey: multiprocessSigningKey, Binary: binary, Env: settings,
	})
}

type nativeRemovalAnswer struct {
	status        int
	body          string
	OK            bool                       `json:"ok"`
	DB            bool                       `json:"db"`
	NativeRemoval map[string]json.RawMessage `json:"native_removal"`
}

func (p *dispatchProcess) readNativeRemoval(t *testing.T) nativeRemovalAnswer {
	t.Helper()
	read := p.send(t, http.MethodGet, "/healthz", "", nil)
	answer := nativeRemovalAnswer{status: read.status, body: string(read.body)}
	if err := json.Unmarshal(read.body, &answer); err != nil {
		t.Fatalf("decode /healthz %s: %v", read, err)
	}
	return answer
}

func (a nativeRemovalAnswer) probes(t *testing.T) reportedProbes {
	t.Helper()
	var health struct {
		NativeRemoval reportedProbes `json:"native_removal"`
	}
	if err := json.Unmarshal([]byte(a.body), &health); err != nil {
		t.Fatalf("decode native_removal's probes of %s: %v", a.body, err)
	}
	return health.NativeRemoval
}

func (p *dispatchProcess) requireNativeRemoval(t *testing.T, setting bool, turnedOnAt *time.Time, record string, step bool) {
	t.Helper()
	answer := p.readNativeRemoval(t)
	if answer.status != http.StatusOK {
		t.Fatalf("/healthz: %d %s, want 200", answer.status, answer.body)
	}
	answer.require(t, setting, turnedOnAt, record, step)
}

func (a nativeRemovalAnswer) require(t *testing.T, setting bool, turnedOnAt *time.Time, record string, step bool) {
	t.Helper()
	a.requirePending(t, setting, turnedOnAt, record, step)
}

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
	_, probe := a.NativeRemoval["probe"]
	_, transferProbe := a.NativeRemoval["transfer_read_probe"]
	listed, hasPending := a.NativeRemoval["pending"]
	facts := make([]string, 0, len(got.Pending))
	for _, entry := range got.Pending {
		facts = append(facts, entry.Fact)
	}
	if len(a.NativeRemoval) != 10 || !unproven || !turnOff || !served || !probe || !transferProbe || !hasPending || string(listed) == "null" ||
		got.Setting != setting || !sameTime || got.Record != record || got.Step != step || !slices.Equal(facts, pending) {
		t.Fatalf("/healthz native_removal = %s, want setting %t, turned_on_at %v, record %s, step %t and pending %q:\n%s",
			encoded, setting, turnedOnAt, record, step, pending, a.body)
	}
}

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

func revokeFromLatchTestRole(t *testing.T, database *store.Store, privilege, role string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), "revoke "+privilege+" from "+role); err != nil {
		t.Fatalf("revoke %s from %s: %v", privilege, role, err)
	}
}

const legacyFollowSession = "planner"

type legacyFollowListener struct {
	*httptest.Server
	topics   atomic.Pointer[map[string][]string]
	removals atomic.Int32
}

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

func (l *legacyFollowListener) follow(session string, topics ...string) {
	l.topics.Store(&map[string][]string{session: topics})
}
