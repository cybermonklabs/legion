//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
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

func commentsReadTogether(t *testing.T, builds *twoBuilds, writer *dispatchProcess, issue, body string) []model.Event {
	t.Helper()
	if _, err := builds.database.Pool.Exec(t.Context(), `
		create function outbox_run_not_due() returns trigger language plpgsql as $$
		begin new.next_attempt_at := now() + interval '1 hour'; return new; end $$;
		create trigger outbox_run_not_due before insert on events
		for each row when (new.issue_key = '`+issue+`') execute function outbox_run_not_due()`); err != nil {
		t.Fatal(err)
	}
	run := make([]model.Event, 4)
	for i := range run {
		run[i].ID = commentEvent(t, builds, writer, issue, fmt.Sprintf("%s, %d.", body, i+1))
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `
		drop function outbox_run_not_due() cascade;
		update events set next_attempt_at = null where issue_key = '`+issue+`' and published_at is null;
		insert into events (seq, type, actor, payload, notify)
		values (0, 'wakes.test', '{"kind":"user","id":"alice"}', '{}', false)`); err != nil {
		t.Fatal(err)
	}
	return run
}

func storedTopicSends(t *testing.T, js natsgo.JetStreamContext, run []model.Event) map[string][]string {
	t.Helper()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string][]string{}
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(testnatsstream.NotificationsStream, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && strings.HasPrefix(message.Subject, envoybustest.DispatchTopicPrefix) &&
			slices.ContainsFunc(run, func(event model.Event) bool { return item.SourceEventID == fmt.Sprint(event.ID) }) {
			stored[message.Subject] = append(stored[message.Subject], item.SourceEventID)
		}
	}
	return stored
}

func requireRunStoredOnceInOrder(t *testing.T, js natsgo.JetStreamContext, run []model.Event) {
	t.Helper()
	want := make([]string, len(run))
	for i, event := range run {
		want[i] = fmt.Sprint(event.ID)
	}
	stored := storedTopicSends(t, js, run)
	if len(stored) != 2 {
		t.Fatalf("the stream holds events %v on %v, want them on both of their issue's subjects", want, stored)
	}
	for subject, ids := range stored {
		if !slices.Equal(ids, want) {
			t.Errorf("%s holds events %v, want each once in order %v", subject, ids, want)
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
// is let go. A meaning graph that a server builds waits for blocker's transaction too, as
// concurrent index builds wait for every older one, and is no record.
func killBeforeMark(t *testing.T, builds *twoBuilds, publisher *dispatchProcess, blocker int32) {
	t.Helper()
	record := lockwaittest.WaitingOn("advisory") + ` and $1 = any(pg_blocking_pids(pid))`
	waiting := func() int {
		var count int
		if err := builds.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+record, blocker).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	testwait.Until(t, "the "+builds.buildName(publisher)+"'s record waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count != 0
	})
	if err := publisher.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the killed publisher's exit", publisher.Exited)
	if _, err := builds.database.Pool.Exec(t.Context(), `
		select pg_terminate_backend(pid, 5000) from pg_stat_activity
		where datname = current_database() and `+record, blocker); err != nil {
		t.Fatalf("end the killed publisher's waiting record: %v", err)
	}
	testwait.Until(t, "no record left waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count == 0
	})
}

func sendKilledBeforeMark(t *testing.T, builds *twoBuilds, conn *natsgo.Conn, js natsgo.JetStreamContext, writer, publisher *dispatchProcess, issue, body string) (run []model.Event, replies []string) {
	t.Helper()
	sends, err := conn.SubscribeSync(envoybustest.DispatchTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sends.Unsubscribe() }()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	held, blocker := holdOutboxMarks(t, builds, issue)
	run = commentsReadTogether(t, builds, writer, issue, body)
	testwait.Until(t, "the stream storing each comment of the run on both issue subjects", func() (map[string][]string, bool) {
		stored := storedTopicSends(t, js, run)
		count := 0
		for _, ids := range stored {
			count += len(ids)
		}
		return stored, count >= 2*len(run)
	})
	replies = repliesOf(t, conn, sends, run)
	killBeforeMark(t, builds, publisher, blocker)
	if marked := publishedOf(t, builds.database, run); len(marked) != 0 {
		t.Fatalf("setup: the killed %s marked events %v", builds.buildName(publisher), marked)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `drop function outbox_mark_boundary() cascade`); err != nil {
		t.Fatal(err)
	}
	return run, replies
}

// An event that one build sent and did not mark is stored once, in its order, after the other build
// takes the hold, whether it went in a fast batch or alone. One comment at a time makes two sends,
// too few for a batch, so each direction kills the sender of four comments that the other build wrote
// and that one read of the outbox took: under the lane window set here, a build that sends fast
// batches sends six of their eight topic sends as one batch and the last two alone. The previous
// release may send each alone. This tree's build has to show its batch, or the test would pass on
// single sends.
func TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold(t *testing.T) {
	t.Parallel()
	const machine, laneWindow = "outbox-roll", 6
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	envoybustest.SetStreamAllowsBatches(t, conn, true)
	env := map[string]string{machineIDSetting: machine, outboxLaneWindowSetting: strconv.Itoa(laneWindow)}
	previous := builds.startPrevious(t, env)
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	current := builds.startCurrent(t, env)
	project := uniqueProjectKey(t, "ROLL")
	previous.createProject(t, project, "The outbox across a roll")
	issue, _ := previous.createIssueIn(t, project, "Across the roll", "")
	waitForEveryEventPublished(t, builds.database)

	sentByPrevious, replies := sendKilledBeforeMark(t, builds, conn, js, current, previous, issue, "Sent by the previous build")
	alone := slices.DeleteFunc(replies, func(reply string) bool { return strings.HasSuffix(reply, fastBatchReplySuffix) })
	t.Logf("the %s sent the run's %d events with %d sends alone and the others in fast batches", builds.previousName(), len(sentByPrevious), len(alone))
	current.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireRunStoredOnceInOrder(t, js, sentByPrevious)

	previous = builds.startPrevious(t, env)
	sentByCurrent, replies := sendKilledBeforeMark(t, builds, conn, js, previous, current, issue, "Sent by this tree's build")
	batches := slices.Collect(maps.Values(fastBatchesOf(t, natsgrant.DispatchOutboxInbox(machine), replies)))
	if len(replies) != 2*len(sentByCurrent) || !slices.Equal(batches, []int{laneWindow}) {
		t.Fatalf("this tree's build sent the run in %d sends with fast batches of %v, want %d sends with one fast batch of %d", len(replies), batches, 2*len(sentByCurrent), laneWindow)
	}
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireRunStoredOnceInOrder(t, js, sentByCurrent)
	stop(t, previous)
}
