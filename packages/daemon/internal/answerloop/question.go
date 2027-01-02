package answerloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/websearch"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func (l *Loop) process(ctx context.Context, q store.AnswerQuestion) error {
	h, err := intake.DecodeHandoff(q.Handoff)
	if err != nil {
		return l.drop(ctx, &q, fmt.Sprintf("its recorded hand-off cannot be read: %v", err))
	}
	if outsideAnswerLoop(q.Role, q.Token, h) {
		return l.drop(ctx, &q, "the stored question belongs to the controller")
	}
	origin, err := ReadOrigin(h)
	if err != nil {
		return l.drop(ctx, &q, fmt.Sprintf("its recorded hand-off is no question: %v", err))
	}
	switch q.State {
	case store.QuestionReceived, store.QuestionGenerating:
		return l.generate(ctx, q, origin)
	case store.QuestionAppended:
		return l.post(ctx, q, origin)
	case store.QuestionForwarded:
		return l.deliverForward(ctx, q, origin)
	}
	return nil
}

func (l *Loop) generate(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	if decided(q) {
		l.cfg.Log.Info("answers: the question's reply is recorded already; it is settled, not answered again",
			"question", q.ID, "session", q.Session, "state", q.State)
		return l.settle(ctx, q, origin)
	}
	conv, ok, err := l.cfg.Store.AgentConversation(ctx, q.Session)
	if err != nil {
		return err
	}
	if !ok {
		return l.decideFault(ctx, q, origin, ReasonNoConversation)
	}
	if l.cfg.Gate.Running(conv.Token, conv.Session) {
		return l.forward(ctx, q, origin)
	}
	sessionStore, refused, err := l.sessionStore(ctx, conv)
	if err != nil {
		return err
	}
	if refused != "" {
		l.cfg.Log.Warn("answers: the engine resumes no such conversation", "question", q.ID, "session", q.Session,
			"harness", conv.Harness, "location", conv.Location, "reason", refused)
		return l.decideFault(ctx, q, origin, refused)
	}
	now := l.cfg.Now()
	spent, err := l.cfg.Store.AnswerSpend(ctx, l.cfg.Project, now)
	if err != nil {
		return err
	}
	if spent >= l.cfg.Answers.Bounds.DailyUSD {
		return l.decideFault(ctx, q, origin, ReasonOverLimit)
	}
	facts, err := l.cfg.Issues.Facts(ctx, conv.Issue)
	if err != nil {
		return fmt.Errorf("read what changed on %s: %w", conv.Issue, err)
	}
	if facts.Repository.IsZero() {
		return l.decideFault(ctx, q, origin, ReasonNoRepository)
	}
	if q.State != store.QuestionGenerating {
		if err := l.move(ctx, &q, store.QuestionGenerating, store.QuestionReceived); err != nil {
			return err
		}
	}
	pullRequest := 0
	if facts.PullRequest != nil {
		pullRequest = facts.PullRequest.Number
	}
	agent := ghtool.Agent{Issue: conv.Issue, Role: conv.Role, Session: conv.Session, Phase: facts.Phase, Repository: facts.Repository,
		Head: facts.HandoffCommits[conv.Role], PullRequest: pullRequest}
	if l.cfg.AppID != nil {
		agent.AppID = l.cfg.AppID(ctx, conv.Issue, conv.Role)
	}
	tool, err := l.cfg.Tools.Open(ctx, agent, q.ID)
	if err != nil {
		return fmt.Errorf("open the gh tool: %w", err)
	}
	defer func() {
		if err := tool.Close(); err != nil {
			l.cfg.Log.Warn("answers: the gh tool's directory was not removed", "question", q.ID, "error", err)
		}
	}()
	var dispatchTool answer.Dispatch
	if l.cfg.DispatchTools != nil {
		opened, err := l.cfg.DispatchTools.Open(conv.Session, q.ID, l.toolPlace(ctx, q, origin))
		if err != nil {
			return fmt.Errorf("open the dispatch tool: %w", err)
		}
		defer func() {
			if err := opened.Close(); err != nil {
				l.cfg.Log.Warn("answers: the dispatch tool's directory was not removed", "question", q.ID, "error", err)
			}
		}()
		dispatchTool = opened
	}
	var webSearch answer.WebSearch
	if l.cfg.WebSearchTools != nil {
		opened, err := l.cfg.WebSearchTools.Open(q.ID)
		if err != nil {
			return fmt.Errorf("open the web_search tool: %w", err)
		}
		webSearch = opened
	}
	earlier, err := l.earlierCalls(ctx, q, tool)
	if err != nil {
		return err
	}
	req := answer.Request{
		Agent:         answer.Agent{Token: conv.Token, Role: conv.Role, Issue: conv.Issue, Session: conv.Session, Phase: facts.Phase, GHUsage: agent.Usage()},
		Store:         sessionStore,
		ChangeNote:    changeNote(conv.Issue, facts),
		Question:      answer.Question{ID: q.ID, Text: origin.Text, Asker: origin.Asker, Where: origin.Where},
		MayAskNothing: q.MayAskNothing, Again: true, Earlier: earlier,
		GH: tool, Dispatch: dispatchTool, WebSearch: webSearch, Paused: l.cfg.Paused, Log: l.cfg.Log,
	}
	var reply answer.Reply
	ran, err := l.cfg.Gate.Write(conv.Token, conv.Session, func() error {
		var invocation int64
		if recordsDispatchCallback(origin) {
			var err error
			invocation, err = l.cfg.Store.BeginAnswerInvocation(ctx, q.ID)
			if err != nil {
				return fmt.Errorf("record answer invocation before running: %w", err)
			}
		}
		var answerErr error
		reply, answerErr = l.cfg.Answer(ctx, req)
		if invocation != 0 && answerErr == nil && reply.RunnerExit != nil {
			dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := l.cfg.Store.RecordAnswerRunnerExit(dbCtx, invocation, *reply.RunnerExit); err != nil {
				return fmt.Errorf("record the reaped answer child: %w", err)
			}
		}
		return answerErr
	})
	if reply.CostUSD > 0 {
		if spendErr := l.cfg.Store.AddAnswerSpend(context.WithoutCancel(ctx), l.cfg.Project, now, reply.CostUSD); spendErr != nil {
			l.cfg.Log.Error("answers: the answer's cost was not added to the day's spend", "question", q.ID, "costUSD", reply.CostUSD, "error", spendErr)
		}
	}
	switch {
	case errors.Is(err, answer.ErrRunnerExitUnknown):
		// Do not forward, wake, or post in the stopped agent's name. Record the reason first
		// so a daemon restart after the controller notice cannot answer the question again.
		q.ReplyKind, q.ReplyText, q.PassReason, q.Wake = "", "", string(answer.RunnerExitUnknown), false
		if err := l.move(ctx, &q, store.QuestionGenerating, store.QuestionGenerating); err != nil {
			return err
		}
		return l.passOnUnposted(ctx, q, origin)
	case err != nil:
		return err
	case !ran:
		l.cfg.Log.Info("answers: the agent's claim runs the conversation or is starting; the question is forwarded, nothing answered",
			"question", q.ID, "session", q.Session)
		return l.forward(ctx, q, origin)
	}
	switch {
	case reply.Fault == answer.Lease || reply.Fault == answer.Ended:
		return l.keep(q, reply)
	case reply.Fault == answer.ProviderError && l.paused() && !l.wakes(q):
		return l.keepForResume(ctx, q, reply)
	}
	switch {
	case reply.Fault == answer.ToolList:
		q.ReplyKind, q.ReplyText, q.PassReason, q.Wake = "", "", string(reply.Fault), false
	case reply.Fault != "":
		text, err := l.faultText(ctx, q.ID, Reason(reply.Fault))
		if err != nil {
			return err
		}
		q.ReplyKind, q.ReplyText, q.PassReason = "", text, string(reply.Fault)
	default:
		q.ReplyKind, q.ReplyText, q.PassReason = string(reply.Kind), reply.Text, ""
		switch reply.Kind {
		case answer.NotAnswered:
			q.PassReason = string(ReasonNotAnswered)
		case answer.NeedsWork:
			q.PassReason = string(ReasonNeedsWork)
		}
	}
	if reply.Fault != answer.ToolList && unposted(q) && l.wakes(q) {
		q.Wake = true
		if err := l.move(ctx, &q, store.QuestionAppended, store.QuestionGenerating); err != nil {
			return err
		}
		return l.post(ctx, q, origin)
	}
	if err := l.move(ctx, &q, store.QuestionGenerating, store.QuestionGenerating); err != nil {
		return err
	}
	return l.settle(ctx, q, origin)
}

func (l *Loop) sessionStore(ctx context.Context, conv store.AgentConversation) (answer.Store, Reason, error) {
	if conv.Harness != runtime.BackendOmp {
		return answer.Store{}, ReasonUnknownFormat, nil
	}
	if dsnFile := l.cfg.Answers.ConversationStore.DSNFile; dsnFile != "" {
		lookup, cancel := context.WithTimeout(ctx, sessionLookupTimeout)
		defer cancel()
		conn, err := l.connectSessionTable(lookup, dsnFile)
		if err != nil {
			return answer.Store{}, "", fmt.Errorf("read the session row of %s: %w", conv.Session, err)
		}
		path, found, unlisted, err := ompsessions.FindByID(lookup, conn, conv.Session)
		_ = conn.Close(context.Background())
		switch {
		case err != nil:
			return answer.Store{}, "", fmt.Errorf("read the session row of %s: %w", conv.Session, err)
		case !found:
			return answer.Store{}, ReasonNoConversation, nil
		case unlisted:
			l.cfg.Log.Warn("answers: the id table leads to no file of the session, which was found by its name",
				"session", conv.Session, "sessionFile", path)
		}
		return answer.Store{DSNFile: dsnFile, SessionFile: path}, "", nil
	}
	if !filepath.IsAbs(conv.Location) {
		return answer.Store{}, ReasonUnknownFormat, nil
	}
	if _, err := os.Stat(conv.Location); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return answer.Store{}, ReasonNoConversation, nil
		}
		return answer.Store{}, "", fmt.Errorf("read the session file of %s: %w", conv.Session, err)
	}
	return answer.Store{SessionDir: filepath.Dir(conv.Location)}, "", nil
}

func (l *Loop) connectSessionTable(ctx context.Context, dsnFile string) (*ompsessions.Conn, error) {
	if l.cfg.SessionTableURL != "" {
		return ompsessions.ConnectURL(ctx, l.cfg.SessionTableURL)
	}
	return ompsessions.Connect(ctx, dsnFile)
}

const sessionLookupTimeout = 30 * time.Second

var errKept = errors.New("answers: the question waits for a later pass")

func (l *Loop) keep(q store.AnswerQuestion, reply answer.Reply) error {
	l.cfg.Log.Info("answers: the answer ended with nothing posted; the question waits for a later pass", "question", q.ID,
		"issue", q.Issue, "role", q.Role, "session", q.Session, "fault", reply.Fault, "detail", reply.Detail)
	return errKept
}

var errKeptForResume = errors.New("answers: the question waits for the project's resume")

func (l *Loop) keepForResume(ctx context.Context, q store.AnswerQuestion, reply answer.Reply) error {
	if err := l.move(ctx, &q, store.QuestionReceived, store.QuestionGenerating); err != nil {
		return err
	}
	l.mu.Lock()
	l.kept[q.Session] = true
	l.mu.Unlock()
	l.cfg.Log.Info("answers: the model provider failed while the project is paused; the question waits for the resume", "question", q.ID,
		"issue", q.Issue, "role", q.Role, "session", q.Session, "detail", reply.Detail)
	return errKeptForResume
}

func (l *Loop) settle(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	switch {
	case q.ReplyKind == string(answer.None):
		return l.drop(ctx, &q, "the message asks the agent nothing; its exchange is in the conversation")
	case q.PassReason == string(answer.ToolList), q.PassReason == string(answer.RunnerExitUnknown), endedUnanswered(q):
		return l.passOnUnposted(ctx, q, origin)
	}
	if q.State != store.QuestionAppended {
		if err := l.move(ctx, &q, store.QuestionAppended, q.State); err != nil {
			return err
		}
	}
	return l.post(ctx, q, origin)
}

func (l *Loop) passOnUnposted(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	return l.passOn(ctx, q, origin, q.State)
}

func (l *Loop) passOn(ctx context.Context, q store.AnswerQuestion, origin Origin, from store.QuestionState) error {
	if err := l.cfg.PassOn.PassOn(ctx, q, Reason(q.PassReason), origin); err != nil {
		return fmt.Errorf("pass the question on: %w", err)
	}
	return l.move(ctx, &q, store.QuestionPassedOn, from)
}

func decided(q store.AnswerQuestion) bool {
	return q.ReplyKind != "" || q.ReplyText != "" || q.PassReason != ""
}

func (l *Loop) earlierCalls(ctx context.Context, q store.AnswerQuestion, tool Tool) ([]store.AnswerToolCall, error) {
	calls, err := l.cfg.Store.AnswerToolCalls(ctx, q.ID)
	if err != nil {
		return nil, err
	}
	for i, call := range calls {
		if call.Result != nil {
			continue
		}
		var outcome string
		switch call.Tool {
		case store.ToolDispatch:
			outcome = dispatchtool.UnknownOutcome
		case store.ToolWebSearch:
			outcome = websearch.UnknownOutcome
		default:
			found, err := tool.Lookup(ctx, call.Seq)
			switch {
			case errors.Is(err, ghtool.ErrNotAWrite):
				continue
			case errors.Is(err, ghtool.ErrApprovalOutcomeUnknown):
				outcome = "The daemon has no committed approval, so the outcome is unknown. A review visible on GitHub alone does not confirm it. " +
					"Only the stopped-answer tool may retry this call. Retry the identical approval through the daemon with " +
					"gh pr review <number> -R <owner>/<repo> --approve, using the same pull request and original --body text, if any, without the tool-added Legion footer."
			case err != nil:
				l.cfg.Log.Warn("answers: a gh call of unknown outcome could not be looked up", "question", q.ID, "seq", call.Seq, "error", err)
				continue
			case found.Exists:
				outcome = "The daemon stopped while this call ran. GitHub shows what it posted, at " + found.URL + "; do not post it again."
			default:
				outcome = "The daemon stopped while this call ran. GitHub shows nothing it posted."
			}
		}
		calls[i].Result = &outcome
		if err := l.cfg.Store.FinishAnswerToolCall(ctx, q.ID, call.Seq, outcome, nil, l.cfg.Now().UTC()); err != nil {
			return nil, err
		}
	}
	return calls, nil
}

func (l *Loop) decideFault(ctx context.Context, q store.AnswerQuestion, origin Origin, reason Reason) error {
	from := q.State
	text, err := l.faultText(ctx, q.ID, reason)
	if err != nil {
		return err
	}
	q.ReplyKind, q.ReplyText, q.PassReason = "", text, string(reason)
	q.Wake = l.wakes(q)
	if err := l.move(ctx, &q, store.QuestionAppended, from); err != nil {
		return err
	}
	return l.post(ctx, q, origin)
}

func heldDecision(q store.AnswerQuestion, posted bool) (record.AgentMessageDecision, error) {
	h, err := intake.DecodeHandoff(q.Handoff)
	if err != nil {
		return record.AgentMessageDecision{}, err
	}
	event, err := intake.DispatchOf(h.Envelope)
	if err != nil {
		return record.AgentMessageDecision{}, err
	}
	decision, err := readDecision(event)
	if err != nil {
		return record.AgentMessageDecision{}, err
	}
	if posted {
		// The resumed conversation already has the complete exchange. Only
		// selections are separate from the person's free-form question.
		decision.Text = "Act on the decision in your saved conversation at " + decision.Ref + ". The daemon already answered the question there."
		if a := event.Payload.Answer; a != nil && len(a.Selected) > 0 {
			decision.Text = "Selected: " + strings.Join(a.Selected, "; ") + "\n" + decision.Text
		}
	}
	decision.Relayed = q.DecisionRelayed
	return decision, nil
}

func (l *Loop) wakes(q store.AnswerQuestion) bool {
	return q.Wake || l.cfg.Gate.Released(q.Token, q.Session)
}

func unposted(q store.AnswerQuestion) bool {
	return q.PassReason != "" || q.ReplyKind == string(answer.None)
}

func (l *Loop) recordedWrites(ctx context.Context, question string) ([]record.AgentQuestionWrite, []dispatchtool.Write, error) {
	calls, err := l.cfg.Store.AnswerToolCalls(ctx, question)
	if err != nil {
		return nil, nil, err
	}
	return ghtool.Writes(calls), dispatchtool.Writes(calls), nil
}

func (l *Loop) faultText(ctx context.Context, question string, reason Reason) (string, error) {
	writes, dispatchWrites, err := l.recordedWrites(ctx, question)
	if err != nil {
		return "", err
	}
	return l.faultReply(reason, writes, dispatchWrites), nil
}

func (l *Loop) faultReply(reason Reason, writes []record.AgentQuestionWrite, dispatchWrites []dispatchtool.Write) string {
	return l.faultSentence(reason) + ranWrites(writes) + ranDispatchWrites(dispatchWrites) + " I passed your question to the Legion controller."
}

func (l *Loop) faultSentence(reason Reason) string {
	b := l.cfg.Answers.Bounds
	switch reason {
	case Reason(answer.AnswerSeconds):
		return fmt.Sprintf("I could not answer within the %d-second bound.", int(b.Answer.Seconds()))
	case Reason(answer.ModelCalls):
		return fmt.Sprintf("I could not answer within the bound of %d model calls.", b.ModelCalls)
	case Reason(answer.Length):
		return fmt.Sprintf("My answer was cut off at the %d-token output bound.", b.OutputTokens)
	case Reason(answer.Malformed):
		return "My reply was not in the form the daemon checks, so it is not posted."
	case Reason(answer.NoReply):
		return "My model ended its answer with no reply, so nothing of it is posted."
	case Reason(answer.OmpFailed):
		return "The Oh My Pi that resumes my conversation failed, so I could not answer."
	case Reason(answer.ProviderError):
		return "My model provider failed to answer."
	case ReasonNoProvider:
		return "No model provider is configured for the model my conversation ran on."
	case ReasonNoPrice:
		return "No price is configured for the model my conversation ran on, so I am not answered on it."
	case ReasonUnmetered:
		return "My model provider reported no usage for the calls that answered, so my answer cannot be priced and I am not answered on it."
	case ReasonUnknownFormat:
		return "My conversation holds a format the daemon cannot read or write, so I cannot answer from it."
	case ReasonNoConversation:
		return "My conversation is no longer kept, so I cannot answer from it."
	case ReasonNoRepository:
		return "The daemon records no repository for my issue, so my gh tool has none to call on and I cannot answer."
	case ReasonOverLimit:
		return fmt.Sprintf("I am over the project's daily limit of $%s for answers.", strconv.FormatFloat(b.DailyUSD, 'f', -1, 64))
	}
	return "I could not answer (" + string(reason) + ")."
}

func ghWriteList(writes []record.AgentQuestionWrite) string {
	named := make([]string, len(writes))
	for i, w := range writes {
		if w.Repository == "" {
			named[i] = fmt.Sprintf("`gh %s` (naming no repository, %s)", w.Command, exitText(w.Exit))
		} else {
			named[i] = fmt.Sprintf("`gh %s` on %s (%s)", w.Command, w.Repository, exitText(w.Exit))
		}
	}
	return strings.Join(named, "; ")
}

func ranWrites(writes []record.AgentQuestionWrite) string {
	if len(writes) == 0 {
		return ""
	}
	return " I had already run these gh writes: " + ghWriteList(writes) + "."
}

func dispatchWriteList(writes []dispatchtool.Write) string {
	named := make([]string, len(writes))
	for i, w := range writes {
		named[i] = fmt.Sprintf("`dispatch %s` (%s)", w.Command, exitText(w.Exit))
	}
	return strings.Join(named, "; ")
}

func ranDispatchWrites(writes []dispatchtool.Write) string {
	if len(writes) == 0 {
		return ""
	}
	return " I had already run these Dispatch writes: " + dispatchWriteList(writes) + "."
}

func writesNote(writes []record.AgentQuestionWrite, dispatchWrites []dispatchtool.Write) string {
	var lists string
	if len(writes) > 0 {
		lists += " gh writes: " + ghWriteList(writes) + "."
	}
	if len(dispatchWrites) > 0 {
		lists += " Dispatch writes: " + dispatchWriteList(dispatchWrites) + "."
	}
	if lists == "" {
		return ""
	}
	return "\n\nThe Legion daemon's answer loop had already run these writes in your name for this message." + lists +
		" Do not repeat them: for one with no exit status, read what it did first."
}

func exitText(exit *int) string {
	if exit == nil {
		return "no exit status"
	}
	return fmt.Sprintf("exit %d", *exit)
}

func (l *Loop) post(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	if q.Wake && unposted(q) {
		return l.woken(ctx, q, origin)
	}
	if q.PassReason == string(ReasonPostRefused) || q.PassReason == string(ReasonPostNoRoute) {
		return l.finishRefusal(ctx, q, origin)
	}
	mark := "\n\n" + answerMark(q.ID)
	text := q.ReplyText
	if origin.Kind != KindEnvoy {
		text = withinEvent(text, mark)
	}
	body := text + mark
	var err error
	if origin.Kind == KindEnvoy {
		err = l.replyEnvoy(q.Session).Send(ctx, notify.Message{Target: origin.Sender, SourceSession: q.Session, Text: body, InReplyTo: origin.EventID, IdempotencyKey: q.ID})
	} else {
		err = l.sendThroughNoRoute(ctx, q, func() error { return l.postRecordedDispatchCallback(ctx, q, origin, body) })
	}
	refused := refusedForGood
	if origin.Direct && origin.AnswerOrigin == nil {
		refused = directReplyRefused
	}
	if refused(err) {
		reason := ReasonPostRefused
		wake := l.wakes(q)
		if dispatch.NoRoute(err) {
			reason = ReasonPostNoRoute
			l.cfg.Log.Warn("answers: the reply met no route at Dispatch at every send; it is not posted, and the question goes on as post_no_route",
				"question", q.ID, "session", q.Session, "released", wake, "sends", len(noRouteRetryDelays)+1, "error", err)
		} else {
			l.cfg.Log.Error("answers: the reply was refused for good", "question", q.ID, "session", q.Session, "released", wake, "error", err)
		}
		q.PassReason, q.Wake = string(reason), wake
		if err := l.move(ctx, &q, store.QuestionAppended, store.QuestionAppended); err != nil {
			return err
		}
		if wake {
			return l.woken(ctx, q, origin)
		}
		return l.finishRefusal(ctx, q, origin)
	}
	if err != nil {
		return fmt.Errorf("post the reply: %w", err)
	}
	// A pause stop holds an unanswered delivery. Only a decision is still
	// owed to the agent after the answer reached its original thread.
	q.Wake = q.HoldsDecision
	if q.Wake {
		if err := l.wakeFor(ctx, q, origin, "", true); err != nil {
			return err
		}
	}
	if q.PassReason == "" {
		return l.move(ctx, &q, store.QuestionPosted, store.QuestionAppended)
	}
	return l.passOn(ctx, q, origin, store.QuestionAppended)
}

func (l *Loop) finishRefusal(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	if err := l.cfg.PassOn.PassOn(ctx, q, Reason(q.PassReason), origin); err != nil {
		return err
	}
	return l.move(ctx, &q, store.QuestionDropped, store.QuestionAppended)
}

func recordsDispatchCallback(origin Origin) bool {
	return origin.Attempt > 0 && (origin.Kind == KindMessage || origin.Kind == KindMention)
}

func (l *Loop) postRecordedDispatchCallback(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
	if !recordsDispatchCallback(origin) {
		return l.postOnDispatch(ctx, q, origin, body)
	}
	admission, err := l.cfg.Store.AdmitAnswerCallback(ctx, q.ID, origin.Attempt, origin.AnswerOrigin != nil)
	if err != nil {
		return fmt.Errorf("record answer callback before sending: %w", err)
	}
	if err := l.postOnDispatch(ctx, q, origin, body); err != nil {
		return err
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := l.cfg.Store.AcknowledgeAnswerCallback(dbCtx, admission); err != nil {
		return fmt.Errorf("record the answer callback acknowledgement: %w", err)
	}
	return nil
}

func (l *Loop) postOnDispatch(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
	if grant := origin.AnswerOrigin; grant != nil {
		return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyWithGrant(ctx, *grant, origin.Attempt, q.Session, body))
	}
	switch origin.Kind {
	case KindMessage:
		return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyToMessage(ctx, origin.MessageID, origin.Attempt, q.Session, body))
	case KindMention:
		if origin.Direct {
			return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyToDirectPost(ctx, origin.CommentID, origin.Target, origin.Attempt, q.Session, body))
		}
		return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyToComment(ctx, origin.CommentID, origin.Target, origin.Attempt, q.Session, body))
	case KindAskReply:
		return l.postOnAsk(ctx, q, origin, body)
	case KindThreadReply:
		return l.postInThread(ctx, q, origin, body)
	}
	return fmt.Errorf("no route posts a %s", origin.Kind)
}

var noRouteRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

func (l *Loop) sendThroughNoRoute(ctx context.Context, q store.AnswerQuestion, send func() error) error {
	err := send()
	for i, delay := range noRouteRetryDelays {
		if !dispatch.NoRoute(err) {
			return err
		}
		wait := time.Duration(float64(delay) * (0.75 + l.cfg.Rand()/2))
		l.cfg.Log.Info("answers: Dispatch served no route for the reply; it is sent again after a wait", "question", q.ID, "session", q.Session,
			"send", i+1, "wait", wait, "error", err)
		if err := l.cfg.Sleep(ctx, wait); err != nil {
			return err
		}
		err = send()
	}
	return err
}

func withinEvent(text, mark string) string {
	room := dispatchtool.EventBodyMax - dispatchtool.Units16(mark)
	if dispatchtool.Units16(text) <= room {
		return text
	}
	room--
	units := 0
	for at, r := range text {
		if units += utf16.RuneLen(r); units > room {
			return text[:at] + "…"
		}
	}
	return text
}

func (l *Loop) toolPlace(ctx context.Context, q store.AnswerQuestion, o Origin) dispatchtool.Place {
	switch o.Kind {
	case KindMessage:
		return dispatchtool.Place{Comments: []string{o.MessageID}}
	case KindEnvoy:
		return dispatchtool.Place{Session: o.Sender}
	case KindMention, KindAskReply, KindThreadReply:
	default:
		return dispatchtool.Place{}
	}
	held, err := l.threadComments(ctx, o)
	if err != nil {
		l.cfg.Log.Warn("answers: the thread the answer is posted in was not read; the dispatch tool refuses replies to the comments the question names alone",
			"question", q.ID, "error", err)
	}
	place := dispatchtool.Place{Ask: o.AskID}
	for _, id := range append([]string{o.CommentID, o.Thread}, held...) {
		if id != "" && !slices.Contains(place.Comments, id) {
			place.Comments = append(place.Comments, id)
		}
	}
	return place
}

func (l *Loop) threadComments(ctx context.Context, o Origin) ([]string, error) {
	var ids []string
	var replies []dispatch.Comment
	if o.AskID != "" {
		ask, err := l.cfg.Dispatch.AskThread(ctx, o.AskID)
		if err != nil {
			return nil, fmt.Errorf("read the thread of ask %s: %w", o.AskID, err)
		}
		replies = ask.Replies
		ids = make([]string, 0, len(replies))
	} else {
		root := o.Thread
		if root == "" {
			root = o.CommentID
		}
		thread, err := l.cfg.Dispatch.Thread(ctx, root)
		if err != nil {
			return nil, fmt.Errorf("read the comment thread of %s: %w", root, err)
		}
		replies = thread.Replies
		ids = append(make([]string, 0, 1+len(replies)), thread.Root.ID)
	}
	for _, c := range replies {
		ids = append(ids, c.ID)
	}
	return ids, nil
}

func (l *Loop) woken(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	writes, dispatchWrites, err := l.recordedWrites(ctx, q.ID)
	if err != nil {
		return fmt.Errorf("read the writes of the question %s, to name them to the released %s: %w", q.ID, q.Session, err)
	}
	if err := l.wakeFor(ctx, q, origin, writesNote(writes, dispatchWrites), false); err != nil {
		return err
	}
	return l.move(ctx, &q, store.QuestionWoken, store.QuestionAppended)
}

func (l *Loop) wakeFor(ctx context.Context, q store.AnswerQuestion, origin Origin, note string, posted bool) error {
	wake := Wake{Key: q.ID, Issue: q.Issue, Role: q.Role, Token: q.Token, Session: q.Session}
	if q.HoldsDecision {
		decision, err := heldDecision(q, posted)
		if err != nil {
			return fmt.Errorf("read the decision %s holds for its agent's wake: %w", q.ID, err)
		}
		wake.Decision = &decision
		if posted {
			origin.Text = decision.Text
		}
	}
	wake.Text = wakeMessage(origin) + note
	if err := l.cfg.Wakes.Wake(ctx, wake); err != nil {
		return fmt.Errorf("give the question %s to the released %s: %w", q.ID, q.Session, err)
	}
	l.cfg.Log.Info("answers: the question goes to the released agent through its wake", "question", q.ID, "issue", q.Issue,
		"role", q.Role, "session", q.Session, "reason", q.PassReason)
	return nil
}

func (l *Loop) postOnAsk(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
	ask, err := l.cfg.Dispatch.AskThread(ctx, origin.AskID)
	if err != nil {
		return err
	}
	if l.holdsAnswer(q, ask.Replies, "the ask's thread") {
		return nil
	}
	return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyOnAsk(ctx, origin.Issue, origin.AskID, q.Session, body))
}

func (l *Loop) postInThread(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
	thread, err := l.cfg.Dispatch.Thread(ctx, origin.Thread)
	if err != nil {
		return err
	}
	if l.holdsAnswer(q, thread.Replies, "the comment thread") {
		return nil
	}
	return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyInThread(ctx, origin.Issue, origin.CommentID, q.Session, body))
}

func (l *Loop) replyDispatch(session string) Dispatch {
	if l.cfg.ReplyDispatch != nil {
		return l.cfg.ReplyDispatch(session)
	}
	return l.cfg.Dispatch
}

// dispatchReplyError classifies the backend's specific delegation policy refusal only on
// writes through the dedicated reply client, never on reads or on the shared Dispatch client.
func (l *Loop) dispatchReplyError(err error) error {
	var refusal *dispatch.Error
	if l.cfg.ReplyDispatch != nil && errors.As(err, &refusal) &&
		refusal.Status == http.StatusForbidden && refusal.Code == "DELEGATION_ONLY_TOKEN" {
		return fmt.Errorf("%w: %w", ErrDelegationRefused, err)
	}
	return err
}

func (l *Loop) holdsAnswer(q store.AnswerQuestion, replies []dispatch.Comment, where string) bool {
	marker := answerMark(q.ID)
	for _, reply := range replies {
		if reply.Author.Kind == "session" && reply.Author.ID == q.Session && strings.Contains(reply.Body, marker) {
			l.cfg.Log.Info("answers: "+where+" already holds the reply; not posted again", "question", q.ID, "comment", reply.ID)
			return true
		}
	}
	return false
}

var ErrDelegationRefused = errors.New("answer delegation refused by policy")

func refusedForGood(err error) bool {
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusForbidden &&
		(refusal.Code == "REPLY_FORBIDDEN" || refusal.Code == "ACTOR_SESSION_MISMATCH") {
		return true
	}
	_, permanent := dispatch.PermanentRefusal(err)
	return permanent || errors.Is(err, ErrDelegationRefused) || errors.Is(err, notify.ErrRefused)
}

func directReplyRefused(err error) bool {
	if errors.Is(err, ErrDelegationRefused) {
		return true
	}
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch {
	case refusal.Code == "",
		refusal.Status < 400 || refusal.Status >= 500,
		refusal.Status == http.StatusUnauthorized, refusal.Status == http.StatusRequestTimeout, refusal.Status == http.StatusTooManyRequests,
		refusal.Status == http.StatusConflict && (refusal.Code == dispatch.IdempotencyKeyInFlight || refusal.Code == dispatch.IdempotencyKeyCommitted):
		return false
	}
	return true
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (l *Loop) drop(ctx context.Context, q *store.AnswerQuestion, because string) error {
	l.cfg.Log.Info("answers: question ends with nothing posted", "question", q.ID, "because", because)
	return l.move(ctx, q, store.QuestionDropped, q.State)
}

type forwardPayload struct {
	Kind     string        `json:"kind"`
	Question string        `json:"question"`
	ID       string        `json:"question_id"`
	Text     string        `json:"text"`
	Asker    string        `json:"asker"`
	Where    string        `json:"where"`
	Ref      string        `json:"ref"`
	Calls    []forwardCall `json:"gh_calls"`
}

type forwardCall struct {
	Seq    int      `json:"seq"`
	Tool   string   `json:"tool"`
	Args   []string `json:"args"`
	Result *string  `json:"result"`
	Exit   *int     `json:"exit"`
}

func (l *Loop) forward(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	if q.ForwardDelivered {
		return l.passOnEnded(ctx, q, origin)
	}
	if err := l.move(ctx, &q, store.QuestionForwarded, q.State); err != nil {
		return err
	}
	return l.deliverForward(ctx, q, origin)
}

const supersededForwardLine = "answers: superseded: the answer to the forward names an earlier holder of the role than one the daemon has seen, so whom the question reached is not recorded"

func (l *Loop) deliverForward(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	if !l.cfg.Gate.Running(q.Token, q.Session) {
		l.cfg.Log.Info("answers: the agent stopped before the forwarded question reached it; the loop answers it", "question", q.ID)
		return l.move(ctx, &q, store.QuestionReceived, store.QuestionForwarded)
	}
	calls, err := l.cfg.Store.AnswerToolCalls(ctx, q.ID)
	if err != nil {
		return err
	}
	payload := forwardPayload{Kind: "agent-question", Question: origin.Text, ID: q.ID, Asker: origin.Asker, Where: origin.Where, Ref: origin.Ref}
	var text strings.Builder
	fmt.Fprintf(&text, "A question reached you while you were stopped, from %s (%s, %s):\n\n%s\n\nAnswer it there yourself.", origin.Asker, origin.Where, origin.Ref, origin.Text)
	if len(calls) > 0 {
		text.WriteString(" The daemon's answer loop already ran these tool calls for it; do not repeat a write:\n")
	}
	for _, call := range calls {
		payload.Calls = append(payload.Calls, forwardCall{Seq: call.Seq, Tool: call.Tool, Args: call.Args, Result: call.Result, Exit: call.Exit})
		result := "outcome unknown"
		if call.Result != nil {
			result = *call.Result
		}
		args, _ := json.Marshal(call.Args)
		fmt.Fprintf(&text, "\n%d. %s %s\n%s\n", call.Seq, call.Tool, args, result)
	}
	payload.Text = text.String()
	summary := fmt.Sprintf("A question for the %s of %s from %s", q.Role, q.Issue, origin.Asker)
	if l.cfg.SendInterrupted != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode the question for %s: %w", q.Session, err)
		}
		err = l.cfg.SendInterrupted(ctx, notify.Message{
			Target: q.Session, SourceSession: dispatch.DaemonSession(q.Issue), Text: summary, Payload: string(encoded),
			IdempotencyKey: record.AnswerKeyPrefix + q.ID, ConnectedOnly: true,
		})
		if errors.Is(err, notify.ErrNoHolder) {
			l.cfg.Log.Info("answers: the forwarded question waits for its original session", "question", q.ID, "session", q.Session)
			return nil
		}
		if err != nil {
			return fmt.Errorf("forward the question to %s: %w", q.Session, err)
		}
		return l.recordForward(ctx, q, payload, notify.Published{Holder: q.Session})
	}
	taken, err := l.cfg.Envoy.Publish(ctx, notify.RoleTopicPrefix+string(q.Token), summary, payload, record.AfterRefusals(record.AnswerKeyPrefix+q.ID, q.ForwardRefusals))
	if errors.Is(err, notify.ErrPublishRefused) {
		if noted := l.cfg.Store.NoteForwardRefusal(ctx, q.ID); noted != nil {
			return fmt.Errorf("forward the question to %s: %w; counting the refusal did not confirm its commit: %w", q.Token, err, noted)
		}
	}
	if errors.Is(err, notify.ErrNoHolder) {
		l.cfg.Log.Info("answers: the forwarded question waits until the agent holds its role", "question", q.ID, "token", q.Token)
		return nil
	}
	if ended := (*notify.EndedError)(nil); errors.As(err, &ended) {
		return l.forwardEnded(ctx, q, origin, ended)
	}
	if err != nil {
		return fmt.Errorf("forward the question to %s: %w", q.Token, err)
	}
	return l.recordForward(ctx, q, payload, taken)
}

func (l *Loop) recordForward(ctx context.Context, q store.AnswerQuestion, payload forwardPayload, taken notify.Published) error {
	next := q
	next.ForwardDelivered, next.UpdatedAt = true, l.cfg.Now().UTC()
	notice := workerevent.Event{Kind: workerevent.Notice, Issue: q.Issue, Role: string(q.Role), Session: taken.Holder,
		Notice: payload.Kind, Reason: "question forwarded", TextSHA256: workerevent.TextDigest(payload.Text)}
	leftOut := func(superseded *supervise.SupersededError) {
		l.cfg.Log.Warn(supersededForwardLine, "question", q.ID, "role", superseded.Role, "epoch", superseded.Epoch, "highestEpoch", superseded.Highest)
	}
	if err := l.cfg.Store.DeliverForward(ctx, next, notice, taken.Epoch, leftOut, store.QuestionForwarded); err != nil {
		return err
	}
	l.logState(next, Reason(next.PassReason))
	return nil
}

func (l *Loop) forwardEnded(ctx context.Context, q store.AnswerQuestion, origin Origin, ended *notify.EndedError) error {
	l.cfg.Log.Warn("answers: the forwarded question ended before the agent read it", "question", q.ID, "token", q.Token, "reason", ended.Reason)
	q.ForwardDelivered = true
	if !l.cfg.Gate.Running(q.Token, q.Session) {
		return l.move(ctx, &q, store.QuestionReceived, store.QuestionForwarded)
	}
	return l.passOnEnded(ctx, q, origin)
}

func (l *Loop) passOnEnded(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	q.PassReason = string(ReasonNotAnswered)
	if err := l.move(ctx, &q, store.QuestionReceived, q.State); err != nil {
		return err
	}
	return l.passOnUnposted(ctx, q, origin)
}

func endedUnanswered(q store.AnswerQuestion) bool {
	return q.ForwardDelivered && q.PassReason != "" && q.ReplyKind == "" && q.ReplyText == ""
}

func changeNote(issue string, facts IssueFacts) string {
	if !facts.Recorded {
		return "The daemon holds no record of " + issue + ", so it cannot say what changed on it since you stopped."
	}
	var note strings.Builder
	fmt.Fprintf(&note, "Since you stopped: Dispatch shows %s as %s, and the daemon has it in phase %s.", issue, facts.DispatchStatus, facts.Phase)
	if pr := facts.PullRequest; pr != nil {
		fmt.Fprintf(&note, " Its pull request #%d is %s, its head %s.", pr.Number, pr.State, pr.Head)
	} else {
		note.WriteString(" The daemon records no pull request for it.")
	}
	return note.String()
}
