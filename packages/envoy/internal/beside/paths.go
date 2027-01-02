package beside

import (
	"cmp"
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	causes "github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

const (
	pathLegacy = "legacy"
	pathNative = "native"

	firstPathWait = 30 * time.Second
)

// MailPaths are the paths of a session's mail that the program can run, as the broker names them.
var MailPaths = []string{pathLegacy, pathNative}

// NativeLogin is the session's login where the program can run each of MailPaths. Transport is the one at Envoy's
// listener and Dispatch. Credential makes the login of one connection to NATS.
type NativeLogin struct {
	Client     *cipherclient.Client
	Transport  http.RoundTripper
	Credential func() (nats.Option, natscred.Keeper)
}

type paths struct {
	l      *link
	login  NativeLogin
	option nats.Option
	keeper natscred.Keeper
	turn   chan struct{}

	on  string
	hub *hubSide

	asking sync.Mutex

	mu      sync.Mutex
	path    string
	rights  nativeclient.Rights
	session *nativeclient.Session
}

func newPaths(l *link, login NativeLogin) *paths {
	p := &paths{l: l, login: login, turn: make(chan struct{}, 1)}
	p.option, p.keeper = login.Credential()
	return p
}

func (p *paths) start(ctx context.Context) {
	go p.keepToken(ctx)
	first := time.NewTimer(firstPathWait)
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case <-p.turn:
	case <-first.C:
	}
	failed := p.follow(ctx)
	go func() {
		for {
			var again <-chan time.Time
			if failed != nil {
				p.l.Log.Error("the agent's mail does not come yet", "error", failed, "again_after", cipherclient.PathAskEvery)
				again = time.After(cipherclient.PathAskEvery)
			}
			select {
			case <-ctx.Done():
				return
			case <-p.turn:
			case <-again:
			}
			failed = p.follow(ctx)
		}
	}()
}

func (p *paths) keepToken(ctx context.Context) {
	for {
		err := p.login.Client.Run(ctx, func(_ context.Context, token *cipherclient.Token) error {
			if err := p.take(token); err != nil {
				p.l.Log.Error("the session's login does not say what it may see on the native path", "error", err)
			}
			return nil
		})
		if ctx.Err() != nil {
			return
		}
		p.l.Log.Error("the session's login is refused", "error", err, "again_after", cipherclient.PathAskEvery)
		select {
		case <-ctx.Done():
			return
		case <-time.After(cipherclient.PathAskEvery):
		}
	}
}

func pathOf(token *cipherclient.Token) string {
	if token.Path == "" && token.PathProblem == "" {
		return pathLegacy
	}
	return token.Path
}

func (p *paths) take(token *cipherclient.Token) error {
	path, rights := pathOf(token), nativeclient.Rights{}
	if path == pathNative {
		authority, err := token.Authority()
		if err == nil {
			rights, err = nativeclient.NewRights(p.l.session, authority, p.option)
		}
		if err != nil {
			return err
		}
		if place := token.PathPlace; place != nil {
			rights.PathChange = new(uint64(*place))
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if path != "" {
		p.path, p.rights = path, rights
	}
	if path == pathNative && p.session != nil {
		p.session.SetRights(rights)
	}
	select {
	case p.turn <- struct{}{}:
	default:
	}
	return nil
}

func (p *paths) askAgain(ctx context.Context) error {
	p.asking.Lock()
	defer p.asking.Unlock()
	ctx, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	held, err := p.login.Client.Token(ctx)
	if err != nil {
		return err
	}
	p.login.Client.Drop(held)
	token, err := p.login.Client.Token(ctx)
	if err != nil {
		return err
	}
	return p.take(token)
}

func (p *paths) moved(ctx context.Context, why error) bool {
	said, is := pathRefusal(why)
	if !is {
		return false
	}
	if err := p.askAgain(ctx); err != nil {
		p.l.Log.Error("nobody can say where the session's mail is", "error", err)
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.path != pathLegacy && (p.path != "" || said.Reason != causes.NotRequested.String())
}

func (p *paths) holds(rights nativeclient.Rights) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return rights.Context == p.rights.Context && rights.Authority == p.rights.Authority
}

func (p *paths) serve(session *nativeclient.Session) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session = session; session != nil && p.path == pathNative {
		session.SetRights(p.rights)
	}
}

func (p *paths) follow(ctx context.Context) error {
	p.l.changing.Lock()
	defer p.l.changing.Unlock()
	p.mu.Lock()
	path, rights := cmp.Or(p.path, p.on, pathLegacy), p.rights
	p.mu.Unlock()
	if ctx.Err() != nil || path == p.on {
		return nil
	}
	if n := p.l.native.Swap(nil); n != nil {
		n.leave()
	}
	if p.hub != nil {
		p.hub.end()
		p.hub, p.l.wanting, p.l.elsewhere = nil, time.Time{}, time.Time{}
	}
	p.on = ""
	p.l.Log.Info("the session's mail comes this way", "path", path)
	if path == pathNative {
		n, err := p.joinNative(ctx, rights)
		if err != nil {
			return err
		}
		p.l.native.Store(n)
	} else {
		if err := p.l.takeChangesBack(); err != nil {
			return err
		}
		hub, err := p.l.joinHub(ctx, []bus.DialOption{bus.WithCredential(p.login.Credential())})
		if err != nil {
			return err
		}
		p.hub = hub
	}
	p.on, p.l.isNew = path, false
	return nil
}

func (p *paths) end() {
	p.l.changing.Lock()
	defer p.l.changing.Unlock()
	if n := p.l.native.Load(); n != nil {
		n.end()
	}
	if p.hub != nil {
		p.hub.end()
	}
}
