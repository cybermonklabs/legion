package answerloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type Store interface {
	AgentConversation(ctx context.Context, session string) (store.AgentConversation, bool, error)
	ReceiveQuestion(ctx context.Context, q store.AnswerQuestion) (store.AnswerQuestion, bool, error)
	OpenQuestions(ctx context.Context, project string) ([]store.AnswerQuestion, error)
	UpdateQuestion(ctx context.Context, q store.AnswerQuestion, from ...store.QuestionState) error
	NoteForwardRefusal(ctx context.Context, id string, at time.Time) error
	DeliverForward(ctx context.Context, q store.AnswerQuestion, notice workerevent.Event, epoch uint64, leftOut func(*supervise.SupersededError), from ...store.QuestionState) error
	AnswerToolCalls(ctx context.Context, question string) ([]store.AnswerToolCall, error)
	FinishAnswerToolCall(ctx context.Context, question string, seq int, result string, exit *int, at time.Time) error
	AnswerSpend(ctx context.Context, project string, at time.Time) (float64, error)
	AddAnswerSpend(ctx context.Context, project string, at time.Time, usd float64) error
	BeginAnswerInvocation(context.Context, string) (int64, error)
	RecordAnswerRunnerExit(context.Context, int64, store.AnswerRunnerExit) error
	AdmitAnswerCallback(context.Context, string, int, bool) (int64, error)
	AcknowledgeAnswerCallback(context.Context, int64) error
}

type Dispatch interface {
	Reader
	ReplyWithGrant(ctx context.Context, origin listenerwire.AnswerOrigin, attempt int, session, body string) error
	ReplyToMessage(ctx context.Context, messageID, target string, attempt int, session, body string) error
	ReplyToComment(ctx context.Context, commentID, target string, attempt int, session, body string) error
	ReplyToDirectPost(ctx context.Context, commentID, target string, attempt int, session, body string) error
	ReplyOnAsk(ctx context.Context, issue, askID, session, body string) error
	ReplyInThread(ctx context.Context, issue, commentID, session, body string) error
}

type Envoy interface {
	Send(ctx context.Context, m notify.Message) error
	Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (notify.Published, error)
}

type Gate interface {
	Running(token claim.Token, session string) bool
	Released(token claim.Token, session string) bool
	Write(token claim.Token, session string, write func() error) (bool, error)
}

type IssueFacts struct {
	Recorded       bool
	DispatchStatus string
	Phase          string
	Repository     ghrepo.Repository
	PullRequest    *PullRequestFacts
	HandoffCommits map[claim.Role]string
}

type PullRequestFacts struct {
	Number int
	State  string
	Head   string
}

type Issues interface {
	Facts(ctx context.Context, issue string) (IssueFacts, error)
}

type Tool interface {
	answer.GH
	Lookup(ctx context.Context, seq int) (ghtool.Found, error)
	Close() error
}

type Tools interface {
	Open(ctx context.Context, agent ghtool.Agent, question string) (Tool, error)
}

type DispatchTool interface {
	answer.Dispatch
	Close() error
}

type DispatchTools interface {
	Open(session, question string, place dispatchtool.Place) (DispatchTool, error)
}

type WebSearchTools interface {
	Open(question string) (answer.WebSearch, error)
}

type PassOn interface {
	PassOn(ctx context.Context, question store.AnswerQuestion, reason Reason, origin Origin) error
}

type Decision struct {
	record.AgentMessageDecision
	Conversation store.AgentConversation
}

type Decisions interface {
	Decide(ctx context.Context, d Decision) error
	Relayed(ctx context.Context, d Decision) (bool, error)
	Pass(ctx context.Context, d Decision) error
}

type Wakes interface {
	Wake(ctx context.Context, w Wake) error
}

type Wake struct {
	Key      string
	Issue    string
	Role     claim.Role
	Token    claim.Token
	Session  string
	Text     string
	Decision *record.AgentMessageDecision
}

type Reason string

const (
	ReasonNotAnswered    Reason = "not_answered"
	ReasonNeedsWork      Reason = "needs_work"
	ReasonOverLimit      Reason = "over_limit"
	ReasonNoConversation Reason = "no_conversation"
	ReasonUnknownFormat  Reason = "unknown_format"
	ReasonNoRepository   Reason = "no_repository"
	ReasonNoProvider     Reason = Reason(answer.NoProvider)
	ReasonNoPrice        Reason = Reason(answer.NoPrice)
	ReasonUnmetered      Reason = Reason(answer.Unmetered)
	ReasonPostRefused    Reason = "post_refused"
	ReasonPostNoRoute    Reason = "post_no_route"
)

type Config struct {
	Project         string
	SessionTableURL string
	Answers         config.Answers
	Store           Store
	Dispatch        Dispatch
	Envoy           Envoy
	SendInterrupted func(context.Context, notify.Message) error
	Gate            Gate
	Issues          Issues
	Tools           Tools
	PassOn          PassOn
	Decisions       Decisions
	Wakes           Wakes

	ReplyDispatch func(session string) Dispatch
	ReplyEnvoy    func(session string) Envoy

	DispatchTools  DispatchTools
	WebSearchTools WebSearchTools
	AppID          func(ctx context.Context, issue string, role claim.Role) string
	Answer         func(ctx context.Context, req answer.Request) (answer.Reply, error)
	Paused         func() bool
	PauseStopped   func(context.Context, claim.Token, string) (bool, error)
	Now            func() time.Time
	Sleep          func(ctx context.Context, d time.Duration) error
	Rand           func() float64
	Log            *slog.Logger
	Sweep          time.Duration
}

type Loop struct {
	cfg  Config
	wake chan struct{}

	mu      sync.Mutex
	running map[string]bool
	waiting bool
	kept    map[string]bool
	workers sync.WaitGroup

	leftForSlot func(session string)
}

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
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Float64
	}
	return &Loop{cfg: cfg, wake: make(chan struct{}, 1), running: map[string]bool{}, kept: map[string]bool{}}, nil
}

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

func (l *Loop) Poke() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *Loop) paused() bool { return l.cfg.Paused != nil && l.cfg.Paused() }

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
			l.work(pg.Worker(ctx, pg.ClassSupervise), q.Session)
		})
	}
}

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
	if outsideAnswerLoop(conv.Role, conv.Token, h) {
		l.cfg.Log.Info("answers: the controller is outside the answer loop", "session", conv.Session, "event", h.Envelope.EventID)
		return true, nil
	}
	verdict, err := Classify(ctx, h, conv, l.cfg.Dispatch)
	if err != nil {
		return false, err
	}
	pausedStop := false
	if l.cfg.PauseStopped != nil && l.paused() {
		pausedStop, err = l.cfg.PauseStopped(ctx, conv.Token, conv.Session)
		switch {
		case errors.Is(err, store.ErrPauseCauseUnknown):
			// Only a selected, stopped legacy session lacks this witness.
			// Record its question now. Keep any work for that exact session
			// in the paused outbox instead of exhausting intake retries.
			l.cfg.Log.Warn("answers: holding work for a selected legacy session", "session", conv.Session, "error", err)
			pausedStop = true
		case err != nil:
			return false, fmt.Errorf("check the pause stop of %s: %w", conv.Session, err)
		}
	}
	released := pausedStop || l.cfg.Gate.Released(conv.Token, conv.Session)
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
		return verdict.Decision == nil, nil
	}
	origin := verdict.Question
	now := l.cfg.Now().UTC()
	q, inserted, err := l.cfg.Store.ReceiveQuestion(ctx, store.AnswerQuestion{
		ID: QuestionID(l.cfg.Project, origin.Identity, string(conv.Token)), Project: l.cfg.Project, Identity: origin.Identity,
		Session: conv.Session, Token: conv.Token, Issue: conv.Issue, Role: conv.Role, Kind: string(origin.Kind),
		MayAskNothing: origin.MayAskNothing, Handoff: raw, Wake: pausedStop || held != nil,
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

func (l *Loop) wakeAgent(ctx context.Context, conv store.AgentConversation, identity, text string, decision *record.AgentMessageDecision, because string) error {
	key := QuestionID(l.cfg.Project, identity, string(conv.Token))
	if err := l.cfg.Wakes.Wake(ctx, Wake{Key: key, Issue: conv.Issue, Role: conv.Role, Token: conv.Token, Session: conv.Session, Text: text, Decision: decision}); err != nil {
		return fmt.Errorf("give %s to the released %s: %w", identity, conv.Session, err)
	}
	l.cfg.Log.Info("answers: the message goes to the released agent through its wake", "message", identity, "key", key,
		"issue", conv.Issue, "role", conv.Role, "session", conv.Session, "because", because)
	return nil
}

func wakeMessage(o Origin) string {
	return fmt.Sprintf("%s sent you, in %s (%s), while you were stopped:\n%s", o.Asker, o.Where, o.Ref, o.Text)
}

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

func (l *Loop) keepForAsker(ctx context.Context, h intake.Handoff, conv store.AgentConversation, d Origin) (dropped bool, err error) {
	err = l.replyEnvoy(d.Sender).Send(ctx, notify.Message{
		Target: conv.Session, SourceSession: d.Sender, Text: d.Text, InReplyTo: h.Envelope.InReplyTo,
		IdempotencyKey: d.Identity, LiveOnly: true,
	})
	switch {
	case errors.Is(err, notify.ErrRefused) && !errors.Is(err, ErrDelegationRefused):
		l.cfg.Log.Warn("answers: the loop's own answer is not kept for the asking agent: delivery was refused",
			"delivery", d.Identity, "session", conv.Session, "error", err)
		return true, nil
	case err != nil:
		return false, fmt.Errorf("give the answer %s to %s: %w", d.Identity, conv.Session, err)
	}
	l.cfg.Log.Info("answers: the loop's own answer is sent to the asking agent's session again, for the listener to keep",
		"delivery", d.Identity, "issue", conv.Issue, "role", conv.Role, "session", conv.Session)
	return false, nil
}

func (l *Loop) replyEnvoy(session string) Envoy {
	if l.cfg.ReplyEnvoy != nil {
		return l.cfg.ReplyEnvoy(session)
	}
	return l.cfg.Envoy
}

func outsideAnswerLoop(role claim.Role, token claim.Token, h intake.Handoff) bool {
	return role == claim.RoleController || token.IsController() || claim.Token(h.RoleToken).IsController()
}

func (l *Loop) conversationFor(ctx context.Context, h intake.Handoff) (store.AgentConversation, bool, error) {
	// The listener resolved the role before it recorded this delivery. A later
	// registration cannot transfer that attempt or grant access to its history.
	conv, ok, err := l.cfg.Store.AgentConversation(ctx, h.TargetSession)
	if err != nil || !ok || conv.Project != l.cfg.Project {
		return store.AgentConversation{}, false, err
	}
	if lane, role := strings.CutPrefix(h.OriginalTopic, notify.RoleTopicPrefix); role {
		project, token, legacy := subjectforms.CanonicalRole(lane)
		if !legacy {
			if named, err := claim.ProjectToken(project); err != nil || named != l.cfg.Project {
				return store.AgentConversation{}, false, nil
			}
		}
		if token != h.RoleToken || token != string(conv.Token) {
			l.cfg.Log.Warn("answers: a role hand-off names a different role than its target's recorded conversation; it is not answered",
				"session", h.TargetSession, "topic", h.OriginalTopic, "role_token", h.RoleToken, "conversation_token", conv.Token)
			return store.AgentConversation{}, false, nil
		}
	}
	return conv, true, nil
}

func (l *Loop) logState(q store.AnswerQuestion, reason Reason) {
	attrs := []any{"question", q.ID, "issue", q.Issue, "role", q.Role, "session", q.Session, "state", q.State, "kind", q.Kind}
	if reason != "" {
		attrs = append(attrs, "reason", reason)
	}
	l.cfg.Log.Info("answers: question", attrs...)
}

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

type TerminalReadIdentity struct {
	Issuer, Subject, Audience string
}

type terminalReadAccess struct {
	Reader TerminalReadIdentity
	Sealer TerminalReadIdentity
}

// withTerminalAssignment must hold the current assignment or its revision fence while use runs.
// The authority provides the verified original broker principal and a distinct identity for each operation.
type withTerminalAssignment func(context.Context, string, func(terminalReadAccess, listenerwire.AnswerTerminalSubject) error) error

type terminalEvidenceStore interface {
	SealAnswerWithoutCallback(context.Context, string, string, func(store.AnswerQuestion) error) error
	CheckAnswerTerminalSeal(context.Context, string, string) error
}

var (
	errTerminalReader          = errors.New("the verified service identity cannot perform this terminal evidence operation")
	errStaleTerminalAssignment = errors.New("the requested answer assignment is no longer current")
)

// terminalReadHandler is left unmounted until the deployment supplies a verifier and a
// revision-fenced assignment authority for this specific operation.
func terminalReadHandler(evidence terminalEvidenceStore, verify func(*http.Request) (TerminalReadIdentity, error), withCurrent withTerminalAssignment) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if evidence == nil || verify == nil || withCurrent == nil {
			http.Error(w, "the terminal evidence authority is unavailable", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		reader, err := verify(r)
		if err != nil || reader.Issuer == "" || reader.Subject == "" || reader.Audience == "" {
			http.Error(w, "a verified terminal evidence identity is required", http.StatusUnauthorized)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			http.Error(w, "an application/json request is required", http.StatusUnsupportedMediaType)
			return
		}
		var request listenerwire.AnswerTerminalRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, listenerwire.AnswerTerminalWireLimit))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&request); err != nil || dec.Decode(new(any)) != io.EOF || !request.Valid() {
			http.Error(w, "the terminal evidence request is invalid", http.StatusBadRequest)
			return
		}
		encoded, err := json.Marshal(request.Subject)
		if err != nil {
			http.Error(w, "the terminal evidence request is invalid", http.StatusBadRequest)
			return
		}
		sealed := false
		err = withCurrent(ctx, request.Subject.Assignment, func(access terminalReadAccess, current listenerwire.AnswerTerminalSubject) error {
			allowed := access.Reader
			if request.Operation == listenerwire.AnswerTerminalSeal {
				allowed = access.Sealer
			}
			if access.Reader == access.Sealer || reader != allowed {
				return errTerminalReader
			}
			if sealed || current != request.Subject {
				return errStaleTerminalAssignment
			}
			var err error
			if request.Operation == listenerwire.AnswerTerminalRead {
				err = evidence.CheckAnswerTerminalSeal(ctx, current.Question, string(encoded))
			} else {
				err = evidence.SealAnswerWithoutCallback(ctx, current.Question, string(encoded), func(question store.AnswerQuestion) error {
					return matchTerminalQuestion(question, current)
				})
			}
			sealed = err == nil
			return err
		})
		switch {
		case errors.Is(err, errTerminalReader):
			http.Error(w, "this identity cannot perform the requested terminal evidence operation", http.StatusForbidden)
		case errors.Is(err, errStaleTerminalAssignment), errors.Is(err, store.ErrAnswerTerminalUnavailable):
			http.Error(w, "terminal evidence for the exact assignment is unavailable", http.StatusConflict)
		case err != nil || !sealed || ctx.Err() != nil:
			http.Error(w, "the terminal evidence authority is unavailable", http.StatusServiceUnavailable)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(listenerwire.AnswerTerminalResponse{Request: request, ExitedWithoutRequest: true})
		}
	})
}

func matchTerminalQuestion(q store.AnswerQuestion, subject listenerwire.AnswerTerminalSubject) error {
	if q.ID != subject.Question || q.Session != subject.Session || string(q.Token) != subject.Claim {
		return store.ErrAnswerTerminalUnavailable
	}
	handoff, err := intake.DecodeHandoff(q.Handoff)
	if err != nil || handoff.Envelope.Source != "dispatch" || handoff.TargetSession != q.Session ||
		handoff.RoleToken != string(q.Token) || handoff.Project != q.Project {
		return store.ErrAnswerTerminalUnavailable
	}
	origin, err := ReadOrigin(handoff)
	if err != nil || origin.Attempt != subject.Attempt || !matchesRecordedTerminalOrigin(handoff, origin, subject) || origin.Identity != q.Identity ||
		QuestionID(q.Project, q.Identity, string(q.Token)) != q.ID {
		return store.ErrAnswerTerminalUnavailable
	}
	return nil
}

func matchesRecordedTerminalOrigin(handoff intake.Handoff, origin Origin, subject listenerwire.AnswerTerminalSubject) bool {
	if origin.AnswerOrigin != nil {
		return *origin.AnswerOrigin == subject.Origin
	}
	// The old Dispatch publisher kept the same identity in the authenticated Envoy envelope.
	rolePublish := handoff.OriginalTopic == "notifications.role."+subject.Claim &&
		handoff.Envelope.DedupeKey == "publish."+subject.Origin.Delivery
	sessionSend := handoff.OriginalTopic == "notifications.agent."+subject.Session &&
		handoff.Envelope.DedupeKey == "agent."+subject.Session+"."+subject.Origin.Delivery
	if !rolePublish && !sessionSend {
		return false
	}
	switch origin.Kind {
	case KindMessage:
		event, err := intake.DispatchOf(handoff.Envelope)
		return err == nil && event.Payload.Target != nil && *event.Payload.Target == subject.Origin.Recipient &&
			subject.Origin.Route == listenerwire.AnswerMessageReply && origin.MessageID == subject.Origin.Origin
	case KindMention:
		return !origin.Direct && origin.Target == subject.Origin.Recipient &&
			subject.Origin.Route == listenerwire.AnswerCommentReply && origin.CommentID == subject.Origin.Origin
	default:
		return false
	}
}
