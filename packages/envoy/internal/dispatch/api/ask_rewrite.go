package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

// ask_rewrite.go serves POST /asks/{id}/rewrites at /api/v1 and /api/v2, a person's Rewrite of an
// open question. The route answers at once
// and the rewrite runs in the background:
//
//   - One rewrite of an ask runs at a time (ask_rewrites): a request while a fresh run is
//     rewriting starts none and is answered that run's state, so a second press gets the first's
//     result. Each request is a writing_check_events row, rewrite_requested, with the person as
//     its reader.
//   - The run calls the component's Rewrite at once, on Dispatch's record alone, and its Preserve
//     says whether the rewrite keeps what a rewrite keeps.
//   - The rewrite is applied through the edit route's own writer (writeAskEdit), a decision
//     block's through rewriteDecisionBlock, only while the ask is open and its wording is the
//     wording the run read: an agent's edit during the run is never written over. Its ask.edited
//     holds the old wording, who asked, why and whether the agent's answer was read, and is quiet.
//   - Beside the model call, when a session opened the ask and the listener reads it live with a
//     host that advertises btw, Dispatch sends it one side question as its own system actor: a
//     message to that session, on its own conversation and not on the issue, whose text names the
//     ask (ask_rewrite_side_question.go). Once that question can have gone out, the run writes its
//     outcome, the applied rewrite or its failure, only after the question has settled: stored
//     with the run's row naming it, or none going out. An answer within the side question's wait
//     refines the applied rewrite with a second quiet ask.edited, while the ask still holds the
//     run's rewrite; else the refine writes nothing and fails nothing. The message thread keeps
//     the reply.
//   - A run that has not ended once it is older than askRewriteBound by the database's clock is
//     ended as failed, "the rewrite did not finish" (expireAskRewriteTx): by its own timer
//     (endAtBound), by a press that finds it, or by the maintenance pass for a run whose process
//     stopped. Every write that ends a run decides on its row under the ask's owner's lock, so of
//     the expiry and the run's own outcome the first to take that lock writes and the other
//     writes nothing, and a read reports the row as it was committed.
//
// The run emits ask.rewriting when it starts, then ask.edited or ask.rewrite_failed, all quiet:
// no session gets them as a card, and the browser's live socket carries them.

// rewriteRequestedRoute is the route a Rewrite request's writing_check_events row names.
const rewriteRequestedRoute = "/api/v1/asks/{id}/rewrites"

// reviewerActor is the actor Dispatch writes a Rewrite's side question, its applied edit and its
// failure as, and sends a definition's side question from: Dispatch itself.
var reviewerActor = model.Actor{Kind: "system", ID: "dispatch-reviewer"}

// askRewriteAnswer is what POST /asks/{id}/rewrites answers: the ask, whether this request started
// a rewrite or found one running, and the ask's rewrite as a read now carries it, with the trees
// of its original wording for a caller that sent `Dispatch-Trees: 1`.
type askRewriteAnswer struct {
	AskID   string         `json:"ask_id"`
	Started bool           `json:"started"`
	Rewrite askRewriteRead `json:"rewrite"`
}

// askRewriteStart is what a request of Rewrite found: the ask, whether the request started a
// rewrite, and the ask's rewrite, which the route answers in its read shape (askRewriteAnswer).
type askRewriteStart struct {
	askID   string
	started bool
	rewrite model.TextRewrite
}

// askRewriteRun is one run of a person's Rewrite: the ask, the run's id, which the ask's
// ask_rewrites row names while it is the run in progress, when its row says it started, the
// person who asked, the model the run calls (Rewrite and Define's model group, or the test model
// the request named, requestModel), and the side question an earlier run of the ask sent that
// still waits for its answer, nil for none.
type askRewriteRun struct {
	askID, run string
	started    time.Time
	person     model.Actor
	model      reviewer.Model
	waiting    *waitingSideQuestion
}

// The refusals of POST /asks/{id}/rewrites beside its path's and its caller's.
var (
	rewriteModelRefusal    = apicode.Refusal{Condition: apicode.RewriteModelUnconfigured, Code: apicode.RewriteNoModel}
	rewriteNotOpenRefusal  = apicode.Refusal{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen}
	rewriteApprovalRefusal = apicode.Refusal{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed}
)

// rewriteAsk is POST /asks/{id}/rewrites. Every request for an ask that exists is recorded,
// whatever came of it, once its transaction has ended.
func (s *server) rewriteAsk(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var base reviewer.Model
	if s.deps.RewriteDefine != nil {
		base = s.deps.RewriteDefine.config.Model
	}
	chosen, err := s.requestModel(r, base)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	start, project, found, err := s.startAskRewrite(r.Context(), person, r.PathValue("id"), chosen)
	if found {
		s.recordRewriteRequest(person, project)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The answer carries the original wording the request has just read, so its trees are read
	// where it stands, as every write's own answer is (shapeBuilt), once the transaction has ended.
	answer := askRewriteAnswer{AskID: start.askID, Started: start.started, Rewrite: askRewriteReadOf(start.rewrite)}
	shapeBuilt(wantsDisplayTrees(r), func(reader *displayTreeReader) {
		answer.Rewrite.register(reader, start.rewrite.Original)
	})
	WriteJSON(w, http.StatusAccepted, answer)
}

// startAskRewrite starts a run of person's Rewrite of the ask id with chosen, or answers the run
// that holds it: an open question alone is rewritten, an approval request never, and none at all
// where no model group for Rewrite and Define is set, which an ask that does not exist answers 404
// before. It decides on the ask as it stands under its owner's lock, so an answer, a decline or an
// agent's edit that committed while the request waited for that lock is what it reads, and the
// wording it keeps as the run's original is the ask's then. It answers the ask's project and
// whether the ask exists, for the request's record: once it has read the project, every refusal,
// the 410 of a deleted document among them, is of an ask that exists.
func (s *server) startAskRewrite(ctx context.Context, person model.Actor, id string, chosen reviewer.Model) (askRewriteStart, string, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return askRewriteStart{}, "", false, err
	}
	defer tx.Rollback(ctx)
	unlocked, err := s.loadAsk(ctx, tx, id)
	if err != nil {
		return askRewriteStart{}, "", false, err
	}
	project, err := readAskProject(ctx, tx, id)
	if err != nil {
		return askRewriteStart{}, "", false, err
	}
	// The owner first, as every write of an ask takes it, so the run's row and its event never
	// wait on a writer that holds the owner and waits on the ask. The ask is read again under it,
	// as applyAskRewrite reads it: the read above ran before the lock. A question held in,
	// anchored to or owned by a deleted document is refused 410 ARTIFACT_DELETED before its state
	// is read. The record's document check is shared with Define (refuseDeletedAskDocument).
	if _, _, err := ownerStatus(ctx, ownerOf(unlocked.IssueKey, unlocked.ArtifactID), lockedOwnerRead(tx), refusesDeleted); err != nil {
		return askRewriteStart{}, project, true, err
	}
	ask, document, scope, err := s.readAskForTransition(ctx, tx, id)
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	if err := document.deletedError(); err != nil {
		return askRewriteStart{}, project, true, err
	}
	if err := refuseDeletedAskDocument(ctx, tx, refs.AskScopeOf(ask, "")); err != nil {
		return askRewriteStart{}, project, true, err
	}
	switch {
	case s.deps.RewriteDefine == nil:
		return askRewriteStart{}, project, true, errorf(apicode.RewriteNoModel,
			"this deployment sets no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*)")
	case ask.Kind == "approval":
		return askRewriteStart{}, project, true, errorf(apicode.AskKindFixed,
			"an approval request is not rewritten: its question is Dispatch's own, and the document under approval is what its reader reads")
	case ask.State != "open":
		return askRewriteStart{}, project, true, errorf(apicode.AskNotOpen, "only an open question is rewritten")
	}
	original := askWordingRead(ask)
	encodedOriginal, err := encodeJSON(original)
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	encodedPerson, err := encodeJSON(person)
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	run := askRewriteRun{askID: ask.ID, run: uuid.NewString(), person: person, model: chosen}
	owner := ownerOf(ask.IssueKey, ask.ArtifactID)
	// A run past askRewriteBound is ended as failed before the row is read, as its own timer or the
	// maintenance pass would end it (expireAskRewriteTx), so the press takes the row from a
	// committed end and that end's event goes out with this run's.
	held, expired, err := s.expireAskRewriteTx(ctx, tx, owner, scope, ask.ID, "")
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	// A press while the run before still waits for the asking session's answer sends the session
	// no second question: this run waits for the answer to the one already out.
	if run.waiting, err = s.waitingAskRewriteQuestion(ctx, tx, ask.ID); err != nil {
		return askRewriteStart{}, project, true, err
	}
	var questionMessage *string
	if run.waiting != nil {
		questionMessage = &run.waiting.message
	}
	// The run takes the row unless a run holds it rewriting: a request while one runs is answered
	// that run's state and starts nothing. Every column a run writes but question_message starts
	// empty, so nothing of the run before reaches this one's card or record. question_message takes
	// the side question still out, in the transaction that found it waiting, so the row the next
	// press reads it from (waitingAskRewriteQuestion) names it whatever becomes of this run.
	err = tx.QueryRow(ctx, `
		insert into ask_rewrites (ask_id, run, state, asked_by, original, question_message)
		values ($1, $2, 'rewriting', $3, $4, $5)
		on conflict (ask_id) do update
		set run = excluded.run, state = 'rewriting', asked_by = excluded.asked_by, original = excluded.original,
			question_message = excluded.question_message, reason = null, calls = '[]', started_at = now(), finished_at = null,
			first_text_at = null, refined_at = null
		where ask_rewrites.state <> 'rewriting'
		returning started_at`,
		ask.ID, run.run, encodedPerson, encodedOriginal, questionMessage).Scan(&run.started)
	if errors.Is(err, pgx.ErrNoRows) {
		running, err := s.runningAskRewrite(ctx, tx, ask.ID)
		return askRewriteStart{askID: ask.ID, rewrite: running}, project, true, err
	}
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	rewrite := model.TextRewrite{State: model.RewriteRewriting, By: model.RewriteByPerson, At: run.started.UTC(), Original: original}
	event, err := s.appendEvent(ctx, tx, owner.event("ask.rewriting", person,
		model.AskRewriteEventPayload{ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID, Rewrite: rewrite, ScopeArtifactID: scope}))
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return askRewriteStart{}, project, true, err
	}
	if expired != nil {
		s.publish(ctx, *expired)
		s.log().Warn(askRewriteExpiredLine, "ask", ask.ID, "run", held.run, "by", "press")
	}
	s.publish(ctx, event)
	// The run sends the asking session its side question and appends the rewrite's events after
	// this answer (runAskRewrite), so the answer cannot name who the write reaches.
	partialWriteRecipients(ctx)
	s.detached.Go(func() { s.runAskRewrite(s.postContext(), run) })
	return askRewriteStart{askID: ask.ID, started: true, rewrite: rewrite}, project, true, nil
}

// postContext is the context a Rewrite's run and a request's own record of it run on: the
// server's lifetime, with none of the values of the request that set them off (its Idempotency-Key
// above all, which their writes must not bind its recovery point to), and its own transaction
// tracking.
func (s *server) postContext() context.Context {
	lifetime := s.lifetime
	if lifetime == nil {
		lifetime = context.Background()
	}
	return poolguard.WithTransactionTracking(lifetime)
}

// recordRewriteRequest records one Rewrite request in writing_check_events: rewrite_requested,
// with the person who asked as its reader, and the ask's project.
func (s *server) recordRewriteRequest(person model.Actor, project string) {
	event := store.WritingCheckEvent{
		Route: rewriteRequestedRoute, Method: http.MethodPost, ActorKind: person.Kind, ActorID: person.ID,
		Outcome: store.WritingCheckRewriteRequested, Reader: person.ID, Project: project,
	}
	if person.Act != nil {
		event.ActSession, event.TokenID = person.Act.Session, person.Act.TokenID
	}
	s.recordWritingCheck(s.postContext(), event)
}

// recordWritingCheck inserts one writing_check_events row, on the pool and outside any transaction
// of the request, dated by the server's clock (server.clock). A failure is logged: the row is a
// record of the request, and no request fails for it.
func (s *server) recordWritingCheck(ctx context.Context, event store.WritingCheckEvent) {
	if s.deps.Store == nil {
		return
	}
	event.At = s.clock().Now()
	if err := s.deps.Store.InsertWritingCheckEvent(ctx, event); err != nil {
		slog.Warn("dispatch: record a writing check event", "route", event.Method+" "+event.Route,
			"outcome", event.Outcome, "error", err)
	}
}

// runningAskRewrite is the rewrite the ask's running run carries, as a second request is answered.
func (s *server) runningAskRewrite(ctx context.Context, q queryer, askID string) (model.TextRewrite, error) {
	var (
		original  []byte
		startedAt time.Time
	)
	if err := q.QueryRow(ctx, `select original, started_at from ask_rewrites where ask_id = $1`, askID).Scan(&original, &startedAt); err != nil {
		return model.TextRewrite{}, err
	}
	rewrite := model.TextRewrite{State: model.RewriteRewriting, By: model.RewriteByPerson, At: startedAt.UTC()}
	if err := json.Unmarshal(original, &rewrite.Original); err != nil {
		return model.TextRewrite{}, fmt.Errorf("read the original of ask %s's rewrite: %w", askID, err)
	}
	return rewrite, nil
}

// askWordingRead is an ask's wording as a rewrite's original holds it: its question, options and
// choice, the options' words alone (reviewer.OptionWords).
func askWordingRead(ask model.Ask) model.TextWording {
	return model.TextWording{Body: ask.Question, Options: reviewer.OptionWords(ask.Options), Multiple: ask.Multiple}
}

// intervalOf is d as a Postgres interval, for a statement that compares a stored time with now().
func intervalOf(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

// runAskRewrite is one run of a person's Rewrite, in the background: the record, the component's
// Rewrite and Preserve on that record alone, while the asking session's side question goes out
// beside the model call (askRewriteSideQuestion), and, once that question has settled, the
// rewrite applied or the run failed with why; then, where the session answered within the side
// question's wait, the refine (refineAskRewrite). The run's own end at askRewriteBound is armed
// as it starts (endAtBound) and stopped once the run has committed its own outcome, the rewrite or
// its failure. Every way the first rewrite ends writes the run's row and appends its quiet event
// only while the run still holds the row rewriting, as its write reads it under the ask's owner's
// lock, so a run its bound ended first writes no outcome of its own. The row keeps every model
// call the run made, and the run logs its record once it ends.
func (s *server) runAskRewrite(ctx context.Context, run askRewriteRun) {
	began := s.clock().Now()
	deadline := began.Add(sideQuestionWait)
	bounded, stopBound := s.endAtBound(run, began)
	// Once the run's own failure has committed, its end at the bound would only take the ask's
	// owner's lock behind that owner's writers to find the row moved on.
	fail := func(reason string) {
		if s.failAskRewrite(ctx, run, reason) {
			stopBound()
		}
	}
	var (
		outcome = "failed"
		calls   []reviewer.Call
		applied askRewriteWrite
		refined time.Time
	)
	defer func() {
		record := s.modelAidRecord("rewrite", run.run, calls)
		record.Outcome, record.Started = outcome, run.started
		if !applied.at.IsZero() {
			// The rewrite shows whole, so its first words and the whole answer are one write.
			record.FirstText = applied.at.Sub(run.started)
			record.Whole = record.FirstText
		}
		if !refined.IsZero() {
			record.Refined = refined.Sub(run.started)
		}
		modelrun.Log(s.log(), record)
	}()
	subject, err := reviewer.AskSubject(ctx, s.deps.Store, run.askID)
	if err != nil {
		fail("Dispatch could not read the question")
		slog.Warn("dispatch: read an ask to rewrite", "ask", run.askID, "error", err)
		return
	}
	subject.Reader = run.person.ID
	record, err := reviewer.BuildRecord(ctx, s.deps.Store, subject)
	if err != nil {
		fail("Dispatch could not read the record of the question")
		slog.Warn("dispatch: read the record of an ask to rewrite", "ask", run.askID, "error", err)
		return
	}
	// The side question goes out on a goroutine of its own, so on a context that tracks its own
	// transactions (postContext), and its wait ends with the run, so a run that ends before the
	// answer could be read leaves no wait behind it.
	asking := s.postContext()
	waiting, stopWaiting := context.WithCancel(asking)
	defer stopWaiting()
	answers, settled := s.askRewriteSideQuestion(asking, waiting, run, subject, deadline)
	rd := s.deps.RewriteDefine
	rewritten, err := reviewer.Rewrite(ctx, run.model, rd.config.Rules, record, reviewer.Answer{})
	calls = rewritten.Calls
	s.recordAskRewriteCalls(ctx, run, calls)
	if !s.awaitSideQuestionSettled(run, settled, bounded) {
		return
	}
	if reason, ended := rewriteTrouble(run.askID, rewritten, err); reason != "" {
		outcome = ended
		fail(reason)
		return
	}
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.person}
	applied, reason, err := s.applyAskRewrite(ctx, run, subject.Text, rewritten.Text, edit)
	switch {
	case err != nil:
		fail("Dispatch could not write the rewrite")
		slog.Warn("dispatch: write an ask's rewrite", "ask", run.askID, "error", err)
		return
	case reason != "":
		outcome = "not_applied"
		fail(reason)
		return
	case applied.at.IsZero():
		// Another run took the row, or this run's end at its bound came first, or it is past that
		// bound: either way its rewrite is no longer the ask's to show, and the end at the bound,
		// still armed, records the last.
		outcome = "not_applied"
		return
	}
	stopBound()
	outcome = "rewritten"
	side := <-answers
	if side.answer.Text == "" {
		return
	}
	// A refine the ask no longer takes would spend a model call on nothing; the write checks
	// again under the owner's lock, since the ask can still change while the refine is made.
	if takes, reason, err := s.refineTakes(ctx, run, applied); err != nil || !takes {
		slog.Info("dispatch: a rewrite's refine was not made", "ask", run.askID, "reason", reason, "error", err)
		return
	}
	refine, err := reviewer.Rewrite(ctx, run.model, rd.config.Rules, record, side.answer)
	calls = append(calls, refine.Calls...)
	s.recordAskRewriteCalls(ctx, run, calls)
	refined = s.refineAskRewrite(ctx, run, applied, side, refine, err)
}

// refineAskRewrite writes the run's refine, the rewrite that read the asking session's answer
// (side), over the run's applied rewrite, and answers when it was written. A refine that cannot
// be made, or that the ask no longer takes (applyAskRewriteRefine), writes nothing a person sees:
// it logs why and answers the zero time, and the run stays rewritten.
func (s *server) refineAskRewrite(ctx context.Context, run askRewriteRun, applied askRewriteWrite, side sideAnswer, refine reviewer.Rewritten, made error) time.Time {
	reason, _ := rewriteTrouble(run.askID, refine, made)
	var (
		written askRewriteWrite
		err     error
	)
	if reason == "" {
		edit := model.AskRewriteEdit{
			By: model.RewriteByPerson, AskedBy: run.person, AgentAnswer: true, QuestionMessage: side.message,
			Original: &applied.original,
		}
		written, reason, err = s.applyAskRewriteRefine(ctx, run, applied, refine.Text, edit)
	}
	switch {
	case err != nil:
		slog.Warn("dispatch: write a rewrite's refine", "ask", run.askID, "error", err)
	case reason != "":
		slog.Info("dispatch: a rewrite's refine was not written", "ask", run.askID, "reason", reason)
	}
	return written.at
}

// rewriteTrouble is why a rewrite the component made, or failed to make, is not written, and the
// outcome a run that ends on it records: failed where the model or Dispatch failed, not_applied
// where the rewrite breaks what a rewrite keeps or a bound of a question. Both are "" for a
// rewrite that may be written.
func rewriteTrouble(askID string, rewritten reviewer.Rewritten, err error) (reason, outcome string) {
	var failed *reviewer.ModelError
	switch {
	case errors.As(err, &failed):
		return "the model gave no rewrite: " + modelFailure(failed), "failed"
	case err != nil:
		slog.Warn("dispatch: rewrite an ask", "ask", askID, "error", err)
		return "the rewrite could not be made", "failed"
	case rewritten.NotApplied != nil:
		return rewritten.NotApplied.Reason, "not_applied"
	}
	if err := validateAskQuestion(rewritten.Text.Body); err != nil {
		return "the rewrite breaks a bound of a question: " + err.Error(), "not_applied"
	}
	if err := validateAskWording(rewritten.Text.Body, rewritten.Text.Options); err != nil {
		return "the rewrite breaks a bound of a question: " + err.Error(), "not_applied"
	}
	return "", ""
}

// recordAskRewriteCalls keeps the model calls of the run in its ask_rewrites row, as a
// definition keeps its own: what each was for, the deployment, the model the provider served and
// the tokens it used. A row another run took keeps its own calls.
func (s *server) recordAskRewriteCalls(ctx context.Context, run askRewriteRun, calls []reviewer.Call) {
	if len(calls) == 0 {
		return
	}
	encoded, err := encodeJSON(callsOf(calls))
	if err == nil {
		_, err = s.deps.Store.Pool.Exec(ctx, `update ask_rewrites set calls = $3 where ask_id = $1 and run = $2`, run.askID, run.run, encoded)
	}
	if err != nil {
		slog.Warn("dispatch: record a rewrite's model calls", "ask", run.askID, "error", err)
	}
}

// reviewerCall is one model call a rewrite or a definition made, as its record keeps it: what it
// was for, the deployment its request named, the tries it made where it asked again after a
// malformed reply (absent for one), the model id the provider served, the tokens the provider
// reported over its tries (the prompt, the reply, and the prompt tokens written to and read from
// its cache), and the fault it ended on, "" for none.
type reviewerCall struct {
	Purpose          string `json:"purpose"`
	Deployment       string `json:"deployment"`
	Attempts         int    `json:"attempts,omitempty"`
	Served           string `json:"served"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	Fault            string `json:"fault,omitempty"`
}

// callsOf is calls as a record keeps them (reviewerCall). The served model is the provider's
// text, so it is kept with line feeds alone (pmdoc.LineFeeds), as every text a write stores is;
// the deployment is the configured one and is kept as it is.
func callsOf(calls []reviewer.Call) []reviewerCall {
	read := make([]reviewerCall, len(calls))
	for i, call := range calls {
		read[i] = reviewerCall{
			Purpose: call.Purpose, Deployment: call.Deployment, Served: pmdoc.LineFeeds(call.Served),
			InputTokens: call.Usage.Input, OutputTokens: call.Usage.Output,
			CacheWriteTokens: call.Usage.CacheWrite, CacheReadTokens: call.Usage.CacheRead,
			Fault: string(call.Fault),
		}
		if call.Attempts > 1 {
			read[i].Attempts = call.Attempts
		}
	}
	return read
}

// modelFailure says why a model call gave no usable answer, as a failed rewrite's reason does.
func modelFailure(failed *reviewer.ModelError) string {
	switch {
	case failed.Err != nil && errors.Is(failed.Err, context.DeadlineExceeded):
		return "it did not answer in time"
	case failed.Err != nil:
		return "the call failed"
	}
	return string(failed.Fault)
}

// askAddress is the ask's `dispatch://` address, under its issue or its project document
// (refs.AskRef), or its bare id where no address names it.
func (s *server) askAddress(ctx context.Context, id string) string {
	var issueKey, project, slug string
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(k.issue_key, ''), coalesce(a.project_key, ''), coalesce(a.slug, '')
		from asks k left join artifacts a on a.id = k.artifact_id
		where k.id = $1::uuid`, id).Scan(&issueKey, &project, &slug); err != nil {
		return id
	}
	if address := refs.AskRef(text.Ref{IssueKey: issueKey, Project: project, Document: slug, ID: id}); address != "" {
		return address
	}
	return id
}

// askRewriteWrite is what a run's write into its ask did: when it was written (the transaction's
// now()), the ask's edited_at after it, and the wording before it; the zero value where it wrote
// nothing.
type askRewriteWrite struct {
	at       time.Time
	editedAt string
	original model.TextWording
}

// askRewriteRunRow is the ask's ask_rewrites row as a run's write reads it (readAskRewriteRunRow):
// the run that holds it, its state, when the run started, and the database's clock as the read
// ran.
type askRewriteRunRow struct {
	run, state    string
	startedAt, at time.Time
}

// readAskRewriteRunRow reads the ask's ask_rewrites row on q. Its clock is clock_timestamp() and
// not the transaction's start, so a test of the run's age made after a wait for a lock reads the
// time after that wait.
func readAskRewriteRunRow(ctx context.Context, q queryer, askID string) (askRewriteRunRow, error) {
	var row askRewriteRunRow
	err := q.QueryRow(ctx, `select run::text, state, started_at, clock_timestamp() from ask_rewrites where ask_id = $1`, askID).Scan(
		&row.run, &row.state, &row.startedAt, &row.at)
	return row, err
}

// rewriting says whether run holds the row rewriting.
func (row askRewriteRunRow) rewriting(run string) bool {
	return row.run == run && row.state == model.RewriteRewriting
}

// left is how long the run that holds the row has until askRewriteBound, by the database's clock
// as the row was read: zero or less once the bound has passed. It is the one test of a run's age
// that decides anything: the apply refuses a run with none left, and the expiry ends it
// (expireAskRewriteTx).
func (row askRewriteRunRow) left() time.Duration {
	return row.startedAt.Add(askRewriteBound()).Sub(row.at)
}

// applyAskRewrite writes rewrite into the ask as the run's first rewrite (writeRunRewrite). It
// writes nothing, and answers no reason, where the run no longer holds the ask's row rewriting or
// has passed askRewriteBound, which its end at the bound then records (endAtBound); it writes
// nothing, and answers why, where the ask is no longer open or its wording is no longer read, the
// wording the run read. The run's row becomes rewritten, with when its words were stored.
func (s *server) applyAskRewrite(ctx context.Context, run askRewriteRun, read, rewrite reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, rewrite, record, func(row askRewriteRunRow) (bool, string) {
		// By its state alone a run that took the lock past its bound could still apply. No rewrite
		// lands once the database's clock is past the bound, which is also what a read of an older
		// build, still serving during a rollout, reports by the row's age.
		return row.rewriting(run.run) && row.left() > 0, ""
	}, func(ask model.Ask) (bool, string) {
		switch {
		case ask.State != "open":
			return false, "the question was answered or closed while it was rewritten"
		case !sameAskWording(ask, read):
			return false, "the asking agent changed the question while it was rewritten"
		}
		return true, ""
	}, func(written askRewriteWrite) (string, []any) {
		return `update ask_rewrites set state = 'rewritten', finished_at = $3, first_text_at = $3
			where ask_id = $1 and run = $2 and state = 'rewriting'`, []any{run.askID, run.run, written.at}
	})
}

// applyAskRewriteRefine writes refined into the ask as the run's refine over applied, its first
// rewrite (writeRunRewrite), only while the run holds the row rewritten (refineHolds) and the ask
// takes it (refineTake). Else it writes nothing and answers why. The run's row keeps when the
// refine was stored. The refine is an edit like any other: an answer to the wording before it is
// refused ASK_EDITED, since the person did not read the refine.
func (s *server) applyAskRewriteRefine(ctx context.Context, run askRewriteRun, applied askRewriteWrite, refined reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, refined, record, func(row askRewriteRunRow) (bool, string) {
		return refineHolds(run, row)
	}, func(ask model.Ask) (bool, string) {
		return refineTake(applied, ask)
	}, func(written askRewriteWrite) (string, []any) {
		return `update ask_rewrites set refined_at = $3 where ask_id = $1 and run = $2`, []any{run.askID, run.run, written.at}
	})
}

// refineHolds says whether the run's row still takes its refine, and else why not: only while the
// run holds it and is rewritten.
func refineHolds(run askRewriteRun, row askRewriteRunRow) (bool, string) {
	if row.run != run.run || row.state != model.RewriteRewritten {
		return false, "another run holds the ask's rewrite"
	}
	return true, ""
}

// refineTake says whether the ask takes the run's refine over applied, and else why not: only
// while the ask is open and nothing has edited it since the run's first rewrite, its edited_at
// still the one applied left.
func refineTake(applied askRewriteWrite, ask model.Ask) (bool, string) {
	switch {
	case ask.State != "open":
		return false, "the question was answered or closed before the refine"
	case ask.EditedAt == nil || *ask.EditedAt != applied.editedAt:
		return false, "the question was edited after its rewrite"
	}
	return true, ""
}

// refineTakes reads the ask and the run's row outside any transaction and says whether the run's
// refine over applied would be written now (refineHolds, refineTake), and else why not.
func (s *server) refineTakes(ctx context.Context, run askRewriteRun, applied askRewriteWrite) (bool, string, error) {
	ask, err := s.loadAsk(ctx, s.deps.Store.Pool, run.askID)
	if err != nil {
		return false, "", err
	}
	row, err := readAskRewriteRunRow(ctx, s.deps.Store.Pool, run.askID)
	if err != nil {
		return false, "", err
	}
	if holds, reason := refineHolds(run, row); !holds {
		return false, reason, nil
	}
	takes, reason := refineTake(applied, ask)
	return takes, reason, nil
}

// errAskRewriteRowMoved is a write's own refusal of a run's row it no longer finds as it tested
// it: the write's transaction rolls back, and the run takes it as nothing written.
var errAskRewriteRowMoved = errors.New("the run no longer holds its ask's rewrite as tested")

// askRewriteRowMarked refuses a write of a run's row that matched no row (errAskRewriteRowMoved).
func askRewriteRowMarked(tag pgconn.CommandTag) error {
	if tag.RowsAffected() == 0 {
		return errAskRewriteRowMoved
	}
	return nil
}

// writeRunRewrite writes rewrite into the ask as an edit of the run's, in one transaction with the
// run's row: through rewriteDecisionBlock for a decision block, else through the edit route's
// writer (writeAskEdit), as Dispatch's quiet edit carrying record. holds tests the run's row
// right after the ask's owner's lock, before any document read, and takes the ask; each says
// whether the edit is written, and else why not, "" for no reason. A refusal of the edit path,
// the document's or the route's own (askRewriteRefusal), is a reason too, and so is the 410
// ARTIFACT_DELETED of a document a delete marked during the run. mark answers the statement that
// marks the run's row in the same transaction, and its arguments, from what was written; a mark
// that matches no row rolls the transaction back, and it answers nothing written. Everything up to
// Commit is the read phase (Docs.Join): the edit and the run's row queue their writes on the
// ledger, and Commit sends them as one batch.
func (s *server) writeRunRewrite(ctx context.Context, run askRewriteRun, rewrite reviewer.Text, record model.AskRewriteEdit,
	holds func(askRewriteRunRow) (bool, string), takes func(model.Ask) (bool, string),
	mark func(askRewriteWrite) (string, []any)) (askRewriteWrite, string, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return askRewriteWrite{}, "", err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	unlocked, err := s.loadAsk(ctx, tx, run.askID)
	if err != nil {
		return askRewriteWrite{}, "", err
	}
	// A question held in, anchored to or owned by a document deleted during the run takes no
	// rewrite, as startAskRewrite refuses one. Each 410 ARTIFACT_DELETED is the run's reason
	// (askRewriteRefusal), so the person reads who deleted the document and when.
	refused := func(err error) (askRewriteWrite, string, error) {
		if reason := s.askRewriteRefusal(err); reason != "" {
			return askRewriteWrite{}, reason, nil
		}
		return askRewriteWrite{}, "", err
	}
	if _, _, err := ownerStatus(documentCtx, ownerOf(unlocked.IssueKey, unlocked.ArtifactID), lockedOwnerRead(tx), refusesDeleted); err != nil {
		return refused(err)
	}
	// The run's row is tested first under the ask's owner's lock, which every write that ends a
	// run holds first (endAskRewriteTx, startAskRewrite), so it takes no row lock: of the expiry
	// and this write, the one that took the lock first decides.
	row, err := readAskRewriteRunRow(ctx, tx, run.askID)
	if err != nil {
		return askRewriteWrite{}, "", err
	}
	if write, reason := holds(row); !write {
		return askRewriteWrite{}, reason, nil
	}
	ask, document, scope, err := s.readAskForTransition(documentCtx, tx, run.askID)
	if err != nil {
		return askRewriteWrite{}, "", err
	}
	if err := document.deletedError(); err != nil {
		return refused(err)
	}
	if err := refuseDeletedAskDocument(documentCtx, tx, refs.AskScopeOf(ask, "")); err != nil {
		return refused(err)
	}
	if write, reason := takes(ask); !write {
		return askRewriteWrite{}, reason, nil
	}
	var (
		rewritten model.Ask
		previous  = model.NewAskEditPrevious(ask)
		event     *model.Event
	)
	if ask.BlockID != nil {
		rewritten, event, err = s.rewriteDecisionBlock(documentCtx, tx, ledger, ask, scope, rewrite, record)
	} else {
		rewritten, _, event, err = s.writeAskEdit(documentCtx, tx, ledger, ask, scope, rewriteWording(rewrite), reviewerActor, &record)
	}
	if reason := s.askRewriteRefusal(err); reason != "" {
		return askRewriteWrite{}, reason, nil
	}
	if err != nil {
		return askRewriteWrite{}, "", err
	}
	at, err := ledger.Now(ctx)
	if err != nil {
		return askRewriteWrite{}, "", err
	}
	written := askRewriteWrite{
		at: at, editedAt: *rewritten.EditedAt,
		original: model.TextWording{Body: previous.Question, Options: previous.Options, Multiple: previous.Multiple},
	}
	statement, args := mark(written)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", statement, args...).Exec(askRewriteRowMarked)
		return nil
	}); err != nil {
		return askRewriteWrite{}, "", err
	}
	if err := ledger.Commit(ctx); errors.Is(err, errAskRewriteRowMoved) {
		return askRewriteWrite{}, "", nil
	} else if err != nil {
		return askRewriteWrite{}, "", err
	}
	s.publish(ctx, *event)
	s.storeDisplayTrees(ctx, rewritten.ID, texttrees.AskWrittenTexts(
		texttrees.AskWrittenTexts(nil, rewritten.Question, rewritten.Options), previous.Question, previous.Options)...)
	return written, "", nil
}

// sameAskWording reports whether ask's question, options and choice are read's.
func sameAskWording(ask model.Ask, read reviewer.Text) bool {
	if ask.Question != read.Body || ask.Multiple != read.Multiple || len(ask.Options) != len(read.Options) {
		return false
	}
	for i, option := range ask.Options {
		if option.Label != read.Options[i].Label || option.Description != read.Options[i].Description {
			return false
		}
	}
	return true
}

// rewriteDecisionBlock writes a person's rewrite of a decision block through the edit route's
// writer (writeAskEdit) into the ask's `:::ask` block, which the document's next version holds,
// and into its row, and the quiet ask.edited it appends holds the original wording (previous),
// who asked for the rewrite and why (record). Dispatch itself writes it (reviewerActor), so the
// document's version and the event name Dispatch; record.AskedBy names who asked. The rewrite
// read the block's question as the document holds it, in markdown (reviewer.BuildRecord), so its
// question is written back as markdown, its pictures, links and marks with it, while the row takes
// the plain text the block parses back to; a rewrite that would drop a picture or a link the block
// holds is refused, as *docs.ErrAskBlockUnrepresentable, which askRewriteRefusal gives as the reason
// it was not applied. ctx is the document context of tx's ledger (docs.API.Join), whose writes
// the rewrite queues on ledger, and the caller has taken the ask's owner's lock and read the ask
// under it; it publishes the event once its Commit has run the write phase.
func (s *server) rewriteDecisionBlock(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, scope string, rewrite reviewer.Text, record model.AskRewriteEdit) (model.Ask, *model.Event, error) {
	if ask.BlockID == nil {
		return model.Ask{}, nil, fmt.Errorf("ask %q is no decision block", ask.ID)
	}
	wording := rewriteWording(rewrite)
	wording.QuestionMarkdown = true
	rewritten, _, event, err := s.writeAskEdit(ctx, tx, ledger, ask, scope, wording, reviewerActor, &record)
	return rewritten, event, err
}

// rewriteWording is a rewrite's wording as an edit of an ask writes it: its question, with the
// line feeds a block's text reaches the parser with (pmdoc.LineFeeds), its choice, and, where it
// names them, its options' labels and descriptions with no id, since a stored ask's option ids
// are the index's to mint.
func rewriteWording(rewrite reviewer.Text) askWording {
	question, multiple := pmdoc.LineFeeds(rewrite.Body), rewrite.Multiple
	wording := askWording{Question: &question, Multiple: &multiple}
	if rewrite.Options != nil {
		options := make([]model.AskOption, len(rewrite.Options))
		for i, option := range rewrite.Options {
			options[i] = model.AskOption{Label: pmdoc.LineFeeds(option.Label), Description: pmdoc.LineFeeds(option.Description)}
		}
		wording.Options = &options
	}
	return wording
}

// handlerRefusal is how a route would answer a handler's error: its status, and the code and the
// message it is refused with, under /api/v1's names (handlerRefusalOf).
type handlerRefusal struct {
	status        int
	code, message string
}

// handlerRefusalOf is how a route answers err, as writeHandlerError writes it: the one decision
// every route's answer is written from, read here by a caller that needs the status and the words
// a route would answer an error with, without answering it (a Rewrite's run, askRewriteRefusal).
// It writes the answer into an errorAnswer and reads it back, under /api/v1, as a caller with no
// request is answered; the message is the same in both versions.
func (s *server) handlerRefusalOf(err error) handlerRefusal {
	answer := &errorAnswer{header: http.Header{}, status: http.StatusOK}
	s.writeHandlerError(answer, nil, err)
	var body errorBody
	if decodeErr := json.Unmarshal(answer.body.Bytes(), &body); decodeErr != nil {
		return handlerRefusal{status: http.StatusInternalServerError, code: apicode.InternalError.V1Name(), message: err.Error()}
	}
	return handlerRefusal{status: answer.status, code: body.Code, message: body.Error}
}

// askRewriteRefusal is why the edit path refused to write a person's Rewrite into a decision block
// or an ask, as the failed rewrite's reason; "" for an error that is no such refusal. A decision
// block that cannot hold the rewrite says so. Any other refusal the edit route would answer below
// 500 (handlerRefusalOf), a document's refusal as much as the handler's own, is refused with the
// message that route would answer, one a later write could clear among them (a full queue of
// conditional edits, a document a newer build wrote, a history that does not load): no later write
// takes a person's Rewrite up again, so the person reads why it was not written rather than
// Dispatch's own failure.
func (s *server) askRewriteRefusal(err error) string {
	if err == nil {
		return ""
	}
	var (
		unrepresentable *docs.ErrAskBlockUnrepresentable
		invalid         *docs.ErrInvalidAskBlock
	)
	switch {
	case errors.As(err, &unrepresentable):
		return "the decision block cannot hold the rewrite: " + unrepresentable.Reason
	case errors.As(err, &invalid):
		return "the decision block cannot hold the rewrite: " + invalid.Error()
	}
	if refusal := s.handlerRefusalOf(err); refusal.status < http.StatusInternalServerError {
		return refusal.message
	}
	return ""
}

// failAskRewrite ends the run as failed with reason, which the card shows as the failed rewrite's
// tooltip: the run's row records it and a quiet ask.rewrite_failed carries the ask's rewrite as a
// read now gives it (writeAskRewriteFailure). It answers whether it wrote that failure. A run
// whose row another run took, or whose end at its bound came first (expireAskRewrite), records
// nothing.
func (s *server) failAskRewrite(ctx context.Context, run askRewriteRun, reason string) bool {
	wrote, err := s.writeAskRewriteFailure(ctx, run, reason)
	if err != nil {
		slog.Warn("dispatch: record a failed rewrite", "ask", run.askID, "reason", reason, "error", err)
	}
	return wrote
}

// writeAskRewriteFailure writes the run's own failure (endAskRewriteTx) under the ask's owner's
// lock (endAskRewriteUnderLock), and answers whether it wrote it. It tests no age: a run's own
// failure past askRewriteBound that takes the lock before the run's end at the bound is what a
// read then reports.
func (s *server) writeAskRewriteFailure(ctx context.Context, run askRewriteRun, reason string) (bool, error) {
	return s.endAskRewriteUnderLock(ctx, run.askID, lockedOwnerRead, func(tx pgx.Tx, owner owner, scope string) (*model.Event, error) {
		return s.endAskRewriteTx(ctx, tx, owner, scope, run.askID, run.run, reason)
	})
}

// askRewriteExpiredLine is the line logged, with the ask, the run and what ended it, once a run
// past askRewriteBound has been ended as failed.
const askRewriteExpiredLine = "dispatch: a rewrite run outlived its bound and is recorded failed"

// expireAskRewrite is the end of the run run of the ask askID once it has outlived
// askRewriteBound, in a transaction of its own that takes the ask's owner's lock through lock
// (endAskRewriteUnderLock) and decides under it (expireAskRewriteTx). It answers whether it ended
// the run and, where the run still holds the row rewriting inside its bound, how long it has left;
// zero where the row has moved on. Its triggers are the run's own timer (endAtBound), which waits
// for the lock (lockedOwnerRead), and the maintenance pass (expireLeftAskRewrites), which leaves a
// busy owner to its next pass (triedOwnerRead); a press ends such a run in its own transaction.
func (s *server) expireAskRewrite(ctx context.Context, askID, run string, lock func(pgx.Tx) ownerRead) (bool, time.Duration, error) {
	var left time.Duration
	ended, err := s.endAskRewriteUnderLock(ctx, askID, lock, func(tx pgx.Tx, owner owner, scope string) (*model.Event, error) {
		row, event, err := s.expireAskRewriteTx(ctx, tx, owner, scope, askID, run)
		if event == nil && row.rewriting(run) {
			left = row.left()
		}
		return event, err
	})
	return ended, left, err
}

// endAskRewriteUnderLock runs end in a transaction of its own, which takes the ask's owner's lock
// first through lock and holds it to its commit, and publishes the event end answers once it has
// committed. It answers whether end wrote one.
func (s *server) endAskRewriteUnderLock(ctx context.Context, askID string, lock func(pgx.Tx) ownerRead, end func(pgx.Tx, owner, string) (*model.Event, error)) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	owner, scope, err := s.loadAskOwnerAndScope(ctx, tx, askID)
	if err != nil {
		return false, err
	}
	// The end writes no text of the ask's document, so it is recorded on a deleted one too.
	if _, _, err := ownerStatus(ctx, owner, lock(tx), readsDeleted); err != nil {
		return false, err
	}
	event, err := end(tx, owner, scope)
	if err != nil || event == nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	s.publish(ctx, *event)
	return true, nil
}

// endAskRewriteTx ends the run run of the ask askID as failed with reason, in tx, which holds the
// lock of the ask's owner (owner, with the ask's scope), only where the run still holds the row
// rewriting. It appends the run's quiet ask.rewrite_failed and answers it, to publish once tx
// commits; where no row matches it writes nothing and answers nil.
func (s *server) endAskRewriteTx(ctx context.Context, tx pgx.Tx, owner owner, scope, askID, run, reason string) (*model.Event, error) {
	var (
		original   []byte
		finishedAt time.Time
	)
	err := tx.QueryRow(ctx, `
		update ask_rewrites set state = 'failed', reason = $3, finished_at = clock_timestamp()
		where ask_id = $1 and run = $2 and state = 'rewriting'
		returning original, finished_at`, askID, run, reason).Scan(&original, &finishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rewrite := model.TextRewrite{State: model.RewriteFailed, By: model.RewriteByPerson, At: finishedAt.UTC(), Reason: reason}
	if err := json.Unmarshal(original, &rewrite.Original); err != nil {
		return nil, err
	}
	event, err := s.appendEvent(ctx, tx, owner.event("ask.rewrite_failed", reviewerActor,
		model.AskRewriteEventPayload{ID: askID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Rewrite: rewrite, ScopeArtifactID: scope}))
	if err != nil {
		return nil, err
	}
	return &event, nil
}

// expireAskRewriteTx ends, in tx under the ask's owner's lock, the run that holds the ask's row
// rewriting once it has no time left by the database's clock as the row is read under that lock
// (askRewriteRunRow.left): failed with askRewriteStopped (endAskRewriteTx). run is the run to end,
// "" for whichever run holds the row, as a press ends it. It answers the row as it read it, and
// the event to publish once tx commits, nil where it ended no run.
func (s *server) expireAskRewriteTx(ctx context.Context, tx pgx.Tx, owner owner, scope, askID, run string) (askRewriteRunRow, *model.Event, error) {
	row, err := readAskRewriteRunRow(ctx, tx, askID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return row, nil, nil
	case err != nil:
		return row, nil, err
	case (run != "" && row.run != run) || row.state != model.RewriteRewriting || row.left() > 0:
		return row, nil, nil
	}
	event, err := s.endAskRewriteTx(ctx, tx, owner, scope, askID, row.run, askRewriteStopped)
	return row, event, err
}
