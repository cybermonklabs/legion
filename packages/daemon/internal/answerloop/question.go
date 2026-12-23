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
	"github.com/sjawhar/legion/daemon/internal/websearch"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// process takes q one step on from where it stands: a question whose reply is not recorded is
// answered (one whose reply an earlier pass recorded is settled, not answered again: settle), an
// appended one posted, a held forward offered to its agent again.
func (l *Loop) process(ctx context.Context, q store.AnswerQuestion) error {
	h, err := intake.DecodeHandoff(q.Handoff)
	if err != nil {
		return l.drop(ctx, &q, fmt.Sprintf("its recorded hand-off cannot be read: %v", err))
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

// generate has the engine answer q as its agent, on the agent's own session (Config.Answer),
// unless an earlier pass recorded q's reply already (it is settled, not answered again:
// settle), its claim runs the conversation (forwarded), the conversation is none the engine
// resumes (sessionStore: recorded under another harness than Oh My Pi, or gone), the day's spend
// is over the limit, or the daemon's record names no repository of the agent's issue, for the
// answer's gh tool to call on (the daemon's reply, for each). The engine's Oh My Pi writes the
// exchange into the session itself, as it answers; the loop records the reply, then posts it.
// An answer the model gave none to is the daemon's reply naming the fault and every gh and
// dispatch write the question's calls ran (faultText), recorded and posted the same way; but one
// the tool list refused (answer.ToolList), whose Oh My Pi would have offered the model another
// tool, so that the engine asked it nothing, is recorded by its reason alone, and the daemon posts
// nothing and passes q to the controller (passOnUnposted).
//
// The answer runs under the gate (Gate.Write), so no start of the claim resumes the session while
// the engine's Oh My Pi writes it: a claim that runs the conversation or is starting by then gets
// the question forwarded, nothing answered, and a start that comes during the answer ends it
// (answer.Ended). Such an answer, and one whose Oh My Pi stopped because another process writes
// the session (answer.Lease), posts nothing and leaves q generating for a later pass (keep). Every
// answer is asked as one asked again (answer.Request.Again), so the engine reads first what the
// session holds of q: a question a restart finds generating, one a kept answer left, one kept for
// the resume (keepForResume) and one a forward gave back (deliverForward) may each have left its
// prompt, its reply or a cut-off turn there, and the last two are received again, so the row
// alone does not say which question an earlier run began; the read finds nothing of a question
// no run began, which is then asked as any first question is.
//
// For an agent whose claim the daemon released (wakes) a reply the loop does not post as the
// agent's answer — one not answered, a request for work, a fault, and one that asks nothing — is
// recorded and not posted: the agent is given the message itself through Wakes, with a note of
// the gh and dispatch writes the question's calls already ran (post, woken), and answers it once
// woken. A reply that answers is posted as for any stopped agent.
//
// A model call the provider fails while the project is paused keeps q for the resume
// (keepForResume), whatever the agent: no reply is recorded, and nothing is posted or passed on.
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
	// The day's limit is checked before each answer starts, and nothing is reserved: the answers
	// already running when the day reaches it finish and add their cost, so the day can pass the
	// limit by at most bounds.concurrent answers' cost.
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
	// The answer's gh tool opens on no repository (ghtool.Open), so a question whose issue the
	// record names none of ends here, before it is generating: an answer that started would meet
	// the same refusal at every pass, and the conversation's later questions would wait behind it.
	if facts.Repository.IsZero() {
		return l.decideFault(ctx, q, origin, ReasonNoRepository)
	}
	if q.State != store.QuestionGenerating {
		if err := l.move(ctx, &q, store.QuestionGenerating, store.QuestionReceived); err != nil {
			return err
		}
	}
	// The answer's gh tool, and the model's description of it from agent.Usage, name the issue's
	// repository and, where the record holds one, its pull request, so a call names its
	// repository rather than leaving gh to read one from a working directory that has none.
	pullRequest := 0
	if facts.PullRequest != nil {
		pullRequest = facts.PullRequest.Number
	}
	agent := ghtool.Agent{Issue: conv.Issue, Role: conv.Role, Session: conv.Session, Phase: facts.Phase, Repository: facts.Repository,
		Head: facts.HandoffCommits[conv.Role], PullRequest: pullRequest}
	if l.cfg.AppID != nil {
		agent.AppID = l.cfg.AppID(conv.Role)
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
	// The answer's dispatch tool, where the daemon found the dispatch command, runs as the agent's
	// own session, and refuses a write aimed where post posts this answer (toolPlace).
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
	// The answer's web_search tool, where the daemon's answers configures one.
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
	// The answer is handed the project's pause flag, so its tools refuse every write while the
	// project is paused (answer.Request.Paused).
	req := answer.Request{
		Agent:         answer.Agent{Role: conv.Role, Issue: conv.Issue, Session: conv.Session, Phase: facts.Phase, GHUsage: agent.Usage()},
		Store:         sessionStore,
		ChangeNote:    changeNote(conv.Issue, facts),
		Question:      answer.Question{ID: q.ID, Text: origin.Text, Asker: origin.Asker, Where: origin.Where},
		MayAskNothing: q.MayAskNothing, Again: true, Earlier: earlier,
		GH: tool, Dispatch: dispatchTool, WebSearch: webSearch, Paused: l.cfg.Paused, Log: l.cfg.Log,
	}
	var reply answer.Reply
	ran, err := l.cfg.Gate.Write(conv.Token, conv.Session, func() error {
		var answerErr error
		reply, answerErr = l.cfg.Answer(ctx, req)
		return answerErr
	})
	if reply.CostUSD > 0 {
		if spendErr := l.cfg.Store.AddAnswerSpend(context.WithoutCancel(ctx), l.cfg.Project, now, reply.CostUSD); spendErr != nil {
			l.cfg.Log.Error("answers: the answer's cost was not added to the day's spend", "question", q.ID, "costUSD", reply.CostUSD, "error", spendErr)
		}
	}
	switch {
	case !ran:
		l.cfg.Log.Info("answers: the agent's claim runs the conversation or is starting; the question is forwarded, nothing answered",
			"question", q.ID, "session", q.Session)
		return l.forward(ctx, q, origin)
	case err != nil:
		return err
	}
	switch {
	case reply.Fault == answer.Lease || reply.Fault == answer.Ended:
		return l.keep(q, reply)
	case reply.Fault == answer.ProviderError && l.paused():
		return l.keepForResume(ctx, q, reply)
	}
	switch {
	case reply.Fault == answer.ToolList:
		// The engine sent no prompt, and the daemon says nothing in the agent's name: the reason
		// alone is recorded.
		q.ReplyKind, q.ReplyText, q.PassReason = "", "", string(reply.Fault)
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
	if unposted(q) && l.wakes(q) {
		q.Wake = true
		if err := l.move(ctx, &q, store.QuestionAppended, store.QuestionGenerating); err != nil {
			return err
		}
		return l.post(ctx, q, origin)
	}
	// The reply is recorded before the question is marked appended, or passed on with nothing
	// posted: a pass that stops between the two, killed or refused by the store, finds it recorded
	// (decided) and takes it on from there rather than answering again.
	if err := l.move(ctx, &q, store.QuestionGenerating, store.QuestionGenerating); err != nil {
		return err
	}
	return l.settle(ctx, q, origin)
}

// sessionStore is where conv's session lives as the engine resumes it (answer.Store), or the
// reason the engine resumes no such session, which sends its question to the controller before
// anything starts. Only an Oh My Pi session is resumed: a conversation recorded under any other
// harness, a Claude Code phase worker's transcript among them, is a format the daemon does not
// know (ReasonUnknownFormat), for which no Oh My Pi starts and no model is called. Under a
// database store, the one whose DSN file the conversation store names
// (answers.conversation_store.dsn_file, or runtime.tmux.session_dsn_file under tmux's database
// store: config.Answers.ConversationStore), the session is the newest row the session table holds
// under conv's session id, as the role launcher resumes a session named by its id alone
// (ompsessions.FindByID, launcher.sessionByID). The loop reads that row within
// sessionLookupTimeout on a connection of its own, closed once it answers, reached as the role
// launcher reaches a generation's session database (launcher.sessionDial, connectSessionTable): under
// cloudsql-iam, a store that names its database (ConversationStore.Database), its own pgx client
// opens Config.SessionTableURL and never the URL the DSN file holds, since that file's text is in
// the spelling Oh My Pi reads, which names the session proxy's socket where pgx does not look for
// it (ompsessions.Endpoint.AgentURL beside ClientURL); under postgres, a DSN file and no database
// (tmux's database store among them), the loop keeps no URL of its own and connects with what the
// DSN file holds at each lookup, read afresh (ompsessions.Connect), since that file is a
// projection something else may replace. Under both the store names the DSN file as it is, which
// the engine's Oh My Pi reads (answer.Store.DSNFile), and that row's path
// (answer.Store.SessionFile), which the engine's Oh My Pi opens as it is: handed the bare id, it
// would look the id up in the folder of its own working directory, where the agent's row never
// lies. A table that holds no such row is a conversation no longer kept (ReasonNoConversation),
// and a DSN file that cannot be read, or a database that cannot be asked or does not answer within
// that bound, is an error. Under the files store it is the session file at conv.Location, whose
// directory is the store's session directory: a file that is gone is a conversation no longer
// kept (ReasonNoConversation), and a location that is no absolute path, and so no session file's,
// is again a format the daemon does not know.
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
		path, found, err := ompsessions.FindByID(lookup, conn, conv.Session)
		_ = conn.Close(context.Background())
		switch {
		case err != nil:
			return answer.Store{}, "", fmt.Errorf("read the session row of %s: %w", conv.Session, err)
		case !found:
			return answer.Store{}, ReasonNoConversation, nil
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

// connectSessionTable opens sessionStore's connection to the session table: at
// Config.SessionTableURL, which New takes beside a store that names its database (cloudsql-iam)
// and beside no other (ompsessions.ConnectURL), else at what dsnFile holds now, read afresh at
// each lookup (ompsessions.Connect).
func (l *Loop) connectSessionTable(ctx context.Context, dsnFile string) (*ompsessions.Conn, error) {
	if l.cfg.SessionTableURL != "" {
		return ompsessions.ConnectURL(ctx, l.cfg.SessionTableURL)
	}
	return ompsessions.Connect(ctx, dsnFile)
}

// sessionLookupTimeout bounds sessionStore's read of the session table, its connect included, so
// a database that does not answer ends that read with an error, which leaves the question for a
// later pass, rather than holding its conversation's worker: the bound the tmux runtime's
// database store keeps on its own lookup of a session (tmux's sessionLookupTimeout).
const sessionLookupTimeout = 30 * time.Second

// errKept is the end of a pass at a question keep left: the question waits for a later pass, and
// the ones after it in its conversation wait with it (work).
var errKept = errors.New("answers: the question waits for a later pass")

// keep leaves q generating after an answer that posted nothing and was the question's to answer
// still: the daemon ended it, before it starts the session's agent or as it stops (answer.Ended),
// or its Oh My Pi stopped because another process writes the session, most likely the agent
// itself running again (answer.Lease). Nothing is recorded, posted or passed to the controller,
// as nothing is for a question kept for the resume (keepForResume); the run's cost is the day's
// already. A later pass forwards q to the agent where its claim runs the conversation by then,
// and else answers it again, the engine reading first what this run left in the session
// (answer.Request.Again), handed the tool calls it made (earlierCalls).
func (l *Loop) keep(q store.AnswerQuestion, reply answer.Reply) error {
	l.cfg.Log.Info("answers: the answer ended with nothing posted; the question waits for a later pass", "question", q.ID,
		"issue", q.Issue, "role", q.Role, "session", q.Session, "fault", reply.Fault, "detail", reply.Detail)
	return errKept
}

// errKeptForResume is the end of a pass at a question keepForResume kept: the question waits for
// the project's resume, and the ones after it in its conversation wait with it (work).
var errKeptForResume = errors.New("answers: the question waits for the project's resume")

// keepForResume keeps q for the project's resume: a model call of its answer ended in the
// provider's fault while the project is paused, which is what every call meets while the model
// gateway refuses the project's calls, and a pause is how the project waits that out. q is
// received again, and nothing is posted or passed to the controller; the run's cost is
// the day's already, and the run after the resume is handed the tool calls this one made
// (earlierCalls). Its conversation is kept (Loop.kept), so no worker takes it, or a later
// question of it, until schedule reads the project running, which the resume's Poke has it do.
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

// settle takes a question whose reply is recorded on: a message that asked the agent nothing ends
// with nothing posted, one the tool list refused (answer.ToolList) is passed on with nothing
// posted (passOnUnposted), and any other is marked appended and posted. A pass that finds the
// reply recorded already (generate's decided) ends here too, so one question is answered, billed
// and posted once however often the loop stops between the two writes.
func (l *Loop) settle(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	switch {
	case q.ReplyKind == string(answer.None):
		return l.drop(ctx, &q, "the message asks the agent nothing; its exchange is in the conversation")
	case q.PassReason == string(answer.ToolList):
		return l.passOnUnposted(ctx, q, origin)
	}
	if q.State != store.QuestionAppended {
		if err := l.move(ctx, &q, store.QuestionAppended, q.State); err != nil {
			return err
		}
	}
	return l.post(ctx, q, origin)
}

// passOnUnposted passes q, a question the tool list refused (answer.ToolList), to the controller
// with nothing posted: when Oh My Pi would offer the model another tool, the daemon asks nothing
// and posts nothing, and the controller receives the question. generate records the reason in
// q's row before PassOn reads it, as post has every reason written first, and PassOn passes a
// question once by its id: a pass that stops before q is marked passed on leaves the reason
// recorded (decided), and the next pass passes q on again here, with no model call and nothing
// posted.
func (l *Loop) passOnUnposted(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	return l.passOn(ctx, q, origin, q.State)
}

// passOn passes q to the controller under the reason its row records (q.PassReason), then moves
// it from state from to passed on.
func (l *Loop) passOn(ctx context.Context, q store.AnswerQuestion, origin Origin, from store.QuestionState) error {
	if err := l.cfg.PassOn.PassOn(ctx, q, Reason(q.PassReason), origin); err != nil {
		return fmt.Errorf("pass the question on: %w", err)
	}
	return l.move(ctx, &q, store.QuestionPassedOn, from)
}

// decided is whether q's reply is recorded already: generate records it, in the agent's kind, as
// the daemon's text for a fault, or as the reason alone for the tool list refused
// (answer.ToolList), before it settles q (settle).
func decided(q store.AnswerQuestion) bool {
	return q.ReplyKind != "" || q.ReplyText != "" || q.PassReason != ""
}

// earlierCalls are the tool calls an earlier run of q made, each with its result. A gh comment or
// review call the daemon stopped during is looked up on GitHub by its footer first, and what was
// found is recorded as its result, so the model is told whether it posted; a gh call that posts
// nothing, or one whose target cannot be read, stays of unknown outcome. A dispatch call the
// daemon stopped during is looked up nowhere, since its mark is no key Dispatch can be searched
// by: dispatchtool.UnknownOutcome is recorded as its result, which tells the model to read
// Dispatch before it writes again. A web search the daemon stopped during is neither looked up nor
// made again: websearch.UnknownOutcome is recorded as its result.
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

// decideFault fixes the daemon's own reply in the agent's name for a question the model gave no
// answer to, naming the bound or fault and every gh and dispatch write the question's calls ran
// (faultText), and posts it; the question is passed on. For an agent whose claim the daemon
// released (wakes) nothing is posted or passed on: the agent is given the message itself (post).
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

// heldDecision is the person's decision q's recorded hand-off carries, read as Classify read it
// when Receive held it on q (readDecision), with the relay's answer Receive read for it then
// (store.AnswerQuestion.DecisionRelayed): Receive holds one on a question only for a Dispatch
// event that carries a decision.
func heldDecision(q store.AnswerQuestion) (record.AgentMessageDecision, error) {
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
	decision.Relayed = q.DecisionRelayed
	return decision, nil
}

// wakes is whether q's agent is given its message through Wakes rather than told a reply the loop
// would not post as its answer, or passed to the controller: its claim was released when the
// loop received q with a decision (store.AnswerQuestion.Wake), or is released now that the loop
// decides it (Gate.Released).
func (l *Loop) wakes(q store.AnswerQuestion) bool {
	return q.Wake || l.cfg.Gate.Released(q.Token, q.Session)
}

// unposted is whether q's reply is one the loop does not post as the agent's answer: one it
// passes on (a pass reason, a fault's or a refused post's among them), or one that asks nothing
// (answer.None).
func unposted(q store.AnswerQuestion) bool {
	return q.PassReason != "" || q.ReplyKind == string(answer.None)
}

// recordedWrites are the gh writes (ghtool.Writes) and the dispatch writes (dispatchtool.Writes)
// the recorded calls of question ran, this run's and an earlier one's: the one read of a
// question's call list, which the daemon's reply for a fault (faultText) and the note a released
// agent is woken with (woken) both name their writes from.
func (l *Loop) recordedWrites(ctx context.Context, question string) ([]record.AgentQuestionWrite, []dispatchtool.Write, error) {
	calls, err := l.cfg.Store.AnswerToolCalls(ctx, question)
	if err != nil {
		return nil, nil, err
	}
	return ghtool.Writes(calls), dispatchtool.Writes(calls), nil
}

// faultText is the daemon's reply for question, which got no answer for reason: faultReply over
// the gh writes its recorded calls ran and the dispatch writes (recordedWrites).
func (l *Loop) faultText(ctx context.Context, question string, reason Reason) (string, error) {
	writes, dispatchWrites, err := l.recordedWrites(ctx, question)
	if err != nil {
		return "", err
	}
	return l.faultReply(reason, writes, dispatchWrites), nil
}

// faultReply is the daemon's reply, as the agent, for reason, naming each of writes (ranWrites)
// and each of dispatchWrites (ranDispatchWrites): an asker told only that the agent could not
// answer would not know that it already approved, merged, commented or posted.
func (l *Loop) faultReply(reason Reason, writes []record.AgentQuestionWrite, dispatchWrites []dispatchtool.Write) string {
	return l.faultSentence(reason) + ranWrites(writes) + ranDispatchWrites(dispatchWrites) + " I passed your question to the Legion controller."
}

// faultSentence is what the daemon's reply says of reason.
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

// ghWriteList names each of writes by its command, its repository and gh's exit, joined by "; ". It
// is the one rendering of a list of gh writes as text, which the daemon's reply (ranWrites) and
// the note a released agent is woken with (writesNote) share: the controller's notice and `legion
// state` carry the same writes as data.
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

// ranWrites is the sentence of the daemon's reply naming each of writes (ghWriteList), "" for none.
func ranWrites(writes []record.AgentQuestionWrite) string {
	if len(writes) == 0 {
		return ""
	}
	return " I had already run these gh writes: " + ghWriteList(writes) + "."
}

// dispatchWriteList names each of writes, the dispatch writes the question's calls ran, by its
// command and dispatch's exit, joined by "; ".
func dispatchWriteList(writes []dispatchtool.Write) string {
	named := make([]string, len(writes))
	for i, w := range writes {
		named[i] = fmt.Sprintf("`dispatch %s` (%s)", w.Command, exitText(w.Exit))
	}
	return strings.Join(named, "; ")
}

// ranDispatchWrites is the sentence of the daemon's reply naming each of writes (dispatchWriteList),
// "" for none.
func ranDispatchWrites(writes []dispatchtool.Write) string {
	if len(writes) == 0 {
		return ""
	}
	return " I had already run these Dispatch writes: " + dispatchWriteList(writes) + "."
}

// writesNote is what a released agent is told after the message of a question the loop gave it
// unanswered, when the question's calls already ran gh or dispatch writes: each, by the summary
// the daemon's reply names it by (ghWriteList, dispatchWriteList), so the agent does not repeat a
// write. It carries no call's arguments or output, and does not say the controller was told. It is
// "" for no write, so such a message is told as wakeMessage tells it.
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

// exitText is a write's exit as the daemon's reply names it: `exit <n>`, or `no exit status` where
// its program answered none.
func exitText(exit *int) string {
	if exit == nil {
		return "no exit status"
	}
	return fmt.Sprintf("exit %d", *exit)
}

// post posts q's reply where it was asked, in the agent's name, once: every route is safe to call
// again (a delivery's reply route keeps one reply per attempt, an ask's thread and a comment's
// thread are read for the question's marker first, an Envoy message carries the question's id as
// its idempotency key). Then the question is passed on when it must be, and marked done. A post
// refused for good drops the question and passes it on: at the direct-reply route by that route's
// own reading (directReplyRefused), at every other by refusedForGood. A post to Dispatch that meets
// a process serving no route for it is sent again after each wait of noRouteRetryDelays
// (sendThroughNoRoute), and one that meets no route at every send ends as a refused post does,
// passed on as ReasonPostNoRoute, so it holds no later question of its conversation. It posts while
// the project is paused as while it runs. A reply posted on Dispatch is cut, where it must be, so
// its body with the question's marker fits whole in the Dispatch event of it (withinEvent); the row
// keeps it whole.
//
// For an agent whose claim the daemon released, a reply the loop does not post as its answer (one
// it would pass on, or one that asks nothing: store.AnswerQuestion.Wake) and a post refused for
// good are neither posted nor passed on: the agent is given the message itself, and a note of the
// gh and dispatch writes the question's calls already ran (woken). A question that also carries
// the agent's decision, held for it since Receive, is posted, and then the agent is given the
// message with the sentence that says where its answer was posted (answeredNote), after the
// answer is in its conversation.
//
// The row holds the reason a question is passed on for before PassOn marks it passed: `legion
// state` lists a passed question with its row's pass_reason (questionsForController), so a read
// between the two, or a stop before the question is marked done, would list it with none. The
// reply's reason is written with the reply (generate, decideFault); a refused post writes its own
// here first.
func (l *Loop) post(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	if q.Wake && unposted(q) {
		return l.woken(ctx, q, origin)
	}
	mark := "\n\n" + answerMark(q.ID)
	text := q.ReplyText
	if origin.Kind != KindEnvoy {
		text = withinEvent(text, mark)
	}
	body := text + mark
	var err error
	if origin.Kind == KindEnvoy {
		err = l.cfg.Envoy.Send(ctx, notify.Message{Target: origin.Sender, SourceSession: q.Session, Text: body, InReplyTo: origin.EventID, IdempotencyKey: q.ID})
	} else {
		err = l.sendThroughNoRoute(ctx, q, func() error { return l.postOnDispatch(ctx, q, origin, body) })
	}
	refused := refusedForGood
	if origin.Direct {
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
		if q.PassReason != string(reason) || q.Wake != wake {
			q.PassReason, q.Wake = string(reason), wake
			if err := l.move(ctx, &q, store.QuestionAppended, store.QuestionAppended); err != nil {
				return err
			}
		}
		if wake {
			return l.woken(ctx, q, origin)
		}
		if err := l.cfg.PassOn.PassOn(ctx, q, reason, origin); err != nil {
			return err
		}
		return l.move(ctx, &q, store.QuestionDropped, store.QuestionAppended)
	}
	if err != nil {
		return fmt.Errorf("post the reply: %w", err)
	}
	if q.Wake {
		if err := l.wakeFor(ctx, q, wakeMessage(origin)+answeredNote(origin)); err != nil {
			return err
		}
	}
	if q.PassReason == "" {
		return l.move(ctx, &q, store.QuestionPosted, store.QuestionAppended)
	}
	return l.passOn(ctx, q, origin, store.QuestionAppended)
}

// postOnDispatch posts body, q's reply, where origin, a question asked on Dispatch, was asked.
func (l *Loop) postOnDispatch(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
	switch origin.Kind {
	case KindMessage:
		return l.cfg.Dispatch.ReplyToMessage(ctx, origin.MessageID, origin.Attempt, q.Session, body)
	case KindMention:
		if origin.Direct {
			return l.cfg.Dispatch.ReplyToDirectPost(ctx, origin.CommentID, origin.Target, origin.Attempt, q.Session, body)
		}
		return l.cfg.Dispatch.ReplyToComment(ctx, origin.CommentID, origin.Target, origin.Attempt, q.Session, body)
	case KindAskReply:
		return l.postOnAsk(ctx, q, origin, body)
	case KindThreadReply:
		return l.postInThread(ctx, q, origin, body)
	}
	return fmt.Errorf("no route posts a %s", origin.Kind)
}

// noRouteRetryDelays are the waits before each send again of a post that met a Dispatch process
// serving no route for it: the schedule of Dispatch's own clients (NO_ROUTE_RETRY_DELAYS_MS in
// packages/contracts/src/dispatch-api-constants.ts), which no package this module may import
// exports, so it is written here and held to that source by a test.
var noRouteRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// sendThroughNoRoute is send's answer, the post of q's reply, made again after each wait of
// noRouteRetryDelays, each jittered by a quarter (Config.Rand) and logged, while it is the answer
// of a Dispatch process that serves no route for the request (dispatch.NoRoute): while a release of
// Dispatch rolls out, an older build answers too, and the next send may reach the build that serves
// the route. No handler ran, so the send is the same request each time. After the last wait it
// answers the last send's answer, and an end of ctx during a wait answers that end.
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

// withinEvent is text cut, where it must be, so that text and then mark, the question's marker
// after a blank line, are at most the dispatchtool.EventBodyMax UTF-16 units a Dispatch event
// carries of a body whole. The event of a longer body carries its first part alone, which leaves
// the marker at its end off: the decoder would read the loop's answer as the agent's own act on
// an ask, and the loop could read its own reply as a question. A cut text ends in "…", cut
// between two characters, so no surrogate pair is split. An Envoy message carries its whole text
// (intake.HandoffEnvelope's Payload), so post cuts no reply it sends there.
func withinEvent(text, mark string) string {
	room := dispatchtool.EventBodyMax - dispatchtool.Units16(mark)
	if dispatchtool.Units16(text) <= room {
		return text
	}
	room-- // the "…" the cut text ends in, one unit
	units := 0
	for at, r := range text {
		if units += utf16.RuneLen(r); units > room {
			return text[:at] + "…"
		}
	}
	return text
}

// toolPlace is where post posts the reply to q, whose hand-off is o, as the answer's dispatch tool
// is handed it (dispatchtool.Place), so the tool refuses a write the model aims there, a second
// reply: a message (ReplyToMessage), whose id a Dispatch that holds each message as a comment gives
// that comment, so a comment replying to it lands where the reply does; an Envoy message's sender
// (Envoy.Send), which a comment to that session reaches too; and for a reply on an ask
// (postOnAsk), a reply in a comment thread (postInThread), a mention (ReplyToComment, which
// Dispatch puts in the mention's thread, or on the ask that thread hangs under) and a post of a
// direct conversation (ReplyToDirectPost, which Dispatch puts in the post's thread), the ask and
// every comment of the thread, a reply naming any of which Dispatch puts in that thread
// (dispatchtool.Place): the comments the hand-off names (the question's own, the thread's root),
// and every comment the thread holds when the answer starts, read once (threadComments). A read
// that fails, a direct post's that Dispatch refuses among them, costs the answer nothing: the tool
// is handed the hand-off's comments alone, and the loop logs one warning naming the question and
// the error. A comment that arrives in the thread while the answer runs is in no list, the one
// reply there the tool does not refuse.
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

// threadComments are the ids of every comment of the thread post posts the reply to o in, as
// Dispatch holds it now: the replies on o's ask (Dispatch.AskThread, which lists every comment
// under it), else the root and every reply of o's comment thread (Dispatch.Thread of its root, or
// of o's own comment where that is the root, a mention nobody replied to yet).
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

// woken gives q's message to its agent, whose claim the daemon released, through Wakes in place
// of the reply the loop does not post, and ends q woken: nothing is posted, the controller is
// told nothing, and the woken agent answers the message itself. The message is told word for
// word, and after it, apart, the gh and dispatch writes q's recorded calls ran (writesNote), so
// the agent does not repeat one. A call list that cannot be read is an error before anything is
// given or moved, so q stays appended and the next pass reads it again: the wake is keyed by q's
// id, so the pass that follows a stop after it was asked for asks for none again.
func (l *Loop) woken(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	writes, dispatchWrites, err := l.recordedWrites(ctx, q.ID)
	if err != nil {
		return fmt.Errorf("read the writes of the question %s, to name them to the released %s: %w", q.ID, q.Session, err)
	}
	if err := l.wakeFor(ctx, q, wakeMessage(origin)+writesNote(writes, dispatchWrites)); err != nil {
		return err
	}
	return l.move(ctx, &q, store.QuestionWoken, store.QuestionAppended)
}

// wakeFor gives text to q's released agent through Wakes, addressed to q.Token and keyed by q's id,
// so a pass the daemon stopped after the row was written writes none again. A question that holds
// the person's decision for the wake (store.AnswerQuestion.HoldsDecision) names it on the wake
// (Wake.Decision), read from q's hand-off as Receive read it, with the relay's answer Receive read
// then (heldDecision), so the decision still reaches someone if the claim fails or retires before
// the wake gives it; a hand-off that no longer reads so is an error before anything is given.
func (l *Loop) wakeFor(ctx context.Context, q store.AnswerQuestion, text string) error {
	wake := Wake{Key: q.ID, Issue: q.Issue, Role: q.Role, Token: q.Token, Session: q.Session, Text: text}
	if q.HoldsDecision {
		decision, err := heldDecision(q)
		if err != nil {
			return fmt.Errorf("read the decision %s holds for its agent's wake: %w", q.ID, err)
		}
		wake.Decision = &decision
	}
	if err := l.cfg.Wakes.Wake(ctx, wake); err != nil {
		return fmt.Errorf("give the question %s to the released %s: %w", q.ID, q.Session, err)
	}
	l.cfg.Log.Info("answers: the question goes to the released agent through its wake", "question", q.ID, "issue", q.Issue,
		"role", q.Role, "session", q.Session, "reason", q.PassReason)
	return nil
}

// postOnAsk comments on the ask's thread, unless the thread already holds the agent's comment
// carrying the question's marker: a post the daemon stopped after is not made twice.
func (l *Loop) postOnAsk(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
	ask, err := l.cfg.Dispatch.AskThread(ctx, origin.AskID)
	if err != nil {
		return err
	}
	if l.holdsAnswer(q, ask.Replies, "the ask's thread") {
		return nil
	}
	return l.cfg.Dispatch.ReplyOnAsk(ctx, origin.Issue, origin.AskID, q.Session, body)
}

// postInThread replies to the question in its comment thread, unless the thread already holds
// the agent's reply carrying the question's marker: a post the daemon stopped after is not made
// twice.
func (l *Loop) postInThread(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
	thread, err := l.cfg.Dispatch.Thread(ctx, origin.Thread)
	if err != nil {
		return err
	}
	if l.holdsAnswer(q, thread.Replies, "the comment thread") {
		return nil
	}
	return l.cfg.Dispatch.ReplyInThread(ctx, origin.Issue, origin.CommentID, q.Session, body)
}

// holdsAnswer is whether replies, those of where, hold the agent's reply carrying q's marker.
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

// refusedForGood is whether err is a refusal a retry would meet again: Dispatch's own refusal of
// the write, as the outbox reads one (dispatch.PermanentRefusal: a 4xx with Dispatch's code, but a
// credential answer, a stale issue, a contended parent or an outage), or the listener's refusal
// (notify.ErrRefused: its 4xx but an outage, a 408 or a 429 that something in front of it sent).
func refusedForGood(err error) bool {
	_, permanent := dispatch.PermanentRefusal(err)
	return permanent || errors.Is(err, notify.ErrRefused)
}

// directReplyRefused is whether err, the direct-reply route's answer (Dispatch.ReplyToDirectPost),
// is a refusal post passes the question on for rather than sends again at the next pass: a 4xx
// with Dispatch's code, an input refusal, COMMENT_NOT_FOUND, COMMENT_NOT_DIRECT,
// ACTOR_SESSION_MISMATCH, DELEGATION_ONLY_TOKEN, DEFINITION_ANSWER_LATE and REPLY_FORBIDDEN among
// them, and the router's 404 (dispatch.NoRoute) after its last wait (sendThroughNoRoute). Every
// REPLY_FORBIDDEN is final, a successor's too, which Dispatch may take later: a question held open
// is tried at every sweep and holds each later question of its conversation (work), where a
// pass-on reaches the controller, or the released agent's wake. A 401, a 408, a 429, 409
// KEY_IN_FLIGHT and KEY_COMMITTED, a 4xx with no code (a 403 with none included), every 5xx and a
// failure of the transport keep the question for the next pass. It differs from refusedForGood,
// the reading of the comment and message reply routes, in each coded 403.
func directReplyRefused(err error) bool {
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

// sleep waits d on a timer, or until ctx ends, whose error it then answers (Config.Sleep).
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

// drop ends q with nothing posted.
func (l *Loop) drop(ctx context.Context, q *store.AnswerQuestion, because string) error {
	l.cfg.Log.Info("answers: question ends with nothing posted", "question", q.ID, "because", because)
	return l.move(ctx, q, store.QuestionDropped, q.State)
}

// forwardPayload is what a forwarded question carries to the running agent: the question, who
// asked and where, how to answer it, and every tool call the loop already made for it, with its
// tool and its result, so the agent does not repeat a write.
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

// forward hands q to the agent that runs its conversation, nothing answered or posted.
func (l *Loop) forward(ctx context.Context, q store.AnswerQuestion, origin Origin) error {
	if err := l.move(ctx, &q, store.QuestionForwarded, q.State); err != nil {
		return err
	}
	return l.deliverForward(ctx, q, origin)
}

// deliverForward publishes a forwarded question to its agent's role topic. While no live session
// holds the role it is held and offered again at each sweep; once the claim no longer runs the
// conversation it goes back to the loop to answer.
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
	holder, err := l.cfg.Envoy.Publish(ctx, notify.RoleTopicPrefix+string(q.Token), summary, payload, answerDedupePrefix+q.ID)
	if errors.Is(err, notify.ErrNoHolder) {
		l.cfg.Log.Info("answers: the forwarded question waits until the agent holds its role", "question", q.ID, "token", q.Token)
		return nil
	}
	if err != nil {
		return fmt.Errorf("forward the question to %s: %w", q.Token, err)
	}
	next := q
	next.ForwardDelivered, next.UpdatedAt = true, l.cfg.Now().UTC()
	// The notice's digest is of the text the agent is given, the question with the tool calls
	// already run for it (payload.Text), not of the summary, which names only the role, the issue
	// and the asker.
	notice := workerevent.Event{Kind: workerevent.Notice, Issue: q.Issue, Role: string(q.Role), Session: holder,
		Notice: payload.Kind, Reason: "question forwarded", TextSHA256: workerevent.TextDigest(payload.Text)}
	if err := l.cfg.Store.DeliverForward(ctx, next, notice, store.QuestionForwarded); err != nil {
		return err
	}
	l.logState(next, Reason(next.PassReason))
	return nil
}

// changeNote is what has changed on the agent's issue since it stopped, as the model is told it.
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
