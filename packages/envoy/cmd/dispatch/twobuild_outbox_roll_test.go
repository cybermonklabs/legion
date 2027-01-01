//go:build twobuild

package main

import (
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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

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

// commentsReadTogether has writer comment eight times and lets one read of the outbox take all eight. Until then it holds
// both rows that an outbox can read: the previous release reads the event's own columns, and this tree's build the
// state row, which its append writes without them. Each table's trigger goes in a transaction of its own, since the
// outboxes read both tables and a drop locks each against them.
func commentsReadTogether(t *testing.T, builds *twoBuilds, writer *dispatchProcess, issue, body string) []model.Event {
	t.Helper()
	exec := func(sql string) {
		t.Helper()
		if _, err := builds.database.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`
		create function outbox_run_not_due() returns trigger language plpgsql as $$
		begin new.next_attempt_at := now() + interval '1 hour'; return new; end $$;
		create trigger outbox_run_not_due before insert on events
		for each row when (new.issue_key = '` + issue + `') execute function outbox_run_not_due()`)
	exec(`
		create function outbox_run_state_not_due() returns trigger language plpgsql as $$
		begin
			if exists (select from events where id = new.id and issue_key = tg_argv[0]) then
				new.next_attempt_at := now() + interval '1 hour';
			end if;
			return new;
		end $$;
		create trigger outbox_run_state_not_due before insert on event_delivery_state
		for each row execute function outbox_run_state_not_due('` + issue + `')`)
	run := make([]model.Event, 8)
	ids := make([]int64, len(run))
	for i := range run {
		run[i].ID = commentEvent(t, builds, writer, issue, fmt.Sprintf("%s, %d.", body, i+1))
		ids[i] = run[i].ID
	}
	var held int
	if err := builds.database.Pool.QueryRow(t.Context(), `
		select count(*) from events e join event_delivery_state s using (id)
		where e.id = any($1) and e.published_at is null and s.published_at is null
		  and e.next_attempt_at > now() and s.next_attempt_at > now()`, ids).Scan(&held); err != nil || held != len(run) {
		t.Fatalf("setup: %d of the %d comments of the %s are held for both builds' outboxes: %v", held, len(run), builds.buildName(writer), err)
	}
	exec(`drop function outbox_run_state_not_due() cascade`)
	exec(`
		drop function outbox_run_not_due() cascade;
		update events set next_attempt_at = null where issue_key = '` + issue + `' and published_at is null;
		update event_delivery_state s set next_attempt_at = null from events e
		where e.id = s.id and e.issue_key = '` + issue + `' and s.published_at is null and s.next_attempt_at is not null;
		insert into events (seq, type, actor, payload, notify)
		values (0, 'wakes.test', '{"kind":"user","id":"alice"}', '{}', false)`)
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

func requireRunStoredOnceInOrder(t *testing.T, js natsgo.JetStreamContext, run []model.Event, subjects []string) {
	t.Helper()
	want := make([]string, len(run))
	for i, event := range run {
		want[i] = fmt.Sprint(event.ID)
	}
	stored := storedTopicSends(t, js, run)
	if got := slices.Sorted(maps.Keys(stored)); !slices.Equal(got, subjects) {
		t.Fatalf("the stream holds events %v on %v, want them on %v", want, stored, subjects)
	}
	for subject, ids := range stored {
		if !slices.Equal(ids, want) {
			t.Errorf("%s holds events %v, want each once in order %v", subject, ids, want)
		}
	}
}

func sendKilledBeforeMark(t *testing.T, builds *twoBuilds, conn *natsgo.Conn, js natsgo.JetStreamContext, writer, publisher *dispatchProcess, project, issue, body string) (run []model.Event, subjects, replies []string) {
	t.Helper()
	sends, err := conn.SubscribeSync(envoybustest.DispatchTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sends.Unsubscribe() }()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	held, blocker := holdOutboxMarks(t, builds.database, issue)
	run = commentsReadTogether(t, builds, writer, issue, body)
	canonical := contracts.DispatchIssueSubject(project, issue, "comment.created")
	testwait.Until(t, "the stream storing each comment of the run on "+canonical, func() (map[string][]string, bool) {
		stored := storedTopicSends(t, js, run)
		subjects = slices.Sorted(maps.Keys(stored))
		return stored, len(stored[canonical]) >= len(run)
	})
	replies = repliesOf(t, conn, sends, run)
	killBeforeMark(t, builds.database, publisher, blocker)
	if marked := publishedOf(t, builds.database, run); len(marked) != 0 {
		t.Fatalf("setup: the killed %s marked events %v", builds.buildName(publisher), marked)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `drop function outbox_mark_boundary() cascade`); err != nil {
		t.Fatal(err)
	}
	return run, subjects, replies
}

// An event that one build sent and did not mark is stored once, in its order, after the other build
// takes the hold, whether it went in a fast batch or alone. One comment at a time makes one send,
// too few for a batch, so each direction kills the sender of eight comments that the other build
// wrote and that one read of the outbox took: under the lane window set here, this tree's build
// sends the first six as one batch and the last two alone. The previous release may send each alone,
// and may store each comment on the issue's subject without the project too. This tree's build stores
// none there, so after either direction the run stands on the subjects that the previous release
// sends on. This tree's build has to show its batch, or the test would pass on single sends.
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
	head := streamHead(t, js)

	sentByPrevious, previousSubjects, replies := sendKilledBeforeMark(t, builds, conn, js, current, previous, project, issue, "Sent by the previous build")
	alone := slices.DeleteFunc(replies, func(reply string) bool { return strings.HasSuffix(reply, fastBatchReplySuffix) })
	t.Logf("the %s sent the run's %d events with %d sends alone and the others in fast batches", builds.previousName(), len(sentByPrevious), len(alone))
	current.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireRunStoredOnceInOrder(t, js, sentByPrevious, previousSubjects)
	requireStoredCommentsOfBothBuilds(t, js, head, builds.database, issue, len(sentByPrevious))
	requireFaultCompatibility(t, builds.database, issue)

	previous = builds.startPrevious(t, env)
	sentByCurrent, currentSubjects, replies := sendKilledBeforeMark(t, builds, conn, js, previous, current, project, issue, "Sent by this tree's build")
	if want := []string{contracts.DispatchIssueSubject(project, issue, "comment.created")}; !slices.Equal(currentSubjects, want) {
		t.Fatalf("this tree's build stored the run on %v, want %v", currentSubjects, want)
	}
	batches := slices.Collect(maps.Values(fastBatchesOf(t, natsgrant.DispatchOutboxInbox(machine), replies)))
	if len(replies) != len(sentByCurrent) || !slices.Equal(batches, []int{laneWindow}) {
		t.Fatalf("this tree's build sent the run in %d sends with fast batches of %v, want %d sends with one fast batch of %d", len(replies), batches, len(sentByCurrent), laneWindow)
	}
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireRunStoredOnceInOrder(t, js, sentByCurrent, previousSubjects)
	requireStoredCommentsOfBothBuilds(t, js, head, builds.database, issue, len(sentByPrevious)+len(sentByCurrent))
	requireFaultCompatibility(t, builds.database, issue)
	stop(t, previous)
}

func requireOneStoredWake(t *testing.T, js natsgo.JetStreamContext, subject, waiting string, source int64) {
	t.Helper()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	var stored []string
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(testnatsstream.NotificationsStream, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if message.Subject != subject {
			continue
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the wake at sequence %d: %v: %s", sequence, err, message.Data)
		}
		stored = append(stored, item.SourceEventID+" under "+message.Header.Get(natsgo.MsgIdHdr))
	}
	want := fmt.Sprintf("%d under %s", source, envoybustest.ForwardMsgID(events.EnvelopeEventID(source)+":dependency:"+waiting, subject))
	if len(stored) != 1 || stored[0] != want {
		t.Fatalf("the stream holds the wakes %q on %s, want %q alone", stored, subject, want)
	}
}

func TestThePreviousBuildFinishesThisBuildsTaskWakeUnderItsMessageID(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	current := builds.startCurrent(t, nil)
	current.awaitLoggedLine(t, outboxHoldTookLine)
	from, to := uniqueProjectKey(t, "WSR"), uniqueProjectKey(t, "WTG")
	current.createProject(t, from, "A project with the work to finish")
	current.createProject(t, to, "A project with a waiting issue")
	blocker, _ := current.createIssueIn(t, from, "The work to finish first", "")
	waiting, _ := current.createIssueIn(t, to, "The work that waits", "")
	current.call(t, http.MethodPatch, "/api/v1/issues/"+waiting, jsonBody(t, map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	waitForEveryEventPublished(t, builds.database)
	held, holder := holdOutboxMarks(t, builds.database, blocker)
	var source model.Event
	if err := pgx.BeginFunc(t.Context(), builds.database.Pool, func(tx pgx.Tx) error {
		source, err = events.NewBroker().Append(t.Context(), tx, model.Event{IssueKey: &blocker, Type: "issue.updated",
			Actor: model.Actor{Kind: "system", ID: "wake-source"}, Payload: model.IssueEventPayload{Changed: []string{"status"}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	killBeforeMark(t, builds.database, current, holder)
	wake := contracts.DispatchIssueSubject(to, waiting, "workflow.task.dependency_changed")
	recorded := func() (finished, completed bool) {
		t.Helper()
		if err := builds.database.Pool.QueryRow(t.Context(), `select published_at is not null, $2 = any(published_destinations) from events where id = $1`,
			source.ID, wake).Scan(&finished, &completed); err != nil {
			t.Fatal(err)
		}
		return finished, completed
	}
	if finished, completed := recorded(); finished || completed {
		t.Fatalf("setup: the killed publisher recorded its source event: published %t, wake %t", finished, completed)
	}
	requireOneStoredWake(t, js, wake, waiting, source.ID)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `drop function outbox_mark_boundary() cascade`); err != nil {
		t.Fatal(err)
	}

	previous := builds.startPrevious(t, nil)
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	if finished, completed := recorded(); !finished || !completed {
		t.Fatalf("the previous build left the source event with published %t, wake %t, want both", finished, completed)
	}
	requireOneStoredWake(t, js, wake, waiting, source.ID)
	stop(t, previous)
}
