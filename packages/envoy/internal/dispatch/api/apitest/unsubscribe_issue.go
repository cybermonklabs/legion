package apitest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// UnsubscribeIssue is an issue as the person Login reads it from the server at Dispatch, beside its
// events in that server's Database and their messages on the bus.
type UnsubscribeIssue struct {
	Dispatch string
	Database *store.Store
	NATS     *natsgo.Conn
	Login    string
	Key      string
}

// Health is what the server answers GET /healthz with, or why it does not answer.
func (i UnsubscribeIssue) Health(t testing.TB) string {
	t.Helper()
	answer, err := trySend(t, http.MethodGet, i.Dispatch+"/healthz", nil, nil)
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("%d %s", answer.Status, http.StatusText(answer.Status))
}

// NewUnsubscribeIssue makes an issue in project.
func NewUnsubscribeIssue(t testing.TB, in UnsubscribeIssue, project, title string) UnsubscribeIssue {
	t.Helper()
	var made struct {
		Key string `json:"key"`
	}
	send(t, http.MethodPost, in.Dispatch+"/api/v2/issues", in.person, map[string]any{
		"project": project, "title": title, "force": true,
	}).decode(t, http.StatusCreated, &made)
	in.Key = made.Key
	return in
}

// RouteTo makes session the issue's route.
func (i UnsubscribeIssue) RouteTo(t testing.TB, session string) {
	t.Helper()
	send(t, http.MethodPatch, i.Dispatch+"/api/v2/issues/"+i.Key, i.person, map[string]string{
		"route": "session:" + session,
	}).decode(t, http.StatusOK, new(struct{}))
}

// NewUnsubscribeProject makes a project.
func NewUnsubscribeProject(t testing.TB, in UnsubscribeIssue, key string) {
	t.Helper()
	answer := send(t, http.MethodPost, in.Dispatch+"/api/v1/projects", in.person, map[string]string{"key": key, "name": key})
	if answer.Status != http.StatusCreated {
		t.Fatalf("make the project %s: %s", key, answer)
	}
}

// Topic is the topic that a follower of the issue holds.
func (i UnsubscribeIssue) Topic() string { return contracts.LegacyDispatchIssueSubject(i.Key, ">") }

func (i UnsubscribeIssue) person(request *http.Request) {
	request.Header.Set("X-Dispatch-User", i.Login)
}

// Press is the person's subscriber DELETE of session.
func (i UnsubscribeIssue) Press(t testing.TB, session string) UnsubscribeAnswer {
	t.Helper()
	return i.Remove(t, session, i.person)
}

// PressUnder is Press under the Idempotency-Key key, as the page sends it.
func (i UnsubscribeIssue) PressUnder(t testing.TB, session, key string) UnsubscribeAnswer {
	t.Helper()
	return i.Remove(t, session, func(request *http.Request) {
		i.person(request)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	})
}

// TryPress is Press for a server that may end before it answers.
func (i UnsubscribeIssue) TryPress(t testing.TB, session string) error {
	t.Helper()
	_, err := trySend(t, http.MethodDelete, i.subscribersURL()+"/"+session, i.person, nil)
	return err
}

// Remove is the subscriber DELETE of session with credential.
func (i UnsubscribeIssue) Remove(t testing.TB, session string, credential func(*http.Request)) UnsubscribeAnswer {
	t.Helper()
	return send(t, http.MethodDelete, i.subscribersURL()+"/"+session, credential, nil)
}

// Requested is the id of the one request that answer, a 202, made of session.
func (i UnsubscribeIssue) Requested(t testing.TB, session string, answer UnsubscribeAnswer) string {
	t.Helper()
	var taken struct {
		Recipients struct {
			EventIDs []int64 `json:"event_ids"`
		} `json:"write_recipients"`
	}
	answer.decode(t, http.StatusAccepted, &taken)
	stored := i.Events(t, session)
	if len(taken.Recipients.EventIDs) != 1 || len(stored) == 0 {
		t.Fatalf("the press answered %s with the events %+v stored, want one request of its own", answer, stored)
	}
	request := stored[len(stored)-1]
	if request.ID != taken.Recipients.EventIDs[0] || request.Type != "subscription.remove_requested" {
		t.Fatalf("the press answered %s with the events %+v stored, want the newest one to be its request", answer, stored)
	}
	return request.EventID()
}

// UnsubscribeEvent is one event of the issue about a session's subscription.
type UnsubscribeEvent struct {
	ID       int64
	Type     string
	Names    *int64
	Reported bool
	Pending  bool
}

// EventID is the event's id as its message has it.
func (e UnsubscribeEvent) EventID() string { return events.EnvelopeEventID(e.ID) }

// Events is each event of the issue about session's subscription, in the order of their ids.
func (i UnsubscribeIssue) Events(t testing.TB, session string) []UnsubscribeEvent {
	t.Helper()
	rows, err := i.Database.Pool.Query(testwait.Context(t), `
		select id, type, (payload ->> 'request_event_id')::bigint,
			payload -> 'reported' is not distinct from 'true'::jsonb,
			payload -> 'pending' is not distinct from 'true'::jsonb
		from events
		where issue_key = $1 and payload ->> 'session_id' = $2 and type like 'subscription.%'
		order by id
	`, i.Key, session)
	if err != nil {
		t.Fatalf("read %s's subscription events of %s: %v", i.Key, session, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[UnsubscribeEvent])
	if err != nil {
		t.Fatalf("read %s's subscription events of %s: %v", i.Key, session, err)
	}
	return stored
}

// Reports is each event with reported: true that names the request eventID.
func (i UnsubscribeIssue) Reports(t testing.TB, session, eventID string) []UnsubscribeEvent {
	t.Helper()
	request, _ := events.ParseEnvelopeEventID(eventID)
	return slices.DeleteFunc(i.Events(t, session), func(event UnsubscribeEvent) bool {
		return !event.Reported || event.Names == nil || *event.Names != request
	})
}

// Marked says whether the subscriber list has session, and whether it marks it as requested.
func (i UnsubscribeIssue) Marked(t testing.TB, session string) (listed, requested bool) {
	t.Helper()
	var page struct {
		Items []struct {
			SessionID            string `json:"session_id"`
			UnsubscribeRequested bool   `json:"unsubscribe_requested"`
		} `json:"items"`
		Total int `json:"total"`
	}
	send(t, http.MethodGet, i.subscribersURL()+"?limit=200", i.person, nil).decode(t, http.StatusOK, &page)
	if page.Total != len(page.Items) {
		t.Fatalf("%s's subscriber list has %d rows on its first page of %d", i.Key, len(page.Items), page.Total)
	}
	for _, row := range page.Items {
		if row.SessionID == session {
			return true, row.UnsubscribeRequested
		}
	}
	return false, false
}

// RequireRequested fails t unless session is requested: the list marks it, and no event with
// reported: true names any of the requests.
func (i UnsubscribeIssue) RequireRequested(t testing.TB, when, session string, requests ...string) {
	t.Helper()
	if listed, requested := i.Marked(t, session); !requested {
		t.Fatalf("%s: the list has %s: %t, and marks it: %t; want it marked as requested", when, session, listed, requested)
	}
	for _, request := range requests {
		if reports := i.Reports(t, session, request); len(reports) != 0 {
			t.Fatalf("%s: the events %+v report %s, want no report of it yet", when, reports, request)
		}
	}
}

// RequireReported fails t unless exactly one event with reported: true names each of the requests.
func (i UnsubscribeIssue) RequireReported(t testing.TB, when, session string, requests ...string) {
	t.Helper()
	for _, request := range requests {
		if reports := i.Reports(t, session, request); len(reports) != 1 {
			t.Fatalf("%s: the events %+v report %s, want exactly one", when, reports, request)
		}
	}
}

// RequireEnded is RequireReported, and the list then has session only where it follows the issue.
func (i UnsubscribeIssue) RequireEnded(t testing.TB, when, session string, follows bool, requests ...string) {
	t.Helper()
	i.RequireReported(t, when, session, requests...)
	type row struct{ listed, requested bool }
	testwait.Until(t, when+": the list to show "+session+" as its report leaves it", func() (row, bool) {
		var read row
		read.listed, read.requested = i.Marked(t, session)
		return read, read == row{listed: follows}
	})
}

// Touch writes a later event on the issue and returns its id once the bus holds it on the issue's
// own subject, which a follower of the issue reads. A copy the event owes the issue's route session
// stays owed while DISPATCH_CONTROLLER_DELIVERY_GATE is off, so Touch does not wait for the whole
// event to be published.
func (i UnsubscribeIssue) Touch(t testing.TB) string {
	t.Helper()
	answer := send(t, http.MethodPatch, i.Dispatch+"/api/v2/issues/"+i.Key, i.person, map[string]string{"title": i.Key + " touched"})
	if answer.Status != http.StatusOK {
		t.Fatalf("write a later event on %s: %s", i.Key, answer)
	}
	var id int64
	if err := i.Database.Pool.QueryRow(testwait.Context(t), `select max(id) from events where issue_key = $1 and type = 'issue.updated'`,
		i.Key).Scan(&id); err != nil {
		t.Fatalf("read the later event of %s: %v", i.Key, err)
	}
	eventID, followed := events.EnvelopeEventID(id), contracts.LegacyDispatchIssueSubject(i.Key, "issue.updated")
	testwait.Until(t, "the bus to hold "+eventID+" on "+followed+" (the subjects it holds it on)", func() ([]string, bool) {
		subjects := i.Subjects(t, eventID)
		return subjects, slices.Contains(subjects, followed)
	})
	return eventID
}

func (i UnsubscribeIssue) awaitPublished(t testing.TB, eventID string) {
	t.Helper()
	id, _ := events.ParseEnvelopeEventID(eventID)
	testwait.Until(t, "the outbox to publish "+eventID, func() (string, bool) {
		var published bool
		err := i.Database.Pool.QueryRow(testwait.Context(t), `select published_at is not null from event_delivery where id = $1`, id).Scan(&published)
		if err != nil {
			t.Fatalf("read whether %s is published: %v", eventID, err)
		}
		return "not published", published
	})
}

// Subjects is each subject on which the bus holds a message of the event eventID.
func (i UnsubscribeIssue) Subjects(t testing.TB, eventID string) []string {
	t.Helper()
	var subjects []string
	i.eachMessage(t, eventID, func(_ natsgo.JetStreamContext, message *natsgo.RawStreamMsg) {
		subjects = append(subjects, message.Subject)
	})
	return subjects
}

// DropMessage waits for the message of the request eventID to be published to session, and then
// takes it out of the stream.
func (i UnsubscribeIssue) DropMessage(t testing.TB, session, eventID string) {
	t.Helper()
	i.awaitPublished(t, eventID)
	addressed := false
	i.eachMessage(t, eventID, func(js natsgo.JetStreamContext, message *natsgo.RawStreamMsg) {
		addressed = addressed || message.Subject == contracts.LegacyAgentSubject(session)
		if err := js.DeleteMsg(consumernames.NotificationStream, message.Sequence); err != nil {
			t.Fatalf("delete message %d on %s: %v", message.Sequence, message.Subject, err)
		}
	})
	if !addressed {
		t.Fatalf("the stream held no message of %s on %s's own agent subject", eventID, session)
	}
}

func (i UnsubscribeIssue) eachMessage(t testing.TB, eventID string, visit func(natsgo.JetStreamContext, *natsgo.RawStreamMsg)) {
	t.Helper()
	js, err := i.NATS.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo(consumernames.NotificationStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
		message, err := js.GetMsg(consumernames.NotificationStream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read message %d: %v", seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode message %d on %s: %v", seq, message.Subject, err)
		}
		if item.EventID == eventID {
			visit(js, message)
		}
	}
}

func (i UnsubscribeIssue) subscribersURL() string {
	return i.Dispatch + "/api/v2/issues/" + i.Key + "/subscribers"
}
