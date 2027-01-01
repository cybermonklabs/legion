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
	"path/filepath"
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

var abilities = []string{"aside", "steer"}

// Settings is what the program knows before it joins the agent. StateDir keeps what must outlive the program, and
// an empty one keeps nothing. Login is the session's login at Envoy's listener and Dispatch, and at the hub.
type Settings struct {
	Socket      string
	ListenerURL string
	NATSURLs    []string
	DispatchURL string
	Title       string
	Dir         string
	StateDir    string
	Version     string
	Login       func(session string) (http.RoundTripper, []bus.DialOption, error)
	Log         *slog.Logger
}

// Run joins the agent and carries its messages until the agent's session or ctx ends.
func Run(ctx context.Context, s Settings) error {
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
	session, err := conversation.Session(ctx)
	if err != nil {
		return <-ended
	}
	transport, options, err := s.Login(session)
	if err != nil {
		return err
	}
	l := &link{
		Settings: s, session: session, sources: conversation.Sources, instance: id.New(), changed: make(chan struct{}, 1),
		http: &http.Client{Transport: transport, Timeout: callTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	l.mail = NewMail(MailConfig{
		Session: session, Names: s.namesFile(session), Put: conversation.Put, Log: s.Log,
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
	go l.mail.Run(ctx)
	go l.keepRegistered(ctx)
	return <-ended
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
	instance string
	hub      *nats.Conn
	http     *http.Client
	mail     *Mail
	sources  func() json.RawMessage
	changed  chan struct{}
}

func (l *link) connection(up bool, err error) {
	if !up {
		l.Log.Warn("the connection to the hub is down", "error", err)
		return
	}
	l.mail.Reconnected()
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
		wait := contracts.SessionHeartbeat
		if err := l.register(ctx); err != nil {
			wait = 20*time.Second + rand.N(20*time.Second)
			l.Log.Warn("the session is not registered", "error", err, "again_after", wait)
		}
		next = time.After(wait)
	}
}

type registration struct {
	listenerwire.SubscribeRequest
	TranscriptSources json.RawMessage `json:"transcript_sources"`
}

func (l *link) register(ctx context.Context) error {
	flushed, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	if err := l.hub.FlushWithContext(flushed); err != nil {
		return err
	}
	var answer listenerwire.SubscribeResponse
	err := l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/interests/subscribe", registration{TranscriptSources: l.sources(), SubscribeRequest: listenerwire.SubscribeRequest{
		SessionID: l.session, Dir: l.Dir, Title: l.Title, Topics: []string{}, Capabilities: abilities,
		SelfSubscribed: true, Plugin: programName, PluginVersion: l.Version, ClientInstanceID: l.instance, Delivery: l.mail.Registration(),
	}}, &answer)
	if err != nil {
		return err
	}
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		return errors.New("the listener gives the session no consumer")
	}
	l.mail.Registered(answer.Delivery, answer.Topics)
	return nil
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

type refusal struct {
	status int
	body   string
}

func (r *refusal) Error() string { return fmt.Sprintf("status %d: %s", r.status, r.body) }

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
		return nil, &refusal{status: response.StatusCode, body: string(raw[:min(len(raw), 500)])}
	}
	return raw, nil
}
