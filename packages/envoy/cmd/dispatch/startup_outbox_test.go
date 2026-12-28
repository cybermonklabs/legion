package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheStartNamesTheCopiesAnOlderBuildOwes(t *testing.T) {
	database := storetest.Open(t)
	worker, api := jobRunner{roles: workerRole}, jobRunner{roles: apiRole}
	// started is what the start of the outbox logs above INFO in a process of runner's roles, its
	// goroutine stopped before it serves. A process whose roles hold no outbox opens no pool for it.
	started := func(t *testing.T, runner jobRunner) []slog.Record {
		t.Helper()
		var logged logtest.Recorder
		logtest.SetDefault(t, &logged)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		startup := &startupState{
			ctx: ctx, database: database, broker: events.NewBroker(), met: metrics.New(), runner: runner, serving: make(chan struct{}),
		}
		var outboxPool *store.Pool
		if runner.allows(jobOutboxPublisher) {
			outboxPool = database.Pool
		}
		startup.startOutbox(outboxPool)
		cancel()
		if outboxPool != nil {
			testwait.Receive(t, "the outbox the start made to stop", startup.outboxStopped)
		}
		var raised []slog.Record
		for _, record := range logged.Records() {
			if record.Level > slog.LevelInfo {
				raised = append(raised, record)
			}
		}
		return raised
	}

	t.Run("nothing is owed", func(t *testing.T) {
		if raised := started(t, worker); len(raised) != 0 {
			t.Fatalf("the start logged %v, want no warning and no error", raised)
		}
	})

	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('OWED', 'Owed', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('OWED-1', 'OWED', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into comments (id, issue_key, author, body)
		values ('00000000-0000-0000-0000-00000000000a', 'OWED-1', '{"kind":"user","id":"alice"}', 'Before the intents.');
		insert into comment_mentions (comment_id, target, delivery)
		values ('00000000-0000-0000-0000-00000000000a', 'session:s1', 'steer');
		insert into comment_deliveries (comment_id, target, attempt, delivery, state)
		values ('00000000-0000-0000-0000-00000000000a', 'session:s1', 1, 'steer', 'pending');
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('OWED-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"00000000-0000-0000-0000-00000000000a"}', true);
		insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values
			('00000000-0000-0000-0000-00000000000a', 'notifications.agent.s1', 1, 's1'),
			('00000000-0000-0000-0000-00000000000a', 'notifications.agent.s2', 1, 's2');
	`); err != nil {
		t.Fatalf("seed what an older build owes: %v", err)
	}
	t.Run("copies are owed", func(t *testing.T) {
		raised := started(t, worker)
		if len(raised) != 1 || raised[0].Level != slog.LevelError {
			t.Fatalf("the start logged %v, want one line at ERROR", raised)
		}
		counts := map[string]int64{}
		raised[0].Attrs(func(attr slog.Attr) bool {
			counts[attr.Key] = attr.Value.Int64()
			return true
		})
		if counts["fallback_copies"] != 2 || counts["comment_events"] != 1 || len(counts) != 2 {
			t.Fatalf("the line counts %v, want fallback_copies 2 and comment_events 1", counts)
		}
	})
	t.Run("copies are owed, in a process without the outbox", func(t *testing.T) {
		if raised := started(t, api); len(raised) != 0 {
			t.Fatalf("the start logged %v, want nothing: the process with the outbox names what is owed", raised)
		}
	})

	if _, err := database.Pool.Exec(t.Context(), `drop table comment_fallback_copies`); err != nil {
		t.Fatalf("take the table away: %v", err)
	}
	t.Run("the count fails", func(t *testing.T) {
		if raised := started(t, worker); len(raised) != 1 || raised[0].Level != slog.LevelWarn {
			t.Fatalf("the start logged %v, want one line at WARN", raised)
		}
	})
}

// The server's outbox reads Envoy's keep-end notices through the reader startOutbox opens
// (envoybus.ConnectKeptExpiries): an event routed to a role nobody holds is kept on the role's kept
// lane, and the notice a listener stores when that copy's hour ends, under a complete message id,
// gives the copy's expiry row and the receipt mark of that id. SIGTERM then stops the process with
// status 0 inside its shutdown budget, and the reader's close, after the outbox stops, never runs
// past its bound. With KeptExpiryNotices left unset, the notice is never read and no expiry row
// appears.
func TestDispatchReadsAKeepEndNoticeThroughItsStartupReader(t *testing.T) {
	// Not parallel: it holds the exit after SIGTERM to stopGrace, a wall-clock bound load could
	// break.
	ctx := context.Background()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	fixture := bustest.Connect(t, natsURL)
	listenertest.OpenRoleRegistry(t, fixture)
	listenertest.OpenSessionRegistry(t, fixture)
	client := bustest.Client(t, natsURL)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, SkipProvision: true})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	process.waitHealthy(t)
	testwait.Until(t, "the process's outbox taking the publisher hold", func() (bool, bool) {
		var held bool
		if err := database.Pool.QueryRow(ctx,
			`select exists (select from duty_holds where name = 'dispatch-outbox' and expires_at > now())`).Scan(&held); err != nil {
			t.Fatalf("read the publisher hold: %v", err)
		}
		return held, held
	})

	const role = "startup-notice-reader"
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ('TT-1', 'TT', 1, 'Routed', $1, '{"kind":"user","id":"alice"}', 'U'),
		       ('TT-2', 'TT', 2, 'Not routed', null, '{"kind":"user","id":"alice"}', 'U')
	`, "role:"+role); err != nil {
		t.Fatalf("create the issues: %v", err)
	}
	routed := appendMessage(t, database, "TT-1")
	kept := testwait.Until(t, "the outbox keeping the routed event's copy on role "+role+"'s kept lane", func() (bus.StoredMessage, bool) {
		stored, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return stored, false
		}
		if err != nil {
			t.Fatalf("read role %s's kept lane: %v", role, err)
		}
		return stored, true
	})
	var item contracts.Envelope
	if err := json.Unmarshal(kept.Data, &item); err != nil {
		t.Fatalf("decode the kept copy: %v", err)
	}
	if item.SourceEventID != fmt.Sprint(routed.ID) {
		t.Fatalf("role %s's kept lane holds event %q, want the routed event %d", role, item.SourceEventID, routed.ID)
	}
	notice, err := json.Marshal(bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
		Attempt:   bus.KeptCopyAttempt(kept.MsgID, item.DedupeKey, role),
		DedupeKey: item.DedupeKey, Sequence: kept.Sequence,
		KeptAt: kept.Time.UnixMilli(), DroppedAt: kept.Time.Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	deliveryID := "role-expired:" + kept.MsgID + ":startup-reader"
	if _, err := client.JS().Publish(bus.KeptExpiredSubject(role), notice, natsgo.MsgId(deliveryID)); err != nil {
		t.Fatalf("store the copy's expiry notice: %v", err)
	}
	appendMessage(t, database, "TT-2")

	type recorded struct{ expiries, marks int }
	testwait.Until(t, "the notice's expiry row and receipt mark", func() (recorded, bool) {
		var read recorded
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from outbox_role_copy_expiries where event_id = $1 and role = $2),
			       (select count(*) from outbox_role_expiry_deliveries where delivery_id = $3)
		`, routed.ID, role, []byte(deliveryID)).Scan(&read.expiries, &read.marks); err != nil {
			t.Fatalf("read the notice's records: %v", err)
		}
		return read, read.expiries == 1 && read.marks == 1
	})

	signalled := process.Terminate(t)
	process.WaitExit(t, "SIGTERM once the notice was recorded")
	if elapsed := time.Since(signalled); elapsed > stopGrace {
		t.Errorf("Dispatch exited %v after SIGTERM, past its shutdown budget of %v", elapsed, stopGrace)
	}
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
	for _, line := range strings.Split(process.Output.String(), "\n") {
		if strings.Contains(line, exitCloseWarning) && strings.Contains(line, "client=kept-expiries") {
			t.Errorf("the notice reader's close ran past its bound at exit: %s", line)
		}
	}
}

// TestOnlyAProcessThatRunsTheOutboxConnectsTheNoticeReader reads each role's whole log after its
// exit, so a connection that opened late counts too.
func TestOnlyAProcessThatRunsTheOutboxConnectsTheNoticeReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	for index, row := range []struct {
		roles    string
		connects bool
	}{{"worker", true}, {"api", false}, {"rooms", false}} {
		process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL: natsURL, SkipProvision: index > 0, SigningKey: multiprocessSigningKey, Env: map[string]string{"DISPATCH_ROLES": row.roles},
		})
		process.waitHealthy(t)
		const connected = `msg="envoy nats connected" name=dispatch-kept-expiries`
		if row.connects {
			process.WaitForOutput(t, connected)
		}
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
		if got := strings.Contains(process.Output.String(), "dispatch-kept-expiries"); got != row.connects {
			t.Errorf("a process of role %s connected the notice reader: %t, want %t\n%s", row.roles, got, row.connects, process.Output.String())
		}
	}
}

func appendMessage(t *testing.T, database *store.Store, key string) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	event, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: "for the role"},
	})
	if err != nil {
		t.Fatalf("append the message on %s: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the message on %s: %v", key, err)
	}
	return event
}
