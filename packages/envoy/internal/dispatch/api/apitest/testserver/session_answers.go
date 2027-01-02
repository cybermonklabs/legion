//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type AnswersFixture struct {
	Handler   http.Handler
	Database  *store.Store
	Deps      core.Deps
	Served    *api.ServerForTest
	Listener  *apitest.BroadcastListener
	Issue     string
	Title     string
	admission *envoybustest.Client
}

func NewAnswersFixture(t *testing.T) *AnswersFixture {
	t.Helper()
	return NewAnswersFixtureWith(t, nil, nil)
}

func NewAnswersFixtureThrough(t *testing.T, publisher outbox.Publisher) *AnswersFixture {
	t.Helper()
	return NewAnswersFixtureWith(t, nil, publisher)
}

func NewAnswersFixtureWith(t *testing.T, c clock.Clock, publisher outbox.Publisher, intercepts ...func(http.ResponseWriter, *http.Request) bool) *AnswersFixture {
	t.Helper()
	return NewAnswersFixtureServing(t, TestServerOptions{Clock: c, OutboxPublisher: publisher}, intercepts...)
}

// NewAnswersFixtureStoringUpTo is NewAnswersFixtureThrough whose controller delivery admission
// stores no first copy of Dispatch's on a session's subject past maxPayload bytes: such a copy leaves
// native.OriginHeaderRoomBytes free under the server's max_payload for a later copy's headers, so the
// admission's server (ControllerDeliveryAdmissionUpTo) takes maxPayload and that room.
func NewAnswersFixtureStoringUpTo(t *testing.T, publisher outbox.Publisher, maxPayload int) *AnswersFixture {
	t.Helper()
	return NewAnswersFixtureServing(t, TestServerOptions{OutboxPublisher: publisher, AdmissionMaxPayload: maxPayload + native.OriginHeaderRoomBytes})
}

func NewAnswersFixtureServing(t *testing.T, options TestServerOptions, intercepts ...func(http.ResponseWriter, *http.Request) bool) *AnswersFixture {
	t.Helper()
	listener, sends := apitest.NewBroadcastListener(t, `[
		{"session_id":"`+apitest.AnswersSession+`","title":"Answers","capabilities":["aside","btw","steer"],"last_seen":200},
		{"session_id":"`+apitest.AnswersOther+`","title":"Other","capabilities":["aside","btw","steer"],"last_seen":100}
	]`, intercepts...)
	options.EnvoyURL, options.Relay, options.ControllerDeliveryGate = listener.URL, true, true
	handler, database, deps, served := NewRegisteredTestServer(t, options)
	const title = "Session answers"
	issue := apitest.CreateInteractionIssue(t, handler, "ANS", title, "The issue's spec.")
	return &AnswersFixture{Handler: handler, Database: database, Deps: deps, Served: served, Listener: sends, Issue: issue.Key, Title: title}
}

func (f *AnswersFixture) Request(t *testing.T, method, target string, body map[string]any, actor string) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	if strings.HasPrefix(actor, "session-") {
		body["actor"] = apitest.AnswersActor(actor)
		response = apitest.SessionRequest(t, f.Handler, method, target, body)
	} else {
		response = apitest.DispatchRequest(t, f.Handler, method, target, body, actor)
	}
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, actor, response.Code, response.Body.String())
	}
	return response
}

func (f *AnswersFixture) Write(t *testing.T, method, target string, body map[string]any, actor string) string {
	t.Helper()
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, f.Request(t, method, target, body, actor)).ID
}

func (f *AnswersFixture) Ask(t *testing.T, session, question string) string {
	t.Helper()
	return f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Postgres"}, {"label": "SQLite"}},
	}, session)
}

func (f *AnswersFixture) Answer(t *testing.T, askID string, selected []string, text string, replaces *time.Time) model.Ask {
	t.Helper()
	body := map[string]any{"selected": selected, "text": text}
	if replaces != nil {
		body["expected_answer_at"] = replaces.UTC().Format(time.RFC3339Nano)
	}
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Ask](t, response)
}

func (f *AnswersFixture) Decline(t *testing.T, askID string, note *string) model.Ask {
	t.Helper()
	body := map[string]any{}
	if note != nil {
		body["note"] = *note
	}
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("decline ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Ask](t, response)
}

func (f *AnswersFixture) Comment(t *testing.T, body map[string]any, actor string) string {
	t.Helper()
	id := f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", body, actor)
	if _, mentions := body["mentions"]; mentions {
		SettledCommentDeliveries(t, f.Database, id)
	}
	return id
}

func (f *AnswersFixture) Message(t *testing.T, body map[string]any, actor string) string {
	t.Helper()
	id := f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/messages", body, actor)
	if _, targeted := body["target"]; targeted {
		AwaitIntentsSettled(t, f.Database, id)
	}
	return id
}

func (f *AnswersFixture) Direct(t *testing.T, session string, body map[string]any, actor string) string {
	t.Helper()
	id := f.Write(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", body, actor)
	AwaitIntentsSettled(t, f.Database, id)
	return id
}

func (f *AnswersFixture) Route(t *testing.T, route string) {
	t.Helper()
	apitest.ChangeIssue(t, f.Handler, f.Issue, map[string]any{"route": route}, "alice")
}

func (f *AnswersFixture) Follow(t *testing.T, method, askID, session string) {
	t.Helper()
	response := apitest.SessionRequest(t, f.Handler, method, "/api/v1/asks/"+askID+"/followers/"+session, map[string]any{
		"actor": apitest.AnswersActor(session),
	})
	if response.Code != http.StatusNoContent {
		t.Fatalf("%s %s as a follower of ask %s: status=%d body=%s", method, session, askID, response.Code, response.Body.String())
	}
}

func (f *AnswersFixture) Credit(t *testing.T, actor map[string]any) {
	t.Helper()
	session := actor["id"].(string)
	response := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/artifacts/spec/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line " + session + " wrote."}},
		"summary": session + "'s line",
		"actor":   actor,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("%s writes a version of %s's spec: status=%d body=%s", session, f.Issue, response.Code, response.Body.String())
	}
}

func (f *AnswersFixture) PublishOutbox(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the outbox to publish every event that can carry a person's words to a session (those still unpublished)", func() (int, bool) {
		var unpublished int
		if err := f.Database.Pool.QueryRow(context.Background(), `
			select count(*) from event_delivery
			where published_at is null
			  and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered',
			               'ask.resolved')
		`).Scan(&unpublished); err != nil {
			t.Fatalf("count unpublished events: %v", err)
		}
		return unpublished, unpublished == 0
	})
}

func (f *AnswersFixture) Destinations(t *testing.T, eventType, id string) []string {
	t.Helper()
	var topics []string
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select published_destinations from event_delivery where type = $1 and payload->>'id' = $2
	`, eventType, id).Scan(&topics); err != nil {
		t.Fatalf("read %s destinations for %s: %v", eventType, id, err)
	}
	return topics
}

func (f *AnswersFixture) PublishOutboxItself(t *testing.T) {
	t.Helper()
	if f.admission == nil {
		f.admission = ControllerDeliveryAdmission(t, f.Database)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: f.Database, Publisher: AdmittedOutboxPublisher{Publisher: apitest.AcceptingPublisher{}, Admission: f.admission}, Broker: f.Deps.Events,
			Listen:     f.Database.Pool.Listener,
			RoleClaims: apitest.UnclaimedRoles{}, Sessions: apitest.UnclaimedRoles{},
			Intents:                api.ServerBackgroundForTest(f.Served).RelayIntent,
			ControllerDeliveryGate: true,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once cancelled", stopped)
	}()
	f.PublishOutbox(t)
}

func (f *AnswersFixture) PublishedRecipient(t *testing.T, eventType, id, session string) {
	t.Helper()
	tag, err := f.Database.Pool.Exec(context.Background(), `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select e.id, $3, $4, $5, 1, true, false, e.created_at
		from events e where e.type = $1 and e.payload->>'id' = $2
		on conflict (event_id, addressee_kind, md5(addressee)) do update set reason = excluded.reason, at_commit = excluded.at_commit
	`, eventType, id, model.RecipientKindSession, session, model.RecipientReasonPublished)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write the published row of %s on the %s of %s: %v %v", session, eventType, id, tag, err)
	}
}

func (f *AnswersFixture) SentCommentDelivery(t *testing.T, commentID, session string) bool {
	t.Helper()
	var sent bool
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from comment_deliveries where comment_id = $1 and session_id = $2 and state = 'sent')
	`, commentID, session).Scan(&sent); err != nil {
		t.Fatalf("read comment %s deliveries: %v", commentID, err)
	}
	return sent
}

func (f *AnswersFixture) SetCommentDelivery(t *testing.T, commentID, session, state string) {
	t.Helper()
	if _, err := f.Database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = $3 where comment_id = $1 and session_id = $2
	`, commentID, session, state); err != nil {
		t.Fatalf("set comment %s deliveries to %s: %v", commentID, state, err)
	}
	if _, err := f.Database.Pool.Exec(context.Background(), `
		update delivery_intents i set state = $3
		where i.post_kind = 'comment' and i.post_id = $1
		  and exists (
		      select 1 from comment_deliveries d
		      where d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		        and d.session_id = $2)
	`, commentID, session, state); err != nil {
		t.Fatalf("set the delivery intents of comment %s to %s: %v", commentID, state, err)
	}
}

func (f *AnswersFixture) List(t *testing.T, session, query string) displaymodel.SessionAnswersResponse {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+session+"/answers"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s answers%s: status=%d body=%s", session, query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response)
}

func (f *AnswersFixture) Only(t *testing.T, session string) displaymodel.SessionAnswerWithTrees {
	t.Helper()
	listed := f.List(t, session, "")
	if listed.Total != 1 || len(listed.Items) != 1 {
		t.Fatalf("%s answers = %+v, want exactly one item", session, listed)
	}
	return listed.Items[0]
}

func (f *AnswersFixture) Empty(t *testing.T, session string) {
	t.Helper()
	if listed := f.List(t, session, ""); listed.Total != 0 || len(listed.Items) != 0 {
		t.Fatalf("%s answers = %+v, want none", session, listed)
	}
}

func (f *AnswersFixture) IssuePlace(t *testing.T, item displaymodel.SessionAnswerWithTrees, segment string) {
	t.Helper()
	if item.Owner == nil || item.Owner.Issue == nil || item.Owner.Issue.Key != f.Issue || item.Owner.Issue.Title != f.Title || item.Owner.Document != nil {
		t.Fatalf("item owner = %+v, want issue %s %q", item.Owner, f.Issue, f.Title)
	}
	if want := "dispatch://" + f.Issue + "/" + segment + "/" + item.ID; item.Ref == nil || *item.Ref != want {
		t.Fatalf("item ref = %v, want %s", item.Ref, want)
	}
	if want := "/issues/" + f.Issue + "/" + segment + "s/" + item.ID; item.Href != want {
		t.Fatalf("item href = %q, want %s", item.Href, want)
	}
}

func (f *AnswersFixture) ListInBoth(t *testing.T, session string) displaymodel.SessionAnswersResponse {
	t.Helper()
	listed := f.List(t, session, "")
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v2/agents/"+session+"/answers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s answers on /api/v2: status=%d body=%s", session, response.Code, response.Body.String())
	}
	paged := apitest.DecodeBody[conversations.SessionAnswersV2ForTest](t, response)
	v1Items, err := json.Marshal(listed.Items)
	if err != nil {
		t.Fatalf("encode %s's /api/v1 items: %v", session, err)
	}
	v2Items, err := json.Marshal(paged.Items)
	if err != nil {
		t.Fatalf("encode %s's /api/v2 items: %v", session, err)
	}
	if paged.Total != listed.Total || !bytes.Equal(v2Items, v1Items) {
		t.Fatalf("%s's /api/v2 answers = total %d, items %s; want the /api/v1 total %d and items %s",
			session, paged.Total, v2Items, listed.Total, v1Items)
	}
	return listed
}
