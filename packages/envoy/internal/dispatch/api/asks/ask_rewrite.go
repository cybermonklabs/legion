package asks

import (
	"context"

	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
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

// sideQuestionWaitLine is what a run logs, at INFO, right before it waits for its side question to
// settle (awaitSideQuestionSettled).
const sideQuestionWaitLine = "dispatch: a rewrite waits for its side question before it writes its outcome"

type AskRewriteRun struct {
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

func (s *Server) recordRewriteRequest(person model.Actor, project, method, route string) {
	event := store.WritingCheckEvent{
		Route: route, Method: method, ActorKind: person.Kind, ActorID: person.ID,
		Outcome: store.WritingCheckRewriteRequested, Reader: person.ID, Project: project,
	}
	if person.Act != nil {
		event.ActSession, event.TokenID = person.Act.Session, person.Act.TokenID
	}
	s.recordWritingCheck(conversationkit.Of(s.Server).PostContext(), event)
}

func (s *Server) recordWritingCheck(ctx context.Context, event store.WritingCheckEvent) {
	if s.Deps.Store == nil {
		return
	}
	event.At = s.Clock().Now()
	if err := s.Deps.Store.InsertWritingCheckEvent(ctx, event); err != nil {
		slog.Warn("dispatch: record a writing check event",
			append([]any{"route", event.Method + " " + event.Route, "outcome", event.Outcome}, apirefusal.LogFields(err)...)...)
	}
}

func (s *Server) runAskRewrite(ctx context.Context, run AskRewriteRun) {
	stopBeat := modelrun.Beat(ctx, conversationkit.RunHeartbeat, s.Clock(), func(ctx context.Context) error {
		return run.Rewriting.Beat(ctx, s.Deps.Store.Pool)
	})
	defer stopBeat()
	began := s.Clock().Now()
	deadline := began.Add(core.SideQuestionWait)
	var (
		outcome = "failed"
		calls   []reviewer.Call
		applied AskRewriteWrite
		refined time.Time
		drafts  = s.newAskRewriteDrafts(run)
	)
	defer func() {
		record := conversationkit.Of(s.Server).ModelAidRecord("rewrite", run.Rewriting.Run, run.Started, calls)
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
	record, err := reviewer.BuildRecord(ctx, s.Deps.Store, s.Deps.Docs, subject)
	if err != nil {
		s.failAskRewrite(ctx, run, "Dispatch could not read the record of the question")
		s.Log().Warn("dispatch: read the record of an ask to rewrite", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return
	}
	asking := conversationkit.Of(s.Server).PostContext()
	waiting, stopWaiting := context.WithCancel(asking)
	defer stopWaiting()
	asked := subject
	asked.Text = record.Asked
	answers, settled := s.AskRewriteSideQuestion(asking, waiting, run, asked, deadline)
	rd := s.Deps.RewriteDefine
	rewritten, err := reviewer.Rewrite(ctx, run.model, rd.Config.Rules, record, reviewer.Answer{}, run.Instructions, func(text reviewer.Text) {
		drafts.put(ctx, text)
	})
	if err := drafts.writer.Flush(ctx); err != nil {
		s.Log().Warn("dispatch: write a rewrite's draft", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
	}
	calls = rewritten.Calls
	s.recordAskRewriteCalls(ctx, run, calls)
	s.awaitSideQuestionSettled(ctx, run, settled, began)
	if reason, ended := rewriteTrouble(run, rewritten, err); reason != "" {
		outcome = ended
		s.failAskRewrite(ctx, run, reason)
		return
	}
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.By, Reason: run.Instructions, Kept: keepNames(rewritten.Kept)}
	applied, reason, err := s.ApplyAskRewrite(ctx, run, record.Text, rewritten.Text, edit)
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

func (s *Server) refineAskRewrite(ctx context.Context, run AskRewriteRun, applied AskRewriteWrite, side SideAnswer, refine reviewer.Rewritten, made error) time.Time {
	reason, _ := rewriteTrouble(run, refine, made)
	var (
		written AskRewriteWrite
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

func rewriteTrouble(run AskRewriteRun, rewritten reviewer.Rewritten, err error) (reason, outcome string) {
	var failed *reviewer.ModelError
	switch {
	case errors.As(err, &failed):
		return "the model gave no rewrite: " + conversationkit.ModelFailure(failed), "failed"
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

func (s *Server) recordAskRewriteCalls(ctx context.Context, run AskRewriteRun, calls []reviewer.Call) {
	if len(calls) == 0 {
		return
	}
	encoded, err := core.EncodeJSON(conversationkit.CallsOf(calls))
	if err == nil {
		err = run.Rewriting.RecordCalls(ctx, s.Deps.Store.Pool, encoded)
	}
	if err != nil {
		slog.Warn("dispatch: record a rewrite's model calls", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
	}
}

type SideAnswer struct {
	answer reviewer.Answer
	post   string
}

// awaitSideQuestionSettled waits, before the run writes its outcome, until its side question has
// settled (AskRewriteSideQuestion). The row leaves rewriting as the run writes its outcome, its
// rewrite or its failure, and a press that then found no question named on it would start a run
// that asks the session a second one. While the run waits, its row reads rewriting and its
// heartbeat goes on, so a press gets the run's state and starts nothing. The failures before the
// model call need no wait: they come before the question can go out, and a question the run joins
// is named on its row from its start. A run that must wait logs one line right before it waits,
// and none where the question has settled. The wait ends at the run's bound, began plus
// AskRewriteBound, or with ctx; the run then writes its outcome, and a question stored after that
// rolls back (asks.Rewriting.QueueQuestion), so no second one goes out for it.
func (s *Server) awaitSideQuestionSettled(ctx context.Context, run AskRewriteRun, settled <-chan struct{}, began time.Time) {
	select {
	case <-settled:
		return
	default:
	}
	s.Log().Info(sideQuestionWaitLine, "ask", run.AskID, "run", run.Rewriting.Run)
	bound := s.Clock().NewTimerAt(began.Add(core.AskRewriteBound()))
	defer bound.Stop()
	select {
	case <-settled:
	case <-bound.C():
		s.Log().Warn("dispatch: a rewrite writes its outcome before its side question settled: its bound passed",
			"ask", run.AskID, "run", run.Rewriting.Run)
	case <-ctx.Done():
	}
}

// AskRewriteSideQuestion asks the asking session the run's one side question where it takes one
// now (SideQuestionSession), on a goroutine of its own, so the run calls the model without waiting
// for the listener's answer or the session's. A run that joins an earlier run's question still
// waiting (AskRewriteRun.waiting), which its row names from its start, sends none and waits for the
// answer to that one. It returns the channel its one SideAnswer comes on, the zero SideAnswer where
// no question goes out, and the channel it closes once the question has settled: stored, with the
// run's row naming it, or none going out. Where that is known without a call, for a question the
// run joins and for a writer no side question can reach (SideQuestionReachable), it closes that
// channel before it returns, so whether the run waits for it never turns on when a goroutine runs;
// else the goroutine closes it at the post's commit, or once it knows no question is stored.
func (s *Server) AskRewriteSideQuestion(ctx, waiting context.Context, run AskRewriteRun, subject reviewer.Subject, deadline time.Time) (<-chan SideAnswer, <-chan struct{}) {
	answers, settled := make(chan SideAnswer, 1), make(chan struct{})
	settle := sync.OnceFunc(func() { close(settled) })
	sends := run.waiting == nil && conversationkit.Of(s.Server).SideQuestionReachable(subject.Writer)
	if !sends {
		settle()
	}
	if !s.Detached.Go(func() {
		defer settle()
		switch {
		case run.waiting != nil:
			answers <- s.awaitRewriteAnswer(waiting, subject.Writer, *run.waiting)
		case sends && conversationkit.Of(s.Server).SideQuestionSession(ctx, subject.Writer):
			answers <- s.sendRewriteSideQuestion(ctx, waiting, run, subject, deadline, settle)
		default:
			answers <- SideAnswer{}
		}
	}) {
		settle()
		answers <- SideAnswer{}
	}
	return answers, settled
}

// sendRewriteSideQuestion sends the run's side question and waits for its answer. It calls stored
// once the transaction that stores the post has committed, before the post's event goes out. The
// run's row names the question in that transaction (asks.Rewriting.QueueQuestion), so a press that
// can find the question stored finds it waiting too and asks no second one; where the run no longer
// holds its row rewriting, the post rolls back and no session is asked for this run.
func (s *Server) sendRewriteSideQuestion(ctx, waiting context.Context, run AskRewriteRun, subject reviewer.Subject, deadline time.Time, stored func()) SideAnswer {
	question, err := reviewer.RewriteQuestion(conversationkit.Of(s.Server).AskAddress(ctx, run.AskID), subject.Text)
	if err != nil {
		s.Log().Warn("dispatch: write a rewrite's side question", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return SideAnswer{}
	}
	post, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (string, error) {
		return s.postRewriteSideQuestion(ctx, run, subject.Writer, question, stored)
	})
	switch {
	case errors.Is(err, asks.ErrRunEnded):
		s.Log().Info("dispatch: a rewrite's side question was not stored: its run had ended", "ask", run.AskID, "run", run.Rewriting.Run)
		return SideAnswer{}
	case err != nil:
		s.Log().Warn("dispatch: send a rewrite's side question", append([]any{"ask", run.AskID}, apirefusal.LogFields(err)...)...)
		return SideAnswer{}
	}
	return s.awaitRewriteAnswer(waiting, subject.Writer, waitingSideQuestion{post: post, question: question, deadline: deadline})
}

func (s *Server) postRewriteSideQuestion(ctx context.Context, run AskRewriteRun, writer, question string, stored func()) (string, error) {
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
	post, created, err := conversationkit.Of(s.Server).QueueDirectPost(ctx, tx, ledger, core.OwnDirectPost{
		Session: writer, Body: question, Delivery: "btw", Author: conversationkit.ReviewerActor.After(run.By),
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
	if err := s.Hooks.RunBeforeCommentCommit(ctx, ledger, tx, post.ID, &intents); err != nil {
		return "", err
	}
	if err := ledger.Commit(ctx); err != nil {
		return "", err
	}
	stored()
	s.Publish(ctx, core.AppendedEvents(created)...)
	return post.ID, nil
}

func (s *Server) awaitRewriteAnswer(waiting context.Context, writer string, asked waitingSideQuestion) SideAnswer {
	answer := reviewer.Answer{Question: asked.question, Text: s.awaitSideAnswer(waiting, asked.post, writer, asked.deadline)}
	return SideAnswer{answer: answer, post: asked.post}
}

func (s *Server) awaitSideAnswer(ctx context.Context, id, session string, deadline time.Time) string {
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

type AskRewriteWrite struct {
	at       time.Time
	editedAt string
	original model.TextWording
	left     *docs.AskBlockWords
}

type rewriteNotTaken string

func (reason rewriteNotTaken) Error() string { return string(reason) }

func (s *Server) ApplyAskRewrite(ctx context.Context, run AskRewriteRun, read, rewrite reviewer.Text, record model.AskRewriteEdit) (AskRewriteWrite, string, error) {
	edit, inBlock := rewriteEdit(rewrite, record), read.Kind == reviewer.KindDecisionBlock
	if inBlock {
		edit.Read = &docs.AskBlockWords{Markdown: read.Body, Options: read.Options, Multiple: read.Multiple}
	}
	return s.writeRunRewrite(ctx, run, edit, func(ask asks.Ask, state string) error {
		switch {
		case state != model.RewriteRewriting:
			return rewriteNotTaken("")
		case ask.State != asks.StateOpen:
			return rewriteNotTaken("the question was answered or closed while it was rewritten")
		case !inBlock && !sameAskWording(ask, read):
			return rewriteNotTaken("the asking agent changed the question while it was rewritten")
		}
		return nil
	}, run.Rewriting.QueueRewritten)
}

func (s *Server) applyAskRewriteRefine(ctx context.Context, run AskRewriteRun, applied AskRewriteWrite, refined reviewer.Text, record model.AskRewriteEdit) (AskRewriteWrite, string, error) {
	edit := rewriteEdit(refined, record)
	edit.Read = applied.left
	return s.writeRunRewrite(ctx, run, edit, func(ask asks.Ask, state string) error {
		if reason := refineNotTaken(applied, ask, state); reason != "" {
			return rewriteNotTaken(reason)
		}
		return nil
	}, run.Rewriting.QueueRefined)
}

func refineNotTaken(applied AskRewriteWrite, ask asks.Ask, state string) string {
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

func (s *Server) refineTakes(ctx context.Context, run AskRewriteRun, applied AskRewriteWrite) (reason string, err error) {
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

func (s *Server) writeRunRewrite(ctx context.Context, run AskRewriteRun, edit asking.Edit,
	judge func(ask asks.Ask, state string) error, keep func(*store.WriteBatch, time.Time)) (AskRewriteWrite, string, error) {
	rewritten, at, err := conversationkit.Of(s.Server).AskUses().RewordInRun(ctx, asking.RunEdit{
		Run: run.Rewriting, Edit: edit, Judge: judge, Record: keep,
	}, conversationkit.ReviewerActor.After(run.By))
	var notTaken rewriteNotTaken
	var refused *asking.EditRefused
	switch {
	case errors.As(err, &notTaken):
		return AskRewriteWrite{}, string(notTaken), nil
	case errors.Is(err, asks.ErrRunEnded):
		// The run's heartbeat lapsed between its judge and its write (asks.Rewriting.QueueRewritten).
		return AskRewriteWrite{}, "", nil
	case errors.As(err, &refused):
		if reason := s.AskRewriteRefusal(refused.Err); reason != "" {
			return AskRewriteWrite{}, reason, nil
		}
		return AskRewriteWrite{}, "", err
	case err != nil:
		return AskRewriteWrite{}, "", err
	}
	s.PublishAt(ctx, rewritten.CommittedAt, rewritten.Events...)
	previous := rewritten.Previous
	original := rewritten.Original
	texts := texttrees.AskWrittenTexts(nil, rewritten.Ask.Question, rewritten.Ask.Options)
	texts = texttrees.AskWrittenTexts(texts, previous.Question, previous.Options)
	graphkit.Of(s.Server).StoreDisplayTrees(ctx, rewritten.Ask.ID, texttrees.AskWrittenTexts(texts, original.Body, original.Options)...)
	return AskRewriteWrite{at: at, editedAt: *rewritten.Ask.EditedAt, original: original, left: rewritten.Left}, "", nil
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

func (s *Server) AskRewriteRefusal(err error) string {
	if err == nil {
		return ""
	}
	var (
		unrepresentable *docs.ErrAskBlockUnrepresentable
		invalid         *docs.ErrInvalidAskBlock
	)
	switch {
	case errors.Is(err, docs.ErrAskBlockChanged):
		return "the question changed while it was rewritten"
	case errors.As(err, &unrepresentable):
		return "the decision block cannot hold the rewrite: " + unrepresentable.Reason
	case errors.As(err, &invalid):
		return "the decision block cannot hold the rewrite: " + invalid.Error()
	}
	if refusal := requestkit.Of(s.Server).HandlerRefusalOf(nil, err); refusal.Status < http.StatusInternalServerError {
		return refusal.Message
	}
	return ""
}

func (s *Server) failAskRewrite(ctx context.Context, run AskRewriteRun, reason string) {
	events, committed, err := conversationkit.Of(s.Server).AskUses().FailRun(ctx, run.Run, reason, conversationkit.ReviewerActor.After(run.By))
	if err != nil {
		slog.Warn("dispatch: record a failed rewrite", append([]any{"ask", run.AskID, "reason", reason}, apirefusal.LogFields(err)...)...)
		return
	}
	s.PublishAt(ctx, committed, events...)
}
