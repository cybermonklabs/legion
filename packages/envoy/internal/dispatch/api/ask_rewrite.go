package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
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
// open question, and GET /asks/{id}/rewrites/stream, its draft as the model writes it. The route
// answers at once and the rewrite runs in the background:
//
//   - One rewrite of an ask runs at a time (ask_rewrites): a request while a run still runs
//     (stoppedRun) starts none and is answered that run's state, so a second press gets the
//     first's result. Each request is a writing_check_events row, rewrite_requested, with the
//     person as its reader.
//   - The run calls the component's Rewrite at once, on Dispatch's record alone, and its Preserve
//     says whether the rewrite keeps what a rewrite keeps. Its row holds the draft so far while
//     the model writes it, which the stream route serves, and a heartbeat while the run runs.
//   - The rewrite is applied through the edit route's own writer (writeAskEdit), a decision
//     block's through rewriteDecisionBlock, only while the ask is open and its wording is the
//     wording the run read: an agent's edit during the run is never written over. Its ask.edited
//     holds the old wording, who asked, why and whether the agent's answer was read, and is quiet.
//   - Beside the model call, when a session opened the ask and the listener reads it live with a
//     host that advertises btw, Dispatch sends it one side question as its own system actor: a
//     message to that session, on its own conversation and not on the issue, whose text names the
//     ask (createStoredMessage). An answer within the side question's wait refines the applied
//     rewrite with a second quiet ask.edited, while the ask still holds the run's rewrite; else the
//     refine writes nothing and fails nothing. The message thread keeps the reply.
//
// The run emits ask.rewriting when it starts, then ask.edited or ask.rewrite_failed, all quiet:
// no session gets them as a card, and the browser's live socket carries them.

// rewriteRequestedRoute is the route a Rewrite request's writing_check_events row names.
const rewriteRequestedRoute = "/api/v1/asks/{id}/rewrites"

// sideQuestionPoll is how often a run looks for the asking session's answer to its side question.
const sideQuestionPoll = 250 * time.Millisecond

// reviewerActor is the actor Dispatch writes a Rewrite's side question, its applied edit and its
// failure as, and sends a definition's side question from: Dispatch itself.
var reviewerActor = model.Actor{Kind: "system", ID: "dispatch-reviewer"}

// askRewriteAnswer is what POST /asks/{id}/rewrites answers: the ask, whether this request started
// a rewrite or found one running, and the ask's rewrite as a read now carries it.
type askRewriteAnswer struct {
	AskID   string            `json:"ask_id"`
	Started bool              `json:"started"`
	Rewrite model.TextRewrite `json:"rewrite"`
}

// askRewriteRun is one run of a person's Rewrite: the ask, the run's id, which the ask's
// ask_rewrites row names while it is the run in progress, when its row says it started, the
// person who asked, the instructions they gave it, "" for none, the model the run calls (Rewrite
// and Define's model group, or the test model the request named, requestModel), and the side
// question an earlier run of the ask sent that still waits for its answer, nil for none.
type askRewriteRun struct {
	askID, run   string
	started      time.Time
	person       model.Actor
	instructions string
	model        reviewer.Model
	waiting      *waitingSideQuestion
}

// waitingSideQuestion is a side question a run sent the asking session that has no answer yet and
// whose wait has not ended: its message, its words and when its wait ends on the server's clock.
type waitingSideQuestion struct {
	message, question string
	deadline          time.Time
}

// The refusals of POST /asks/{id}/rewrites beside its path's and its caller's.
var (
	rewriteModelRefusal    = apicode.Refusal{Condition: apicode.RewriteModelUnconfigured, Code: apicode.RewriteNoModel}
	rewriteNotOpenRefusal  = apicode.Refusal{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen}
	rewriteApprovalRefusal = apicode.Refusal{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed}
)

// rewriteAsk is POST /asks/{id}/rewrites. Its optional body's instructions, more than their bound
// once trimmed, are refused before the ask is read. Every other request for an ask that exists is
// recorded, whatever came of it, once its transaction has ended.
func (s *server) rewriteAsk(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input askRewriteInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	instructions, err := rewriteInstructions(input.Instructions)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
	answer, project, found, err := s.startAskRewrite(r.Context(), person, r.PathValue("id"), instructions, chosen)
	if found {
		s.recordRewriteRequest(person, project)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, answer)
}

// rewriteInstructions is the instructions a Rewrite's body gave as its run keeps them: trimmed of
// the white space at both ends, with line feeds alone (pmdoc.LineFeeds), "" for none. More than
// rewriteInstructionsMax code points once trimmed is 400 REWRITE_INSTRUCTIONS_TOO_LONG.
func rewriteInstructions(given string) (string, error) {
	instructions := strings.TrimSpace(given)
	if count := utf8.RuneCountInString(instructions); count > rewriteInstructionsMax {
		return "", errorf(apicode.RewriteInstructionsTooLong, "%s",
			routeDescriptionNumbers.Sprintf("a Rewrite's instructions hold at most %d characters, and these hold %d", rewriteInstructionsMax, count))
	}
	return pmdoc.LineFeeds(instructions), nil
}

// draftStreamPoll is how often a draft stream reads its run's row (draftstream.Options.Poll).
const draftStreamPoll = 200 * time.Millisecond

// streamAskRewrite is GET /asks/{id}/rewrites/stream: the draft of the ask's Rewrite as the model
// writes it (draftstream.Serve), to a caller who reads the ask, as {"body": <question so far>},
// until the run no longer runs or the run's bound passed. An ask of a project the caller does not
// read answers as one that does not exist, and an ask with no run in progress one end frame.
func (s *server) streamAskRewrite(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingReader(w, r); !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	id := r.PathValue("id")
	if !s.readsProjectOf(w, r, s.projectOfAsk, errorf(apicode.NotFound, "no ask has the id %s", id)) {
		return
	}
	options := draftstream.Options{Poll: draftStreamPoll, Bound: askRewriteBound(), Clock: s.clock()}
	draftstream.Serve(w, r, options, func(ctx context.Context) (json.RawMessage, bool, error) {
		return s.askRewriteDraft(ctx, id)
	})
}

// askRewriteDraftStatement reads, $1 an ask's id, its run's draft while the run still runs
// (stoppedRun), and null with whether it runs: no row for an ask no run ever took.
var askRewriteDraftStatement = `
	select case when running then r.draft end, running
	from ask_rewrites r, lateral (select r.state = 'rewriting' and not ` + stoppedRun("r", askRewriteBound()) + ` as running) l
	where r.ask_id = $1`

// askRewriteDraft is the draft stream's read of the ask id's run (draftstream.Source): the draft
// so far as {"body": …}, none for a run with no draft yet, and done once the run no longer runs
// or for an ask with no run.
func (s *server) askRewriteDraft(ctx context.Context, id string) (json.RawMessage, bool, error) {
	var (
		draft   *string
		running bool
	)
	err := s.deps.Store.Pool.QueryRow(ctx, askRewriteDraftStatement, id).Scan(&draft, &running)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, true, nil
	case err != nil:
		return nil, false, err
	case draft == nil:
		return nil, !running, nil
	}
	encoded, err := json.Marshal(struct {
		Body string `json:"body"`
	}{*draft})
	return encoded, false, err
}

// startAskRewrite starts a run of person's Rewrite of the ask id with chosen, following
// instructions, "" for none, or answers the run that holds it: an open question alone is
// rewritten, an approval request never, and none at all where no model group for Rewrite and
// Define is set, which an ask that does not exist answers 404 before. It decides on the ask as it
// stands under its owner's lock, so an answer, a decline or an agent's edit that committed while
// the request waited for that lock is what it reads, and the wording it keeps as the run's
// original is the ask's then. It answers the ask's project and whether the ask exists, for the
// request's record: once it has read the project, every refusal, the 410 of a deleted document
// among them, is of an ask that exists.
func (s *server) startAskRewrite(ctx context.Context, person model.Actor, id, instructions string, chosen reviewer.Model) (askRewriteAnswer, string, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return askRewriteAnswer{}, "", false, err
	}
	defer tx.Rollback(ctx)
	unlocked, err := s.loadAsk(ctx, tx, id)
	if err != nil {
		return askRewriteAnswer{}, "", false, err
	}
	project, err := readAskProject(ctx, tx, id)
	if err != nil {
		return askRewriteAnswer{}, "", false, err
	}
	// The owner first, as every write of an ask takes it, so the run's row and its event never
	// wait on a writer that holds the owner and waits on the ask. The ask is read again under it,
	// as applyAskRewrite reads it: the read above ran before the lock. A question held in,
	// anchored to or owned by a deleted document is refused 410 ARTIFACT_DELETED before its state
	// is read. The record's document check is shared with Define (refuseDeletedAskDocument).
	if _, _, err := ownerStatus(ctx, ownerOf(unlocked.IssueKey, unlocked.ArtifactID), lockedOwnerRead(tx), refusesDeleted); err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	ask, document, scope, err := s.readAskForTransition(ctx, tx, id)
	if err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	if err := document.deletedError(); err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	if err := refuseDeletedAskDocument(ctx, tx, refs.AskScopeOf(ask, "")); err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	switch {
	case s.deps.RewriteDefine == nil:
		return askRewriteAnswer{}, project, true, errorf(apicode.RewriteNoModel,
			"this deployment sets no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*)")
	case ask.Kind == "approval":
		return askRewriteAnswer{}, project, true, errorf(apicode.AskKindFixed,
			"an approval request is not rewritten: its question is Dispatch's own, and the document under approval is what its reader reads")
	case ask.State != "open":
		return askRewriteAnswer{}, project, true, errorf(apicode.AskNotOpen, "only an open question is rewritten")
	}
	original := askWordingRead(ask)
	encodedOriginal, err := encodeJSON(original)
	if err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	encodedPerson, err := encodeJSON(person)
	if err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	run := askRewriteRun{askID: ask.ID, run: uuid.NewString(), person: person, instructions: instructions, model: chosen}
	// A press while the run before still waits for the asking session's answer sends the session
	// no second question: this run waits for the answer to the one already out.
	if run.waiting, err = s.waitingAskRewriteQuestion(ctx, tx, ask.ID); err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	// The run takes the row unless a run that still runs holds it: a request while one runs is
	// answered that run's state and starts nothing. A run whose process stopped (stoppedRun) is
	// replaced at once. Every column a run writes starts empty, or as this run's request gave it
	// (its instructions, null for none), so nothing of the run before reaches this one's card or
	// record, and the row's heartbeat starts with the commit, so a process that stops before the
	// run's first beat leaves a heartbeat that lapses.
	err = tx.QueryRow(ctx, `
		insert into ask_rewrites (ask_id, run, state, asked_by, original, instructions, heartbeat_at)
		values ($1, $2, 'rewriting', $3, $4, nullif($5::text, ''), now())
		on conflict (ask_id) do update
		set run = excluded.run, state = 'rewriting', asked_by = excluded.asked_by, original = excluded.original,
			instructions = excluded.instructions,
			question_message = null, reason = null, calls = '[]', started_at = now(), finished_at = null,
			first_text_at = null, refined_at = null, draft = null, heartbeat_at = now()
		where ask_rewrites.state <> 'rewriting' or `+stoppedRun("ask_rewrites", askRewriteBound())+`
		returning started_at`,
		ask.ID, run.run, encodedPerson, encodedOriginal, instructions).Scan(&run.started)
	if errors.Is(err, pgx.ErrNoRows) {
		running, err := s.runningAskRewrite(ctx, tx, ask.ID)
		return askRewriteAnswer{AskID: ask.ID, Rewrite: running}, project, true, err
	}
	if err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	rewrite := model.TextRewrite{
		State: model.RewriteRewriting, By: model.RewriteByPerson, At: run.started.UTC(), Original: original, Instructions: instructions,
	}
	event, err := s.appendEvent(ctx, tx, ownerOf(ask.IssueKey, ask.ArtifactID).event("ask.rewriting", person,
		model.AskRewriteEventPayload{ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID, Rewrite: rewrite, ScopeArtifactID: scope}))
	if err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return askRewriteAnswer{}, project, true, err
	}
	s.publish(ctx, event)
	// The run sends the asking session its side question and appends the rewrite's events after
	// this answer (runAskRewrite), so the answer cannot name who the write reaches.
	partialWriteRecipients(ctx)
	s.detached.Go(func() { s.runAskRewrite(s.postContext(), run) })
	return askRewriteAnswer{AskID: ask.ID, Started: true, Rewrite: rewrite}, project, true, nil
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
	rewrite := model.TextRewrite{State: model.RewriteRewriting, By: model.RewriteByPerson}
	if err := q.QueryRow(ctx, `select original, started_at, coalesce(instructions, '') from ask_rewrites where ask_id = $1`, askID).Scan(
		&original, &startedAt, &rewrite.Instructions); err != nil {
		return model.TextRewrite{}, err
	}
	rewrite.At = startedAt.UTC()
	if err := json.Unmarshal(original, &rewrite.Original); err != nil {
		return model.TextRewrite{}, fmt.Errorf("read the original of ask %s's rewrite: %w", askID, err)
	}
	return rewrite, nil
}

// waitingAskRewriteQuestion is the side question the ask's last run sent that still waits: sent
// less than sideQuestionWait ago, with no session's reply and not every delivery attempt failed
// (the ends of awaitSideAnswer), nil where there is none.
func (s *server) waitingAskRewriteQuestion(ctx context.Context, q queryer, askID string) (*waitingSideQuestion, error) {
	var (
		waiting waitingSideQuestion
		left    float64
	)
	err := q.QueryRow(ctx, `
		select m.id::text, m.body, extract(epoch from m.created_at + $2::interval - now())::float8
		from ask_rewrites r join messages m on m.id = r.question_message
		where r.ask_id = $1 and m.created_at > now() - $2::interval
			and not exists (select 1 from messages reply where reply.in_reply_to = m.id and reply.author->>'kind' = 'session')
			and not coalesce((select bool_and(state = 'failed') from message_deliveries where message_id = m.id), false)`,
		askID, intervalOf(sideQuestionWait)).Scan(&waiting.message, &waiting.question, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	waiting.deadline = s.clock().Now().Add(time.Duration(left * float64(time.Second)))
	return &waiting, nil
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
// Rewrite and Preserve on that record alone, and the rewrite applied or the run failed with why,
// while the asking session's side question goes out beside the model call (askRewriteSideQuestion);
// then, where the session answered within the side question's wait, the refine
// (refineAskRewrite). The run keeps its row's heartbeat until it ends, and its first model call
// keeps its draft in the row as the model writes it. Every way the first rewrite ends writes the
// run's row and appends its quiet event, the row keeps every model call the run made, and the run
// logs its record once it ends.
func (s *server) runAskRewrite(ctx context.Context, run askRewriteRun) {
	stopBeat := modelrun.Beat(ctx, runHeartbeat, s.clock(), func(ctx context.Context) error {
		_, err := s.deps.Store.Pool.Exec(ctx, `
			update ask_rewrites set heartbeat_at = now() where ask_id = $1 and run = $2 and finished_at is null`,
			run.askID, run.run)
		return err
	})
	defer stopBeat()
	deadline := s.clock().Now().Add(sideQuestionWait)
	var (
		outcome = "failed"
		calls   []reviewer.Call
		applied askRewriteWrite
		refined time.Time
		drafts  = s.newAskRewriteDrafts(run)
	)
	defer func() {
		record := s.modelAidRecord("rewrite", run.run, run.started, calls)
		record.Outcome = outcome
		// An applied rewrite's first words are its first draft's, or, with no draft, the rewrite's.
		if !applied.at.IsZero() {
			record.Whole = applied.at.Sub(run.started)
			record.FirstText = record.Whole
			if first := drafts.first(); !first.IsZero() && first.Before(applied.at) {
				record.FirstText = first.Sub(run.started)
			}
		}
		if !refined.IsZero() {
			record.Refined = refined.Sub(run.started)
		}
		modelrun.Log(s.log(), record)
	}()
	subject, err := reviewer.AskSubject(ctx, s.deps.Store, run.askID)
	if err != nil {
		s.failAskRewrite(ctx, run, "Dispatch could not read the question")
		slog.Warn("dispatch: read an ask to rewrite", "ask", run.askID, "error", err)
		return
	}
	subject.Reader = run.person.ID
	record, err := reviewer.BuildRecord(ctx, s.deps.Store, subject)
	if err != nil {
		s.failAskRewrite(ctx, run, "Dispatch could not read the record of the question")
		slog.Warn("dispatch: read the record of an ask to rewrite", "ask", run.askID, "error", err)
		return
	}
	// The side question goes out on a goroutine of its own, so on a context that tracks its own
	// transactions (postContext), and its wait ends with the run, so a run that ends before the
	// answer could be read leaves no wait behind it.
	asking := s.postContext()
	waiting, stopWaiting := context.WithCancel(asking)
	defer stopWaiting()
	answers := s.askRewriteSideQuestion(asking, waiting, run, subject, deadline)
	rd := s.deps.RewriteDefine
	rewritten, err := reviewer.Rewrite(ctx, run.model, rd.config.Rules, record, reviewer.Answer{}, run.instructions, func(text reviewer.Text) {
		drafts.put(ctx, text)
	})
	if err := drafts.writer.Flush(ctx); err != nil {
		slog.Warn("dispatch: write a rewrite's draft", "ask", run.askID, "error", err)
	}
	calls = rewritten.Calls
	s.recordAskRewriteCalls(ctx, run, calls)
	if reason, ended := rewriteTrouble(run, rewritten, err); reason != "" {
		outcome = ended
		s.failAskRewrite(ctx, run, reason)
		return
	}
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.person, Reason: run.instructions, Kept: keepNames(rewritten.Kept)}
	applied, reason, err := s.applyAskRewrite(ctx, run, subject.Text, rewritten.Text, edit)
	switch {
	case err != nil:
		s.failAskRewrite(ctx, run, "Dispatch could not write the rewrite")
		slog.Warn("dispatch: write an ask's rewrite", "ask", run.askID, "error", err)
		return
	case reason != "":
		outcome = "not_applied"
		s.failAskRewrite(ctx, run, reason)
		return
	case applied.at.IsZero():
		// Another run took the row, and this one's rewrite is no longer the ask's to show.
		outcome = "not_applied"
		return
	}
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
	refine, err := reviewer.Rewrite(ctx, run.model, rd.config.Rules, record, side.answer, run.instructions, nil)
	calls = append(calls, refine.Calls...)
	s.recordAskRewriteCalls(ctx, run, calls)
	refined = s.refineAskRewrite(ctx, run, applied, side, refine, err)
}

// rewriteDraftPeriod is how often a run writes its draft to its row at most (modelrun.Drafts).
const rewriteDraftPeriod = 150 * time.Millisecond

// askRewriteDrafts writes a run's draft, the question so far, into its row as the model writes
// it (modelrun.Drafts), only while the row's run is this run and still rewriting; the first draft
// that holds words marks the row's first_text_at.
type askRewriteDrafts struct {
	writer *modelrun.Drafts

	mu sync.Mutex
	// firstText is when the first draft was stored, zero before it.
	firstText time.Time
}

func (s *server) newAskRewriteDrafts(run askRewriteRun) *askRewriteDrafts {
	d := &askRewriteDrafts{}
	d.writer = modelrun.NewDrafts(rewriteDraftPeriod, s.clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
		var body *string
		if err := json.Unmarshal(draft, &body); err != nil {
			return err
		}
		var firstText *time.Time
		err := s.deps.Store.Pool.QueryRow(ctx, `
			update ask_rewrites set draft = $3,
				first_text_at = case when $4 then coalesce(first_text_at, now()) else first_text_at end
			where ask_id = $1 and run = $2 and state = 'rewriting'
			returning first_text_at`, run.askID, run.run, body, first).Scan(&firstText)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		if first && firstText != nil {
			d.mu.Lock()
			d.firstText = *firstText
			d.mu.Unlock()
		}
		return nil
	})
	return d
}

// put takes one draft of the reviewer's draft callback: a try's start, the zero Text, starts the
// draft again, and a draft whose question holds words is held for the row.
func (d *askRewriteDrafts) put(ctx context.Context, text reviewer.Text) {
	switch {
	case text.Body == "" && text.Kind == "" && text.Title == "" && text.Options == nil && !text.Multiple:
		d.writer.Reset(ctx)
	case text.Body != "":
		encoded, err := json.Marshal(text.Body)
		if err == nil {
			d.writer.Put(ctx, encoded)
		}
	}
}

// first is when the run's first draft was stored, zero where none was.
func (d *askRewriteDrafts) first() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.firstText
}

// refineAskRewrite writes the run's refine, the rewrite that read the asking session's answer
// (side), over the run's applied rewrite, and answers when it was written. A refine that cannot
// be made, or that the ask no longer takes (applyAskRewriteRefine), writes nothing a person sees:
// it logs why and answers the zero time, and the run stays rewritten.
func (s *server) refineAskRewrite(ctx context.Context, run askRewriteRun, applied askRewriteWrite, side sideAnswer, refine reviewer.Rewritten, made error) time.Time {
	reason, _ := rewriteTrouble(run, refine, made)
	var (
		written askRewriteWrite
		err     error
	)
	if reason == "" {
		edit := model.AskRewriteEdit{
			By: model.RewriteByPerson, AskedBy: run.person, Reason: run.instructions, Kept: keepNames(refine.Kept),
			AgentAnswer: true, QuestionMessage: side.message, Original: &applied.original,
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

// rewriteTrouble is why a rewrite the component made for run, or failed to make, is not written,
// and the outcome a run that ends on it records: failed where the model or Dispatch failed,
// not_applied where the rewrite breaks what a rewrite keeps or a bound of a question. Both are ""
// for a rewrite that may be written. A run with instructions that a rule of what a rewrite keeps
// stopped is told that rule first (reviewer.NotApplied.Told), so its person can change them.
func rewriteTrouble(run askRewriteRun, rewritten reviewer.Rewritten, err error) (reason, outcome string) {
	var failed *reviewer.ModelError
	switch {
	case errors.As(err, &failed):
		return "the model gave no rewrite: " + modelFailure(failed), "failed"
	case err != nil:
		slog.Warn("dispatch: rewrite an ask", "ask", run.askID, "error", err)
		return "the rewrite could not be made", "failed"
	case rewritten.NotApplied != nil && run.instructions != "":
		return rewritten.NotApplied.Told(), "not_applied"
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

// keepNames is the names of kept, as an ask.edited's rewrite record keeps them
// (model.AskRewriteEdit.Kept), nil for none.
func keepNames(kept []reviewer.Keep) []string {
	var names []string
	for _, keep := range kept {
		names = append(names, string(keep))
	}
	return names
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
// its cache), how long its tries waited for the pacer and how long their model runs took, in
// milliseconds, and the fault it ended on, "" for none.
type reviewerCall struct {
	Purpose          string `json:"purpose"`
	Deployment       string `json:"deployment"`
	Attempts         int    `json:"attempts,omitempty"`
	Served           string `json:"served"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	QueuedMS         int64  `json:"queued_ms"`
	ElapsedMS        int64  `json:"elapsed_ms"`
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
			QueuedMS: call.Queued.Milliseconds(), ElapsedMS: call.Elapsed.Milliseconds(),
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

// sideAnswer is the asking session's answer to a run's side question, the zero Answer where none
// came, and the message that holds the question, "" where none was sent.
type sideAnswer struct {
	answer  reviewer.Answer
	message string
}

// askRewriteSideQuestion asks the asking session the run's one side question where it takes one
// now (sideQuestionSession: live, its host advertising btw), on a goroutine of its own, so the run
// calls the model without waiting for the listener's answer or the session's: a session that is
// not live would hold the run for the whole wait and answer nothing. The question goes as a
// message from Dispatch to that session, kept on its own conversation, whose text names the ask
// by its address, so the reference graph links the two; the session's reply is kept in the same
// thread. A run that finds an earlier run's question still waiting (askRewriteRun.waiting) sends
// none and waits for the answer to that one until that question's wait ends. The lookup and the
// send run on ctx and the wait for the answer on waiting, until deadline. It answers the channel
// the goroutine sends its one sideAnswer on, the zero sideAnswer where no question goes out.
func (s *server) askRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) <-chan sideAnswer {
	answers := make(chan sideAnswer, 1)
	s.detached.Go(func() {
		switch {
		case run.waiting != nil:
			answers <- s.awaitRewriteSideQuestion(ctx, waiting, run, subject.Writer, run.waiting.message, run.waiting.question, run.waiting.deadline)
		case s.sideQuestionSession(ctx, subject.Writer):
			answers <- s.sendRewriteSideQuestion(ctx, waiting, run, subject, deadline)
		default:
			answers <- sideAnswer{}
		}
	})
	return answers
}

// sendRewriteSideQuestion is askRewriteSideQuestion's goroutine where it asks: the question sent,
// and its answer awaited (awaitRewriteSideQuestion).
func (s *server) sendRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) sideAnswer {
	question, err := reviewer.RewriteQuestion(s.askAddress(ctx, run.askID), subject.Text)
	if err != nil {
		slog.Warn("dispatch: write a rewrite's side question", "ask", run.askID, "error", err)
		return sideAnswer{}
	}
	target, delivery := "session:"+subject.Writer, "btw"
	input := createMessageInput{Body: question, Target: &target, Delivery: &delivery}
	if _, err := validateCreateMessage(&input); err != nil {
		slog.Warn("dispatch: write a rewrite's side question", "ask", run.askID, "error", err)
		return sideAnswer{}
	}
	message, _, err := s.createStoredMessage(ctx, "", nil, input, delivery, false, reviewerActor)
	if err != nil {
		slog.Warn("dispatch: send a rewrite's side question", "ask", run.askID, "error", err)
		return sideAnswer{}
	}
	return s.awaitRewriteSideQuestion(ctx, waiting, run, subject.Writer, message.ID, question, deadline)
}

// awaitRewriteSideQuestion keeps message, the side question asked as question, on the run's row,
// and waits on waiting until deadline for writer's answer to it.
func (s *server) awaitRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, writer, message, question string, deadline time.Time) sideAnswer {
	if _, err := s.deps.Store.Pool.Exec(ctx, `
		update ask_rewrites set question_message = $3 where ask_id = $1 and run = $2`, run.askID, run.run, message); err != nil {
		slog.Warn("dispatch: record a rewrite's side question", "ask", run.askID, "error", err)
	}
	answer := reviewer.Answer{Question: question, Text: s.awaitSideAnswer(waiting, message, writer, deadline)}
	return sideAnswer{answer: answer, message: message}
}

// awaitSideAnswer waits until deadline for session's reply to the message id, and answers its
// body; "" where no reply came in time, where every delivery attempt failed, where the reply was
// an error report, or where ctx ended, as it does once no run reads the answer.
func (s *server) awaitSideAnswer(ctx context.Context, id, session string, deadline time.Time) string {
	for {
		var (
			body   string
			failed bool
		)
		err := s.deps.Store.Pool.QueryRow(ctx, `
			select
				coalesce((select body from messages
					where in_reply_to = $1::uuid and author->>'kind' = 'session' and author->>'id' = $2
					order by created_at, id limit 1), ''),
				coalesce((select bool_and(state = 'failed') from message_deliveries where message_id = $1::uuid), false)`,
			id, session).Scan(&body, &failed)
		switch {
		case err != nil && ctx.Err() != nil:
			return ""
		case err != nil:
			slog.Warn("dispatch: read the answer to a side question", "message", id, "error", err)
			return ""
		case body != "":
			return body
		case failed:
			return ""
		}
		wait := deadline.Sub(s.clock().Now())
		if wait <= 0 {
			return ""
		}
		if err := s.clock().Sleep(ctx, min(wait, sideQuestionPoll)); err != nil {
			return ""
		}
	}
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

// askRewriteRunRow is the run's ask_rewrites row as a run's write reads it: the run that holds it
// and its state.
type askRewriteRunRow struct {
	run, state string
}

// applyAskRewrite writes rewrite into the ask as the run's first rewrite (writeRunRewrite). It
// writes nothing, and answers no reason, where the run is no longer the ask's run in progress; it
// writes nothing, and answers why, where the ask is no longer open or its wording is no longer
// read, the wording the run read. The run's row becomes rewritten, with its draft cleared and when
// its first words were stored: its first draft's time, or, with no draft, the rewrite's.
func (s *server) applyAskRewrite(ctx context.Context, run askRewriteRun, read, rewrite reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, rewrite, record, func(ask model.Ask, row askRewriteRunRow) (bool, string) {
		switch {
		case row.run != run.run || row.state != model.RewriteRewriting:
			return false, ""
		case ask.State != "open":
			return false, "the question was answered or closed while it was rewritten"
		case !sameAskWording(ask, read):
			return false, "the asking agent changed the question while it was rewritten"
		}
		return true, ""
	}, func(written askRewriteWrite) (string, []any) {
		return `update ask_rewrites set state = 'rewritten', finished_at = $3, first_text_at = coalesce(first_text_at, $3),
			draft = null where ask_id = $1 and run = $2`, []any{run.askID, run.run, written.at}
	})
}

// applyAskRewriteRefine writes refined into the ask as the run's refine over applied, its first
// rewrite (writeRunRewrite), only while the ask takes it (refineTake). Else it writes nothing and
// answers why. The run's row keeps when the refine was stored. The refine is an edit like any
// other: an answer to the wording before it is refused ASK_EDITED, since the person did not read
// the refine.
func (s *server) applyAskRewriteRefine(ctx context.Context, run askRewriteRun, applied askRewriteWrite, refined reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, refined, record, func(ask model.Ask, row askRewriteRunRow) (bool, string) {
		return refineTake(run, applied, ask, row)
	}, func(written askRewriteWrite) (string, []any) {
		return `update ask_rewrites set refined_at = $3 where ask_id = $1 and run = $2`, []any{run.askID, run.run, written.at}
	})
}

// refineTake says whether the ask takes the run's refine over applied, and else why not: only
// while the run still holds the ask's row and is rewritten, the ask is open, and nothing has
// edited it since the run's first rewrite, its edited_at still the one applied left.
func refineTake(run askRewriteRun, applied askRewriteWrite, ask model.Ask, row askRewriteRunRow) (bool, string) {
	switch {
	case row.run != run.run || row.state != model.RewriteRewritten:
		return false, "another run holds the ask's rewrite"
	case ask.State != "open":
		return false, "the question was answered or closed before the refine"
	case ask.EditedAt == nil || *ask.EditedAt != applied.editedAt:
		return false, "the question was edited after its rewrite"
	}
	return true, ""
}

// refineTakes reads the ask and the run's row outside any transaction and says whether the ask
// would take the run's refine over applied now (refineTake), and else why not.
func (s *server) refineTakes(ctx context.Context, run askRewriteRun, applied askRewriteWrite) (bool, string, error) {
	ask, err := s.loadAsk(ctx, s.deps.Store.Pool, run.askID)
	if err != nil {
		return false, "", err
	}
	var row askRewriteRunRow
	if err := s.deps.Store.Pool.QueryRow(ctx, `select run::text, state from ask_rewrites where ask_id = $1`, run.askID).Scan(
		&row.run, &row.state); err != nil {
		return false, "", err
	}
	takes, reason := refineTake(run, applied, ask, row)
	return takes, reason, nil
}

// writeRunRewrite writes rewrite into the ask as an edit of the run's, in one transaction with the
// run's row: through rewriteDecisionBlock for a decision block, else through the edit route's
// writer (writeAskEdit), as Dispatch's quiet edit carrying record. takes reads the ask and the
// run's row and says whether the edit is written, and else why not, "" for no reason. A refusal of
// the edit path, the document's or the route's own (askRewriteRefusal), is a reason too, and so is
// the 410 ARTIFACT_DELETED of a document a delete marked during the run. mark answers the
// statement that marks the run's row in the same transaction, and its arguments, from what was
// written. Everything up to Commit is the read phase (Docs.Join): the edit and the run's row queue
// their writes on the ledger, and Commit sends them as one batch.
func (s *server) writeRunRewrite(ctx context.Context, run askRewriteRun, rewrite reviewer.Text, record model.AskRewriteEdit,
	takes func(model.Ask, askRewriteRunRow) (bool, string), mark func(askRewriteWrite) (string, []any)) (askRewriteWrite, string, error) {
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
	// The run's row is read under the ask's owner's lock, which every writer of its run and its
	// state holds first (startAskRewrite, writeAskRewriteFailure), so it takes no row lock.
	var row askRewriteRunRow
	if err := tx.QueryRow(ctx, `select run::text, state from ask_rewrites where ask_id = $1`, run.askID).Scan(
		&row.run, &row.state); err != nil {
		return askRewriteWrite{}, "", err
	}
	if write, reason := takes(ask, row); !write {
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
	if err := queueExec(ledger, statement, args...); err != nil {
		return askRewriteWrite{}, "", err
	}
	if err := ledger.Commit(ctx); err != nil {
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
// tooltip: the run's row records it and clears its draft, and a quiet ask.rewrite_failed carries
// the ask's rewrite as a read now gives it. A run whose row another run took records nothing.
func (s *server) failAskRewrite(ctx context.Context, run askRewriteRun, reason string) {
	if err := s.writeAskRewriteFailure(ctx, run, reason); err != nil {
		slog.Warn("dispatch: record a failed rewrite", "ask", run.askID, "reason", reason, "error", err)
	}
}

func (s *server) writeAskRewriteFailure(ctx context.Context, run askRewriteRun, reason string) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	owner, scope, err := s.loadAskOwnerAndScope(ctx, tx, run.askID)
	if err != nil {
		return err
	}
	// The failure writes no text of the ask's document, so it is recorded on a deleted one too.
	if _, _, err := ownerStatus(ctx, owner, lockedOwnerRead(tx), readsDeleted); err != nil {
		return err
	}
	var (
		original   []byte
		finishedAt time.Time
	)
	err = tx.QueryRow(ctx, `
		update ask_rewrites set state = 'failed', reason = $3, finished_at = now(), draft = null
		where ask_id = $1 and run = $2 and state = 'rewriting'
		returning original, finished_at`, run.askID, run.run, reason).Scan(&original, &finishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rewrite := model.TextRewrite{
		State: model.RewriteFailed, By: model.RewriteByPerson, At: finishedAt.UTC(), Reason: reason, Instructions: run.instructions,
	}
	if err := json.Unmarshal(original, &rewrite.Original); err != nil {
		return err
	}
	event, err := s.appendEvent(ctx, tx, owner.event("ask.rewrite_failed", reviewerActor,
		model.AskRewriteEventPayload{ID: run.askID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Rewrite: rewrite, ScopeArtifactID: scope}))
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, event)
	return nil
}
