package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/poolguard"
)

const sideQuestionPoll = 250 * time.Millisecond

var ReviewerActor = model.Actor{Kind: "system", ID: "dispatch-reviewer"}

type askRewriteRun struct {
	asking.Run
	model   reviewer.Model
	waiting *waitingSideQuestion
}

type waitingSideQuestion struct {
	message, question string
	deadline          time.Time
}

func (s *Server) PostContext() context.Context {
	lifetime := s.Lifetime
	if lifetime == nil {
		lifetime = context.Background()
	}
	return poolguard.WithTransactionTracking(lifetime)
}

func (s *Server) recordRewriteRequest(person model.Actor, project, route string) {
	event := store.WritingCheckEvent{
		Route: route, Method: http.MethodPost, ActorKind: person.Kind, ActorID: person.ID,
		Outcome: store.WritingCheckRewriteRequested, Reader: person.ID, Project: project,
	}
	if person.Act != nil {
		event.ActSession, event.TokenID = person.Act.Session, person.Act.TokenID
	}
	s.recordWritingCheck(s.PostContext(), event)
}

func (s *Server) recordWritingCheck(ctx context.Context, event store.WritingCheckEvent) {
	if s.Deps.Store == nil {
		return
	}
	event.At = s.Clock().Now()
	if err := s.Deps.Store.InsertWritingCheckEvent(ctx, event); err != nil {
		slog.Warn("dispatch: record a writing check event", "route", event.Method+" "+event.Route,
			"outcome", event.Outcome, "error", err)
	}
}

func IntervalOf(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

func (s *Server) runAskRewrite(ctx context.Context, run askRewriteRun) {
	stopBeat := modelrun.Beat(ctx, RunHeartbeat, s.Clock(), func(ctx context.Context) error {
		return run.Rewriting.Beat(ctx, s.Deps.Store.Pool)
	})
	defer stopBeat()
	deadline := s.Clock().Now().Add(SideQuestionWait)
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
		slog.Warn("dispatch: read an ask to rewrite", "ask", run.AskID, "error", err)
		return
	}
	subject.Reader = run.By.ID
	record, err := reviewer.BuildRecord(ctx, s.Deps.Store, subject)
	if err != nil {
		s.failAskRewrite(ctx, run, "Dispatch could not read the record of the question")
		slog.Warn("dispatch: read the record of an ask to rewrite", "ask", run.AskID, "error", err)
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
		slog.Warn("dispatch: write a rewrite's draft", "ask", run.AskID, "error", err)
	}
	calls = rewritten.Calls
	s.recordAskRewriteCalls(ctx, run, calls)
	if reason, ended := rewriteTrouble(run, rewritten, err); reason != "" {
		outcome = ended
		s.failAskRewrite(ctx, run, reason)
		return
	}
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.By, Reason: run.Instructions, Kept: keepNames(rewritten.Kept)}
	applied, reason, err := s.ApplyAskRewrite(ctx, run, subject.Text, rewritten.Text, edit)
	switch {
	case err != nil:
		s.failAskRewrite(ctx, run, "Dispatch could not write the rewrite")
		slog.Warn("dispatch: write an ask's rewrite", "ask", run.AskID, "error", err)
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
		slog.Info("dispatch: a rewrite's refine was not made", "ask", run.AskID, "reason", reason, "error", err)
		return
	}
	refine, err := reviewer.Rewrite(ctx, run.model, rd.Config.Rules, record, side.answer, run.Instructions, nil)
	calls = append(calls, refine.Calls...)
	s.recordAskRewriteCalls(ctx, run, calls)
	refined = s.refineAskRewrite(ctx, run, applied, side, refine, err)
}

func (s *Server) refineAskRewrite(ctx context.Context, run askRewriteRun, applied askRewriteWrite, side sideAnswer, refine reviewer.Rewritten, made error) time.Time {
	reason, _ := rewriteTrouble(run, refine, made)
	var (
		written askRewriteWrite
		err     error
	)
	if reason == "" {
		edit := model.AskRewriteEdit{
			By: model.RewriteByPerson, AskedBy: run.By, Reason: run.Instructions, Kept: keepNames(refine.Kept),
			AgentAnswer: true, QuestionMessage: side.message, Original: &applied.original,
		}
		written, reason, err = s.applyAskRewriteRefine(ctx, run, applied, refine.Text, edit)
	}
	switch {
	case err != nil:
		slog.Warn("dispatch: write a rewrite's refine", "ask", run.AskID, "error", err)
	case reason != "":
		slog.Info("dispatch: a rewrite's refine was not written", "ask", run.AskID, "reason", reason)
	}
	return written.at
}

func rewriteTrouble(run askRewriteRun, rewritten reviewer.Rewritten, err error) (reason, outcome string) {
	var failed *reviewer.ModelError
	switch {
	case errors.As(err, &failed):
		return "the model gave no rewrite: " + ModelFailure(failed), "failed"
	case err != nil:
		slog.Warn("dispatch: rewrite an ask", "ask", run.AskID, "error", err)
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

func (s *Server) recordAskRewriteCalls(ctx context.Context, run askRewriteRun, calls []reviewer.Call) {
	if len(calls) == 0 {
		return
	}
	encoded, err := EncodeJSON(CallsOf(calls))
	if err == nil {
		err = run.Rewriting.RecordCalls(ctx, s.Deps.Store.Pool, encoded)
	}
	if err != nil {
		slog.Warn("dispatch: record a rewrite's model calls", "ask", run.AskID, "error", err)
	}
}

type ReviewerCall struct {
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

func CallsOf(calls []reviewer.Call) []ReviewerCall {
	read := make([]ReviewerCall, len(calls))
	for i, call := range calls {
		read[i] = ReviewerCall{
			Purpose: call.Purpose, Deployment: call.Deployment, Served: lineending.ToLF(call.Served),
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

func ModelFailure(failed *reviewer.ModelError) string {
	switch {
	case failed.Err != nil && errors.Is(failed.Err, context.DeadlineExceeded):
		return "it did not answer in time"
	case failed.Err != nil:
		return "the call failed"
	}
	return string(failed.Fault)
}

type sideAnswer struct {
	answer  reviewer.Answer
	message string
}

func (s *Server) askRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) <-chan sideAnswer {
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

func (s *Server) sendRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) sideAnswer {
	question, err := reviewer.RewriteQuestion(s.AskAddress(ctx, run.AskID), subject.Text)
	if err != nil {
		slog.Warn("dispatch: write a rewrite's side question", "ask", run.AskID, "error", err)
		return sideAnswer{}
	}
	target, delivery := "session:"+subject.Writer, "btw"
	input := CreateMessageInput{Body: question, Target: &target, Delivery: &delivery}
	if _, err := ValidateCreateMessage(&input); err != nil {
		slog.Warn("dispatch: write a rewrite's side question", "ask", run.AskID, "error", err)
		return sideAnswer{}
	}
	input.recordWith = run.Rewriting.QueueQuestion
	message, _, err := s.CreateStoredMessage(ctx, "", nil, input, delivery, false, ReviewerActor)
	if err != nil {
		slog.Warn("dispatch: send a rewrite's side question", "ask", run.AskID, "error", err)
		return sideAnswer{}
	}
	return s.awaitRewriteAnswer(waiting, subject.Writer, waitingSideQuestion{message: message.ID, question: question, deadline: deadline})
}

func (s *Server) awaitRewriteAnswer(waiting context.Context, writer string, asked waitingSideQuestion) sideAnswer {
	answer := reviewer.Answer{Question: asked.question, Text: s.awaitSideAnswer(waiting, asked.message, writer, asked.deadline)}
	return sideAnswer{answer: answer, message: asked.message}
}

func (s *Server) awaitSideAnswer(ctx context.Context, id, session string, deadline time.Time) string {
	for {
		var (
			body   string
			failed bool
		)
		err := s.Deps.Store.Pool.QueryRow(ctx, `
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
		wait := deadline.Sub(s.Clock().Now())
		if wait <= 0 {
			return ""
		}
		if err := s.Clock().Sleep(ctx, min(wait, sideQuestionPoll)); err != nil {
			return ""
		}
	}
}

func (s *Server) AskAddress(ctx context.Context, id string) string {
	if facts, err := asks.FactsUnchecked(ctx, s.Deps.Store.Pool, id); err == nil {
		if address := facts.Address(); address != "" {
			return address
		}
	}
	return id
}

type askRewriteWrite struct {
	at       time.Time
	editedAt string
	original model.TextWording
}

type rewriteNotTaken string

func (reason rewriteNotTaken) Error() string { return string(reason) }

func (s *Server) ApplyAskRewrite(ctx context.Context, run askRewriteRun, read, rewrite reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, rewrite, record, func(ask model.Ask, state string) error {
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

func (s *Server) applyAskRewriteRefine(ctx context.Context, run askRewriteRun, applied askRewriteWrite, refined reviewer.Text, record model.AskRewriteEdit) (askRewriteWrite, string, error) {
	return s.writeRunRewrite(ctx, run, refined, record, func(ask model.Ask, state string) error {
		if reason := refineNotTaken(applied, ask, state); reason != "" {
			return rewriteNotTaken(reason)
		}
		return nil
	}, run.Rewriting.QueueRefined)
}

func refineNotTaken(applied askRewriteWrite, ask model.Ask, state string) string {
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

func (s *Server) refineTakes(ctx context.Context, run askRewriteRun, applied askRewriteWrite) (reason string, err error) {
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

func (s *Server) writeRunRewrite(ctx context.Context, run askRewriteRun, rewrite reviewer.Text, record model.AskRewriteEdit,
	judge func(ask model.Ask, state string) error, keep func(*store.WriteBatch, time.Time)) (askRewriteWrite, string, error) {
	rewritten, at, err := s.AskUses().RewordInRun(ctx, asking.RunEdit{
		Run: run.Rewriting, Edit: rewriteEdit(rewrite, record), Judge: judge, Record: keep,
	}, ReviewerActor)
	var notTaken rewriteNotTaken
	var refused *asking.EditRefused
	switch {
	case errors.As(err, &notTaken):
		return askRewriteWrite{}, string(notTaken), nil
	case errors.As(err, &refused):
		if reason := s.AskRewriteRefusal(refused.Err); reason != "" {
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

type HandlerRefusal struct {
	Status  int    `json:"-" dispatch:"private"`
	Code    string `json:"-" dispatch:"private"`
	Message string `json:"-" dispatch:"private"`
}

func (s *Server) HandlerRefusalOf(r *http.Request, err error) HandlerRefusal {
	answer := &ErrorAnswer{HeaderForAPI: http.Header{}, Status: http.StatusOK, CallerLogs: r != nil}
	s.WriteHandlerError(answer, r, err)
	var body ErrorBody
	if decodeErr := json.Unmarshal(answer.Body.Bytes(), &body); decodeErr != nil {
		code, _ := RefusalPair(r, apicode.InternalError)
		return HandlerRefusal{Status: http.StatusInternalServerError, Code: code, Message: err.Error()}
	}
	return HandlerRefusal{Status: answer.Status, Code: body.Code, Message: body.Error}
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
	case errors.As(err, &unrepresentable):
		return "the decision block cannot hold the rewrite: " + unrepresentable.Reason
	case errors.As(err, &invalid):
		return "the decision block cannot hold the rewrite: " + invalid.Error()
	}
	if refusal := s.HandlerRefusalOf(nil, err); refusal.Status < http.StatusInternalServerError {
		return refusal.Message
	}
	return ""
}

func (s *Server) failAskRewrite(ctx context.Context, run askRewriteRun, reason string) {
	events, err := s.AskUses().FailRun(ctx, run.Run, reason, ReviewerActor)
	if err != nil {
		slog.Warn("dispatch: record a failed rewrite", "ask", run.AskID, "reason", reason, "error", err)
		return
	}
	s.Publish(ctx, events...)
}
