package beside

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	programName  = "envoy-agent"
	callTimeout  = 30 * time.Second
	longestReply = 16 << 20
)

// abilities is what a sender can ask of the agent: a message after its turn, and one into it. A side
// question ("btw") is not a message to the conversation, so the program does not offer it.
var abilities = []string{"aside", "steer"}

// Settings is what the program knows before it joins the agent.
type Settings struct {
	Socket string
	// AgentSocket is where the envoy command of the agent asks. Empty offers nothing.
	AgentSocket string
	ListenerURL string
	NATSURLs    []string
	DispatchURL string
	Title       string
	Dir         string
	// Role is the one that Legion gave this agent. Empty: the agent can take one itself.
	Role string
	// StateDir keeps what must outlive the program. Empty keeps nothing.
	StateDir string
	Version  string
	// Login is the session's login at Envoy's listener and Dispatch, and at the hub.
	Login func(session string) (http.RoundTripper, []bus.DialOption, error)
	// Resumed is the start after an end that gave everything back, beside the same agent.
	Resumed bool
	Log     *slog.Logger
}

// firstTurnWait is how long the role from Legion waits for the agent's first turn. A message that was kept for
// the role would else take that turn, before the agent's task.
const firstTurnWait = 30 * time.Second

// Main is Run, and answers the program's status. Status 0 tells the launcher that everything is given
// back (legionacp.ResumedVariable), so the end of the agent's session has another one.
func Main(ctx context.Context, s Settings) int {
	err := Run(ctx, s)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrSessionEnded):
		s.Log.Info("envoy-agent ends", "reason", err)
	default:
		s.Log.Error("envoy-agent ends", "error", err)
	}
	return 1
}

// Run joins the agent and carries its messages until the agent's session or ctx ends.
func Run(ctx context.Context, s Settings) error {
	if s.Role != "" {
		// The listener lists a role by this key.
		name, err := contracts.RoleClaimOf(s.Role)
		if err != nil {
			return fmt.Errorf("the role %q from Legion: %w", s.Role, err)
		}
		s.Role = name.Key
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	conversation := NewConversation(func(ctx context.Context) (io.ReadWriteCloser, error) {
		return new(net.Dialer).DialContext(ctx, "unix", s.Socket)
	}, s.Log)
	ended := make(chan error, 1)
	go func() {
		ended <- conversation.Run(ctx)
		stop()
	}()
	agent := &local{joined: make(chan struct{})}
	if s.AgentSocket != "" {
		go func() {
			if err := agent.serve(ctx, s.AgentSocket); ctx.Err() == nil {
				s.Log.Error("the envoy command of the agent gets no answer", "error", err)
			}
		}()
	}
	session, err := conversation.Session(ctx)
	if err != nil {
		return <-ended
	}
	transport, options, err := s.Login(session)
	if err != nil {
		return err
	}
	l := &link{
		Settings: s, session: session, sources: conversation.Sources, put: conversation.Put, takeBack: conversation.TakeBack, changed: make(chan struct{}, 1),
		http: &http.Client{Transport: transport, Timeout: callTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	if l.asked, err = readAsked(s.askedFile()); err != nil {
		s.Log.Error("what the agent asked of Envoy earlier cannot be read", "error", err)
	}
	if l.asked.Instance == "" {
		l.asked.Instance = id.New()
		if err := l.asked.save(s.askedFile()); err != nil {
			s.Log.Error("the next start of this program is another one to the listener, which can cost the agent its role", "error", err)
		}
	}
	l.mail = NewMail(MailConfig{
		Session: session, Names: s.namesFile(session), Put: conversation.Put, Unfollowed: l.unfollowed, Log: s.Log,
		Pictures: func(text string) []acp.ContentBlock { return l.pictures(ctx, text) },
		Refused:  func(e listenerwire.Envelope, reason string) bool { return l.refused(ctx, e, reason) },
		Reply: func(subject, word string) {
			if err := l.hub.Publish(subject, []byte(word)); err != nil {
				s.Log.Warn("an answer to the listener was not sent", "error", err)
			}
		},
	})
	l.hub, err = bus.Dial(programName, s.NATSURLs, environment, append(options,
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithLogger(s.Log), bus.WithConnectionChanges(l.connection))...)
	if err != nil {
		return err
	}
	defer l.hub.Close()
	if _, err := l.hub.Subscribe(bus.DeliverSubject(session), l.mail.Receive); err != nil {
		return err
	}
	for _, one := range l.asked.News {
		l.say(one)
	}
	go l.mail.Run(ctx)
	if s.Role != "" && !s.Resumed {
		l.early.Store(true)
		go func() {
			first, stop := context.WithTimeout(ctx, firstTurnWait)
			defer stop()
			_ = conversation.FirstTurn(first)
			l.early.Store(false)
			l.again()
		}()
	}
	go l.keepRegistered(ctx)
	agent.link = l
	close(agent.joined)
	// Until here the signal ends the program with a status of its own, and what an earlier one registered stays.
	leave := make(chan os.Signal, 1)
	signal.Notify(leave, syscall.SIGTERM)
	select {
	case err := <-ended:
		return err
	case <-leave:
		return l.giveBack(ctx)
	}
}

// environment is the process's own, but bus may reach a server on another machine: in a cluster every
// pod's server is one, and the program goes only to the one that its caller names.
func environment(name string) (string, bool) {
	if name == bus.AllowRemoteEnvVar {
		return "1", true
	}
	return os.LookupEnv(name)
}

func (s Settings) namesFile(session string) string {
	if s.StateDir == "" {
		return ""
	}
	return filepath.Join(s.StateDir, "envoy-names-"+session+".jsonl")
}

// link is the session at Envoy's hub and listener, and at Dispatch.
type link struct {
	Settings
	session string
	hub     *nats.Conn
	http    *http.Client
	mail    *Mail
	sources func() json.RawMessage
	put     func(Message, func(refused string))
	// takeBack is Conversation.TakeBack.
	takeBack func(message string) bool
	changed  chan struct{}

	// early: the agent's first turn has not begun, and the role from Legion waits for it.
	early atomic.Bool

	// changing is held for one registration or change at a time, mu for the fields.
	changing sync.Mutex
	// wanting is since when the session does not have its role.
	wanting time.Time
	mu      sync.Mutex
	asked   asked
	trouble error
}

func (l *link) connection(up bool, err error) {
	if !up {
		l.Log.Warn("the connection to the hub is down", "error", err)
		return
	}
	l.mail.Reconnected()
	l.again()
}

// again has the session registered again.
func (l *link) again() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

// keepRegistered registers the session once the hub's connection is up, after each new connection, and
// at each heartbeat, so that the listener lists it as alive.
func (l *link) keepRegistered(ctx context.Context) {
	var next <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.changed:
		case <-next:
		}
		wait := contracts.SessionHeartbeat
		if err := l.register(ctx); err != nil {
			// Every agent asks again after a fault of the listener, so not all at the same moment.
			wait = 20*time.Second + rand.N(20*time.Second)
			l.Log.Warn("the session or its role is not registered", "error", err, "again_after", wait)
		}
		next = time.After(wait)
	}
}

// registration is the listener's request and what the plugins send with it for Dispatch.
type registration struct {
	listenerwire.SubscribeRequest
	TranscriptSources json.RawMessage `json:"transcript_sources"`
}

func (l *link) register(ctx context.Context) error {
	l.changing.Lock()
	defer l.changing.Unlock()
	own := l.wants()
	if _, err := l.registerNow(ctx, nil); err != nil {
		return err
	}
	// Without an answer about a role, the session is registered all the same: it can send and receive.
	if err := l.keepRole(ctx, own); err != nil {
		return fmt.Errorf("the session's role: %w", err)
	}
	return nil
}

// registerAsked registers for a request of the agent. The next pass comes at once: it tries again after a
// fault, and else looks at the roles, for which the request does not wait.
func (l *link) registerAsked(ctx context.Context, asking []string) (listenerwire.SubscribeResponse, error) {
	defer l.again()
	return l.registerNow(ctx, asking)
}

// fault is why the session is not registered as the agent asked, or empty.
func (l *link) fault() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.trouble == nil {
		return ""
	}
	return l.trouble.Error()
}

// registerNow keeps the topics that the listener knows of the session, adds those that the agent asked
// for and takes off those that it left. asking are the topics of the agent's request, which hears of a
// refusal by the answer. The caller holds l.changing.
func (l *link) registerNow(ctx context.Context, asking []string) (answer listenerwire.SubscribeResponse, err error) {
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.trouble = err
	}()
	if !l.hub.IsConnected() {
		return answer, errNotConnected
	}
	// The listener sends as soon as it answers, so the hub must have the subscription before.
	flushed, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	if err := l.hub.FlushWithContext(flushed); err != nil {
		return answer, err
	}
	err = l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/interests/subscribe", registration{TranscriptSources: l.sources(), SubscribeRequest: listenerwire.SubscribeRequest{
		SessionID: l.session, Dir: l.Dir, Title: l.Title, Topics: forms(l.wants().Topics), Capabilities: abilities,
		SelfSubscribed: true, Plugin: programName, PluginVersion: l.Version, ClientInstanceID: l.wants().Instance, Delivery: l.mail.Registration(),
	}}, &answer)
	if err != nil && l.refusedTopics(err, asking) {
		return l.registerNow(ctx, asking)
	}
	if err != nil {
		return answer, err
	}
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		return answer, errors.New("the listener gives the session no consumer")
	}
	l.mail.Registered(answer.Delivery, without(answer.Topics, l.wants().ending()))
	return answer, l.leave(ctx)
}

// refusedText says to the sender why a message never goes in.
func refusedText(reason string) string {
	switch reason {
	case legionacp.ReasonPlanMode:
		return "it begins with /plan, and an agent of Legion does not go into plan mode. It does not go in when you send it again"
	case legionacp.ReasonProgramDied:
		return "the agent's program ended three times while it began to work on it, so it is not tried again. If you send it again, it counts as a new message"
	}
	return reason
}

// refused tells the agent that sent a message why it never goes in. It answers false when the program
// ends before the listener took that; the next one tells it again, with the same key. The key names this
// session too, because each of several agents can give up the same message of a topic.
func (l *link) refused(ctx context.Context, e listenerwire.Envelope, reason string) bool {
	text := "Your message " + e.EventID + " did not go into this session's conversation: " + refusedText(reason) + "."
	for wait := time.Second; ; wait = min(2*wait, longestAsk) {
		err := l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/messages/send", listenerwire.SendRequest{
			TargetSession: e.SourceSession,
			MessageBody: listenerwire.MessageBody{
				Source: "agent", SourceSession: l.session, Message: text, InReplyTo: new(e.EventID), IdempotencyKey: "refused-" + l.session + "-" + e.EventID,
			},
		}, new(json.RawMessage))
		var refused *refusal
		switch {
		case err == nil:
			return true
		case errors.As(err, &refused) && refused.final():
			l.Log.Warn("the sender of a refused message was not told", "message", e.EventID, "error", err)
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
}

// refusal is an answer that is not 200.
type refusal struct {
	status int
	body   string
}

func (r *refusal) Error() string { return fmt.Sprintf("status %d: %.500s", r.status, r.body) }

// final reports an answer that another try does not change.
func (r *refusal) final() bool {
	switch r.status {
	case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return false
	}
	return r.status >= 400 && r.status < 500
}

func (l *link) call(ctx context.Context, method, address string, body, into any) error {
	raw, err := l.fetch(ctx, method, address, body)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

func (l *link) fetch(ctx context.Context, method, address string, body any) ([]byte, error) {
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		sent = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, address, sent)
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := l.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, longestReply))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, &refusal{status: response.StatusCode, body: string(raw)}
	}
	return raw, nil
}
