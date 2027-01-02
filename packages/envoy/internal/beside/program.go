package beside

import (
	"bytes"
	"cmp"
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
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	programName  = "envoy-agent"
	callTimeout  = 30 * time.Second
	longestReply = 16 << 20
)

var abilities = []string{"steer"}

// Settings is what the program knows before it joins the agent. StateDir keeps what must outlive the program, and
// an empty one keeps nothing. Login is the session's login at Envoy's listener and Dispatch, and at the hub.
// AgentSocket is where the envoy command of the agent asks, and an empty one offers nothing. Role is the one that
// Legion gave this agent; without it, the agent can take one itself. Resumed is the start after an end that gave
// everything back, beside the same agent. Viewed serves the agent over package acprelay, where Dispatch can watch it,
// write to it and stop it, and registers the ability acp, by which Dispatch knows that it can. EveryEvent shows the
// agent also the events of Dispatch that are quiet or its own.
//
// Harness names a conversation of Legion's harness instead of a launcher's socket: the program then submits the
// messages of that conversation's Envoy session at the harness's gateway (Submitter), and serves no viewer and no
// envoy command: the socket of an agent that starts it belongs to that agent.
//
// NativeNATSURLs are the servers of Envoy's native path. With NativeLogin, which is the session's login then in place
// of Login, the agent's mail comes from there while the broker says that the session is on that path, and from the
// listener else. replaces are the agent's earlier sessions, the newest first.
//
// Conversation is the one that the agent opens again. When the agent's program holds it no more, the program signs its
// session in before it ends (signInOnce).
type Settings struct {
	Socket         string
	AgentSocket    string
	Harness        *HarnessSettings
	ListenerURL    string
	NATSURLs       []string
	NativeNATSURLs []string
	DispatchURL    string
	Title          string
	Dir            string
	Role           string
	StateDir       string
	Conversation   string
	Version        string
	Login          func(session string) (http.RoundTripper, []bus.DialOption, error)
	NativeLogin    func(session string, replaces []string) (NativeLogin, error)
	Resumed        bool
	Viewed         bool
	EveryEvent     bool
	Log            *slog.Logger
}

// HarnessSettings names a conversation of Legion's harness: the loopback address of the gateway, the token of the
// gateway's relay service and the conversation's session ID, which is also its session at Envoy.
type HarnessSettings struct {
	Gateway string
	Token   string
	Session string
}

type sink interface {
	Run(ctx context.Context) error
	Session(ctx context.Context) (string, error)
	Sources() json.RawMessage
	Put(m Message, settled func(refused string))
	TakeBack(id string) bool
	Forget(id string) bool
	Withdraw(id string) bool
}

var firstTurnWait = 30 * time.Second

func never() bool { return false }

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
		name, err := contracts.RoleClaimOf(s.Role)
		if err != nil {
			return fmt.Errorf("the role %q from Legion: %w", s.Role, err)
		}
		s.Role = name.Key
	}
	whole := ctx
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	dial := func(ctx context.Context) (io.ReadWriteCloser, error) {
		return new(net.Dialer).DialContext(ctx, "unix", s.Socket)
	}
	var conversation sink
	var launcher *Conversation
	forks, shell := never, never
	if h := s.Harness; h != nil {
		s.Viewed, s.AgentSocket = false, ""
		conversation = NewSubmitter(func(ctx context.Context) (io.ReadWriteCloser, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", h.Gateway)
		}, h.Token, h.Session, s.Log)
	} else {
		launcher = NewConversation(dial, s.Log)
		conversation, forks, shell = launcher, launcher.Forks, launcher.Shell
	}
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
		err := <-ended
		if errors.Is(err, ErrSessionEnded) && s.Conversation != "" {
			_, _ = whole, s.signInOnce
		}
		return err
	}
	s.Title = s.titleOf(session)
	l := &link{
		Settings: s, session: session, sources: conversation.Sources, put: conversation.Put, takeBack: conversation.TakeBack, forget: conversation.Forget, changed: make(chan struct{}, 1),
		dial: dial, forks: forks, withdraw: conversation.Withdraw,
	}
	transport, options, err := l.signIn()
	if err != nil {
		return err
	}
	l.http = s.client(transport)
	var run func(Errand) bool
	var reported func(Errand, string) bool
	if s.DispatchURL != "" {
		run = func(errand Errand) bool { return l.run(ctx, errand) }
		reported = func(errand Errand, refused string) bool { return l.reported(ctx, errand, refused) }
	}
	mail := MailConfig{
		Session: session, Names: s.namesFile(session), Put: conversation.Put, Unfollowed: l.unfollowed, EveryEvent: s.EveryEvent, Log: s.Log,
		Run: run, Shell: shell, Reported: reported,
		Pictures: func(text string) []acp.ContentBlock { return l.pictures(ctx, text) },
		Refused:  func(e listenerwire.Envelope, reason string) bool { return l.refused(ctx, e, reason) },
		Reply: func(subject, word string) {
			if err := l.conn().Publish(subject, []byte(word)); err != nil {
				s.Log.Warn("an answer to the listener was not sent", "error", err)
			}
		},
	}
	if l.paths != nil {
		if mail.handled, err = openHandled(s.handledFile(), s.Log); err != nil {
			return fmt.Errorf("the record of the messages that the conversation has: %w", err)
		}
	}
	l.mail = NewMail(mail)
	for _, one := range l.asked.News {
		if one.ID != l.asked.CutOff {
			l.say(one)
		}
	}
	if launcher != nil && s.Role != "" && !s.Resumed {
		l.early.Store(true)
		go func() {
			first, stop := context.WithTimeout(ctx, firstTurnWait)
			defer stop()
			_ = launcher.FirstTurn(first)
			l.early.Store(false)
			l.again()
		}()
	}
	defer func() {
		if hub := l.conn(); hub != nil {
			hub.Close()
		}
	}()
	side := &hubSide{}
	if l.paths != nil {
		l.paths.start(ctx)
	} else if side, err = l.joinHub(ctx, options); err != nil {
		return err
	}
	agent.link = l
	close(agent.joined)
	leave := make(chan os.Signal, 1)
	signal.Notify(leave, syscall.SIGTERM)
	select {
	case err := <-ended:
		if l.paths != nil {
			l.paths.end()
		} else {
			side.end()
		}
		return err
	case <-leave:
		return l.giveBack(ctx)
	}
}

func (s Settings) titleOf(session string) string {
	return cmp.Or(s.Title, fmt.Sprintf("%s %.8s", filepath.Base(s.Dir), session))
}

func (l *link) signIn() (http.RoundTripper, []bus.DialOption, error) {
	if l.NativeLogin == nil {
		transport, options, err := l.Login(l.session)
		if err == nil {
			l.begin()
		}
		return transport, options, err
	}
	l.begin()
	login, err := l.NativeLogin(l.session, l.replaced())
	if err != nil {
		return nil, nil, err
	}
	l.paths = newPaths(l, login)
	return login.Transport, nil, nil
}

type hubSide struct {
	hub   *nats.Conn
	stop  context.CancelFunc
	views sync.WaitGroup
}

func (l *link) joinHub(ctx context.Context, options []bus.DialOption) (*hubSide, error) {
	ctx, stop := context.WithCancel(ctx)
	hub, err := bus.Dial(programName, l.NATSURLs, environment, append(options,
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithLogger(l.Log), bus.WithConnectionChanges(l.connection))...)
	if err != nil {
		stop()
		return nil, err
	}
	l.mu.Lock()
	l.hub = hub
	l.mu.Unlock()
	side := &hubSide{hub: hub, stop: stop}
	if _, err := hub.Subscribe(bus.DeliverSubject(l.session), l.mail.Receive); err != nil {
		side.end()
		return nil, err
	}
	go l.mail.Run(ctx)
	if l.Viewed {
		side.views.Go(func() { l.view(ctx, hub) })
	}
	go l.keepRegistered(ctx)
	return side, nil
}

func (l *link) view(ctx context.Context, conn *nats.Conn) {
	if err := acprelay.Serve(ctx, conn, l.session, l.dial, l.Log); ctx.Err() == nil {
		l.Log.Error("Dispatch cannot view the agent", "error", err)
	}
}

func (s *hubSide) end() {
	s.stop()
	s.views.Wait()
	s.hub.Close()
}

func (l *link) capabilities() []string {
	offered := slices.Clone(abilities)
	if l.Viewed {
		offered = append(offered, "acp")
	}
	if l.DispatchURL != "" && l.forks() {
		offered = append(offered, modeSideQuestion)
	}
	return offered
}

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

type link struct {
	Settings
	session  string
	hub      *nats.Conn
	http     *http.Client
	mail     *Mail
	sources  func() json.RawMessage
	put      func(Message, func(refused string))
	takeBack func(message string) bool
	forget   func(message string) bool
	withdraw func(message string) bool
	dial     func(context.Context) (io.ReadWriteCloser, error)
	forks    func() bool
	changed  chan struct{}
	isNew    bool

	paths  *paths
	native atomic.Pointer[nativeSide]
	early  atomic.Bool

	changing  sync.Mutex
	wanting   time.Time
	elsewhere time.Time
	mu        sync.Mutex
	asked     asked
	saying    map[string]bool
	trouble   error
}

func (l *link) connection(up bool, err error) {
	if !up {
		l.Log.Warn("the connection to the hub is down", "error", err)
		return
	}
	l.mail.Reconnected()
	l.again()
}

func (l *link) conn() *nats.Conn {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hub
}

func (l *link) again() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

func (l *link) keepRegistered(ctx context.Context) {
	var next <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.changed:
		case <-next:
		}
		if ctx.Err() != nil {
			l.again()
			return
		}
		wait := contracts.SessionHeartbeat
		if err := l.register(ctx); err != nil && ctx.Err() == nil {
			wait = 20*time.Second + rand.N(20*time.Second)
			l.Log.Warn("the session or its role is not registered", "error", err, "again_after", wait)
		}
		next = time.After(wait)
	}
}

type registration struct {
	listenerwire.SubscribeRequest
	TranscriptSources json.RawMessage `json:"transcript_sources"`
}

func (l *link) register(ctx context.Context) error {
	l.changing.Lock()
	defer l.changing.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	own := l.wants()
	if _, err := l.registerNow(ctx, nil); err != nil {
		if l.paths != nil && l.paths.moved(ctx, err) {
			return err
		}
		if l.cutOff(err) {
			return nil
		}
		return err
	}
	if err := l.keepRole(ctx, own); err != nil {
		return fmt.Errorf("the session's role: %w", err)
	}
	return nil
}

func (l *link) registerAsked(ctx context.Context, asking []string) (listenerwire.SubscribeResponse, error) {
	defer l.again()
	return l.registerNow(ctx, asking)
}

func (l *link) fault() string {
	if n := l.native.Load(); n != nil {
		return n.fault()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.trouble == nil {
		return ""
	}
	return l.trouble.Error()
}

func (l *link) registerNow(ctx context.Context, asking []string) (answer listenerwire.SubscribeResponse, err error) {
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.trouble = err
	}()
	hub := l.conn()
	if hub == nil || !hub.IsConnected() {
		return answer, errNotConnected
	}
	flushed, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	if err := hub.FlushWithContext(flushed); err != nil {
		return answer, err
	}
	err = l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/interests/subscribe", registration{TranscriptSources: l.sources(), SubscribeRequest: listenerwire.SubscribeRequest{
		SessionID: l.session, Dir: l.Dir, Title: l.Title, Topics: forms(l.wants().Topics), Capabilities: l.capabilities(),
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
	l.served()
	return answer, l.leave(ctx)
}

func refusedText(reason string) string {
	switch reason {
	case legionacp.ReasonPlanMode:
		return "it begins with /plan, and an agent of Legion does not go into plan mode. It does not go in when you send it again"
	case legionacp.ReasonProgramDied:
		return "the agent's program ended three times while it began to work on it, so it is not tried again. If you send it again, it counts as a new message"
	}
	return reason
}

func (l *link) refused(ctx context.Context, e listenerwire.Envelope, reason string) bool {
	text := "Your message " + e.EventID + " did not go into this session's conversation: " + refusedText(reason) + "."
	told, _ := l.tell(ctx, http.MethodPost, l.ListenerURL+"/v1/messages/send", listenerwire.SendRequest{
		TargetSession: e.SourceSession,
		MessageBody: listenerwire.MessageBody{
			Source: "agent", SourceSession: l.session, Message: text, InReplyTo: new(e.EventID), IdempotencyKey: "refused-" + l.session + "-" + e.EventID,
		},
	})
	return told
}

// reported tells Dispatch that the conversation has a person's post, or, with refused, why it never goes in. It answers
// false when ctx ends before Dispatch took it.
func (l *link) reported(ctx context.Context, errand Errand, refused string) bool {
	actor := map[string]string{"kind": "session", "id": l.session}
	if refused == "" || refused == "taken_back" {
		address := fmt.Sprintf("%s/api/v2/%s/deliveries/%d/state", l.DispatchURL, errand.Post, errand.Attempt)
		told, _ := l.tell(ctx, http.MethodPut, address, map[string]any{"actor": actor, "state": "saved"})
		return told
	}
	reply := map[string]any{"actor": actor, "attempt": errand.Attempt, "error": refusedText(refused)}
	if errand.Target != "" {
		reply["target"] = errand.Target
	}
	told, _ := l.tell(ctx, http.MethodPost, l.DispatchURL+"/api/v2/"+errand.Reply, reply)
	return told
}

// tell sends what a sender has to hear until the server took it or refused it for good. told is false when ctx ends
// before that.
func (l *link) tell(ctx context.Context, method, address string, body any) (told bool, refused *refusal) {
	for wait := time.Second; ; wait = min(2*wait, longestAsk) {
		_, err := l.fetch(ctx, method, address, body)
		switch {
		case err == nil:
			return true, nil
		case errors.As(err, &refused) && refused.final():
			l.Log.Warn("a sender was not told what became of a message", "address", address, "error", err)
			return true, refused
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(wait):
		}
	}
}

type refusal struct {
	status int
	body   string
}

func (r *refusal) Error() string { return fmt.Sprintf("status %d: %.500s", r.status, r.body) }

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
	if response.StatusCode/100 != 2 {
		return nil, &refusal{status: response.StatusCode, body: string(raw)}
	}
	return raw, nil
}
