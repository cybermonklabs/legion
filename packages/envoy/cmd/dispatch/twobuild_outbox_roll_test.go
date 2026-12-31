//go:build twobuild

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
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

func sendKilledBeforeMark(t *testing.T, builds *twoBuilds, js natsgo.JetStreamContext, writer, publisher *dispatchProcess, issue, body string) int64 {
	t.Helper()
	held, blocker := holdOutboxMarks(t, builds.database, issue)
	event := commentEvent(t, builds, writer, issue, body)
	killBeforeMark(t, builds.database, publisher, blocker)
	var marked bool
	if err := builds.database.Pool.QueryRow(t.Context(), `select published_at is not null from events where id = $1`, event).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked {
		t.Fatalf("setup: the killed %s marked event %d", builds.buildName(publisher), event)
	}
	requireStoredOnce(t, js, event)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `drop function outbox_mark_boundary() cascade`); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	previous := builds.startPrevious(t, nil)
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "ROLL")
	previous.createProject(t, project, "The outbox across a roll")
	issue, _ := previous.createIssueIn(t, project, "Across the roll", "")
	session := "ses_" + strings.ToLower(project)
	previous.call(t, http.MethodPatch, "/api/v1/issues/"+issue, fmt.Sprintf(`{"route":"session:%s"}`, session), http.StatusOK)
	waitForEveryEventPublished(t, builds.database)
	head := streamHead(t, js)
	route := commentDestination{session: session}

	sentByPrevious := sendKilledBeforeMark(t, builds, js, current, previous, issue, "Sent by the previous build.")
	current.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireStoredOnce(t, js, sentByPrevious)
	requireStoredComments(t, js, head, builds.database, issue, 1, route)
	requireFaultCompatibility(t, builds.database, issue)

	previous = builds.startPrevious(t, nil)
	sentByCurrent := sendKilledBeforeMark(t, builds, js, previous, current, issue, "Sent by this tree's build.")
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireStoredOnce(t, js, sentByCurrent)
	requireStoredComments(t, js, head, builds.database, issue, 2, route)
	requireFaultCompatibility(t, builds.database, issue)
	stop(t, previous)
}

func requireOneStoredWake(t *testing.T, js natsgo.JetStreamContext, subject string, source int64) {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var stored []string
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(bus.Stream, sequence)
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
	want := fmt.Sprintf("%d under %s", source, bus.StoredMsgID(contracts.Envelope{EventID: events.EnvelopeEventID(source), Topic: subject}))
	if len(stored) != 1 || stored[0] != want {
		t.Fatalf("the stream holds the wakes %q on %s, want %q alone", stored, subject, want)
	}
}

func TestThePreviousBuildFinishesThisBuildsWakeOfAPrivateSourceUnderItsMessageID(t *testing.T) {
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
	hidden, open := uniqueProjectKey(t, "WSR"), uniqueProjectKey(t, "WTG")
	current.createProject(t, hidden, "A private project")
	current.createProject(t, open, "A project with a waiting issue")
	blocker, _ := current.createIssueIn(t, hidden, "The work to finish first", "")
	waiting, _ := current.createIssueIn(t, open, "The work that waits", "")
	current.call(t, http.MethodPatch, "/api/v1/issues/"+waiting, jsonBody(t, map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	waitForEveryEventPublished(t, builds.database)
	if _, err := builds.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, hidden); err != nil {
		t.Fatal(err)
	}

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
	const wakeType = "workflow.task.dependency_changed"
	wake := contracts.DispatchIssueSubject(open, waiting, wakeType)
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
	var targets int
	if err := builds.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`, waiting, wakeType).Scan(&targets); err != nil || targets != 0 {
		t.Fatalf("this build wrote %d wake events that the previous build does not send: %v", targets, err)
	}
	requireOneStoredWake(t, js, wake, source.ID)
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
	requireOneStoredWake(t, js, wake, source.ID)
	stop(t, previous)
}
