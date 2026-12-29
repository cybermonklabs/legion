package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type storedSideQuestion struct {
	writer, question, answer *string
	owed                     bool
}

func (stored storedSideQuestion) String() string {
	shown := func(value *string) string {
		if value == nil {
			return "null"
		}
		return strconv.Quote(*value)
	}
	return fmt.Sprintf("writer=%s question=%s answer=%s owed=%t",
		shown(stored.writer), shown(stored.question), shown(stored.answer), stored.owed)
}

func (stored storedSideQuestion) asks(writer, question string) bool {
	return stored.writer != nil && *stored.writer == writer && stored.question != nil && *stored.question == question &&
		stored.answer == nil
}

func (stored storedSideQuestion) cleared() bool {
	return stored.writer == nil && stored.question == nil && stored.answer == nil
}

func (rig *rewriteRig) storedSideQuestion(id string) storedSideQuestion {
	rig.t.Helper()
	var stored storedSideQuestion
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select writer, agent_question, agent_answer, question_owed from definitions where id = $1::uuid`, id,
	).Scan(&stored.writer, &stored.question, &stored.answer, &stored.owed); err != nil {
		rig.t.Fatalf("read definition %s's side question: %v", id, err)
	}
	return stored
}

func (rig *rewriteRig) oweSideQuestion(id string) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `update definitions set question_owed = true where id = $1::uuid`, id); err != nil {
		rig.t.Fatalf("mark definition %s's side question owed: %v", id, err)
	}
}

func (rig *rewriteRig) endSideQuestionWait(id string) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update definitions set created_at = now() - $2::interval - interval '1 second' where id = $1::uuid`,
		id, intervalOf(sideQuestionWait)); err != nil {
		rig.t.Fatalf("end definition %s's wait: %v", id, err)
	}
}

func (rig *rewriteRig) agentOf(id string) definitionAgent {
	rig.t.Helper()
	response := dispatchRequest(rig.t, rig.handler, http.MethodGet, "/api/v1/definitions/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		rig.t.Fatalf("alice's read of definition %s: %d %s", id, response.Code, response.Body.String())
	}
	return decodeBody[definitionRead](rig.t, response).Agent
}

func (rig *rewriteRig) sentSideQuestion(askID string) (definitionRead, string) {
	rig.t.Helper()
	defined, asked := rig.defineAsks(map[string]any{"ask_id": askID, "words": []string{"store"}})
	if !asked {
		rig.t.Fatalf("alice's Define of store sent no side question: %+v", defined.Agent)
	}
	if frame := rig.definitionFrames(defined.ID)[0]; frame.body != defined.Agent.Question {
		rig.t.Fatalf("the side question's frame carries %q, want the definition's question %q", frame.body, defined.Agent.Question)
	}
	return defined, defined.Agent.Question
}

func definitionReply(t *testing.T, id, body string) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+id+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": askWriter}, "attempt": 1, "body": body,
	}, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

func TestADefinitionsExpiredSideQuestionClaimCannotSettleItsSuccessor(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, question := rig.sentSideQuestion(askID)
	rig.oweSideQuestion(defined.ID)
	ctx := t.Context()
	first, err := rig.served.claimSideQuestion(ctx, defined.ID)
	if err != nil || first.at.IsZero() {
		t.Fatalf("the first worker claims the question: %v, %v", first, err)
	}
	if refused, err := rig.served.claimSideQuestion(ctx, defined.ID); err != nil || !refused.at.IsZero() {
		t.Fatalf("a live claim excludes a competing worker: %v, %v", refused, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update definitions set side_question_claimed_at = now() - interval '20 seconds'
		where id = $1`, defined.ID); err != nil {
		t.Fatal(err)
	}
	successor, err := rig.served.claimSideQuestion(ctx, defined.ID)
	if err != nil || successor.at.IsZero() || successor.at.Equal(first.at) ||
		successor.writer != askWriter || successor.question != question {
		t.Fatalf("a successor claims the same question after expiry: %v, %v", successor, err)
	}
	if err := rig.served.settleSideQuestion(first, false); err != nil {
		t.Fatal(err)
	}
	if stored := rig.storedSideQuestion(defined.ID); !stored.asks(askWriter, question) || stored.owed {
		t.Fatalf("settling the old claim changed the successor's question: %v", stored)
	}
	if err := rig.served.settleSideQuestion(successor, true); err != nil {
		t.Fatal(err)
	}
	if refused, err := rig.served.claimSideQuestion(ctx, defined.ID); err != nil || !refused.at.IsZero() {
		t.Fatalf("the successor's settlement prevents another claim: %v, %v", refused, err)
	}
}

func TestADefinitionRecoveryAndDeliverySweepSendOneSideQuestion(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, _ := rig.sentSideQuestion(askID)
	before := len(rig.definitionFrames(defined.ID))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, err := rig.database.Pool.Exec(ctx, `
		update definitions set created_at = now() - interval '20 seconds',
		    started_at = now() - interval '20 seconds', heartbeat_at = now() - interval '20 seconds',
		    finished_at = null, question_owed = true where id = $1`, defined.ID); err != nil {
		t.Fatal(err)
	}
	hold, release := heldReply(t)
	defer release()
	arrived := make(chan struct{}, 2)
	rig.listener.mu.Lock()
	rig.listener.sendHold, rig.listener.sendArrived = hold, arrived
	rig.listener.mu.Unlock()
	if err := rig.served.resumeDefinition(ctx, defined.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-arrived:
	case <-ctx.Done():
		t.Fatal("the recovered worker never started sending")
	}
	swept := make(chan error, 1)
	go func() { swept <- rig.served.settleOwedDeliveries(ctx) }()
	select {
	case err := <-swept:
		if err != nil {
			t.Fatal(err)
		}
	case <-arrived:
		release()
		if err := <-swept; err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("the sweep neither returned nor reached the listener while the worker was held")
	}
	release()
	rig.completedDefinition("alice", definitionRead{ID: defined.ID, State: definitionDefining})
	if sent := len(rig.definitionFrames(defined.ID)) - before; sent != 1 {
		t.Fatalf("the recovered worker and sweep sent %d frames, want exactly one", sent)
	}
	if stored := rig.storedSideQuestion(defined.ID); stored.owed {
		t.Fatalf("the one send did not settle its claim: %v", stored)
	}
}

func TestDefinitionSideQuestionRetriesAfterControllerDeliveryActivates(t *testing.T) {
	t.Parallel()
	const question = "What is word 1?"
	for _, tc := range []struct {
		name     string
		refusal  listenerwire.APIError
		wantOwed bool
	}{
		{
			name: "gate unavailable",
			refusal: listenerwire.APIError{
				Code:  "controller_delivery_unavailable",
				Error: `controller delivery authority is unavailable for routine Dispatch event "ev-side-question" to "notifications.agent.s1"`,
			},
			wantOwed: true,
		},
		{name: "other service unavailable", refusal: listenerwire.APIError{Error: "the listener is still starting"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused, delivered atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					http.NotFound(w, r)
					return
				}
				var send listenerwire.SendRequest
				if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
					t.Errorf("decode the definition's send: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if send.Source != "dispatch" || send.TargetSession != "s1" || send.Message != question ||
					send.ControllerDelivery != contracts.ControllerDeliveryRoutine {
					t.Errorf("send = %+v, want the routine Dispatch side question to s1", send)
				}
				if !send.GuardAutomaticDelivery {
					refused.Add(1)
					WriteJSON(w, http.StatusServiceUnavailable, tc.refusal)
					return
				}
				delivered.Add(1)
				WriteJSON(w, http.StatusOK, map[string]string{"event_id": "ev-side-question", "recipient": "s1"})
			}))
			t.Cleanup(listener.Close)

			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			createTestIssue(t, handler, "WORD", "An owed side question")
			document := createProjectDocument(t, handler, "WORD", "Glossary", "# Glossary\n\nA word.\n").ID
			id := sweepRig{t: t, database: database}.strandSideQuestions(document, 1, "10 seconds")[0]
			rig := &rewriteRig{t: t, database: database}
			ctx := t.Context()
			if err := served.resumeSideQuestion(ctx, id); err != nil {
				t.Fatalf("resume the side question before activation: %v", err)
			}
			if refused.Load() != 1 || delivered.Load() != 0 {
				t.Fatalf("before activation: %d refusals, %d delivered, want one HTTP refusal and zero sends",
					refused.Load(), delivered.Load())
			}
			stored := rig.storedSideQuestion(id)
			if !tc.wantOwed {
				if stored.owed || !stored.cleared() {
					t.Fatalf("after another HTTP 503: %v, want the question and writer cleared", stored)
				}
				return
			}
			if !stored.owed || !stored.asks("s1", question) {
				t.Fatalf("after the gate-off HTTP 503: %v, want the same writer and question still owed", stored)
			}

			deps.ControllerDeliveryGate = true
			activated := &server{deps: deps}
			for range 2 {
				if err := activated.resumeSideQuestion(ctx, id); err != nil {
					t.Fatalf("resume the side question after activation: %v", err)
				}
			}
			if refused.Load() != 1 || delivered.Load() != 1 {
				t.Fatalf("after activation: %d refusals, %d delivered, want one refusal and one guarded send",
					refused.Load(), delivered.Load())
			}
			if stored := rig.storedSideQuestion(id); stored.owed || !stored.asks("s1", question) {
				t.Fatalf("after the guarded send: %v, want the same writer and question with the debt settled", stored)
			}
		})
	}
}

func TestAnOwedSideQuestionWhoseWaitEndedBeforeItsSendIsNotSent(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, _ := rig.sentSideQuestion(askID)
	ctx := context.Background()
	rig.oweSideQuestion(defined.ID)
	rig.endSideQuestionWait(defined.ID)
	if err := rig.served.resumeSideQuestion(ctx, defined.ID); err != nil {
		t.Fatalf("resume definition %s's side question: %v", defined.ID, err)
	}
	if frames := rig.definitionFrames(defined.ID); len(frames) != 1 {
		t.Fatalf("the listener got %d frames of the side question, want the Define's one alone: the resend sent after the wait ended", len(frames))
	}
	if stored := rig.storedSideQuestion(defined.ID); !stored.owed {
		t.Fatalf("the definition's row after the resend = %v, want it left owed for the next pass", stored)
	}
	if err := rig.served.settleLapsedSideQuestions(ctx); err != nil {
		t.Fatalf("settle the lapsed side questions: %v", err)
	}
	if stored := rig.storedSideQuestion(defined.ID); !stored.cleared() || stored.owed {
		t.Fatalf("the definition's row after the next pass = %v, want its writer and question cleared and its mark settled", stored)
	}
	if agent := rig.agentOf(defined.ID); agent.State != definitionAgentNone || agent.Session != "" || agent.Question != "" {
		t.Fatalf("the definition's agent = %+v, want no side question", agent)
	}
}

func TestAnAnswerWhoseWriteWaitedBehindAClearOfItsSideQuestionIsRefused(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, _ := rig.sentSideQuestion(askID)
	rig.oweSideQuestion(defined.ID)
	ctx := context.Background()
	clearing, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the clear: %v", err)
	}
	defer clearing.Rollback(ctx)
	cleared, err := clearing.Exec(ctx,
		`update definitions set `+settleUnsentSideQuestionSet+` where id = $1::uuid and question_owed`, defined.ID)
	if err != nil || cleared.RowsAffected() != 1 {
		t.Fatalf("clear definition %s's side question: %d rows, %v", defined.ID, cleared.RowsAffected(), err)
	}
	callHandler, callPID := oneConnectionHandler(t, rig.served.deps)
	request := definitionReply(t, defined.ID, agentAnswer)
	replied := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		callHandler.ServeHTTP(response, request)
		replied <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, clearing, callPID, replied); early {
		t.Fatalf("the writer's answer answered %d %s before its write queued behind the clear", response.Code, response.Body.String())
	}
	if err := clearing.Commit(ctx); err != nil {
		t.Fatalf("commit the clear: %v", err)
	}
	response := awaitResponse(t, replied)
	if response.Code != http.StatusForbidden || responseCode(t, response) != "REPLY_FORBIDDEN" {
		t.Fatalf("the writer's answer after the clear: %d %s, want 403 REPLY_FORBIDDEN", response.Code, response.Body.String())
	}
	if stored := rig.storedSideQuestion(defined.ID); !stored.cleared() || stored.owed {
		t.Fatalf("the definition's row after the refused answer = %v, want no answer, no writer and no question", stored)
	}
	if agent := rig.agentOf(defined.ID); agent.State != definitionAgentNone || agent.Session != "" || agent.Question != "" || agent.Answer != "" {
		t.Fatalf("the definition's agent after the refused answer = %+v, want no side question", agent)
	}
}

func TestAClearWhoseWriteWaitedBehindASideQuestionSendKeepsTheSentQuestion(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, question := rig.sentSideQuestion(askID)
	rig.oweSideQuestion(defined.ID)
	ctx := context.Background()
	claim, err := rig.served.claimSideQuestion(ctx, defined.ID)
	if err != nil || claim.at.IsZero() {
		t.Fatalf("claim the side question: %v, %v", claim, err)
	}
	rig.endSideQuestionWait(defined.ID)
	if err := rig.database.Pool.QueryRow(ctx, `
		update definitions set side_question_claimed_at = now() - interval '20 seconds'
		where id = $1 returning side_question_claimed_at`, defined.ID).Scan(&claim.at); err != nil {
		t.Fatal(err)
	}
	settling, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the side question's settle: %v", err)
	}
	defer settling.Rollback(ctx)
	settled, err := settling.Exec(ctx, settleSentSideQuestionSQL, claim.id, claim.at)
	if err != nil || settled.RowsAffected() != 1 {
		t.Fatalf("settle definition %s's side question as sent: %d rows, %v", defined.ID, settled.RowsAffected(), err)
	}
	callStore, pid := oneConnectionStore(t, rig.served.deps)
	deps := rig.served.deps
	deps.Store = callStore
	callServer := directServer(deps)
	cleared := make(chan error, 1)
	go func() {
		cleared <- callServer.settleLapsedSideQuestions(ctx)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, settling, pid, cleared); early {
		t.Fatalf("the clear answered %v before its write queued behind the send's settle", err)
	}
	if err := settling.Commit(ctx); err != nil {
		t.Fatalf("commit the side question's settle: %v", err)
	}
	if err := testwait.Receive(t, "the lapsed side question's clear", cleared); err != nil {
		t.Fatalf("settle the lapsed side questions: %v", err)
	}
	if stored := rig.storedSideQuestion(defined.ID); !stored.asks(askWriter, question) || stored.owed {
		t.Fatalf("the definition's row after the clear = %v, want %s's side question %q, settled, with no answer", stored, askWriter, question)
	}
	if agent := rig.agentOf(defined.ID); agent.State != definitionAgentUnanswered || agent.Session != askWriter ||
		agent.Question != question || agent.Answer != "" {
		t.Fatalf("the definition's agent after the clear = %+v, want %s's unanswered side question %q", agent, askWriter, question)
	}
}
