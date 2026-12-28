package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	agentFileAsker  = conversationSession
	agentFileAnswer = "The second one. [@Planner](dispatch://agent/session-planner) prints it, " +
		"and [@Reviewer](dispatch://role/reviewer) checks the colours."
)

var agentFileAnswerParties = []string{"session:session-planner", "role:reviewer"}

// storeAskOnAgentFile stores an ask on a file the conversation of session holds, as the build that
// still opened such an ask stored it: the file is on no issue and in no project, the asking
// session follows the ask, and the ask's ask.opened event is the file's first event, published.
// It answers the ask and the file.
func storeAskOnAgentFile(t *testing.T, database *store.Store, session string) (string, string) {
	t.Helper()
	var ask, file string
	if err := database.Pool.QueryRow(context.Background(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by, last_seq)
			values ($1, 'cover-png', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text), 1)
			returning id
		), asked as (
			insert into asks (artifact_id, author, question)
			select id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file
			returning *
		), followed as (
			insert into ask_followers (ask_id, session_id) select id, $1 from asked
		), opened as (
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 1, 'ask.opened', author, to_jsonb(asked), false, now() from asked
		)
		select asked.id::text, asked.artifact_id::text from asked`, session).Scan(&ask, &file); err != nil {
		t.Fatalf("store an ask on a conversation's file, opened before such an ask was refused: %v", err)
	}
	return ask, file
}

// committedContractOf is the committed OpenAPI document of version, to hold an answer to.
func committedContractOf(t *testing.T, version apiVersion) *tourContract {
	t.Helper()
	location, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", filepath.FromSlash(openAPIDocumentPathOf(version))))
	if err != nil {
		t.Fatal(err)
	}
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(committedOpenAPIOf(t, version)))
	if err != nil {
		t.Fatalf("read the committed /api/v%d document: %v", version, err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		t.Fatalf("the committed /api/v%d document is no JSON object", version)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatalf("load the committed /api/v%d document: %v", version, err)
	}
	return &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
}

func servedRouteOf(t *testing.T, served *server, method, pattern string) apiRoute {
	t.Helper()
	for _, route := range served.routes() {
		if route.Method == method && route.Pattern == pattern {
			return route
		}
	}
	t.Fatalf("the server mounts no %s %s", method, pattern)
	return apiRoute{}
}

type storedAgentFileAnswer struct {
	state, user, text string
}

func storedAnswerOf(t *testing.T, database *store.Store, ask string) storedAgentFileAnswer {
	t.Helper()
	var stored storedAgentFileAnswer
	var user, text *string
	if err := database.Pool.QueryRow(context.Background(), `
		select state, answer->>'user', answer->>'text' from asks where id = $1::uuid`, ask).Scan(&stored.state, &user, &text); err != nil {
		t.Fatalf("read ask %s's row: %v", ask, err)
	}
	stored.user, stored.text = deref(user), deref(text)
	return stored
}

type answeredEventRow struct {
	artifact               string
	issue, project         *string
	actor                  model.Actor
	id, user, text, author string
	named                  []string
	notify                 bool
}

func answeredEventsOf(t *testing.T, database *store.Store, ask string) []answeredEventRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(artifact_id::text, ''), issue_key, project_key, actor, payload->>'id',
		       payload->'answer'->>'user', payload->'answer'->>'text', payload->'author'->>'id',
		       payload->'named_targets', notify
		from events where type = 'ask.answered' and payload->>'id' = $1 order by id`, ask)
	if err != nil {
		t.Fatalf("read ask %s's ask.answered events: %v", ask, err)
	}
	defer rows.Close()
	var events []answeredEventRow
	for rows.Next() {
		var event answeredEventRow
		var actor, named []byte
		var user, text, author *string
		if err := rows.Scan(&event.artifact, &event.issue, &event.project, &actor, &event.id, &user, &text, &author, &named, &event.notify); err != nil {
			t.Fatalf("scan an ask.answered event of ask %s: %v", ask, err)
		}
		if err := json.Unmarshal(actor, &event.actor); err != nil {
			t.Fatalf("decode the actor %s: %v", actor, err)
		}
		if named != nil {
			if err := json.Unmarshal(named, &event.named); err != nil {
				t.Fatalf("decode named_targets %s: %v", named, err)
			}
		}
		event.user, event.text, event.author = deref(user), deref(text), deref(author)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ask %s's ask.answered events: %v", ask, err)
	}
	return events
}

// answerDestinationsOf runs the outbox until it publishes ask's ask.answered event or records an
// error for it, and answers the subjects it published the event on, each once, in order.
func answerDestinationsOf(t *testing.T, database *store.Store, deps Deps, served *server, ask string) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Publisher: acceptingPublisher{}, Broker: deps.Events,
			Listen:     database.Pool.Listener,
			RoleClaims: unclaimedRoles{}, Sessions: unclaimedRoles{},
			Intents: served.background().RelayIntent,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once cancelled", stopped)
	}()
	type outcome struct {
		published bool
		failure   *string
		subjects  []string
	}
	got := testwait.Until(t, "the outbox to publish ask "+ask+"'s answer or record why it did not", func() (outcome, bool) {
		var read outcome
		if err := database.Pool.QueryRow(context.Background(), `
			select published_at is not null, publish_error, published_destinations
			from events where type = 'ask.answered' and payload->>'id' = $1`, ask).Scan(&read.published, &read.failure, &read.subjects); err != nil {
			t.Fatalf("read ask %s's answer event: %v", ask, err)
		}
		return read, read.published || read.failure != nil
	})
	if !got.published {
		t.Fatalf("the outbox did not publish ask %s's answer: %s", ask, deref(got.failure))
	}
	var once []string
	for _, subject := range got.subjects {
		if !slices.Contains(once, subject) {
			once = append(once, subject)
		}
	}
	return once
}

type writeRecipientsRead struct {
	Recipients struct {
		Items []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"items"`
	} `json:"write_recipients"`
}

func recipientsNamed(t *testing.T, response *httptest.ResponseRecorder) []string {
	t.Helper()
	read := decodeBody[writeRecipientsRead](t, response)
	var named []string
	for _, item := range read.Recipients.Items {
		named = append(named, item.Kind+":"+item.ID)
	}
	slices.Sort(named)
	return named
}

// requireAgentFileAnswer holds the answer of an ask on a file an agent's conversation holds to
// what an answer of an ask on a project document gives: the answer stored, one ask.answered event
// on the file whose payload names the answer and the parties its text names, the asker, the agent
// and the role published that event on their own topics, and the write's recipients naming them.
// It answers the response's body, decoded.
func requireAgentFileAnswer(t *testing.T, database *store.Store, deps Deps, served *server, ask, file string, response *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("alice's answer: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	body := decodeBody[map[string]json.RawMessage](t, response)
	var id, state string
	var answer struct {
		User string `json:"user"`
		Text string `json:"text"`
	}
	if json.Unmarshal(body["id"], &id) != nil || json.Unmarshal(body["state"], &state) != nil || json.Unmarshal(body["answer"], &answer) != nil ||
		id != ask || state != "answered" || answer.User != "alice" || answer.Text != agentFileAnswer {
		t.Errorf("the answer's body = %s, want ask %s answered by alice with her text", response.Body.String(), ask)
	}
	if want, recipients := []string{"role:reviewer", "session:" + agentFileAsker, "session:session-planner"}, recipientsNamed(t, response); !slices.Equal(recipients, want) {
		t.Errorf("the answer's write_recipients name %v, want %v: whoever asked, and the agent and the role its text names", recipients, want)
	}
	if stored := storedAnswerOf(t, database, ask); stored != (storedAgentFileAnswer{state: "answered", user: "alice", text: agentFileAnswer}) {
		t.Errorf("ask %s's row holds %+v, want alice's answer", ask, stored)
	}
	events := answeredEventsOf(t, database, ask)
	if len(events) != 1 {
		t.Fatalf("ask %s has %d ask.answered events, want one", ask, len(events))
	}
	event := events[0]
	if event.artifact != file || event.issue != nil || event.project != nil || event.actor.Kind != "user" || event.actor.ID != "alice" ||
		event.id != ask || event.user != "alice" || event.text != agentFileAnswer || event.author != agentFileAsker ||
		!slices.Equal(event.named, agentFileAnswerParties) || !event.notify {
		t.Errorf("ask %s's ask.answered event = %+v, want one on file %s, by alice, carrying her answer, the asker %s and named_targets %v",
			ask, event, file, agentFileAsker, agentFileAnswerParties)
	}
	if written := eventTypesOn(t, database, file); !slices.Equal(written, []string{"ask.opened", "ask.answered"}) {
		t.Errorf("file %s holds the events %v, want the ask's ask.opened and then its ask.answered alone", file, written)
	}
	want := []string{
		contracts.LegacyAgentSubject(agentFileAsker),
		contracts.LegacyAgentSubject("session-planner"),
		contracts.RoleTopicPrefix + "reviewer",
	}
	if got := answerDestinationsOf(t, database, deps, served, ask); !slices.Equal(got, want) {
		t.Errorf("the outbox published ask %s's answer on %v, want %v: whoever asked, and the agent and the role its text names, and no subject of the file",
			ask, got, want)
	}
	return body
}

func eventTypesOn(t *testing.T, database *store.Store, file string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select type from events where artifact_id = $1::uuid order by id`, file)
	if err != nil {
		t.Fatalf("read file %s's events: %v", file, err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read file %s's events: %v", file, err)
	}
	return written
}

func newAgentFileAnswerServer(t *testing.T) (http.Handler, *store.Store, Deps, *server) {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: database, RoleClaims: unclaimedRoles{}, Sessions: unclaimedRoles{}}, ids)
	}
	return handler, database, deps, served
}

// An ask on a file an agent's conversation holds, opened before such an ask was refused, is on no
// issue and in no project document. A person answers it on /api/v1 as she answers an ask on a
// project document: the route answers 200 with the answered ask its document declares, stores the
// answer and writes one ask.answered event, which the outbox publishes to whoever asked and to the
// agent and the role the answer names. The file has no subscribers, so no topic of its own takes
// a copy.
func TestAPersonAnswersAnAskOnAConversationsFileOnAPIV1(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newAgentFileAnswerServer(t)
	ask, file := storeAskOnAgentFile(t, database, agentFileAsker)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"text": agentFileAnswer, "expected_edited_at": nil,
	}, "alice")
	requireAgentFileAnswer(t, database, deps, served, ask, file, response)
	committedContractOf(t, apiV1).hold(t, servedRouteOf(t, served, http.MethodPost, "/api/v1/asks/{id}/answer"), response)
}

// The same ask answered on /api/v2's state route: 200 with the ask as GET /api/v2/asks/{id} reads
// it, on no issue and in no document, the answer stored, one ask.answered event, and the outbox's
// copies to whoever asked and to the agent and the role the answer names.
func TestAPersonAnswersAnAskOnAConversationsFileOnAPIV2(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newAgentFileAnswerServer(t)
	ask, file := storeAskOnAgentFile(t, database, agentFileAsker)
	response := dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{
		"state": "answered", "text": agentFileAnswer, "expected_edited_at": nil,
	}, "alice")
	body := requireAgentFileAnswer(t, database, deps, served, ask, file, response)
	for _, owner := range []string{"issue", "document"} {
		if value, present := body[owner]; !present || string(value) != "null" {
			t.Errorf("the answer's body carries %s %s (present %t), want null: the ask is on neither", owner, value, present)
		}
	}
	newTourContract(t).hold(t, tourRouteIndex(served)[http.MethodPut+" /api/v2/asks/{id}/state"], response)
}

// The instrument's control: an ask on a project document, answered with the same words, reaches
// whoever asked and the agent and the role its text names, and its document's own topic.
func TestAnAnswerOnAProjectDocumentReachesTheAskerAndTheParties(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newAgentFileAnswerServer(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "Core"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	document := createProjectDocument(t, handler, "CORE", "Cover choice", "# Cover choice\n")
	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Which photo goes on the cover?", "actor": map[string]any{"kind": "session", "id": agentFileAsker},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"text": agentFileAnswer, "expected_edited_at": nil,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("alice's answer: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if want, recipients := []string{"role:reviewer", "session:" + agentFileAsker, "session:session-planner"}, recipientsNamed(t, response); !slices.Equal(recipients, want) {
		t.Errorf("the answer's write_recipients name %v, want %v", recipients, want)
	}
	want := []string{
		"notifications.dispatch.document.CORE." + document.Slug + ".ask.answered",
		contracts.LegacyAgentSubject(agentFileAsker),
		contracts.LegacyAgentSubject("session-planner"),
		contracts.RoleTopicPrefix + "reviewer",
	}
	if got := answerDestinationsOf(t, database, deps, served, ask); !slices.Equal(got, want) {
		t.Errorf("the outbox published ask %s's answer on %v, want %v", ask, got, want)
	}
}
