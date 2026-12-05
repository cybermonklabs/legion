// Package answerloop is the daemon's question pipeline: it takes every message the Envoy listener
// hands off for one of the daemon's agents that is not running (intake.Handoff), decides before any
// model call whether it is a question the agent answers (Classify), has the answer engine answer
// each question as the agent, on the agent's own Oh My Pi session (internal/answer, whose Oh My Pi
// writes the exchange into that session itself: the loop writes no conversation), and posts the
// reply in the agent's name where it was asked. Only an Oh My Pi conversation is answered: one
// recorded under any other harness, a Claude Code phase worker's among them, goes to the controller
// before the engine starts anything (ReasonUnknownFormat).
//
// A question is recorded once (answer_questions), by the message's identity and the agent it was
// handed to, which are stable across retries, restarts and a newer conversation of that agent,
// and moves received -> generating -> appended -> posted, or passed_on when the
// controller must hear of it (PassOn), forwarded when the agent runs its conversation, woken when
// its released agent is given it instead (Wakes), or dropped; appended is a question whose reply
// is decided and recorded. Recovery follows the state: a question whose reply is not recorded is
// answered again, the engine reading first what the session holds of it (answer.Request.Again):
// the reply an earlier run's model made, which is then the answer with no model call, or the turn
// that run was cut off in, which the model finishes. The engine is handed the tool calls the
// earlier run made (a gh comment or review call of unknown outcome looked up on GitHub first,
// ghtool.Lookup; a dispatch call or a web search of unknown outcome told the model as such,
// dispatchtool.UnknownOutcome and websearch.UnknownOutcome, and neither looked up nor made
// again). A question whose reply is recorded is settled, not answered again (settle).
//
// One writer: the questions to one conversation run one after another, at most
// answers.bounds.concurrent conversations at once, and each answer runs under the gate
// (Gate.Write), so no start of the agent's claim resumes the session while the engine's Oh My Pi
// writes it. A conversation its claim runs, or is starting, is never written: the question goes
// to the running agent on its role topic, held until the role is held (Gate). An answer the
// daemon ended (answer.Ended: before it starts the agent, or as it stops) and one whose Oh My Pi
// found another writer of the session (answer.Lease) post nothing and leave the question for a
// later pass (keep). The day's spend is kept per project and UTC day; over
// answers.bounds.daily_usd a question gets the daemon's reply in the agent's name and is passed
// on. So does a question to a conversation whose content OpenAI refused under its cyber policy,
// before the retry that ends its claim's hold and after it, and to any conversation of a claim
// held for such a refusal now (Gate.HeldForCyberPolicy), and no model is called for it; and a
// question whose answer OpenAI refused so (answer.CyberPolicy), whose refusal the loop records on
// the claim first (Gate.CyberPolicyRefused), so the hold reads it for every later question. The
// loop holds a conversation only on evidence of the refusal: an answer's Oh My Pi met it, which
// that record keeps, or a daemon before main's #6963 held the claim for it. An answer runs with no
// model fallback (internal/answer's settings), so each new question to such a conversation would
// send the refused content to OpenAI again, with no other model to move to. A refusal the claim's
// running agent meets is not recorded: since main's #6963 the agent's turn goes on in the same
// session on the next model of its chain, and the session goes back to OpenAI once the refused
// model's cooldown ends (supervise's classifyProviderError), so such a record would protect nothing
// the agent honours.
//
// An agent whose claim the daemon released (an idle release of its issue pod, or a project's
// pause: Gate.Released) is answered for as any stopped agent, and given everything else that
// reached it through one outbox row that wakes it (Wakes): a person's decision on its ask, every
// other hand-off that asks it nothing and is its own (a Dispatch message, comment or reply, an
// edit or resolution of one, the answer to, a reply on, or the resolution or edit of an ask it
// follows, and a message of a source no agent answers; no act of its own session: Verdict's
// wake), a question whose reply the loop does not post (one the controller would hear of, or one
// that asks nothing), which is then not posted, and the loop's own answer to it as an asker. The
// controller and the architect are told none of these. A question the loop answered wakes
// nothing; one that came with a decision is answered and posted first, and the decision's row
// then says where. Once its conversation is held for OpenAI's cyber-policy refusal
// (Gate.HeldForCyberPolicy), or OpenAI refuses the question's own answer so (answer.CyberPolicy),
// such a question wakes nothing, and its decision goes on as an unreleased agent's does (passHeld).
// A row that carries a decision and finds the claim failed or retired before it can wake it passes
// that decision on the same way (Wake.Decision). Both go by whether the parked-decision relay
// carries the decision as Receive read it, once, at the hand-off (Decisions.Relayed and Pass), and
// never read the relay again.
//
// While the project is paused (Config.Paused) the loop answers, posts and passes on as it does
// while the project runs, and the answer's tools run their reads and refuse every write
// (internal/answer). A model call the provider fails while the project is paused keeps its
// question for the resume (keepForResume): the question is received again, nothing is posted or
// passed on, and no question of its conversation is taken until the project resumes.
package answerloop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Store is the loop's record (*store.Store): the conversations the daemon's history holds, the
// questions, their gh calls, and the day's spend.
type Store interface {
	AgentConversation(ctx context.Context, session string) (store.AgentConversation, bool, error)
	RoleConversations(ctx context.Context, token claim.Token) ([]store.AgentConversation, error)
	ReceiveQuestion(ctx context.Context, q store.AnswerQuestion) (store.AnswerQuestion, bool, error)
	OpenQuestions(ctx context.Context, project string) ([]store.AnswerQuestion, error)
	UpdateQuestion(ctx context.Context, q store.AnswerQuestion, from ...store.QuestionState) error
	AnswerToolCalls(ctx context.Context, question string) ([]store.AnswerToolCall, error)
	FinishAnswerToolCall(ctx context.Context, question string, seq int, result string, exit *int, at time.Time) error
	AnswerSpend(ctx context.Context, project string, at time.Time) (float64, error)
	AddAnswerSpend(ctx context.Context, project string, at time.Time, usd float64) error
}

// Dispatch is what the loop reads of Dispatch and writes there in the agent's name
// (*dispatch.HTTPClient): what Classify reads (Reader), and the replies.
type Dispatch interface {
	Reader
	ReplyToMessage(ctx context.Context, messageID string, attempt int, session, body string) error
	ReplyToComment(ctx context.Context, commentID, target string, attempt int, session, body string) error
	ReplyOnAsk(ctx context.Context, issue, askID, session, body string) error
	ReplyInThread(ctx context.Context, issue, commentID, session, body string) error
}

// Envoy sends the loop's messages through the listener (*notify.HTTPPublisher): an answer to an
// agent's message in the answering agent's name, and a question forwarded to the running agent on
// its role topic, which a publisher marks never to be handed off. Publish answers the session the
// listener stored the message for (notify.Publisher.Publish), which the loop does not read.
type Envoy interface {
	Send(ctx context.Context, m notify.Message) error
	Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (string, error)
}

// Gate keeps the loop and a claim's start off one conversation at once (the daemon's answerGate).
// Running is whether session's conversation is its claim's current one and the claim runs it, is
// starting or has been started. Write runs write, an answer whose Oh My Pi writes the session,
// while the claim cannot start, unless Running: then it runs nothing and answers false; a start
// that comes meanwhile ends the answer first (answer.Engine.End), which then posts nothing
// (answer.Ended). Released is whether session's conversation is its claim's current one and the
// daemon released the claim (supervise.Claim.Released: an idle release of its issue pod, or a
// project's pause), which runs nothing and is not starting: the loop answers such an agent's
// questions as any stopped agent's, and gives it everything else it does not answer through
// Wakes. HeldForCyberPolicy is whether the loop has evidence that OpenAI refused the content of
// session's conversation, of token's claim, under its cyber policy
// (supervise.Claim.SessionHeldForCyberPolicy): the claim's cyber_policy_sessions lists the session,
// or the claim is held for such a refusal now (supervise.Claim.HeldForCyberPolicy), which only a
// daemon before main's #6963 failed claims under. The loop calls no model for such a conversation
// (generate): an answer runs with no model fallback (retry.modelFallback false in the settings
// internal/answer writes), so each new question would send the refused content to OpenAI again,
// with no other model of a chain to move to. A retry of the claim, which starts its agent in a new
// session, ends the hold of none of its refused sessions. CyberPolicyRefused records that OpenAI
// refused session's content, of token's claim, under its cyber policy, as an answer's Oh My Pi met
// it (answer.CyberPolicy): the daemon adds the session to the claim's cyber_policy_sessions
// (supervise.Claim.CyberPolicySessions, the column claims.cyber_policy_sessions), so
// HeldForCyberPolicy reads the refusal from then on and no later question sends that content to
// OpenAI again. An error records nothing, and the loop passes the question on only once the refusal
// is recorded (generate). No refusal that the claim's running agent meets is recorded there: since
// main's #6963 that agent's turn goes on in the same session on the next model of its chain, and
// the session goes back to OpenAI once the refused model's cooldown ends (supervise's
// classifyProviderError), so such a record would protect nothing the agent honours.
type Gate interface {
	Running(token claim.Token, session string) bool
	Released(token claim.Token, session string) bool
	HeldForCyberPolicy(token claim.Token, session string) bool
	CyberPolicyRefused(ctx context.Context, token claim.Token, session string) error
	Write(token claim.Token, session string, write func() error) (bool, error)
}

// IssueFacts is what has changed on an agent's issue since it stopped, for the change note: the
// status Dispatch shows, the daemon's phase, the repository the issue works, and its pull request,
// whose repository and number the gh tool's description and its refusals name too (ghtool.Usage).
// Recorded is false for an issue the daemon holds no record of. HandoffCommits is, by role, the
// commit each role's phases row records it completed its round against
// (record.PhaseRow.HandoffCommit), a role whose row records none absent: the head the agent's
// recorded round read, which the gh tool names in a review's footer and submits a review at only
// while the pull request stands there (ghtool.Agent.Head).
type IssueFacts struct {
	Recorded       bool
	DispatchStatus string
	Phase          string
	Repository     ghrepo.Repository
	PullRequest    *PullRequestFacts
	HandoffCommits map[claim.Role]string
}

// PullRequestFacts is the daemon's latest observation of a pull request: its number, its state
// (open, merged, closed) and its head commit.
type PullRequestFacts struct {
	Number int
	State  string
	Head   string
}

// Issues reads an issue's facts from the daemon's record.
type Issues interface {
	Facts(ctx context.Context, issue string) (IssueFacts, error)
}

// Tool is one answer's gh tool (*ghtool.Answer, with ghtool.Lookup and its Close).
type Tool interface {
	answer.GH
	Lookup(ctx context.Context, seq int) (ghtool.Found, error)
	Close() error
}

// Tools opens the gh tool an answer runs with, as agent, for question.
type Tools interface {
	Open(ctx context.Context, agent ghtool.Agent, question string) (Tool, error)
}

// DispatchTool is one answer's dispatch tool (*dispatchtool.Answer, with its Close).
type DispatchTool interface {
	answer.Dispatch
	Close() error
}

// DispatchTools opens the dispatch tool an answer runs with, as the agent's session, for
// question, handed place, where the loop posts that question's reply (the loop's toolPlace), at
// which the tool refuses every write the model aims, a second reply there
// (dispatchtool.Place).
type DispatchTools interface {
	Open(session, question string, place dispatchtool.Place) (DispatchTool, error)
}

// WebSearchTools opens the web_search tool an answer runs with, for question
// (*websearch.Answer).
type WebSearchTools interface {
	Open(question string) (answer.WebSearch, error)
}

// PassOn tells the controller of a question the agent's reply does not settle: one not answered, a
// request for work, one past a bound or a fault, or over the daily limit. reason is the Reason,
// origin the question as its hand-off carries it: its text, who asked (Asker) and where (Ref, a
// dispatch:// reference or the Envoy envelope). It is called once the reply is posted, or with
// nothing posted for a question the tool list refused (answer.ToolList), and again only when a
// pass finds the question not yet marked passed on, so an implementation passes a question once
// by its id. A question of an agent whose claim is released is never passed on: the loop posts
// nothing for it and gives it to the agent itself through Wakes.
type PassOn interface {
	PassOn(ctx context.Context, question store.AnswerQuestion, reason Reason, origin Origin) error
}

// Decision is a person's decision on an ask the stopped agent opened: their answer to the ask
// (ask.answered), or their reply that hands the ask back to the agent (intake.DispatchEvent's
// HandsTurnBack), read from its Dispatch event (record.AgentMessageDecision, the one value of the
// decision's own fields, which Wake and the daemon's agent_message row carry unchanged), and the
// agent's conversation it is passed on for. ID is the decision's own id, the same however often
// it is handed off: `dispatch:<event id>` of the answer, `dispatch:<comment id>` of the reply.
// Asker is the person (`user:<login>`), Ref where they decided (`dispatch://<KEY>/ask/<id>` for an
// answer, `dispatch://<KEY>/comment/<id>` for a reply), Text what they decided: the options they
// selected and their text.
//
// Answered says which of the two it is — the person's answer of the ask, against a reply on its
// thread — and AskKind is that ask's kind as the answer's event names it
// (intake.DispatchPayload.Kind: `question`, or one the daemon does not know, a legacy `action`
// ask's among them); a reply's event names none, so a reply carries "". The two together say
// whether the parked-decision relay sends a decision of that kind at all (record.RelaysAskAnswer).
//
// AskIssue is the issue the ask stands on, which the event names and Ref is built from. It is the
// agent's own issue for an ordinary ask and another issue when the agent opened its ask
// elsewhere — a phase worker's finding on the controller's report issue
// (skill://legion-worker/references/findings.md) — and it is the issue the parked-decision relay
// reads, so it, and not the agent's conversation issue, says whether that relay carries this
// decision (workflow.RelaysDecision). A decision made where no
// issue is named carries "".
//
// Relayed is the relay's answer for a decision Receive gave to a released agent's wake, read
// there once (Decisions.Relayed) and passed with the decision wherever it goes on (Pass); a
// decision Decide passes on carries none, since Decide reads the relay itself.
type Decision struct {
	record.AgentMessageDecision
	Conversation store.AgentConversation
}

// Decisions passes on the decisions the hand-offs carry: to the architect that owns the agent's
// issue while it holds its role, else to the controller, unless the parked-decision relay
// (record.RelayParkedDecision) carries the decision itself. Receive calls Decide for every hand-off
// carrying one, a redelivery and a restart's included, so an implementation passes a decision once
// by its ID, and Decide reads then whether the relay carries it. A decision for an agent whose
// claim is released goes to the agent itself through Wakes instead, and the architect and the
// controller are told nothing of it: Receive reads once, where it gives the decision to the wake,
// whether the relay carries it (Relayed), which acts when the person decides, and keeps that
// answer with the decision (Decision.Relayed) on the wake and on the question that holds it
// (store.AnswerQuestion.DecisionRelayed). Such a decision that no session of the claim takes after
// all is passed on with Pass, which goes by that answer and never reads the relay again: the tree
// it reads can have changed since, a root gone to the backlog that the relay found running when it
// sent nothing, and a decision read again then would reach nobody.
type Decisions interface {
	Decide(ctx context.Context, d Decision) error
	Relayed(ctx context.Context, d Decision) (bool, error)
	Pass(ctx context.Context, d Decision) error
}

// Wakes gives an agent whose claim the daemon released what reaches it that the loop does not
// answer for it (the daemon's releasedWakes): one outbox row per message, which wakes the claim
// and gives the message to the woken session once it holds its role, written once by the
// message's Key however often the loop asks, so an implementation writes nothing for a key it
// wrote before. The loop asks for a decision on the agent's ask in place of passing it to
// Decisions, for every other hand-off that asks the agent nothing and is its own (Verdict's
// wake), for a question whose reply it does not post in place of posting it and passing it on
// (PassOn), and for its own answer to the agent as an asker in place of the send that keeps it
// for a stopped asker (keepForAsker). A question that also carries a decision is asked for once
// its answer is posted, so the woken agent finds the answer in its conversation, where the
// engine's Oh My Pi wrote it. A message that carries a
// decision names it (Wake.Decision), and an implementation that finds the claim failed or retired
// before the woken session takes the message passes that decision on in its place, by the relay's
// answer the wake carries (Decisions.Pass): no session of the claim takes it again, and the
// decision would reach nobody.
type Wakes interface {
	Wake(ctx context.Context, w Wake) error
}

// Wake is one message for a released agent: Key its own id (QuestionID of the message's identity
// and the agent's role token, which for a question is the question's id), Issue, Role and Session
// the agent's conversation's, Text what the woken agent is told (wakeMessage), and Decision the
// person's decision on the agent's ask the message carries, nil for none: one that asks nothing
// besides (Receive), and one a question holds (store.AnswerQuestion.HoldsDecision, wakeFor). The
// decision is the agent's on Issue, Role and Session, so it carries no conversation of its own,
// and its Relayed is the relay's answer Receive read where it gave the decision to the wake.
type Wake struct {
	Key      string
	Issue    string
	Role     claim.Role
	Session  string
	Text     string
	Decision *record.AgentMessageDecision
}

// Reason is why a question is passed on: the kind of reply the agent gave, a bound or fault the
// answer met (answer.Fault), or what the daemon itself found.
type Reason string

const (
	ReasonNotAnswered    Reason = "not_answered"
	ReasonNeedsWork      Reason = "needs_work"
	ReasonOverLimit      Reason = "over_limit"
	ReasonNoConversation Reason = "no_conversation"
	// ReasonUnknownFormat is a conversation the engine cannot resume: one recorded under any
	// harness but Oh My Pi (sessionStore), for which no Oh My Pi starts and no model is called.
	ReasonUnknownFormat Reason = "unknown_format"
	// ReasonNoRepository is a question whose agent's issue the daemon's record names no
	// repository of (IssueFacts.Repository), for which the answer's gh tool opens on none
	// (ghtool.Open): no model is called.
	ReasonNoRepository Reason = "no_repository"
	ReasonNoProvider   Reason = Reason(answer.NoProvider)
	ReasonNoPrice      Reason = Reason(answer.NoPrice)
	ReasonUnmetered    Reason = Reason(answer.Unmetered)
	// ReasonPostRefused is a reply Dispatch or the listener refused for good.
	ReasonPostRefused Reason = "post_refused"
	// ReasonHeldForCyberPolicy is a question to a conversation whose content OpenAI refused under
	// its cyber policy, or to a conversation of a claim held for such a refusal
	// (Gate.HeldForCyberPolicy), for which the loop calls no model; and one whose answer OpenAI
	// refused so (answer.CyberPolicy), which the loop posts nothing of the model's for.
	ReasonHeldForCyberPolicy Reason = "held_for_cyber_policy"
)

// Config is the loop's configuration and collaborators.
type Config struct {
	// Project is the Legion project token (claim.ProjectToken) the loop answers for.
	Project string
	// SessionTableURL is the URL the loop's own pgx client opens the session table at, to look up
	// a session's row (sessionStore), under cloudsql-iam alone: given exactly when the conversation
	// store names its database (Answers.ConversationStore.Database), and "" under postgres, where
	// each lookup reads the URL from the DSN file afresh, and under the files store (New). Under
	// cloudsql-iam the DSN file (Answers.ConversationStore.DSNFile) is the engine's, in the
	// spelling Oh My Pi reads, which pgx cannot read: it names the session proxy's socket in a
	// `path` parameter that only Bun's client reads, where pgx takes the URL for TCP to localhost
	// (ompsessions.Endpoint.AgentURL), so this URL names that socket in the spelling pgx reads
	// (ompsessions.Endpoint.ClientURL).
	SessionTableURL string
	// Answers is `answers`: the bounds the loop keeps itself (concurrent, daily_usd) and names in
	// its replies, and the conversation store an answer's session is resumed from under a
	// database store (ConversationStore.DSNFile, sessionStore). The engine reads its own copy of
	// the providers, the prices and the answer's bounds (answer.Config).
	Answers   config.Answers
	Store     Store
	Dispatch  Dispatch
	Envoy     Envoy
	Gate      Gate
	Issues    Issues
	Tools     Tools
	PassOn    PassOn
	Decisions Decisions
	Wakes     Wakes
	// DispatchTools opens each answer's dispatch tool; nil is a daemon that found no dispatch
	// command (or no bun for it), whose answers are offered gh alone.
	DispatchTools DispatchTools
	// WebSearchTools opens each answer's web_search tool; nil is a daemon whose answers configures
	// none (config.Answers.WebSearchOff), whose answers are offered no web_search tool.
	WebSearchTools WebSearchTools
	// AppID is the configured id of a role's GitHub App (config.GitHubApps), which the gh tool's
	// log line names.
	AppID func(claim.Role) string
	// Answer answers one question as its agent, on the agent's own session: the daemon's engine,
	// (*answer.Engine).Answer.
	Answer func(ctx context.Context, req answer.Request) (answer.Reply, error)
	// Paused says whether the project is paused (the daemon's pause flag, pause.Service.Paused);
	// nil is never paused. While it is, each answer is handed the flag, so its tools refuse every
	// write (answer.Request.Paused), and a model call the provider fails keeps its question for
	// the resume (keepForResume), whose Poke answers it.
	Paused func() bool
	Now    func() time.Time
	Log    *slog.Logger
	// Sweep is how often the loop looks again at the questions it holds: a held forward, and a
	// question an error left (30 s when zero).
	Sweep time.Duration
}

// Loop is the daemon's question pipeline.
type Loop struct {
	cfg  Config
	wake chan struct{}

	mu      sync.Mutex
	running map[string]bool
	// waiting is whether the last schedule left a conversation for want of a free worker.
	waiting bool
	// kept are the sessions whose question a model call the provider failed while the project was
	// paused left for the resume (keepForResume): schedule starts no worker for one while the
	// project is paused, and forgets them all once it reads the project running. It is the loop's
	// memory alone, so a daemon restarted during the pause answers each such question once more.
	kept    map[string]bool
	workers sync.WaitGroup

	// leftForSlot is a test hook, nil outside tests: schedule calls it, under mu, with the session
	// it leaves waiting for want of a free worker.
	leftForSlot func(session string)
}

// New is the loop over cfg. It takes the settings of each of the three stores: no DSN file, no
// database and no SessionTableURL, the files store; a DSN file (Answers.ConversationStore.DSNFile)
// alone, postgres, under which each lookup of a session's row connects with what that file holds
// then; and a DSN file, the store's database (Answers.ConversationStore.Database) and a
// SessionTableURL, cloudsql-iam, under which each lookup connects at SessionTableURL, since the DSN
// file there holds a spelling pgx cannot read (sessionStore). It refuses every other cfg: a
// SessionTableURL or a database with no DSN file, under which the engine has no file to resume a
// session's row with and the loop would read each conversation as the files store does
// (sessionStore), its location as a file on the daemon's own host, and so tell the asker of every
// question to a conversation the session table keeps, whose key no file of that host lies at,
// that the conversation is no longer kept (ReasonNoConversation); a database with no
// SessionTableURL, under which the loop would have no URL its own pgx client can open; and a
// SessionTableURL beside a DSN file and no database, which the loop would never open, since under
// postgres each lookup connects with what the DSN file holds then. Each refusal names the
// settings and never a value, since the URL may hold a password.
func New(cfg Config) (*Loop, error) {
	conversations := cfg.Answers.ConversationStore
	database := conversations.Database != (ompsessions.Database{})
	switch {
	case conversations.DSNFile == "" && cfg.SessionTableURL != "":
		return nil, errors.New("answerloop: the loop names a URL for its own lookup of a session's row in the session table (SessionTableURL) and the conversation store names no DSN file for the engine to resume that row with (Answers.ConversationStore.DSNFile)")
	case conversations.DSNFile == "" && database:
		return nil, errors.New("answerloop: the conversation store names its database (Answers.ConversationStore.Database) and no DSN file for the engine to resume a session's row with (Answers.ConversationStore.DSNFile)")
	case database && cfg.SessionTableURL == "":
		return nil, errors.New("answerloop: the conversation store names its database (Answers.ConversationStore.Database) and the loop names no URL for its own lookup of a session's row in the session table (SessionTableURL)")
	case !database && cfg.SessionTableURL != "":
		return nil, errors.New("answerloop: the loop names a URL for its own lookup of a session's row in the session table (SessionTableURL) and the conversation store names no database (Answers.ConversationStore.Database), under which each lookup connects with what the DSN file holds then (Answers.ConversationStore.DSNFile)")
	}
	if cfg.Sweep <= 0 {
		cfg.Sweep = 30 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Loop{cfg: cfg, wake: make(chan struct{}, 1), running: map[string]bool{}, kept: map[string]bool{}}, nil
}

// Run works the questions until ctx ends, then waits for the answers in flight to end. The sweep
// reads the open questions on ctx itself, one read after another on Run's goroutine, and each
// worker takes a hold mark of its own from ctx (schedule), so the caller gives a context outside
// any transaction or connection of the store, as the daemon's loops run off, since a fresh mark
// cannot see a connection the caller holds (store.ForConcurrentWorker).
func (l *Loop) Run(ctx context.Context) {
	ticker := time.NewTicker(l.cfg.Sweep)
	defer ticker.Stop()
	defer l.workers.Wait()
	for {
		l.schedule(ctx)
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-ticker.C:
		}
	}
}

// Poke wakes the loop to schedule now rather than at its next sweep: a question received, a
// worker that leaves a conversation waiting for its slot, and the project's resume, which takes
// the questions a provider fault during the pause kept (keepForResume).
func (l *Loop) Poke() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// paused is whether the project is paused (Config.Paused).
func (l *Loop) paused() bool { return l.cfg.Paused != nil && l.cfg.Paused() }

// schedule starts a worker for each conversation with open questions that has none, oldest
// question first, while fewer than the bound run. A conversation the bound leaves waiting is
// scheduled as soon as a worker ends. While the project is paused it starts none for a
// conversation whose question a provider fault kept for the resume (kept), and once the project
// runs it forgets every such conversation, which it schedules as any other. Each worker runs on a
// hold mark of its own (store.ForConcurrentWorker): the workers run beside each other and beside
// the sweep, and on ctx's one mark a worker inside a store transaction, or holding a cursor, would
// have the pool refuse every other worker's store call and the sweep's (store.ErrNestedAcquire).
func (l *Loop) schedule(ctx context.Context) {
	open, err := l.cfg.Store.OpenQuestions(ctx, l.cfg.Project)
	if err != nil {
		if ctx.Err() == nil {
			l.cfg.Log.Error("answers: could not read the open questions; trying again at the next sweep", "error", err)
		}
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.kept) > 0 && !l.paused() {
		clear(l.kept)
	}
	l.waiting = false
	for _, q := range open {
		if l.running[q.Session] || l.kept[q.Session] {
			continue
		}
		if len(l.running) >= max(l.cfg.Answers.Bounds.Concurrent, 1) {
			l.waiting = true
			if l.leftForSlot != nil {
				l.leftForSlot(q.Session)
			}
			return
		}
		l.running[q.Session] = true
		l.workers.Go(func() {
			defer func() {
				l.mu.Lock()
				delete(l.running, q.Session)
				waiting := l.waiting
				l.mu.Unlock()
				if waiting {
					l.Poke()
				}
			}()
			l.work(store.ForConcurrentWorker(ctx), q.Session)
		})
	}
}

// work runs session's open questions one after another, in the order they were received, until
// none is left to work now: a held forward is tried once a pass, and an error ends the pass, which
// the next sweep tries again. A question a provider fault kept for the resume ends the pass too
// (errKeptForResume), as does one whose answer the daemon ended or another writer of the session
// stopped (errKept), and the questions after it wait with it, so its conversation is still
// answered in the order it was asked.
func (l *Loop) work(ctx context.Context, session string) {
	tried := map[string]store.QuestionState{}
	for ctx.Err() == nil {
		open, err := l.cfg.Store.OpenQuestions(ctx, l.cfg.Project)
		if err != nil {
			l.cfg.Log.Error("answers: could not read the open questions; trying again at the next sweep", "session", session, "error", err)
			return
		}
		next := slices.IndexFunc(open, func(q store.AnswerQuestion) bool {
			state, seen := tried[q.ID]
			return q.Session == session && (!seen || state != q.State)
		})
		if next < 0 {
			return
		}
		q := open[next]
		tried[q.ID] = q.State
		if err := l.process(ctx, q); err != nil {
			if !errors.Is(err, errKeptForResume) && !errors.Is(err, errKept) && ctx.Err() == nil {
				l.cfg.Log.Error("answers: question not finished; trying again at the next sweep", "question", q.ID, "issue", q.Issue,
					"role", q.Role, "session", q.Session, "state", q.State, "error", err)
			}
			return
		}
	}
}

// Receive is the hand-off consumer's handler (intake.HandoffHandler): it finds the conversation the
// hand-off is for in the daemon's history, classifies it, gives the loop's own answer to the
// asking agent's session once more for the listener to keep (keepForAsker), passes on the
// decision it carries (Decisions), records the question it asks, and wakes the loop. A hand-off
// for a session the history does not hold, one that is no question and carries no decision it
// passes on, and a kept answer the listener refuses for good are logged and dropped, and Receive
// answers dropped: nothing of them is recorded, so a replay of such a hand-off closes it as no
// fact (intake's replayHandoff). A nil error acknowledges it. An error leaves it to be delivered
// again, and given up and kept as an intake message is once the intake's bound is reached
// (intake.OpenHandoffs).
//
// An agent whose claim the daemon released (Gate.Released, read here) has its questions answered
// as any stopped agent's, and is given through Wakes, once each, everything else that reached it
// and that is the agent's own: the loop's answer to it as an asker, in place of the send that
// keeps it for a stopped asker; a person's decision on its ask that asks nothing besides, in place
// of Decisions, which the wake names (Wake.Decision) so that it still reaches someone if the claim
// fails or retires before it wakes; and every other hand-off that is no question and no decision
// and that the verdict says wakes the agent (wakesAgent): each Dispatch event that reached it,
// such as a message, comment or reply that asks nothing or the resolution, answer or edit of an
// ask it follows, and a message of a source no agent answers. A reply on, or an answer to, an ask
// the agent follows and did not open is told as made on an ask it follows (wakesFollower), never
// on its own. A decision that also asks is held on its question (store.AnswerQuestion.Wake and
// HoldsDecision) and given once the answer is posted, so the woken agent finds the answer in its
// conversation. Either way Receive reads here, once, whether the parked-decision relay carries
// the decision (Decisions.Relayed), since that relay acts when the person decides,
// and the wake and the held question keep that answer for the pass that may come later
// (Decision.Relayed, store.AnswerQuestion.DecisionRelayed, Decisions.Pass). The daemon's own
// notices and posts, the broker's messages, anything carrying the loop's own mark, and a person's
// review of the agent's own approval request, which the design gate relays to its architect
// (reviewForArchitect), are none of the agent's (wakesNobody), and reach it neither way; nor does
// an act of the agent's own session (actedByAgent), such as its own reply or its own hand-back of
// its approval request. A claim that is not released is passed its decision as before.
func (l *Loop) Receive(ctx context.Context, h intake.Handoff, raw []byte) (dropped bool, err error) {
	conv, ok, err := l.conversationFor(ctx, h)
	if err != nil {
		return false, err
	}
	if !ok {
		l.cfg.Log.Warn("answers: hand-off dropped: the daemon's history holds no such conversation", "event", h.Envelope.EventID,
			"targetSession", h.TargetSession, "roleToken", h.RoleToken, "topic", h.OriginalTopic)
		return true, nil
	}
	verdict, err := Classify(ctx, h, conv, l.cfg.Dispatch)
	if err != nil {
		return false, err
	}
	released := l.cfg.Gate.Released(conv.Token, conv.Session)
	switch {
	case verdict.Delivery != nil && released:
		return false, l.wakeAgent(ctx, conv, verdict.Delivery.Identity, wakeMessage(*verdict.Delivery), nil, "the loop's own answer to the agent")
	case verdict.Delivery != nil:
		return l.keepForAsker(ctx, h, conv, *verdict.Delivery)
	case verdict.Decision != nil && !released:
		if err := l.cfg.Decisions.Decide(ctx, *verdict.Decision); err != nil {
			return false, fmt.Errorf("pass on the decision %s of %s: %w", verdict.Decision.ID, h.Envelope.EventID, err)
		}
	}
	// held is the decision a released agent's wake carries, with the relay's answer read once here.
	var held *record.AgentMessageDecision
	if released && verdict.Decision != nil {
		relayed, err := l.cfg.Decisions.Relayed(ctx, *verdict.Decision)
		if err != nil {
			return false, fmt.Errorf("read whether the parked-decision relay carries the decision %s of %s: %w", verdict.Decision.ID, h.Envelope.EventID, err)
		}
		verdict.Decision.Relayed = relayed
		held = &verdict.Decision.AgentMessageDecision
	}
	if verdict.Question == nil {
		if released && (held != nil || verdict.wake != wakesNobody) {
			identity, text := handoffMessage(h, verdict.wake == wakesFollower)
			return false, l.wakeAgent(ctx, conv, identity, text, held, verdict.Because)
		}
		l.cfg.Log.Info("answers: hand-off is no question; not answered", "event", h.Envelope.EventID, "issue", conv.Issue,
			"role", conv.Role, "session", conv.Session, "because", verdict.Because)
		// A decision passed on above is the hand-off's record; with none, nothing of it is kept.
		return verdict.Decision == nil, nil
	}
	origin := verdict.Question
	now := l.cfg.Now().UTC()
	q, inserted, err := l.cfg.Store.ReceiveQuestion(ctx, store.AnswerQuestion{
		ID: QuestionID(l.cfg.Project, origin.Identity, string(conv.Token)), Project: l.cfg.Project, Identity: origin.Identity,
		Session: conv.Session, Token: conv.Token, Issue: conv.Issue, Role: conv.Role, Kind: string(origin.Kind),
		MayAskNothing: origin.MayAskNothing, Handoff: raw, Wake: held != nil,
		HoldsDecision: held != nil, DecisionRelayed: held != nil && held.Relayed, ReceivedAt: now,
	})
	if err != nil {
		return false, err
	}
	if !inserted {
		l.cfg.Log.Info("answers: question handed off again; not answered again", "question", q.ID, "issue", q.Issue, "role", q.Role,
			"session", q.Session, "state", q.State, "deliveries", q.Deliveries)
		return false, nil
	}
	l.logState(q, "")
	l.Poke()
	return false, nil
}

// wakeAgent gives text to conv's agent, whose claim the daemon released, through Wakes, keyed by
// the message's identity and the agent's role token (QuestionID), so the message is given once
// however often it is handed off; decision is the person's decision the message carries, nil for
// none. because says what the message is, for the log.
func (l *Loop) wakeAgent(ctx context.Context, conv store.AgentConversation, identity, text string, decision *record.AgentMessageDecision, because string) error {
	key := QuestionID(l.cfg.Project, identity, string(conv.Token))
	if err := l.cfg.Wakes.Wake(ctx, Wake{Key: key, Issue: conv.Issue, Role: conv.Role, Session: conv.Session, Text: text, Decision: decision}); err != nil {
		return fmt.Errorf("give %s to the released %s: %w", identity, conv.Session, err)
	}
	l.cfg.Log.Info("answers: the message goes to the released agent through its wake", "message", identity, "key", key,
		"issue", conv.Issue, "role", conv.Role, "session", conv.Session, "because", because)
	return nil
}

// wakeMessage is a message as its released agent is told it through Wakes: who sent it, where and
// under which reference, then the message word for word.
func wakeMessage(o Origin) string {
	return fmt.Sprintf("%s sent you, in %s (%s), while you were stopped:\n%s", o.Asker, o.Where, o.Ref, o.Text)
}

// handoffMessage is a hand-off that asks nothing as its released agent is told it (wakeMessage),
// and the message's identity, the one a question of it would have (Origin.Identity), which the
// same message carries at every delivery attempt. Only a Dispatch event and an agent session's
// message are read by ReadOrigin, as Classify reads them, and a reply on, or an answer to, an ask
// the agent follows and did not open (followed: the verdict's wakesFollower) is told as made on
// an ask it follows (readOrigin), so the agent does not take another agent's ask, or a decision
// made on it, for its own. A hand-off of any other source, and one ReadOrigin reads nothing of,
// is told as its sender and where it was sent, then its words: a Dispatch event's actor, type and
// issue, then the item's body, else the envelope's source and topic, then its payload; its
// identity is the envelope's dedupe key.
func handoffMessage(h intake.Handoff, followed bool) (identity, text string) {
	env := h.Envelope
	if env.Source == "dispatch" || env.Source == "agent" && env.SourceSession != "" {
		if origin, err := readOrigin(h, followed); err == nil {
			return origin.Identity, wakeMessage(origin)
		}
	}
	words := env.Payload
	if words == "" {
		words = env.PayloadSummary
	}
	sender, where := env.Source, "a message on "+env.Topic
	if env.SourceSession != "" {
		sender += " session " + env.SourceSession
	}
	if event, err := intake.DispatchOf(env); err == nil {
		sender, where = event.Actor.Kind+":"+event.Actor.ID, "a Dispatch "+event.Type
		if issue := eventIssue(event); issue != "" {
			where += " on " + issue
		}
		if event.Payload.Body != "" {
			words = event.Payload.Body
		}
	}
	return env.DedupeKey, fmt.Sprintf("%s sent you, in %s, while you were stopped:\n%s", sender, where, words)
}

// answeredNote is the sentence a released agent is told after a message whose question the loop
// answered (wakeMessage): where the answer was posted, so it does not answer it again.
func answeredNote(o Origin) string {
	return fmt.Sprintf("\n\nThe Legion daemon already answered the question in this message for you, from your conversation, which holds the answer, "+
		"and posted that answer in your name in %s (%s): do not answer it again.", o.Where, o.Ref)
}

// keepForAsker gives the loop's own answer, handed back because the agent it was sent to was
// stopped, to that agent's own session once more, for the listener to keep: the same text, from
// the same sender (the answering agent's session) and in reply to the same envelope, now with
// `"handoff": false` in the send's body (notify.Message's LiveOnly), which the listener never
// hands to a daemon (optedOutOfHandoff in packages/envoy/cmd/listener/api.go). A session the
// listener finds running takes it live; one it knows stopped has it stored, and reads it from its
// own consumer when it runs again within the stream's 72 hours. Nothing is answered, billed or
// posted for it, and nothing is written into the asker's conversation. Its idempotency key is the
// envelope's dedupe key, the delivery's own identity (Origin.Identity), the same at every delivery
// of the hand-off, so a hand-off delivered again and one the daemon is handed after a restart are
// one message the stream keeps once; and it is not the first send's key, which the listener
// answered as a hand-off, so a repeat under that key would be answered that hand-off again and
// stored for nobody. An asker whose claim the daemon released is given the answer through Wakes
// instead (Receive).
//
// A send the listener refuses for good (notify.ErrRefused: it knows no such session) is logged and
// the message dropped, which keepForAsker answers (dropped): no later delivery of it would fare
// better. Any other failure is an error, so the hand-off comes again.
func (l *Loop) keepForAsker(ctx context.Context, h intake.Handoff, conv store.AgentConversation, d Origin) (dropped bool, err error) {
	err = l.cfg.Envoy.Send(ctx, notify.Message{
		Target: conv.Session, SourceSession: d.Sender, Text: d.Text, InReplyTo: h.Envelope.InReplyTo,
		IdempotencyKey: d.Identity, LiveOnly: true,
	})
	switch {
	case errors.Is(err, notify.ErrRefused):
		l.cfg.Log.Warn("answers: the loop's own answer is not kept for the asking agent: the listener refused it",
			"delivery", d.Identity, "session", conv.Session, "error", err)
		return true, nil
	case err != nil:
		return false, fmt.Errorf("give the answer %s to %s: %w", d.Identity, conv.Session, err)
	}
	l.cfg.Log.Info("answers: the loop's own answer is sent to the asking agent's session again, for the listener to keep",
		"delivery", d.Identity, "issue", conv.Issue, "role", conv.Role, "session", conv.Session)
	return false, nil
}

// conversationFor is the conversation a hand-off is answered from: for a message to a role, the
// role's newest conversation; for one to a session, that session's, an older session of a role a
// newer one replaced included. A conversation of another project is none of this daemon's.
func (l *Loop) conversationFor(ctx context.Context, h intake.Handoff) (store.AgentConversation, bool, error) {
	var conv store.AgentConversation
	if token, isRole := strings.CutPrefix(h.OriginalTopic, notify.RoleTopicPrefix); isRole {
		role, err := l.cfg.Store.RoleConversations(ctx, claim.Token(token))
		if err != nil {
			return store.AgentConversation{}, false, err
		}
		if len(role) == 0 {
			return store.AgentConversation{}, false, nil
		}
		conv = role[0]
	} else {
		found, ok, err := l.cfg.Store.AgentConversation(ctx, h.TargetSession)
		if err != nil || !ok {
			return store.AgentConversation{}, false, err
		}
		conv = found
	}
	return conv, conv.Project == l.cfg.Project, nil
}

// logState is a question's one line per transition.
func (l *Loop) logState(q store.AnswerQuestion, reason Reason) {
	attrs := []any{"question", q.ID, "issue", q.Issue, "role", q.Role, "session", q.Session, "state", q.State, "kind", q.Kind}
	if reason != "" {
		attrs = append(attrs, "reason", reason)
	}
	l.cfg.Log.Info("answers: question", attrs...)
}

// move writes q in its new state, from one of from, and logs the transition.
func (l *Loop) move(ctx context.Context, q *store.AnswerQuestion, to store.QuestionState, from ...store.QuestionState) error {
	next := *q
	next.State, next.UpdatedAt = to, l.cfg.Now().UTC()
	if err := l.cfg.Store.UpdateQuestion(ctx, next, from...); err != nil {
		return err
	}
	*q = next
	l.logState(next, Reason(next.PassReason))
	return nil
}
