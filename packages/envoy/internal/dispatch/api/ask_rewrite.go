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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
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

const sideQuestionPoll = 250 * time.Millisecond

var reviewerActor = model.Actor{Kind: "system", ID: "dispatch-reviewer"}

type askRewriteAnswer struct {
	AskID   string         `json:"ask_id"`
	Started bool           `json:"started"`
	Rewrite askRewriteRead `json:"rewrite"`
}

type askRewriteStart struct {
	askID   string
	started bool
	rewrite model.TextRewrite
}

type askRewriteRun struct {
	askID, run   string
	started      time.Time
	person       model.Actor
	instructions string
	model        reviewer.Model
	waiting      *waitingSideQuestion
}

type waitingSideQuestion struct {
	post, question string
	deadline       time.Time
}

var (
	rewriteModelRefusal    = apicode.Refusal{Condition: apicode.RewriteModelUnconfigured, Code: apicode.RewriteNoModel}
	rewriteNotOpenRefusal  = apicode.Refusal{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen}
	rewriteApprovalRefusal = apicode.Refusal{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed}
)

func (s *server) startAskRewrite(ctx context.Context, person model.Actor, id, instructions string, chosen reviewer.Model) (askRewriteStart, string, bool, error) {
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
	run := askRewriteRun{askID: ask.ID, run: uuid.NewString(), person: person, instructions: instructions, model: chosen}
	if run.waiting, err = s.waitingAskRewriteQuestion(ctx, tx, ask.ID); err != nil {
		return askRewriteStart{}, project, true, err
	}
	var questionComment *string
	if run.waiting != nil {
		questionComment = &run.waiting.post
	}
	err = tx.QueryRow(ctx, `
		insert into ask_rewrites (ask_id, run, state, asked_by, original, instructions, question_comment, heartbeat_at)
		values ($1, $2, 'rewriting', $3, $4, nullif($5::text, ''), $6, now())
		on conflict (ask_id) do update
		set run = excluded.run, state = 'rewriting', asked_by = excluded.asked_by, original = excluded.original,
			instructions = excluded.instructions,
			question_comment = excluded.question_comment, reason = null, calls = '[]', started_at = now(), finished_at = null,
			first_text_at = null, refined_at = null, draft = null, heartbeat_at = now()
		where ask_rewrites.state <> 'rewriting' or `+stoppedRun("ask_rewrites", askRewriteBound())+`
		returning started_at`,
		ask.ID, run.run, encodedPerson, encodedOriginal, instructions, questionComment).Scan(&run.started)
	if errors.Is(err, pgx.ErrNoRows) {
		running, err := s.runningAskRewrite(ctx, tx, ask.ID)
		return askRewriteStart{askID: ask.ID, rewrite: running}, project, true, err
	}
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	rewrite := model.TextRewrite{
		State: model.RewriteRewriting, By: model.RewriteByPerson, At: run.started.UTC(), Original: original, Instructions: instructions,
	}
	event, err := s.appendEvent(ctx, tx, ownerOf(ask.IssueKey, ask.ArtifactID).event("ask.rewriting", person,
		model.AskRewriteEventPayload{ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID, Rewrite: rewrite, ScopeArtifactID: scope}))
	if err != nil {
		return askRewriteStart{}, project, true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return askRewriteStart{}, project, true, err
	}
	s.publish(ctx, event)
	partialWriteRecipients(ctx)
	s.detached.Go(func() { s.runAskRewrite(s.postContext(), run) })
	return askRewriteStart{askID: ask.ID, started: true, rewrite: rewrite}, project, true, nil
}

func (s *server) postContext() context.Context {
	lifetime := s.lifetime
	if lifetime == nil {
		lifetime = context.Background()
	}
	return poolguard.WithTransactionTracking(lifetime)
}

func (s *server) recordRewriteRequest(person model.Actor, project, route string) {
	event := store.WritingCheckEvent{
		Route: route, Method: http.MethodPost, ActorKind: person.Kind, ActorID: person.ID,
		Outcome: store.WritingCheckRewriteRequested, Reader: person.ID, Project: project,
	}
	if person.Act != nil {
		event.ActSession, event.TokenID = person.Act.Session, person.Act.TokenID
	}
	s.recordWritingCheck(s.postContext(), event)
}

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

func (s *server) waitingAskRewriteQuestion(ctx context.Context, q queryer, askID string) (*waitingSideQuestion, error) {
	var (
		waiting waitingSideQuestion
		left    float64
	)
	err := q.QueryRow(ctx, `
		select c.id::text, c.body, extract(epoch from c.created_at + $2::interval - now())::float8
		from ask_rewrites r join comments c on c.id = r.question_comment
		where r.ask_id = $1 and c.created_at > now() - $2::interval
			and not exists (select 1 from comments reply where reply.reply_to = c.id and reply.author->>'kind' = 'session')
			and not coalesce((select bool_and(state = 'failed') from comment_deliveries where comment_id = c.id), false)`,
		askID, intervalOf(sideQuestionWait)).Scan(&waiting.post, &waiting.question, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	waiting.deadline = s.clock().Now().Add(time.Duration(left * float64(time.Second)))
	return &waiting, nil
}

func askWordingRead(ask model.Ask) model.TextWording {
	return model.TextWording{Body: ask.Question, Options: reviewer.OptionWords(ask.Options), Multiple: ask.Multiple}
}

func intervalOf(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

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
		outcome = "not_applied"
		return
	}
	outcome = "rewritten"
	side := <-answers
	if side.answer.Text == "" {
		return
	}
	if takes, reason, err := s.refineTakes(ctx, run, applied); err != nil || !takes {
		slog.Info("dispatch: a rewrite's refine was not made", "ask", run.askID, "reason", reason, "error", err)
		return
	}
	refine, err := reviewer.Rewrite(ctx, run.model, rd.config.Rules, record, side.answer, run.instructions, nil)
	calls = append(calls, refine.Calls...)
	s.recordAskRewriteCalls(ctx, run, calls)
	refined = s.refineAskRewrite(ctx, run, applied, side, refine, err)
}

func (s *server) refineAskRewrite(ctx context.Context, run askRewriteRun, applied askRewriteWrite, side sideAnswer, refine reviewer.Rewritten, made error) time.Time {
	reason, _ := rewriteTrouble(run, refine, made)
	var (
		written askRewriteWrite
		err     error
	)
	if reason == "" {
		edit := model.AskRewriteEdit{
			By: model.RewriteByPerson, AskedBy: run.person, Reason: run.instructions, Kept: keepNames(refine.Kept),
			AgentAnswer: true, QuestionMessage: side.post, Original: &applied.original,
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

func keepNames(kept []reviewer.Keep) []string {
	var names []string
	for _, keep := range kept {
		names = append(names, string(keep))
	}
	return names
}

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

func modelFailure(failed *reviewer.ModelError) string {
	switch {
	case failed.Err != nil && errors.Is(failed.Err, context.DeadlineExceeded):
		return "it did not answer in time"
	case failed.Err != nil:
		return "the call failed"
	}
	return string(failed.Fault)
}

type sideAnswer struct {
	answer reviewer.Answer
	post   string
}

func (s *server) askRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) <-chan sideAnswer {
	answers := make(chan sideAnswer, 1)
	s.detached.Go(func() {
		switch {
		case run.waiting != nil:
			answers <- s.awaitRewriteAnswer(waiting, subject.Writer, *run.waiting)
		case s.sideQuestionSession(ctx, subject.Writer):
			answers <- s.sendRewriteSideQuestion(ctx, waiting, run, subject, deadline)
		default:
			answers <- sideAnswer{}
		}
	})
	return answers
}

func (s *server) sendRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) sideAnswer {
	question, err := reviewer.RewriteQuestion(s.askAddress(ctx, run.askID), subject.Text)
	if err != nil {
		slog.Warn("dispatch: write a rewrite's side question", "ask", run.askID, "error", err)
		return sideAnswer{}
	}
	post, err := s.postRewriteSideQuestion(ctx, run, subject.Writer, question)
	if err != nil {
		slog.Warn("dispatch: send a rewrite's side question", "ask", run.askID, "error", err)
		return sideAnswer{}
	}
	return s.awaitRewriteAnswer(waiting, subject.Writer, waitingSideQuestion{post: post, question: question, deadline: deadline})
}

func (s *server) postRewriteSideQuestion(ctx context.Context, run askRewriteRun, writer, question string) (string, error) {
	question = pmdoc.LineFeeds(question)
	if err := blockBoundError(itemblocks.Check("body", question)); err != nil {
		return "", err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	postID := commentRowID()
	if err := opensAttempts.enter(ctx, tx, postID); err != nil {
		return "", err
	}
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var (
		attempt model.CommentDelivery
		intents []string
	)
	post, created, err := s.queueDirectPost(ctx, tx, ledger, ownDirectPost{
		id: postID, session: writer, body: question, delivery: "btw", author: reviewerActor,
	}, &attempt, &intents)
	if err != nil {
		return "", err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `update ask_rewrites set question_comment = $3 where ask_id = $1 and run = $2`, run.askID, run.run, post.ID)
		return nil
	}); err != nil {
		return "", err
	}
	if s.beforeDeliveryCommit != nil {
		if err := ledger.AfterWrites(func(*store.WriteBatch) error {
			return s.beforeDeliveryCommit(ctx, tx, deliveryWrite{PostKind: model.IntentPostComment, PostID: post.ID, IntentIDs: intents})
		}); err != nil {
			return "", err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return "", err
	}
	s.publish(ctx, appendedEvents(created)...)
	return post.ID, nil
}

func (s *server) awaitRewriteAnswer(waiting context.Context, writer string, asked waitingSideQuestion) sideAnswer {
	answer := reviewer.Answer{Question: asked.question, Text: s.awaitSideAnswer(waiting, asked.post, writer, asked.deadline)}
	return sideAnswer{answer: answer, post: asked.post}
}

func (s *server) awaitSideAnswer(ctx context.Context, id, session string, deadline time.Time) string {
	for {
		var (
			body   string
			failed bool
		)
		err := s.deps.Store.Pool.QueryRow(ctx, `
			select
				coalesce((select body from comments
					where reply_to = $1::uuid and author->>'kind' = 'session' and author->>'id' = $2
					order by created_at, id limit 1), ''),
				coalesce((select bool_and(state = 'failed') from comment_deliveries where comment_id = $1::uuid), false)`,
			id, session).Scan(&body, &failed)
		switch {
		case err != nil && ctx.Err() != nil:
			return ""
		case err != nil:
			slog.Warn("dispatch: read the answer to a side question", "post", id, "error", err)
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

type askRewriteWrite struct {
	at       time.Time
	editedAt string
	original model.TextWording
}

type askRewriteRunRow struct {
	run, state string
}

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

func (s *server) applyAskRewriteRefine(ctx context.Context, run askRewriteRun, applied askRewriteWrite, refined reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, refined, record, func(ask model.Ask, row askRewriteRunRow) (bool, string) {
		return refineTake(run, applied, ask, row)
	}, func(written askRewriteWrite) (string, []any) {
		return `update ask_rewrites set refined_at = $3 where ask_id = $1 and run = $2`, []any{run.askID, run.run, written.at}
	})
}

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
		rewritten, _, event, err = s.writeAskEdit(documentCtx, tx, ledger, ask, scope, rewriteWording(rewrite), reviewerActor, &record, nil)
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

func (s *server) rewriteDecisionBlock(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, scope string, rewrite reviewer.Text, record model.AskRewriteEdit) (model.Ask, *model.Event, error) {
	if ask.BlockID == nil {
		return model.Ask{}, nil, fmt.Errorf("ask %q is no decision block", ask.ID)
	}
	blockArtifact, err := blockArtifactOf(ask)
	if err != nil {
		return model.Ask{}, nil, err
	}
	deletes, err := docs.DocumentDeletes(ctx, tx, blockArtifact)
	if err != nil {
		return model.Ask{}, nil, err
	}
	wording := rewriteWording(rewrite)
	wording.QuestionMarkdown = true
	rewritten, _, event, err := s.writeAskEdit(ctx, tx, ledger, ask, scope, wording, reviewerActor, &record, &deletes)
	return rewritten, event, err
}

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

type handlerRefusal struct {
	status        int
	code, message string
}

func (s *server) handlerRefusalOf(err error) handlerRefusal {
	answer := &errorAnswer{header: http.Header{}, status: http.StatusOK}
	s.writeHandlerError(answer, nil, err)
	var body errorBody
	if decodeErr := json.Unmarshal(answer.body.Bytes(), &body); decodeErr != nil {
		return handlerRefusal{status: http.StatusInternalServerError, code: apicode.InternalError.V1Name(), message: err.Error()}
	}
	return handlerRefusal{status: answer.status, code: body.Code, message: body.Error}
}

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
