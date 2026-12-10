package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// definitionSourceVisibilityFlip commits each visibility change before the real statement runs:
// public for source preflight, then private for the guarded answer update.
type definitionSourceVisibilityFlip struct {
	stage  atomic.Int32
	change func(string)
}

func (f *definitionSourceVisibilityFlip) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(data.SQL, "then exists (select from asks where id = $1::uuid)") && f.stage.CompareAndSwap(1, 2):
		f.change("public")
	case strings.Contains(data.SQL, "update definitions set agent_answer = $2") && f.stage.CompareAndSwap(2, 3):
		f.change("private")
	}
	return ctx
}

func (f *definitionSourceVisibilityFlip) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestDefinitionReplyWhoseSourceBecomesHiddenAfterPreflightAnswersAsMissing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	flip := &definitionSourceVisibilityFlip{change: func(visibility string) {
		changed, err := database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key = 'RWD'`, visibility)
		if err != nil {
			t.Fatalf("make the definition's source %s: %v", visibility, err)
		}
		if changed.RowsAffected() != 1 {
			t.Fatalf("make the definition's source %s: changed %d projects, want 1", visibility, changed.RowsAffected())
		}
	}}
	// Only Store is traced; System and the visibility writes use the original pool.
	rig := newSourceQuestionRigWith(t, testServerOptions{
		store: storetest.TracedStore(t, database, flip), system: database,
	})
	ask := rig.ask(rewriteQuestion + " The store holds it.")
	rig.private(t, true)
	defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	rig.revoke(t)
	body := map[string]any{"attempt": 1, "body": agentAnswer}
	flip.stage.Store(1)
	hidden := rig.writer(t, http.MethodPost, "/api/v1/messages/"+defined.ID+"/reply", body, "")
	if stage := flip.stage.Load(); stage != 3 {
		t.Fatalf("the reply reached visibility stage %d, want source preflight and guarded update", stage)
	}
	const missingUUID = "00000000-0000-4000-8000-000000000001"
	missing := rig.writer(t, http.MethodPost, "/api/v1/messages/"+missingUUID+"/reply", body, "")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"MESSAGE_NOT_FOUND"`) {
		t.Fatalf("the unknown message's reply: %d %s", missing.Code, missing.Body.String())
	}
	answeredAsMissing(t, "the definition whose source became hidden after preflight", hidden, missing, defined.ID, missingUUID)
	var answered bool
	if err := database.Pool.QueryRow(t.Context(), `select agent_answer is not null from definitions where id = $1::uuid`, defined.ID).Scan(&answered); err != nil || answered {
		t.Fatalf("the source-hidden definition stored an answer: %t, error %v", answered, err)
	}
}

// definitionAnswerDeletion runs delete once, armed, just before the guarded answer update is sent,
// as a delete that commits between the reply's preflight and its update would, and keeps how many
// rows it deleted.
type definitionAnswerDeletion struct {
	armed   atomic.Bool
	deleted atomic.Int64
	delete  func() int64
}

func (d *definitionAnswerDeletion) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "update definitions set agent_answer = $2") && d.armed.CompareAndSwap(true, false) {
		d.deleted.Store(d.delete())
	}
	return ctx
}

func (d *definitionAnswerDeletion) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// With every project public, a definition deleted between the reply's preflight and its guarded
// update is the row the fallback read does not find, answered 404 NOT_FOUND as every route answers
// pgx.ErrNoRows, not as a definition whose source the caller no longer reads.
func TestDefinitionReplyWhoseDefinitionIsDeletedAfterPreflightAnswersNotFound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	deletion := &definitionAnswerDeletion{}
	// Only Store is traced; System and the delete use the original pool.
	rig := newSourceQuestionRigWith(t, testServerOptions{
		store: storetest.TracedStore(t, database, deletion), system: database,
	})
	ask := rig.ask(rewriteQuestion + " The store holds it.")
	defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	if defined.Agent.State != definitionAgentWaiting {
		t.Fatalf("the all-public definition sent no side question: %+v", defined.Agent)
	}
	deletion.delete = func() int64 {
		deleted, err := database.Pool.Exec(t.Context(), `delete from definitions where id = $1::uuid`, defined.ID)
		if err != nil {
			t.Errorf("delete the definition before its guarded answer update: %v", err)
			return -1
		}
		return deleted.RowsAffected()
	}
	deletion.armed.Store(true)
	response := rig.writer(t, http.MethodPost, "/api/v1/messages/"+defined.ID+"/reply", map[string]any{"attempt": 1, "body": agentAnswer}, "")
	if deletion.armed.Load() || deletion.deleted.Load() != 1 {
		t.Fatalf("the delete before the guarded update: armed %t, deleted %d definitions, want it run once deleting the one", deletion.armed.Load(), deletion.deleted.Load())
	}
	if response.Code != http.StatusNotFound || responseCode(t, response) != "NOT_FOUND" || strings.Contains(response.Body.String(), agentAnswer) {
		t.Fatalf("the reply to a definition deleted after its preflight: %d %s, want 404 NOT_FOUND", response.Code, response.Body.String())
	}
	var left int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from definitions where id = $1::uuid`, defined.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("definitions left under the deleted id: %d, error %v", left, err)
	}
}

func TestDefinitionReplayChecksTheProvenWriterEvenWhenItsKeyHasTheSamePerson(t *testing.T) {
	t.Parallel()
	rig := newSourceQuestionRig(t)
	ask := rig.ask(rewriteQuestion + " The store holds it.")
	rig.private(t, true)
	defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	path := "/api/v1/messages/" + defined.ID + "/reply"
	body := map[string]any{"attempt": 1, "body": agentAnswer}
	first := rig.writer(t, http.MethodPost, path, body, "definition-writer-authority")
	if first.Code != http.StatusAccepted {
		t.Fatalf("the original writer: %d %s", first.Code, first.Body.String())
	}
	other := liveNamedToken(rig.caller.jkt)
	other.Session, other.Person, other.Projects = "another-source-session", "bob", []string{"RWD"}
	rig.broker.broker.Says("another-source-writer", other)
	for _, key := range []string{"definition-writer-authority", "another-writers-new-key"} {
		request := rig.caller.presenting(t, http.MethodPost, path, "another-source-writer", body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := rig.broker.serve(request)
		if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), agentAnswer) {
			t.Fatalf("another proven session of the same person under %s: %d %s", key, response.Code, response.Body.String())
		}
	}
	if repeat := rig.writer(t, http.MethodPost, path, body, "definition-writer-authority"); repeat.Code != http.StatusAccepted || !replayed(repeat) || decodeBody[definitionAnswerRead](t, repeat).Body != agentAnswer {
		t.Fatalf("the original writer's exact repeat: %d %s", repeat.Code, repeat.Body.String())
	}
}

func TestDefinitionKeyedErrorReplayKeepsItsAnswerAfterTheSideQuestionWasNotSent(t *testing.T) {
	t.Parallel()
	rig := newSourceQuestionRig(t)
	ask := rig.ask(rewriteQuestion + " The store holds it.")
	rig.private(t, true)
	defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	rig.oweSideQuestion(defined.ID)
	path := "/api/v1/messages/" + defined.ID + "/reply"
	errorReport := map[string]any{"attempt": 1, "error": "the host could not deliver the frame"}
	first := rig.writer(t, http.MethodPost, path, errorReport, "definition-not-sent-error")
	if first.Code != http.StatusAccepted {
		t.Fatalf("the original error report: %d %s", first.Code, first.Body.String())
	}
	if err := rig.served.recordSideQuestionNotSent(defined.ID); err != nil {
		t.Fatal(err)
	}
	if stored := rig.storedSideQuestion(defined.ID); stored.writer != nil {
		t.Fatalf("the not-sent record kept the internal writer: %s", stored)
	}
	read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/definitions/"+defined.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("the requesting person's read: %d %s", read.Code, read.Body.String())
	}
	if agent := decodeBody[definitionRead](t, read).Agent; agent.State != definitionAgentNone || agent.Session != "" || agent.Question != "" {
		t.Fatalf("the unsent question leaked its internal intended writer: %+v", agent)
	}
	repeat := rig.writer(t, http.MethodPost, path, errorReport, "definition-not-sent-error")
	if repeat.Code != http.StatusAccepted || !replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Fatalf("the original error report's exact repeat changed: first %d %s, repeat %d %s", first.Code, first.Body.String(), repeat.Code, repeat.Body.String())
	}
	if fresh := rig.writer(t, http.MethodPost, path, map[string]any{"attempt": 1, "body": "A new answer after the send failed."}, ""); fresh.Code != http.StatusForbidden {
		t.Fatalf("a new answer to no side question: %d %s", fresh.Code, fresh.Body.String())
	}
}

func TestConcurrentDefinitionRepliesKeepOnlyTheFirstAnswerAndLateRepliesStillFail(t *testing.T) {
	t.Parallel()
	rig := newSourceQuestionRig(t)
	ask := rig.ask(rewriteQuestion + " The store holds it.")
	rig.private(t, true)
	defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	path := "/api/v1/messages/" + defined.ID + "/reply"
	held := holdGateRow(t, rig.database, "the definition both answers update", `select 1 from definitions where id = $1::uuid for update`, defined.ID)
	requests := []*http.Request{
		rig.caller.presenting(t, http.MethodPost, path, rig.token, map[string]any{"attempt": 1, "body": "The first competing answer."}),
		rig.caller.presenting(t, http.MethodPost, path, rig.token, map[string]any{"attempt": 1, "body": "The second competing answer."}),
	}
	answers := []chan *httptest.ResponseRecorder{make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)}
	for index, request := range requests {
		go func() { answers[index] <- rig.broker.serve(request) }()
	}
	awaitWaitersBehind(t, held.tx, 2, "both definition answers to queue", "the held definition", func() {
		for _, answer := range answers {
			select {
			case early := <-answer:
				t.Fatalf("an answer returned before updating the held row: %d %s", early.Code, early.Body.String())
			default:
			}
		}
	})
	held.commit(t)
	var kept string
	var first string
	for _, answer := range answers {
		response := testwait.Receive(t, "a competing definition answer to finish", answer)
		if response.Code != http.StatusAccepted {
			t.Fatalf("a competing definition answer: %d %s", response.Code, response.Body.String())
		}
		body := decodeBody[definitionAnswerRead](t, response).Body
		if body == "" || (first != "" && body != first) {
			t.Fatalf("competing replies kept different answers: %q and %q", first, body)
		}
		first = body
	}
	if err := rig.database.Pool.QueryRow(t.Context(), `select agent_answer from definitions where id = $1::uuid`, defined.ID).Scan(&kept); err != nil || kept != first {
		t.Fatalf("stored answer %q, replies %q, error %v", kept, first, err)
	}
	late := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	if _, err := rig.database.Pool.Exec(t.Context(), `update definitions set created_at = now() - $2::interval where id = $1::uuid`, late.ID, intervalOf(sideQuestionWait+sideQuestionPoll)); err != nil {
		t.Fatal(err)
	}
	response := rig.writer(t, http.MethodPost, "/api/v1/messages/"+late.ID+"/reply", map[string]any{"attempt": 1, "body": "An answer outside its wait."}, "")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "DEFINITION_ANSWER_LATE") {
		t.Fatalf("the late answer: %d %s", response.Code, response.Body.String())
	}
}
