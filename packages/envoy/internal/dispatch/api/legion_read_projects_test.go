package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// legionDaemonLane publishes the state messages of OPEN's daemon to a running intake, which has taken the daemon's
// state at sequence 10.
type legionDaemonLane struct {
	publisher  *bus.Client
	store, run string
	seq        int
}

func (lane *legionDaemonLane) publish(t *testing.T, at time.Time, issues ...string) {
	t.Helper()
	first := lane.seq + 1
	events := make([]map[string]any, len(issues))
	for index, issue := range issues {
		lane.seq++
		events[index] = map[string]any{"seq": lane.seq, "kind": "change", "issue": issue, "changes": []map[string]any{
			{"field": "phase", "old": "planning", "new": "testing"},
		}}
	}
	payload, err := json.Marshal(map[string]any{
		"project": "OPEN", "run": lane.run, "stateId": lane.store, "firstSeq": first, "seq": lane.seq, "at": at, "events": events,
	})
	if err != nil {
		t.Fatalf("encode the state message: %v", err)
	}
	id := uuid.NewString()
	if _, err := lane.publisher.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "agent", SourceEventID: id, Topic: contracts.LegionStateSubject("open"), DedupeKey: "legion-outbox:" + id,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: "OPEN state", Payload: string(payload), TraceID: id,
	}); err != nil {
		t.Fatalf("publish the state message: %v", err)
	}
}

func TestALegionReadOfAHiddenIssueKeepsTheEarlierTime(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	hidden, visible := createPlainIssue(t, handler, "VAULT"), createPlainIssue(t, handler, "OPEN")
	seedMember(t, database, deps, "carol@example.com", "full", "")
	makeMessageProjectPrivate(t, deps)

	_, uri := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("daemon-publisher"))
	if err != nil {
		t.Fatalf("connect the daemon's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	lane := &legionDaemonLane{publisher: publisher, store: uuid.NewString(), run: uuid.NewString(), seq: 10}
	newFakeLegionDaemon(t, handler, "OPEN").serves(fmt.Sprintf(`{
		"daemon":{"project":"OPEN","schemaVersion":1,"stateSeq":%[1]d,"stateId":%[2]q,"stateRun":%[3]q},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"admission":{"cap":2,"active":[%[4]q]},"issues":{%[4]q:{"key":%[4]q,"phase":"planning"}}
	}`, lane.seq, lane.store, lane.run, visible))
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := legion.ReserveLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intake's callers of the lease pool: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := legion.StartIntake(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{uri}, bus.WithName(name))
	}, database.Pool, leases, nil, legion.StateReaders{})
	if err != nil {
		cancel()
		t.Fatalf("start the Legion intake: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})

	awaitWholeRead := func() time.Time {
		t.Helper()
		type wholeRead struct {
			at      time.Time
			failure *string
		}
		read := testwait.Until(t, "the starting read to be recorded", func() (wholeRead, bool) {
			var read wholeRead
			err := database.Pool.QueryRow(t.Context(), `select read_at, error from legion_reads where project = 'OPEN' and kind = 'read'`).Scan(&read.at, &read.failure)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("read the starting read: %v", err)
			}
			return read, err == nil
		})
		if read.failure != nil {
			t.Fatalf("the starting read failed, so the first message would wait for the next one: %s", *read.failure)
		}
		return read.at
	}
	awaitBatch := func(what string, at time.Time) {
		t.Helper()
		testwait.Until(t, what+" to be recorded", func() (bool, bool) {
			var recorded bool
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select from legion_reads where project = 'OPEN' and kind = 'events' and read_at = $1)
			`, at).Scan(&recorded); err != nil {
				t.Fatalf("read the recorded batches: %v", err)
			}
			return recorded, recorded
		})
	}
	requireTimes := func(when string, want map[string]time.Time) {
		t.Helper()
		for login, at := range want {
			board := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/OPEN/legion/board", nil, login)
			requireTaken(t, login+"'s board of OPEN", board, http.StatusOK)
			if got := decodeBody[legionBoardResponse](t, board).Header.ReadAt; got == nil || !got.Equal(at) {
				t.Errorf("after %s %s's board was read at %v, want %v", when, login, got, at)
			}
			issue := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+visible+"/legion", nil, login)
			requireTaken(t, login+"'s Legion state of "+visible, issue, http.StatusOK)
			if got := decodeBody[legionIssueResponse](t, issue).Read; got == nil || !got.At.Equal(at) {
				t.Errorf("after %s %s's %s was read at %+v, want %v", when, login, visible, got, at)
			}
		}
	}
	known := awaitWholeRead()
	requireTimes("the starting read", map[string]time.Time{"alice": known, "carol@example.com": known})

	begin := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	for step, batch := range []struct {
		name    string
		issues  []string
		visible bool
	}{
		{"a batch about the visible issue", []string{visible}, true},
		{"a batch about the hidden issue", []string{hidden}, false},
		{"a batch about both", []string{visible, hidden}, false},
		{"a batch that an earlier build recorded", nil, false},
		{"the next batch about the visible issue", []string{visible}, true},
	} {
		at := begin.Add(time.Duration(step) * time.Minute)
		if batch.issues == nil {
			legionExec(t, database, `insert into legion_reads (project, read_at, ok, bytes, kind) values ('OPEN', $1, true, 512, 'events')`, at)
		} else {
			lane.publish(t, at, batch.issues...)
		}
		awaitBatch(batch.name, at)
		if batch.visible {
			known = at
		}
		requireTimes(batch.name, map[string]time.Time{"alice": at, "carol@example.com": known})
	}
	var wholeReads int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from legion_reads where project = 'OPEN' and kind = 'read'`).Scan(&wholeReads); err != nil {
		t.Fatal(err)
	}
	if wholeReads != 1 {
		t.Errorf("the intake read the daemon whole %d times, want the starting read alone", wholeReads)
	}
}
