//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	_ "github.com/cybermonklabs/legion/packages/envoy/agentloop/protocols"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func NewRewriteListener(t *testing.T, capabilities ...string) (string, *apitest.RewriteListener) {
	t.Helper()
	listener := &apitest.RewriteListener{Capabilities: capabilities, State: "live"}
	upstream, _ := NewFakeListener(t, nil, nil)
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("read the fake listener's URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			if strings.TrimPrefix(r.URL.Path, "/v1/registry/") != apitest.AskWriter {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			listener.Mu.Lock()
			state, hold := listener.State, listener.LookupHold
			if hold != nil {
				listener.LookupsHeld++
			}
			listener.Mu.Unlock()
			if hold != nil {
				select {
				case <-hold:
				case <-r.Context().Done():
				}
				listener.Mu.Lock()
				listener.LookupsHeld--
				listener.Mu.Unlock()
			}
			core.WriteJSON(w, http.StatusOK, map[string]any{
				"session_id": apitest.AskWriter, "state": state, "machine_id": "m1", "host": "m1",
				"capabilities": listener.Capabilities, "roles": []string{},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			listener.Mu.Lock()
			listener.Sends = append(listener.Sends, body)
			count := len(listener.Sends)
			hold, arrived := listener.SendHold, listener.SendArrived
			listener.Mu.Unlock()
			if arrived != nil {
				arrived <- struct{}{}
			}
			if hold != nil {
				select {
				case <-hold:
				case <-r.Context().Done():
				}
			}
			core.WriteJSON(w, http.StatusOK, map[string]any{"event_id": fmt.Sprintf("env-%d", count), "recipient": body["target_session"]})
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL, listener
}

type RewriteRig struct {
	T           *testing.T
	Handler     http.Handler
	Database    *store.Store
	Served      *api.ServerForTest
	EndLifetime context.CancelFunc
	Stand       *modeltest.Model
	Listener    *apitest.RewriteListener
	Issue       string
}

func NewRewriteRig(t *testing.T, capabilities []string, rules ...modeltest.Rule) *RewriteRig {
	t.Helper()
	return NewRewriteRigWith(t, capabilities, apitest.RewriteRigOptions{Rules: rules})
}

func NewRewriteRigWith(t *testing.T, capabilities []string, options apitest.RewriteRigOptions) *RewriteRig {
	t.Helper()
	rules := append(slices.Clone(options.Rules),
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t)}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table where a held text waits until it posts.","links":[]}]}`}},
	)
	stand := modeltest.New(t, rules...)
	listenerURL, listener := NewRewriteListener(t, capabilities...)
	group := apitest.StandInModel(stand.URL)
	if options.Deployment != "" {
		group.Model.ID = options.Deployment
	}
	if options.Anthropic {
		group.Model.Endpoint.Kind = agentloop.AnthropicMessages
	}
	if options.Served != "" {
		group.Model.Endpoint.BaseURL = apitest.ServedAs(t, stand.URL, group.Model.ID, options.Served)
	}
	group.Pace = options.Pace
	if options.Timeout > 0 {
		group.Timeout = options.Timeout
	}
	if options.Kind != "" {
		group.Model.Endpoint.Kind = options.Kind
	}
	if options.Clock == nil {
		options.Clock = clock.Real()
	}
	lifetime, endLifetime := context.WithCancel(t.Context())
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: group, Rules: reviewer.DefaultRules}),
		EnvoyURL:      listenerURL, EnvoyTimeout: 2 * time.Second, Clock: options.Clock, Settle: options.Settle, Relay: true,
		defineBound: options.DefineBound, Logger: options.Logger, BuildCommit: options.BuildCommit,
		TestHooks:       options.TestHooks,
		Lifetime:        lifetime,
		DocsTestOptions: options.DocsTestOptions,
		Metrics:         options.Metrics, Tracer: options.Tracer,
	})
	rig := &RewriteRig{T: t, Handler: handler, Database: database, Served: served, EndLifetime: endLifetime, Stand: stand, Listener: listener}
	rig.Issue = apitest.CreateInteractionIssue(t, handler, "RWD", "Rewrite issue", "The store holds the held texts.\n").Key
	return rig
}

func (rig *RewriteRig) Ask(question string, options ...map[string]string) string {
	rig.T.Helper()
	if len(options) == 0 {
		options = []map[string]string{
			{"label": "Ship it", "description": "Release it today."}, {"label": "Do not file", "description": "Wait."},
		}
	}
	response := apitest.AgentRequest(rig.T, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/asks", map[string]any{
		"question": question, "options": options, "actor": map[string]any{"kind": "session", "id": apitest.AskWriter},
	}, "agent-token")
	if response.Code != http.StatusCreated {
		rig.T.Fatalf("the writer's ask: %d %s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](rig.T, response).ID
}

func (rig *RewriteRig) Rewrite(id string) askroutes.AskRewriteAnswer {
	rig.T.Helper()
	response := apitest.DispatchRequest(rig.T, rig.Handler, http.MethodPost, "/api/v2/asks/"+id+"/rewrites", nil, "alice")
	if response.Code != http.StatusAccepted {
		rig.T.Fatalf("alice's Rewrite of %s: %d %s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[askroutes.AskRewriteAnswer](rig.T, response)
}

func (rig *RewriteRig) WaitRewrite(id, state string) string {
	rig.T.Helper()
	return apitest.WaitAskRewrite(rig.T, rig.Database, id, state)
}

func (rig *RewriteRig) Question(id string) string {
	rig.T.Helper()
	var question string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select question from asks where id = $1::uuid`, id).Scan(&question); err != nil {
		rig.T.Fatal(err)
	}
	return question
}

func (rig *RewriteRig) Options(id string) []model.AskOption {
	rig.T.Helper()
	response := apitest.DispatchRequest(rig.T, rig.Handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		rig.T.Fatalf("alice's read of ask %s: %d %s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](rig.T, response).Ask.Options
}

func (rig *RewriteRig) RewriteRequests() []modeltest.Request {
	var rewrites []modeltest.Request
	for _, request := range rig.Stand.Requests() {
		if strings.Contains(request.Text, apitest.RewriteMarker) {
			rewrites = append(rewrites, request)
		}
	}
	return rewrites
}

func (rig *RewriteRig) SideQuestionOf(id string) string {
	rig.T.Helper()
	return testwait.Until(rig.T, "the side question of ask "+id+", sent to the writer session", func() (string, bool) {
		var question string
		err := rig.Database.Pool.QueryRow(context.Background(), `
			select m.id::text from messages m join message_deliveries d on d.message_id = m.id
			where m.author->>'kind' = 'system' and m.target = 'session:'||$1 and d.session_id = $1 and d.state = 'sent'
				and position('/ask/'||$2 in m.body) > 0`,
			apitest.AskWriter, id).Scan(&question)
		return question, err == nil
	})
}

func (rig *RewriteRig) AnswerSideQuestion(question, body string) {
	rig.T.Helper()
	reply := apitest.AgentRequest(rig.T, rig.Handler, http.MethodPost, "/api/v1/messages/"+question+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.AskWriter}, "attempt": 1, "body": body,
	}, "agent-token")
	if reply.Code != http.StatusCreated {
		rig.T.Fatalf("the writer's answer: %d %s", reply.Code, reply.Body.String())
	}
}

func (rig *RewriteRig) RewriteEdit(id string) model.AskEditEventPayload {
	rig.T.Helper()
	var payload []byte
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select payload from events where type = 'ask.edited' and payload->>'id' = $1 order by id desc limit 1`, id).Scan(&payload); err != nil {
		rig.T.Fatal(err)
	}
	var edited model.AskEditEventPayload
	if err := json.Unmarshal(payload, &edited); err != nil {
		rig.T.Fatal(err)
	}
	return edited
}

func (rig *RewriteRig) Edits(id string) []model.AskEditEventPayload {
	rig.T.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select payload from events where type = 'ask.edited' and payload->>'id' = $1 order by id`, id)
	if err != nil {
		rig.T.Fatal(err)
	}
	defer rows.Close()
	var edits []model.AskEditEventPayload
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			rig.T.Fatal(err)
		}
		var edited model.AskEditEventPayload
		if err := json.Unmarshal(payload, &edited); err != nil {
			rig.T.Fatal(err)
		}
		edits = append(edits, edited)
	}
	if err := rows.Err(); err != nil {
		rig.T.Fatal(err)
	}
	return edits
}

func (rig *RewriteRig) EditedAt(id string) *string {
	rig.T.Helper()
	response := apitest.DispatchRequest(rig.T, rig.Handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		rig.T.Fatalf("alice's read of ask %s: %d %s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](rig.T, response).Ask.EditedAt
}

func (rig *RewriteRig) AnswerAs(id string, editedAt *string) *httptest.ResponseRecorder {
	rig.T.Helper()
	return apitest.DispatchRequest(rig.T, rig.Handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{
		"selected": []string{"Ship it"}, "expected_edited_at": editedAt,
	}, "alice")
}

func (rig *RewriteRig) RunRow(id string) apitest.RewriteRun {
	rig.T.Helper()
	var row apitest.RewriteRun
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select run::text, state, calls::text, reason, question_message::text, started_at, finished_at, first_text_at, refined_at
		from ask_rewrites where ask_id = $1::uuid`, id).Scan(&row.Run, &row.State, &row.Calls, &row.Reason,
		&row.QuestionMessage, &row.StartedAt, &row.FinishedAt, &row.FirstTextAt, &row.RefinedAt); err != nil {
		rig.T.Fatalf("read ask %s's run: %v", id, err)
	}
	return row
}

func (rig *RewriteRig) UploadBlock(markdown string) string {
	rig.T.Helper()
	response := apitest.AgentRequest(rig.T, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/artifacts", map[string]any{
		"name": "rollout.md", "content": markdown, "actor": map[string]any{"kind": "session", "id": apitest.AskWriter},
	}, "agent-token")
	if response.Code != http.StatusCreated {
		rig.T.Fatalf("the document with a decision block: %d %s", response.Code, response.Body.String())
	}
	var askID string
	apitest.WaitUntil(rig.T, "the decision block's ask", func() bool {
		return rig.Database.Pool.QueryRow(context.Background(), `
			select id::text from asks where block_id is not null and issue_key = $1`, rig.Issue).Scan(&askID) == nil
	})
	return askID
}

func (rig *RewriteRig) AskAt(path string, extra map[string]any) string {
	rig.T.Helper()
	body := map[string]any{
		"question": apitest.RewriteQuestion,
		"options": []map[string]string{
			{"label": "Ship it", "description": "Release it today."}, {"label": "Do not file", "description": "Wait."},
		},
		"actor": map[string]any{"kind": "session", "id": apitest.AskWriter},
	}
	for key, value := range extra {
		body[key] = value
	}
	response := apitest.AgentRequest(rig.T, rig.Handler, http.MethodPost, path, body, "agent-token")
	if response.Code != http.StatusCreated {
		rig.T.Fatalf("the writer's ask at %s: %d %s", path, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](rig.T, response).ID
}

func (rig *RewriteRig) AsksOfDeletableDocuments() []apitest.DeletedAskSubject {
	rig.T.Helper()
	block := rig.UploadBlock(apitest.RewriteDocument("Wait."))
	rollout, _ := rig.BlockDocument(block)
	brief := apitest.UploadDocument(rig.T, rig.Handler, "/api/v1/projects/RWD", "brief.md", "# Brief\n\nThe store holds the held texts.\n").Artifact
	return []apitest.DeletedAskSubject{
		{Name: "the decision block of an issue's document", Document: rollout, Ask: block},
		{Name: "a question of a project's document", Document: brief.ID, Ask: rig.AskAt("/api/v1/artifacts/"+brief.ID+"/asks", nil)},
	}
}

func (rig *RewriteRig) Define(login string, body map[string]any) graphkit.DefinitionReadForTest {
	rig.T.Helper()
	response := apitest.DispatchRequest(rig.T, rig.Handler, http.MethodPost, "/api/v2/definitions", body, login)
	if response.Code != http.StatusCreated {
		rig.T.Fatalf("%s's Define: %d %s", login, response.Code, response.Body.String())
	}
	return rig.CompletedDefinition(login, apitest.DecodeBody[graphkit.DefinitionReadForTest](rig.T, response))
}

func (rig *RewriteRig) CompletedDefinition(login string, read graphkit.DefinitionReadForTest) graphkit.DefinitionReadForTest {
	rig.T.Helper()
	if read.State != graphkit.DefinitionDefiningForTest {
		return read
	}
	target := "/api/v2/definitions/" + read.ID
	return testwait.Until(rig.T, "the completed Define (as last read)", func() (graphkit.DefinitionReadForTest, bool) {
		response := apitest.DispatchRequest(rig.T, rig.Handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			rig.T.Fatalf("read Define: %d %s", response.Code, response.Body)
		}
		read := apitest.DecodeBody[graphkit.DefinitionReadForTest](rig.T, response)
		return read, read.State != graphkit.DefinitionDefiningForTest
	})
}

func (rig *RewriteRig) DefineCalls() int {
	calls := 0
	for _, request := range rig.Stand.Requests() {
		if strings.Contains(request.Text, apitest.DefineMarker) {
			calls++
		}
	}
	return calls
}

func (rig *RewriteRig) DefinitionFrames(id string) []apitest.ListenerFrame {
	var frames []apitest.ListenerFrame
	for _, frame := range rig.Listener.Frames() {
		if frame.Id == id {
			frames = append(frames, frame)
		}
	}
	return frames
}

func (rig *RewriteRig) DefineAsks(body map[string]any) (graphkit.DefinitionReadForTest, bool) {
	rig.T.Helper()
	defined := rig.Define("alice", body)
	frames := rig.DefinitionFrames(defined.ID)
	switch agent := defined.Agent; {
	case agent.State == graphkit.DefinitionAgentWaitingForTest && agent.Session == apitest.AskWriter && agent.Question != "" && len(frames) == 1:
		return defined, true
	case agent.State == graphkit.DefinitionAgentNoneForTest && agent.Session == "" && agent.Question == "" && len(frames) == 0:
		return defined, false
	}
	rig.T.Fatalf("alice's Define of %v: agent %+v and frames %+v, want a side question sent or none at all", body, defined.Agent, frames)
	return defined, false
}

func (rig *RewriteRig) PrimaryDocument() string {
	rig.T.Helper()
	var document string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select id::text from artifacts where issue_key = $1 and is_primary`, rig.Issue).Scan(&document); err != nil {
		rig.T.Fatal(err)
	}
	return document
}

func (rig *RewriteRig) BlockDocument(id string) (string, int) {
	rig.T.Helper()
	var document, block string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select block_artifact_id::text, block_id from asks where id = $1::uuid`, id).Scan(&document, &block); err != nil {
		rig.T.Fatal(err)
	}
	var version int
	apitest.WaitUntil(rig.T, "a version of the decision block's document that holds the block", func() bool {
		var markdown string
		return rig.Database.Pool.QueryRow(context.Background(), `
			select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1::uuid order by number desc limit 1`,
			document).Scan(&version, &markdown) == nil && strings.Contains(markdown, block)
	})
	return document, version
}
