//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// transportMigrations are the migrations of the release that judges each live and queued copy by its receiver. They take
// no right from the request roles, so nothing that compares rights finds the tables that they change: transportTables
// names them, and comments, whose write leads to three of them.
var (
	transportMigrations = []int{20261227090000, 20261227150500, 20261227234000, 20261228043000, 20261228043001}
	transportTables     = []string{"agent_sessions", "comments", "delivery_intents", "legion_reads", "live_undelivered_marks_owed", "messages"}
)

// transportRounds has one server of the release before write to each of transportTables, through its requests, its outbox
// and its intake of a Legion daemon's state.
type transportRounds struct {
	rolling  *rollout
	listener *intentListener
	daemon   *bus.Client
	store    string
	run      string
	round    int
	// seq is the newest state event of the daemon. A daemon that has published none answers no whole read.
	seq atomic.Int64
}

func startTransportRounds(t *testing.T, builds *twoBuilds) *transportRounds {
	t.Helper()
	rounds := &transportRounds{listener: startIntentListener(t), store: uuid.NewString(), run: uuid.NewString()}
	rounds.seq.Store(1)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"daemon":{"project":"`+rolloutProject+`","schemaVersion":1,"stateSeq":`+strconv.FormatInt(rounds.seq.Load(), 10)+`,"stateId":"`+rounds.store+`","stateRun":"`+rounds.run+`"},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},"admission":{"cap":2,"active":[]},"issues":{}}`)
	}))
	testcleanup.Add(t, daemon.Close)
	env := rolloutEnv(earlierRolloutApplication)
	for name, value := range rounds.listener.quickSweepEnv() {
		env[name] = value
	}
	side := &rolloutSide{builds: builds, process: builds.startPrevious(t, env), ids: map[string]string{}, named: map[string]string{}}
	side.process.createProject(t, rolloutProject, "Written while a release rolls out")
	side.send(t, rolloutRequest{method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated, keep: map[string]string{"issue": "key"},
		body: `{"project":"` + rolloutProject + `","title":"The issue of every round","force":true}`})
	side.send(t, rolloutRequest{method: http.MethodPut, path: "/api/v1/projects/" + rolloutProject + "/legion/daemon", status: http.StatusOK,
		body: `{"state_url":"` + daemon.URL + `"}`})
	rounds.rolling = &rollout{side: side, told: map[string]bool{}}

	var err error
	if rounds.daemon, err = bus.ConnectOwningStream([]string{builds.nats}, bus.WithName("twobuild-legion-daemon")); err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, rounds.daemon.Close)
	rounds.awaitRows(t, "the first whole read of the Legion daemon", `select count(*) from legion_reads where kind = 'read' and ok`)
	return rounds
}

func (r *transportRounds) rows(t *testing.T, query string, arguments ...any) int {
	t.Helper()
	return migrateRead[int](t, r.rolling.side.builds.database, query, arguments...)
}

func (r *transportRounds) awaitRows(t *testing.T, what, query string, arguments ...any) {
	t.Helper()
	testwait.Until(t, what, func() (withOutput[int], bool) {
		rows := r.rows(t, query, arguments...)
		return readWith(rows, r.rolling.side.process.Output), rows > 0
	})
}

// send has the release before serve one round, and answers a line for each fault. While nothing is private that release
// answers a request whose session it could not record as it answers every other, so each row is read too.
func (r *transportRounds) send(t *testing.T, when string) []string {
	t.Helper()
	side := r.rolling.side
	r.round++
	round, session := strconv.Itoa(r.round), fmt.Sprintf("twobuild-transport-%d", r.round)
	before := rolloutActivity(t, side.builds.database)
	var faults []string
	for _, request := range []rolloutRequest{
		{method: http.MethodPost, path: "/api/v1/issues/{issue}/comments", asSession: true, status: http.StatusCreated, keep: map[string]string{"comment": "id"},
			body: `{"body":"Said in round ` + round + `.","actor":{"kind":"session","id":"` + session + `"},"mentions":[{"target":"session:` + intentSessionOne + `"}]}`},
		{method: http.MethodPost, path: "/api/v1/issues/{issue}/messages", status: http.StatusCreated, keep: map[string]string{"message": "id"},
			body: `{"body":"Said in round ` + round + ` to a role that nobody holds."}`},
	} {
		if answer := side.request(t, request); answer.status != request.status {
			faults = append(faults, fmt.Sprintf("%s, the release before answers %s with %s, want %d", when, request.route(), answer, request.status))
		}
	}
	if len(faults) == 0 {
		for _, row := range []struct{ table, query, id string }{
			{"agent_sessions", `select count(*) from agent_sessions where id = $1`, session},
			{"delivery_intents", `select count(*) from delivery_intents where post_kind = 'comment' and post_id = $1::uuid`, side.ids["comment"]},
		} {
			if r.rows(t, row.query, row.id) == 0 {
				faults = append(faults, fmt.Sprintf("%s, the release before stored no row of %s for %s", when, row.table, row.id))
			}
		}
	}
	if faults = append(faults, r.rolling.refusals(when)...); len(faults) > 0 {
		return faults
	}
	testwait.Until(t, when+", the relay of the mention", func() ([]intentSend, bool) {
		return r.listener.sends(), len(r.listener.storedOf(side.ids["comment"])) > 0
	})

	role := "planner-" + round
	migrateSQL(t, side.builds.database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		select id, $1, issue_key, type, 1, 'no holder', now() - interval '2 hours' from events
		where type = 'message.created' and payload ->> 'id' = $2`, role, side.ids["message"])
	r.awaitRows(t, when+", the outbox's note of the undelivered message", `select count(*) from outbox_role_undelivered_notes n
		join messages m on m.id = n.message_id where n.role = $1 and n.posted_at is not null`, role)

	r.publishState(t, side.ids["issue"])
	r.awaitRows(t, when+", the read of the daemon's state message", `select count(*) from legion_reads where kind = 'events' and read_at = $1::timestamptz`,
		transportStateAt(r.round))
	requireRolloutReaches(t, side.builds.database, before, transportTables)
	return r.rolling.refusals(when)
}

func transportStateAt(round int) string {
	return time.Date(2026, 12, 1, 10, 0, round, 0, time.UTC).Format(time.RFC3339)
}

func (r *transportRounds) publishState(t *testing.T, issue string) {
	t.Helper()
	seq := r.seq.Add(1)
	payload, err := json.Marshal(map[string]any{
		"project": rolloutProject, "run": r.run, "stateId": r.store, "firstSeq": seq, "seq": seq, "at": transportStateAt(r.round),
		"events": []map[string]any{{"seq": seq, "kind": "change", "issue": issue, "changes": []map[string]any{{"field": "phase", "old": "planning", "new": "round " + strconv.Itoa(r.round)}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := r.daemon.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "agent", SourceEventID: id, Topic: contracts.LegionStateSubject(strings.ToLower(rolloutProject)), DedupeKey: "legion-outbox:" + id,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: rolloutProject + " state", Payload: string(payload), TraceID: id,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAServerOfTheReleaseBeforeWorksOnBesideTheTransportMigrations(t *testing.T) {
	t.Parallel()
	builds := rolloutBuilds(t, openPreviousBuild(t))
	if !hasTable(t, builds.database, "live_undelivered_marks_owed") {
		t.Skipf("NOT RUN, so this proves nothing: the %s has no live_undelivered_marks_owed, so it is not of the release right before this one. Name that one with legion-remote-test --two-builds-previous <commit>", builds.previousName())
	}
	pending := (&rollout{side: &rolloutSide{builds: builds}}).pending(t)
	outside := func(migration pgmigrate.Migration) bool {
		return !slices.Contains(transportMigrations, migration.Version)
	}
	embedded, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if held := slices.DeleteFunc(embedded, outside); len(held) != len(transportMigrations) {
		t.Fatalf("this tree has %d of the migrations %d", len(held), transportMigrations)
	}
	changes := slices.DeleteFunc(slices.Clone(pending), outside)
	if len(changes) == 0 {
		t.Skipf("the %s has these migrations already", builds.previousName())
	}
	if len(changes) != len(transportMigrations) {
		t.Fatalf("the %s lacks %d of the migrations %d", builds.previousName(), len(changes), transportMigrations)
	}

	rounds := startTransportRounds(t, builds)
	for _, fault := range rounds.send(t, "before the first migration") {
		t.Error(fault)
	}
	rounds.rolling.apply(t, rolloutVersions(slices.DeleteFunc(pending, func(migration pgmigrate.Migration) bool {
		return migration.Version >= changes[0].Version
	}))...)
	for _, migration := range changes {
		rounds.rolling.apply(t, migration.Version)
		for _, fault := range rounds.send(t, "after "+migration.Name) {
			t.Error(fault)
		}
	}

	for _, control := range []struct{ name, breaks, restores, want string }{
		{"a new column that the release before has to fill", `alter table agent_sessions alter column placed_by_edge drop default`,
			`alter table agent_sessions alter column placed_by_edge set default false`, "stored no row of agent_sessions"},
		{"a right taken from the request roles", `revoke insert on comments from dispatch_app, dispatch_open`,
			`grant insert on comments to dispatch_app, dispatch_open`, "the request role lacks a privilege"},
	} {
		requireTransportFault(t, builds.database, rounds, control.name, control.breaks, control.want)
		migrateSQL(t, builds.database, control.restores)
	}
}

func requireTransportFault(t *testing.T, database *store.Store, rounds *transportRounds, name, breaks, want string) {
	t.Helper()
	migrateSQL(t, database, breaks)
	faults := rounds.send(t, "control, "+name)
	if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, want) }) {
		t.Errorf("control, %s: the round finds %q, want %q among them", name, faults, want)
	}
}
