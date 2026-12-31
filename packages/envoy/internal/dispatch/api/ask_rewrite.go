package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

const sideQuestionPoll = 250 * time.Millisecond

type askRewriteRun struct {
	asking.Run
	model   reviewer.Model
	waiting *waitingSideQuestion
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

func (s *server) recordRewriteRequest(person model.Actor, project, route string) {
	event := store.WritingCheckEvent{
		Route: route, Method: http.MethodPost, ActorKind: person.Kind, ActorID: person.ID,
		Outcome: store.WritingCheckRewriteRequested, Reader: person.ID, Project: project,
	}
	if person.Act != nil {
		event.ActSession, event.TokenID = person.Act.Session, person.Act.TokenID
	}
	s.recordWritingCheck(s.PostContext(), event)
}

func (s *server) recordWritingCheck(ctx context.Context, event store.WritingCheckEvent) {
	if s.Deps.Store == nil {
		return
	}
	event.At = s.Clock().Now()
	if err := s.Deps.Store.InsertWritingCheckEvent(ctx, event); err != nil {
		slog.Warn("dispatch: record a writing check event",
			append([]any{"route", event.Method + " " + event.Route, "outcome", event.Outcome}, apirefusal.LogFields(err)...)...)
	}
}

func (s *server) runAskRewrite(ctx context.Context, run askRewriteRun) {
	stopBeat := modelrun.Beat(ctx, core.RunHeartbeat, s.Clock(), func(ctx context.Context) error {
		return run.Rewriting.Beat(ctx, s.Deps.Store.Pool)
	})
	defer stopBeat()
	deadline := s.Clock().Now().Add(core.SideQuestionWait)
	var (
		outcome = "failed"
		calls   []reviewer.Call
		applied askRewriteWrite
		refined time.Time
		drafts  = s.newAskRewriteDrafts(run)
	)
	defer func() {
		record := s.ModelAidRecord("rewrite", run.Rewriting.Run, run.Started, calls)
		record.Outcome = outcome
		if !applied.at.IsZero() {
			record.Whole = applied.at.Sub(run.Started)
			record.FirstText = record.Whole
			if first := drafts.first(); !first.IsZero() && first.Before(applied.at) {
				record.FirstText = first.Sub(run.Started)
			}
		}
		if !refined.IsZero() {
			record.Refined = refined.Sub(run.Started)
		}
		modelrun.Log(s.Log(), record)
	}()
	subject, err := reviewer.AskSubject(ctx, s.Deps.Store, run.AskID)
	if err != nil {
		s.failAskRewrite(ctx, run, "Dispatch could not read the question")
		s.Log().Warn("dispatch: read an ask to rewrite", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return
	}
	subject.Reader, subject.Viewer = run.By.ID, run.Viewer
	record, err := reviewer.BuildRecord(ctx, s.Deps.Store, subject)
	if err != nil {
		s.failAskRewrite(ctx, run, "Dispatch could not read the record of the question")
		s.Log().Warn("dispatch: read the record of an ask to rewrite", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return
	}
	asking := s.PostContext()
	waiting, stopWaiting := context.WithCancel(asking)
	defer stopWaiting()
	answers := s.askRewriteSideQuestion(asking, waiting, run, subject, deadline)
	rd := s.Deps.RewriteDefine
	rewritten, err := reviewer.Rewrite(ctx, run.model, rd.Config.Rules, record, reviewer.Answer{}, run.Instructions, func(text reviewer.Text) {
		drafts.put(ctx, text)
	})
	if err := drafts.writer.Flush(ctx); err != nil {
		s.Log().Warn("dispatch: write a rewrite's draft", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
	}
	calls = rewritten.Calls
	s.recordAskRewriteCalls(ctx, run, calls)
	if reason, ended := rewriteTrouble(run, rewritten, err); reason != "" {
		outcome = ended
		s.failAskRewrite(ctx, run, reason)
		return
	}
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.By, Reason: run.Instructions, Kept: keepNames(rewritten.Kept)}
	applied, reason, err := s.applyAskRewrite(ctx, run, subject.Text, rewritten.Text, edit)
	switch {
	case err != nil:
		s.failAskRewrite(ctx, run, "Dispatch could not write the rewrite")
		s.Log().Warn("dispatch: write an ask's rewrite", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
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
	if reason, err := s.refineTakes(ctx, run, applied); err != nil || reason != "" {
		s.Log().Info("dispatch: a rewrite's refine was not made", append([]any{"ask", run.AskID, "reason", reason}, apirefusal.LogFields(err)...)...)
		return
	}
	refine, err := reviewer.Rewrite(ctx, run.model, rd.Config.Rules, record, side.answer, run.Instructions, nil)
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
			By: model.RewriteByPerson, AskedBy: run.By, Reason: run.Instructions, Kept: keepNames(refine.Kept),
			AgentAnswer: true, QuestionMessage: side.post, Original: &applied.original,
		}
		written, reason, err = s.applyAskRewriteRefine(ctx, run, applied, refine.Text, edit)
	}
	switch {
	case err != nil:
		slog.Warn("dispatch: write a rewrite's refine", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
	case reason != "":
		slog.Info("dispatch: a rewrite's refine was not written", "ask", run.AskID, "reason", reason)
	}
	return written.at
}

func rewriteTrouble(run askRewriteRun, rewritten reviewer.Rewritten, err error) (reason, outcome string) {
	var failed *reviewer.ModelError
	switch {
	case errors.As(err, &failed):
		return "the model gave no rewrite: " + core.ModelFailure(failed), "failed"
	case err != nil:
		slog.Warn("dispatch: rewrite an ask", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return "the rewrite could not be made", "failed"
	case rewritten.NotApplied != nil && run.Instructions != "":
		return rewritten.NotApplied.Told(), "not_applied"
	case rewritten.NotApplied != nil:
		return rewritten.NotApplied.Reason, "not_applied"
	}
	if err := asking.RefuseEmptyQuestion(rewritten.Text.Body); err != nil {
		return "the rewrite breaks a bound of a question: " + err.Error(), "not_applied"
	}
	if err := asking.RefuseLongWording(rewritten.Text.Body, rewritten.Text.Options); err != nil {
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
	encoded, err := core.EncodeJSON(core.CallsOf(calls))
	if err == nil {
		err = run.Rewriting.RecordCalls(ctx, s.Deps.Store.Pool, encoded)
	}
	if err != nil {
		slog.Warn("dispatch: record a rewrite's model calls", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
	}
}

type sideAnswer struct {
	answer reviewer.Answer
	post   string
}

func (s *server) askRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) <-chan sideAnswer {
	answers := make(chan sideAnswer, 1)
	s.Detached.Go(func() {
		switch {
		case run.waiting != nil:
			answers <- s.awaitRewriteAnswer(waiting, subject.Writer, *run.waiting)
		case s.SideQuestionSession(ctx, subject.Writer):
			answers <- s.sendRewriteSideQuestion(ctx, waiting, run, subject, deadline)
		default:
			answers <- sideAnswer{}
		}
	})
	return answers
}

func (s *server) sendRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) sideAnswer {
	question, err := reviewer.RewriteQuestion(s.AskAddress(ctx, run.AskID), subject.Text)
	if err != nil {
		s.Log().Warn("dispatch: write a rewrite's side question", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return sideAnswer{}
	}
	post, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (string, error) {
		return s.postRewriteSideQuestion(ctx, run, subject.Writer, question)
	})
	if err != nil {
		s.Log().Warn("dispatch: send a rewrite's side question", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return sideAnswer{}
	}
	return s.awaitRewriteAnswer(waiting, subject.Writer, waitingSideQuestion{post: post, question: question, deadline: deadline})
}

func (s *server) postRewriteSideQuestion(ctx context.Context, run askRewriteRun, writer, question string) (string, error) {
	question = lineending.ToLF(question)
	if err := core.BlockBoundError(itemblocks.Check("body", question)); err != nil {
		return "", err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var (
		attempt model.CommentDelivery
		intents []string
	)
	post, created, err := s.QueueDirectPost(ctx, tx, ledger, core.OwnDirectPost{
		Session: writer, Body: question, Delivery: "btw", Author: core.ReviewerActor,
	}, &attempt, &intents)
	if err != nil {
		return "", err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		run.Rewriting.QueueQuestion(b, post.ID)
		return nil
	}); err != nil {
		return "", err
	}
	if s.BeforeDeliveryCommit != nil {
		if err := ledger.AfterWrites(func(*store.WriteBatch) error {
			return s.BeforeDeliveryCommit(ctx, tx, core.DeliveryWrite{PostKind: model.IntentPostComment, PostID: post.ID, IntentIDs: intents})
		}); err != nil {
			return "", err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return "", err
	}
	s.Publish(ctx, core.AppendedEvents(created)...)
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
		err := s.Deps.Store.Pool.QueryRow(ctx, `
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
			slog.Warn("dispatch: read the answer to a side question", append([]any{"post", id}, apirefusal.LogFields(err)...)...)
			return ""
		case body != "":
			return body
		case failed:
			return ""
		}
		wait := deadline.Sub(s.Clock().Now())
		if wait <= 0 {
			return ""
		}
		if err := s.Clock().Sleep(ctx, min(wait, sideQuestionPoll)); err != nil {
			return ""
		}
	}
}

type askRewriteWrite struct {
	at       time.Time
	editedAt string
	original model.TextWording
}

type rewriteNotTaken string

func (reason rewriteNotTaken) Error() string { return string(reason) }

func (s *server) applyAskRewrite(ctx context.Context, run askRewriteRun, read, rewrite reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, rewrite, record, func(ask asks.Ask, state string) error {
		switch {
		case state != model.RewriteRewriting:
			return rewriteNotTaken("")
		case ask.State != asks.StateOpen:
			return rewriteNotTaken("the question was answered or closed while it was rewritten")
		case !sameAskWording(ask, read):
			return rewriteNotTaken("the asking agent changed the question while it was rewritten")
		}
		return nil
	}, run.Rewriting.QueueRewritten)
}

func (s *server) applyAskRewriteRefine(ctx context.Context, run askRewriteRun, applied askRewriteWrite, refined reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, refined, record, func(ask asks.Ask, state string) error {
		if reason := refineNotTaken(applied, ask, state); reason != "" {
			return rewriteNotTaken(reason)
		}
		return nil
	}, run.Rewriting.QueueRefined)
}

func refineNotTaken(applied askRewriteWrite, ask asks.Ask, state string) string {
	switch {
	case state != model.RewriteRewritten:
		return "another run holds the ask's rewrite"
	case ask.State != asks.StateOpen:
		return "the question was answered or closed before the refine"
	case ask.EditedAt == nil || *ask.EditedAt != applied.editedAt:
		return "the question was edited after its rewrite"
	}
	return ""
}

func (s *server) refineTakes(ctx context.Context, run askRewriteRun, applied askRewriteWrite) (reason string, err error) {
	ask, err := s.AskReads().AskUnchecked(ctx, run.AskID)
	if err != nil {
		return "", err
	}
	state, err := run.Rewriting.State(ctx, s.Deps.Store.Pool)
	if err != nil {
		return "", err
	}
	return refineNotTaken(applied, ask, state), nil
}

func (s *server) writeRunRewrite(ctx context.Context, run askRewriteRun, rewrite reviewer.Text, record model.AskRewriteEdit,
	judge func(ask asks.Ask, state string) error, keep func(*store.WriteBatch, time.Time)) (askRewriteWrite, string, error) {
	rewritten, at, err := s.AskUses().RewordInRun(ctx, asking.RunEdit{
		Run: run.Rewriting, Edit: rewriteEdit(rewrite, record), Judge: judge, Record: keep,
	}, core.ReviewerActor)
	var notTaken rewriteNotTaken
	var refused *asking.EditRefused
	switch {
	case errors.As(err, &notTaken):
		return askRewriteWrite{}, string(notTaken), nil
	case errors.As(err, &refused):
		if reason := s.askRewriteRefusal(refused.Err); reason != "" {
			return askRewriteWrite{}, reason, nil
		}
		return askRewriteWrite{}, "", err
	case err != nil:
		return askRewriteWrite{}, "", err
	}
	s.Publish(ctx, rewritten.Events...)
	previous := rewritten.Previous
	s.StoreDisplayTrees(ctx, rewritten.Ask.ID, texttrees.AskWrittenTexts(
		texttrees.AskWrittenTexts(nil, rewritten.Ask.Question, rewritten.Ask.Options), previous.Question, previous.Options)...)
	return askRewriteWrite{
		at: at, editedAt: *rewritten.Ask.EditedAt,
		original: model.TextWording{Body: previous.Question, Options: previous.Options, Multiple: previous.Multiple},
	}, "", nil
}

func sameAskWording(ask asks.Ask, read reviewer.Text) bool {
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

func rewriteEdit(rewrite reviewer.Text, record model.AskRewriteEdit) asking.Edit {
	question, multiple := lineending.ToLF(rewrite.Body), rewrite.Multiple
	edit := asking.Edit{Question: &question, Multiple: &multiple, Rewrite: &record}
	if rewrite.Options != nil {
		options := make([]model.AskOption, len(rewrite.Options))
		for i, option := range rewrite.Options {
			options[i] = model.AskOption{Label: lineending.ToLF(option.Label), Description: lineending.ToLF(option.Description)}
		}
		edit.Options = &options
	}
	return edit
}

type handlerRefusal struct {
	status        int
	code, message string
}

func (s *server) handlerRefusalOf(r *http.Request, err error) handlerRefusal {
	answer := &core.ErrorAnswer{HeaderForAPI: http.Header{}, Status: http.StatusOK, CallerLogs: r != nil}
	if r != nil {
		r = r.WithContext(apirefusal.WithRoutePolicy(r.Context(), nil))
	}
	s.WriteHandlerError(answer, r, err)
	var body core.ErrorBody
	if decodeErr := json.Unmarshal(answer.Body.Bytes(), &body); decodeErr != nil {
		code, _, _ := apirefusal.VersionPair(core.RequestRefusalForm(r), apicode.InternalError)
		return handlerRefusal{status: http.StatusInternalServerError, code: code, message: err.Error()}
	}
	return handlerRefusal{status: answer.Status, code: body.Code, message: body.Error}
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
	if refusal := s.handlerRefusalOf(nil, err); refusal.status < http.StatusInternalServerError {
		return refusal.message
	}
	return ""
}

func (s *server) failAskRewrite(ctx context.Context, run askRewriteRun, reason string) {
	events, err := s.AskUses().FailRun(ctx, run.Run, reason, core.ReviewerActor)
	if err != nil {
		slog.Warn("dispatch: record a failed rewrite", append([]any{"ask", run.AskID, "reason", reason}, apirefusal.LogFields(err)...)...)
		return
	}
	s.Publish(ctx, events...)
}
