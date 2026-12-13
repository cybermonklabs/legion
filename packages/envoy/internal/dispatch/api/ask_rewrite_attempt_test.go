//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A conflict in the request's own transaction starts no Rewrite and records no request. The
// successful second attempt starts one run and records the person's request once.
func TestARewriteRetriedAfterItsOwnConflictRecordsOneRequest(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{testHooks: true})
	id := rig.ask(rewriteQuestion)
	path := "/api/v1/asks/" + id + "/rewrites"
	fault := armTestConflict(t, rig.handler, http.MethodPost, path, pgerrcode.SerializationFailure, 1, store.BeforeFirstWrite, 1, "")

	answer := rig.rewrite(id) // Asserts HTTP 202 through the real API route.
	if !answer.Started || answer.AskID != id || answer.Rewrite.State != model.RewriteRewriting ||
		answer.Rewrite.By != model.RewriteByPerson || answer.Rewrite.Original.Body != rewriteQuestion {
		t.Fatalf("the retried Rewrite answered %+v, want the person's run started", answer)
	}
	trace := readTestAttempts(t, rig.handler, http.MethodPost, path)
	if len(trace) != 2 || trace[0].Attempt != 1 || trace[0].CaseID != fault || !sqlstate.SQLStateOf(trace[0].SQLState).Is(pgerrcode.SerializationFailure) ||
		trace[0].WritingTransactions != 1 || len(trace[0].DurableReasons) != 0 || len(trace[0].Launches) != 0 ||
		trace[1].Attempt != 2 || trace[1].Status != http.StatusAccepted || trace[1].SQLState != "" ||
		trace[1].CaseID != "" || len(trace[1].Refusals) != 0 || trace[1].RequestID != trace[0].RequestID {
		t.Fatalf("the Rewrite's attempts = %+v, want its own "+pgerrcode.SerializationFailure+" followed by one successful attempt", trace)
	}

	rig.waitRewrite(id, model.RewriteRewritten)
	if got := rig.question(id); got != rewriteBody {
		t.Fatalf("the rewritten ask asks %q, want %q", got, rewriteBody)
	}
	if rewritten := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); rewritten == nil ||
		rewritten.State != model.RewriteRewritten || rewritten.By != model.RewriteByPerson || rewritten.Original.Body != rewriteQuestion {
		t.Fatalf("the ask's read carries %+v, want the completed person's Rewrite", rewritten)
	}
	if edited := rig.rewriteEdit(id); edited.Rewrite == nil || edited.Rewrite.AskedBy.ID != "alice" ||
		!edited.Quiet || edited.Previous.Question != rewriteQuestion || edited.EditedBy != reviewerActor {
		t.Fatalf("the Rewrite's ask.edited = %+v, want the quiet edit with the original wording", edited)
	}
	if requests := len(rig.rewriteRequests()); requests != 1 {
		t.Fatalf("the model got %d Rewrite requests, want the successful attempt's one run", requests)
	}
	if runs := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 1 {
		t.Fatalf("%d Rewrite runs, want one", runs)
	}
	if started := countRows(t, rig.database, `select count(*) from events where type = 'ask.rewriting' and payload->>'id' = $1`, id); started != 1 {
		t.Fatalf("%d ask.rewriting events, want the successful attempt's one run", started)
	}
	if requested := countRows(t, rig.database, `select count(*) from writing_check_events where outcome = 'rewrite_requested'`); requested != 1 {
		t.Fatalf("%d rewrite_requested rows, want the person's one request", requested)
	}
}

// Exhausted attempts answer WRITE_CONFLICT without a run or an audit row: none started a Rewrite.
func TestARewriteWhoseAttemptsAllConflictRecordsNoRequest(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{testHooks: true})
	id := rig.ask(rewriteQuestion)
	path := "/api/v1/asks/" + id + "/rewrites"
	fault := armTestConflict(t, rig.handler, http.MethodPost, path, pgerrcode.SerializationFailure, "every", store.BeforeFirstWrite, 1, "")

	response := dispatchRequest(t, rig.handler, http.MethodPost, path, nil, "alice")
	requireWriteConflict(t, response, "")
	trace := readTestAttempts(t, rig.handler, http.MethodPost, path)
	if len(trace) != maxWriteAttempts {
		t.Fatalf("the Rewrite's attempts = %+v, want %d conflicts", trace, maxWriteAttempts)
	}
	for i, attempt := range trace {
		if attempt.Attempt != i+1 || attempt.CaseID != fault || !sqlstate.SQLStateOf(attempt.SQLState).Is(pgerrcode.SerializationFailure) ||
			attempt.WritingTransactions != 1 || len(attempt.DurableReasons) != 0 || len(attempt.Launches) != 0 {
			t.Fatalf("attempt %d = %+v, want its own conflict with no committed write or launch", i+1, attempt)
		}
	}
	if runs := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
		t.Fatalf("%d Rewrite runs, want none after all attempts conflicted", runs)
	}
	if started := countRows(t, rig.database, `select count(*) from events where type = 'ask.rewriting' and payload->>'id' = $1`, id); started != 0 {
		t.Fatalf("%d ask.rewriting events, want none after all attempts conflicted", started)
	}
	if requested := countRows(t, rig.database, `select count(*) from writing_check_events where outcome = 'rewrite_requested'`); requested != 0 {
		t.Fatalf("%d rewrite_requested rows, want none after all attempts conflicted", requested)
	}
	if requests := len(rig.rewriteRequests()); requests != 0 {
		t.Fatalf("the model got %d Rewrite requests, want none after all attempts conflicted", requests)
	}
	if got := rig.question(id); got != rewriteQuestion {
		t.Fatalf("the conflicted ask asks %q, want the unchanged wording %q", got, rewriteQuestion)
	}
}
