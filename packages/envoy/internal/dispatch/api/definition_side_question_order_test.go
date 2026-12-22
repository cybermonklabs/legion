package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// How a Define's side question ends when its writes cross: two sends of it out at once, the
// Define's own and the delivery sweep's (resumeSideQuestion), each finalized as it ends
// (settleSideQuestion, recordSideQuestionNotSent); a resend whose turn comes after the side
// question's wait has ended; an answer whose write waits behind a clear of the side question; and
// a clear whose write waits behind a send's settle.
// Each test drives the server's own finalizers and routes on the rig of rewrite_define_test.go, and
// writes SQL only to stand a row where a send still out, or a wait that ended, leaves it.

// storedSideQuestion is what a definition's row keeps of its side question: its writer, its
// question and its answer, each nil where the row holds none, and whether the side question is
// owed (question_owed).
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

// asks reports whether the row keeps writer's side question, question, with no answer yet.
func (stored storedSideQuestion) asks(writer, question string) bool {
	return stored.writer != nil && *stored.writer == writer && stored.question != nil && *stored.question == question &&
		stored.answer == nil
}

// cleared reports whether the row keeps no side question: no writer, no question and no answer.
func (stored storedSideQuestion) cleared() bool {
	return stored.writer == nil && stored.question == nil && stored.answer == nil
}

// storedSideQuestion reads what definition id's row keeps of its side question.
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

// oweSideQuestion marks definition id's side question owed (question_owed), as a send of it that
// has not ended leaves it: no send of it has been seen through, and no answer has settled it.
func (rig *rewriteRig) oweSideQuestion(id string) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `update definitions set question_owed = true where id = $1::uuid`, id); err != nil {
		rig.t.Fatalf("mark definition %s's side question owed: %v", id, err)
	}
}

// endSideQuestionWait dates definition id's created_at a second further back than its side
// question's wait (sideQuestionWait), so that wait has ended.
func (rig *rewriteRig) endSideQuestionWait(id string) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update definitions set created_at = now() - $2::interval - interval '1 second' where id = $1::uuid`,
		id, intervalOf(sideQuestionWait)); err != nil {
		rig.t.Fatalf("end definition %s's wait: %v", id, err)
	}
}

// agentOf is alice's read of her definition id's side question (GET /api/v1/definitions/{id}).
func (rig *rewriteRig) agentOf(id string) definitionAgent {
	rig.t.Helper()
	response := dispatchRequest(rig.t, rig.handler, http.MethodGet, "/api/v1/definitions/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		rig.t.Fatalf("alice's read of definition %s: %d %s", id, response.Code, response.Body.String())
	}
	return decodeBody[definitionRead](rig.t, response).Agent
}

// sentSideQuestion is alice's Define of `store` in the ask askID, whose one side question went to
// the writer session, and that side question as the definition and the listener's frame both
// carry it: the question the send handed the listener.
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

func TestADefineSideQuestionKeepsItsOriginOnSendAndRecovery(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	input := map[string]any{"ask_id": askID, "words": []string{"store"}}
	human := rig.define("alice", input)
	requireOrigin := func(id, session string, count int) {
		t.Helper()
		frames := rig.definitionFrames(id)
		if len(frames) != count {
			t.Fatalf("Define %s sent %d side questions, want %d", id, len(frames), count)
		}
		for _, frame := range frames {
			actor := frame.actor
			if actor.Kind != "user" || actor.ID != "alice" ||
				(session == "" && actor.Act != nil) ||
				(session != "" && (actor.Act == nil || actor.Act.Session != session)) {
				t.Fatalf("side question actor=%+v, want alice with acting session %q", actor, session)
			}
		}
	}
	requireOrigin(human.ID, "", 1)
	token := mintPersonalToken(t, rig.handler, "alice", "Define worker", nil)
	defineAsWorker := func() definitionRead {
		t.Helper()
		response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions?session=worker", input, token.Token)
		if response.Code != http.StatusCreated {
			t.Fatalf("Define as acting session: status=%d body=%s", response.Code, response.Body.String())
		}
		return decodeBody[definitionRead](t, response)
	}
	agent := defineAsWorker()
	requireOrigin(agent.ID, "worker", 1)
	legacy := rig.define("alice", input)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update definitions set side_question_actor = null where id = $1::uuid`, legacy.ID); err != nil {
		t.Fatalf("mark the legacy row's origin unknown: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into project_controllers (project_key, session) values ('RWD', $1)`, askWriter); err != nil {
		t.Fatalf("bind the question's author as project controller: %v", err)
	}
	recover := func(id string) {
		t.Helper()
		rig.oweSideQuestion(id)
		if err := rig.served.resumeSideQuestion(t.Context(), id); err != nil {
			t.Fatalf("recover side question %s: %v", id, err)
		}
	}
	recover(human.ID)
	requireOrigin(human.ID, "", 2)
	recover(agent.ID)
	requireOrigin(agent.ID, "worker", 1)
	recover(legacy.ID)
	requireOrigin(legacy.ID, "", 1)
	if refused := defineAsWorker(); len(rig.definitionFrames(refused.ID)) != 0 || refused.Agent.State != definitionAgentNone {
		t.Fatalf("Define as a session addressed the controller: %+v", refused.Agent)
	}
	fresh := rig.define("alice", input)
	requireOrigin(fresh.ID, "", 1)
}

// definitionReply is the writer session's answer body to definition id's side question, the
// request POST /api/v1/messages/{id}/reply serves, built on the test's goroutine, which alone may
// fail the test.
func definitionReply(t *testing.T, id, body string) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+id+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": askWriter}, "attempt": 1, "body": body,
	}, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// Two sends of one side question can be out at once, the Define's own and the delivery sweep's
// (resumeSideQuestion), and either can end first. Whichever does, the send that succeeded keeps
// the side question with the writer and the question it handed the listener: a failure that ends
// after the success clears nothing (recordSideQuestionNotSent), and a success that ends after a
// failure cleared the side question writes it back (settleSideQuestion). The definition then
// waits on the writer, and the writer's answer is taken.
func TestASideQuestionSentOnceKeepsItsQuestionWhicheverSendEndsFirst(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	succeed := func(id, question string) {
		t.Helper()
		if err := rig.served.settleSideQuestion(id, askWriter, question); err != nil {
			t.Fatalf("settle definition %s's side question as sent: %v", id, err)
		}
	}
	fail := func(id string) {
		t.Helper()
		if err := rig.served.recordSideQuestionNotSent(id); err != nil {
			t.Fatalf("record definition %s's side question as not sent: %v", id, err)
		}
	}
	for _, order := range []struct {
		name string
		// end finalizes both sends of definition id's side question, question being what the one
		// that succeeded handed the listener.
		end func(id, question string)
	}{
		{name: "the success ends first", end: func(id, question string) {
			succeed(id, question)
			fail(id)
		}},
		{name: "the failure ends first", end: func(id, question string) {
			fail(id)
			// While no send has succeeded, the failure clears the side question, so it is the
			// success after it that keeps it.
			if stored := rig.storedSideQuestion(id); !stored.cleared() || stored.owed {
				t.Fatalf("the failure that ended first left %v, want the side question cleared and settled", stored)
			}
			if agent := rig.agentOf(id); agent.State != definitionAgentNone {
				t.Fatalf("the definition's agent after the failure = %+v, want none", agent)
			}
			succeed(id, question)
		}},
	} {
		defined, question := rig.sentSideQuestion(askID)
		// The Define's own send settled the mark; owed again, both sends are out.
		rig.oweSideQuestion(defined.ID)
		order.end(defined.ID, question)
		if stored := rig.storedSideQuestion(defined.ID); !stored.asks(askWriter, question) || stored.owed {
			t.Fatalf("%s: the definition's row = %v, want %s's side question %q, settled, with no answer", order.name, stored, askWriter, question)
		}
		if agent := rig.agentOf(defined.ID); agent.State != definitionAgentWaiting || agent.Session != askWriter ||
			agent.Question != question || agent.Answer != "" {
			t.Fatalf("%s: the definition's agent = %+v, want its side question waiting on %s", order.name, agent, askWriter)
		}
		answered := httptest.NewRecorder()
		rig.handler.ServeHTTP(answered, definitionReply(t, defined.ID, agentAnswer))
		if answered.Code != http.StatusAccepted {
			t.Fatalf("%s: the writer's answer: %d %s, want 202", order.name, answered.Code, answered.Body.String())
		}
		if got := decodeBody[definitionAnswerRead](t, answered); got != (definitionAnswerRead{ID: defined.ID, State: definitionAgentAnswered, Body: agentAnswer}) {
			t.Fatalf("%s: the writer's answer = %+v, want the definition answered with it", order.name, got)
		}
		if agent := rig.agentOf(defined.ID); agent.State != definitionAgentAnswered || agent.Session != askWriter ||
			agent.Question != question || agent.Answer != agentAnswer {
			t.Fatalf("%s: the definition's agent after the answer = %+v, want the writer's answer to its side question", order.name, agent)
		}
	}
}

// The delivery sweep reads an owed side question within its wait, and its send can wait its turn
// behind the pass's other deliveries until that wait has ended. That send reads the wait again
// and sends nothing (resumeSideQuestion), leaving the side question owed, and the next pass clears
// it (settleLapsedSideQuestions): the definition reads none, not unanswered.
func TestAnOwedSideQuestionWhoseWaitEndedBeforeItsSendIsNotSent(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, _ := rig.sentSideQuestion(askID)
	ctx := context.Background()
	// The row as a process that stopped before its send leaves it, a second past its wait.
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

// An answer's first read takes no lock, so a clear of its side question, the clear of a send
// that failed or of a wait that ended, can commit after that read saw the side question and
// before the answer's write. The write then finds no side question to answer, and the answer is
// refused 403 REPLY_FORBIDDEN, as one to a definition that keeps no side question, with nothing
// of it written: the definition keeps no answer, no writer and no question, and reads none. The
// test holds the clear's row lock uncommitted until the answer's own backend
// (oneConnectionHandler) queues behind it (storetest.WaitForQueuedBehind); the answer's read takes
// no row lock, so what queues is its update.
func TestAnAnswerWhoseWriteWaitedBehindAClearOfItsSideQuestionIsRefused(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, _ := rig.sentSideQuestion(askID)
	// The Define's send is one still out, whose failure the clear below records.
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

// A send can settle while the delivery sweep clears side questions whose wait ended. The clear
// reads its batch before it waits on the send's row lock, so it must read question_owed again
// once the send commits (settleSideQuestion). The listener took the side question: the clear
// leaves its writer and question, with the owed mark settled, and the definition reads unanswered
// after its wait. The test holds the send's own update (settleSideQuestionSQL) until the clear's
// backend (oneConnectionStore) queues behind it (storetest.WaitForQueuedBehind).
func TestAClearWhoseWriteWaitedBehindASideQuestionSendKeepsTheSentQuestion(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "steer"})
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined, question := rig.sentSideQuestion(askID)
	// The Define's send is one still out when its wait ends.
	rig.oweSideQuestion(defined.ID)
	ctx := context.Background()
	rig.endSideQuestionWait(defined.ID)
	settling, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the side question's settle: %v", err)
	}
	defer settling.Rollback(ctx)
	settled, err := settling.Exec(ctx, settleSideQuestionSQL, defined.ID, askWriter, question)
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
