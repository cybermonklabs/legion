//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// outboxMarkLock is the advisory lock the test's trigger holds an outbox's marks behind.
const outboxMarkLock int64 = 0x4F5554424F584D4B

func commentEvent(t *testing.T, builds *twoBuilds, writer *dispatchProcess, issue, body string) int64 {
	t.Helper()
	answer := writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":%q}`, body), http.StatusCreated)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the comment the %s answered: %s (%v)", builds.buildName(writer), answer, err)
	}
	var id int64
	if err := builds.database.Pool.QueryRow(t.Context(), `
		select id from events where type = 'comment.created' and payload ->> 'id' = $1
	`, comment.ID).Scan(&id); err != nil {
		t.Fatalf("read the event of comment %s: %v", comment.ID, err)
	}
	return id
}

func storedTopicSends(t *testing.T, js natsgo.JetStreamContext, event int64) map[string]int {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]int{}
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(bus.Stream, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && item.SourceEventID == fmt.Sprint(event) && strings.HasPrefix(message.Subject, bus.DispatchTopicPrefix) {
			stored[message.Subject]++
		}
	}
	return stored
}

func requireStoredOnce(t *testing.T, js natsgo.JetStreamContext, event int64) {
	t.Helper()
	stored := storedTopicSends(t, js, event)
	if len(stored) != 2 {
		t.Fatalf("the stream holds event %d on %v, want it on both of its issue's subjects", event, stored)
	}
	for subject, copies := range stored {
		if copies != 1 {
			t.Errorf("the stream holds event %d %d times on %s, want once", event, copies, subject)
		}
	}
}

func holdOutboxMarks(t *testing.T, builds *twoBuilds, issue string) (held pgx.Tx, backend int32) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(t.Context(), `
		create function outbox_mark_boundary() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(`+fmt.Sprint(outboxMarkLock)+`); return new; end $$;
		create trigger outbox_mark_boundary before update of published_at on events
		for each row when (old.issue_key = '`+issue+`' and old.published_at is null and new.published_at is not null)
		execute function outbox_mark_boundary()`); err != nil {
		t.Fatal(err)
	}
	held, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	if err := held.QueryRow(t.Context(), `select pg_backend_pid() from pg_advisory_xact_lock($1)`, outboxMarkLock).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	return held, backend
}

// killBeforeMark kills publisher once its record waits on the held mark, and ends that record's
// backend, which goes on waiting after its client is gone and would commit the mark once the lock
// is let go.
func killBeforeMark(t *testing.T, builds *twoBuilds, publisher *dispatchProcess, blocker int32, phase func(string)) {
	t.Helper()
	waiting := func() int {
		var count int
		if err := builds.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid))
		`, blocker).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	testwait.Until(t, "the "+builds.buildName(publisher)+"'s record waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count != 0
	})
	phase("wait_held_mark")
	if err := publisher.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the killed publisher's exit", publisher.Exited)
	phase("kill_and_wait_exit")
	if _, err := builds.database.Pool.Exec(t.Context(), `
		select pg_terminate_backend(pid, 5000) from pg_stat_activity
		where datname = current_database() and $1 = any(pg_blocking_pids(pid))
	`, blocker); err != nil {
		t.Fatalf("end the killed publisher's waiting record: %v", err)
	}
	phase("terminate_backend")
	testwait.Until(t, "no record left waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count == 0
	})
	phase("wait_no_blocked_backend")
}

func sendKilledBeforeMark(t *testing.T, builds *twoBuilds, js natsgo.JetStreamContext, writer, publisher *dispatchProcess, issue, body string, phase func(string)) int64 {
	t.Helper()
	held, blocker := holdOutboxMarks(t, builds, issue)
	phase("hold_marks")
	event := commentEvent(t, builds, writer, issue, body)
	phase("send_comment")
	testwait.Until(t, fmt.Sprintf("the stream storing event %d on both issue subjects", event), func() (map[string]int, bool) {
		stored := storedTopicSends(t, js, event)
		return stored, len(stored) == 2
	})
	phase("observe_storage")
	killBeforeMark(t, builds, publisher, blocker, phase)
	var marked bool
	if err := builds.database.Pool.QueryRow(t.Context(), `select published_at is not null from events where id = $1`, event).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked {
		t.Fatalf("setup: the killed %s marked event %d", builds.buildName(publisher), event)
	}
	phase("verify_unmarked")
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	phase("release_mark_lock")
	if _, err := builds.database.Pool.Exec(t.Context(), `drop function outbox_mark_boundary() cascade`); err != nil {
		t.Fatal(err)
	}
	phase("drop_mark_trigger")
	return event
}

func TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold(t *testing.T) {
	t.Parallel()
	caseStart := time.Now()
	started := caseStart
	phase := func(name string) {
		now := time.Now()
		t.Logf("outbox-handoff phase=%q elapsed=%v total=%v at=%s",
			name, now.Sub(started), now.Sub(caseStart), now.UTC().Format(time.RFC3339Nano))
		started = now
	}
	builds := newTwoBuilds(t)
	phase("shared build templates and case database and NATS")
	dispatchSlots.reserve(t, 2)
	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	phase("process slot and stream connection")
	previous := builds.startPrevious(t, nil)
	phase("startup.previous_healthy")
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	phase("startup.previous_hold_observed")
	current := builds.startCurrent(t, nil)
	phase("startup.current_ready")
	project := uniqueProjectKey(t, "ROLL")
	previous.createProject(t, project, "The outbox across a roll")
	phase("seed.project")
	issue, _ := previous.createIssueIn(t, project, "Across the roll", "")
	phase("seed.issue")
	waitForEveryEventPublished(t, builds.database)
	phase("seed.events_published")

	previousToCurrent := func(step string) { phase("previous_to_current." + step) }
	sentByPrevious := sendKilledBeforeMark(t, builds, js, current, previous, issue, "Sent by the previous build.", previousToCurrent)
	current.awaitLoggedLine(t, outboxHoldTookLine)
	previousToCurrent("take_hold")
	waitForEveryEventPublished(t, builds.database)
	previousToCurrent("settle")
	requireStoredOnce(t, js, sentByPrevious)
	previousToCurrent("census")

	previous = builds.startPrevious(t, nil)
	phase("restart.previous_healthy")
	currentToPrevious := func(step string) { phase("current_to_previous." + step) }
	sentByCurrent := sendKilledBeforeMark(t, builds, js, previous, current, issue, "Sent by this tree's build.", currentToPrevious)
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	currentToPrevious("take_hold")
	waitForEveryEventPublished(t, builds.database)
	currentToPrevious("settle")
	requireStoredOnce(t, js, sentByCurrent)
	currentToPrevious("census")
	stop(t, previous)
	phase("stop.previous")
}
