package beside

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/nativeclient"
)

// signInOnce signs in the session of a conversation that the agent's program holds no more. The agent's next session
// gets the messages that wait for this one only if this one has signed in before, and an agent that ended in its first
// seconds never did. It takes no message and no role, which are for the next session.
func (s Settings) signInOnce(ctx context.Context) {
	ctx, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	s.Title, s.Viewed = s.titleOf(s.Conversation), false
	l := &link{
		Settings: s, session: s.Conversation, changed: make(chan struct{}, 1), forks: never, put: func(Message, func(string)) {},
		sources: func() json.RawMessage { return json.RawMessage(`{"kind":"none"}`) },
	}
	transport, options, err := l.signIn()
	if err == nil {
		own := l.wants()
		if own.Mail[l.session].List != nil {
			return
		}
		l.isNew = !own.Unread
		l.http = s.client(transport)
		l.mail = NewMail(MailConfig{Session: l.session, Put: l.put, Log: s.Log})
		for err = l.signsIn(ctx, options); err != nil && ctx.Err() == nil; err = l.signsIn(ctx, options) {
			s.Log.Warn("the session of a lost conversation does not sign in yet", "session", l.session, "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
	if err != nil {
		s.Log.Error("the session of a lost conversation did not sign in, and its messages can be missing", "session", l.session, "error", err)
		return
	}
	s.Log.Info("the session of a lost conversation signed in, and its messages wait for the next one", "session", l.session)
}

func (l *link) signsIn(ctx context.Context, options []bus.DialOption) error {
	p := l.paths
	if p == nil {
		return l.registerOnce(ctx, options)
	}
	token, err := p.login.Client.Token(ctx)
	if err == nil {
		err = p.take(token)
	}
	if err != nil {
		return err
	}
	switch pathOf(token) {
	case "":
		p.login.Client.Drop(token)
		return &nativeclient.PathUnknownError{Reason: token.PathProblem}
	case pathNative:
		return p.listOnce(ctx)
	}
	err = l.registerOnce(ctx, []bus.DialOption{bus.WithCredential(p.login.Credential())})
	if err != nil {
		p.moved(ctx, err)
	}
	return err
}

func (l *link) registerOnce(ctx context.Context, options []bus.DialOption) error {
	hub, err := bus.DialContext(ctx, programName, l.NATSURLs, environment, append(slices.Clone(options), bus.WithLogger(l.Log))...)
	if err != nil {
		return err
	}
	defer hub.Close()
	l.mu.Lock()
	l.hub = hub
	l.mu.Unlock()
	_, err = l.registerNow(ctx, nil)
	return err
}

func (p *paths) listOnce(ctx context.Context) error {
	p.mu.Lock()
	rights := p.rights
	p.mu.Unlock()
	n, err := p.openNative(func() {}, rights)
	if err != nil {
		return err
	}
	defer n.finish(stopWait, false, false)
	for {
		n.mu.Lock()
		saved := n.saved
		n.mu.Unlock()
		if n.l.wants().Mail[n.l.session].List != nil {
			return nil
		}
		select {
		case <-saved:
		case <-ctx.Done():
			return errors.Join(ctx.Err(), errors.New(n.fault()))
		}
	}
}

func (s Settings) client(transport http.RoundTripper) *http.Client {
	return &http.Client{Transport: transport, Timeout: callTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
