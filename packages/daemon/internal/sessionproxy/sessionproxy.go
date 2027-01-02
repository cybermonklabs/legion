package sessionproxy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/cloudsqlconn"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google/externalaccount"
	"google.golang.org/api/impersonate"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const (
	STSTokenURL  = "https://sts.googleapis.com/v1/token"
	JWTTokenType = "urn:ietf:params:oauth:token-type:jwt"
)

type Dialer interface {
	Dial(ctx context.Context, instance string) (net.Conn, error)
	Close() error
}

type Config struct {
	Socket                    string
	Instance                  string
	ImpersonateServiceAccount string
	WriterAudience            string
	WriterTokenFile           string
	NewDialer                 func(ctx context.Context, signer Signer) (Dialer, error)
	StartCurl                 procgroup.Starter
	ProofTimeout              time.Duration
	Drain                     time.Duration
	Log                       io.Writer
	Admit                     func(Peer) error
	RDS                       ompsessions.Database
	// Generation, when set, bounds the writer connections: every connection but those from the
	// proxy's own process, the launcher, whose connections live until Close. Once it ends, no
	// writer dial starts, a writer dial in flight is cancelled and its client closed, and a dialed
	// writer connection that is not yet forwarding is closed before its first byte. A writer
	// connection already forwarding drains until Close. Start's proof dial is not a writer one.
	Generation *Generation
	// OnStep, when set, is told of each Step a connection reaches, on that connection's own
	// goroutine and with no lock held, before the proxy goes on.
	OnStep func(Step, Peer)

	// selfPID is the proxy's own process, whose connections no Generation bounds: os.Getpid()
	// where 0.
	selfPID int
}

type Signer struct {
	Account                         string
	WriterAudience, WriterTokenFile string
}

type Peer struct {
	PID, UID int
}

type Proxy struct {
	instance   string
	listener   net.Listener
	dialer     Dialer
	connectRDS func(context.Context, net.Conn) (net.Conn, error)
	admit      func(Peer) error

	generation *Generation
	self       int
	onStep     func(Step, Peer)

	cancel   context.CancelFunc
	inFlight sync.WaitGroup
	drain    time.Duration

	connsMu sync.Mutex
	closing bool
	conns   map[net.Conn]net.Conn

	closeOnce sync.Once
	closeErr  error

	logMu sync.Mutex
	log   io.Writer
}

func Start(ctx context.Context, cfg Config) (*Proxy, error) {
	if !filepath.IsAbs(cfg.Socket) {
		return nil, fmt.Errorf("sessionproxy: Socket %q is not an absolute path", cfg.Socket)
	}
	if cfg.RDS != (ompsessions.Database{}) {
		return startRDSWithLogin(ctx, cfg)
	}
	if !ompsessions.ValidInstance(cfg.Instance) {
		return nil, fmt.Errorf("sessionproxy: Instance %q is not the Cloud SQL instance's connection name, project:region:instance, or domain:project:region:instance for a domain-scoped project", cfg.Instance)
	}
	if cfg.ImpersonateServiceAccount != "" {
		if _, ok := ompsessions.ServiceAccountLogin(cfg.ImpersonateServiceAccount); !ok {
			return nil, fmt.Errorf("sessionproxy: ImpersonateServiceAccount %q is not a Google service account's email", cfg.ImpersonateServiceAccount)
		}
	}
	switch {
	case cfg.WriterAudience != "" && cfg.WriterTokenFile == "":
		return nil, errors.New("sessionproxy: WriterAudience needs WriterTokenFile, the file of the token it is the audience of")
	case cfg.WriterTokenFile != "" && cfg.WriterAudience == "":
		return nil, errors.New("sessionproxy: WriterTokenFile needs WriterAudience, the audience of the token it holds")
	case cfg.WriterAudience != "" && cfg.ImpersonateServiceAccount == "":
		return nil, errors.New("sessionproxy: WriterAudience and WriterTokenFile need ImpersonateServiceAccount: the writer token signs in only by impersonating that service account")
	case cfg.WriterAudience != "" && !ompsessions.ValidWriterAudience(cfg.WriterAudience):
		return nil, fmt.Errorf("sessionproxy: WriterAudience %q is not a workload identity provider's full resource name, %s",
			cfg.WriterAudience, ompsessions.WriterAudienceForm)
	case cfg.WriterTokenFile != "" && !filepath.IsAbs(cfg.WriterTokenFile):
		return nil, fmt.Errorf("sessionproxy: WriterTokenFile %q is not an absolute path", cfg.WriterTokenFile)
	}
	listener, err := listenSocket(cfg)
	if err != nil {
		return nil, err
	}

	newDialer := cfg.NewDialer
	if newDialer == nil {
		newDialer = func(ctx context.Context, signer Signer) (Dialer, error) {
			return newConnectorDialer(ctx, signer, cfg.StartCurl)
		}
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	dialer, err := newDialer(runCtx, Signer{
		Account: cfg.ImpersonateServiceAccount, WriterAudience: cfg.WriterAudience, WriterTokenFile: cfg.WriterTokenFile,
	})
	if err != nil {
		cancel()
		_ = listener.Close()
		return nil, fmt.Errorf("sessionproxy: build the dialer for %s: %w", cfg.Instance, err)
	}
	proofCtx, cancelProof := context.WithTimeout(ctx, cfg.ProofTimeout)
	proof, err := dialer.Dial(proofCtx, cfg.Instance)
	timedOut := errors.Is(proofCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancelProof()
	if err != nil {
		cancel()
		_ = listener.Close()
		_ = dialer.Close()
		if timedOut {
			return nil, fmt.Errorf("sessionproxy: dial %s: no answer within %s: %w", cfg.Instance, cfg.ProofTimeout, err)
		}
		return nil, fmt.Errorf("sessionproxy: dial %s: %w", cfg.Instance, err)
	}
	_ = proof.Close()
	listener.SetUnlinkOnClose(false)

	p := &Proxy{
		instance:   cfg.Instance,
		listener:   listener,
		dialer:     dialer,
		admit:      cfg.Admit,
		generation: cfg.Generation,
		self:       cmp.Or(cfg.selfPID, os.Getpid()),
		onStep:     cfg.OnStep,
		cancel:     cancel,
		drain:      cfg.Drain,
		conns:      make(map[net.Conn]net.Conn),
		log:        cfg.Log,
	}
	switch {
	case cfg.WriterAudience != "":
		p.logf("sessionproxy: serving %s on %s as %s with the launcher's writer token", cfg.Instance, cfg.Socket, cfg.ImpersonateServiceAccount)
	case cfg.ImpersonateServiceAccount != "":
		p.logf("sessionproxy: serving %s on %s as %s", cfg.Instance, cfg.Socket, cfg.ImpersonateServiceAccount)
	default:
		p.logf("sessionproxy: serving %s on %s", cfg.Instance, cfg.Socket)
	}
	p.inFlight.Add(1)
	go p.accept(runCtx)
	return p, nil
}

func listenSocket(cfg Config) (*net.UnixListener, error) {
	if cfg.ProofTimeout <= 0 {
		return nil, fmt.Errorf("sessionproxy: ProofTimeout %s is not positive", cfg.ProofTimeout)
	}
	if cfg.Drain < 0 {
		return nil, fmt.Errorf("sessionproxy: Drain %s is negative", cfg.Drain)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.Socket, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("sessionproxy: listen on %s: %w", cfg.Socket, err)
	}
	return listener, nil
}

func (p *Proxy) Close() error {
	first := false
	p.closeOnce.Do(func() {
		first = true
		p.connsMu.Lock()
		p.closing = true
		p.connsMu.Unlock()
		err := p.listener.Close()
		if p.dialer != nil {
			if dialerErr := p.dialer.Close(); err == nil {
				err = dialerErr
			}
		}
		p.cancel()

		drained := make(chan struct{})
		go func() {
			p.inFlight.Wait()
			close(drained)
		}()
		timer := time.NewTimer(p.drain)
		defer timer.Stop()
		select {
		case <-drained:
		case <-timer.C:
			if n := p.closeConns(); n > 0 {
				p.logf("sessionproxy: closed %d connections to %s still open after %s", n, p.instance, p.drain)
			}
			<-drained
		}
		p.closeErr = err
	})
	if !first {
		return nil
	}
	return p.closeErr
}

func (p *Proxy) closeConns() int {
	p.connsMu.Lock()
	defer p.connsMu.Unlock()
	for client, upstream := range p.conns {
		_ = client.Close()
		_ = upstream.Close()
	}
	return len(p.conns)
}

func (p *Proxy) track(client, upstream net.Conn) bool {
	p.connsMu.Lock()
	defer p.connsMu.Unlock()
	if p.closing {
		_ = client.Close()
		_ = upstream.Close()
		return false
	}
	p.conns[client] = upstream
	return true
}

func (p *Proxy) untrack(client net.Conn) {
	p.connsMu.Lock()
	defer p.connsMu.Unlock()
	delete(p.conns, client)
}

func (p *Proxy) accept(ctx context.Context) {
	defer p.inFlight.Done()
	for {
		client, err := p.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				p.logf("sessionproxy: stopped accepting connections for %s: %v", p.instance, err)
			}
			return
		}
		p.inFlight.Add(1)
		go func() {
			defer p.inFlight.Done()
			p.serve(ctx, client)
		}()
	}
}

func (p *Proxy) serve(ctx context.Context, client net.Conn) {
	peer, writer, ok := p.admitted(client)
	if !ok {
		return
	}
	p.step(StepAdmitted, peer)
	var dial *reservation
	if writer {
		if dial = p.generation.beginDial(ctx, client); dial == nil {
			_ = client.Close()
			p.ended(StepEndedBeforeDial, peer, nil)
			return
		}
		defer dial.cancel()
		ctx = dial.ctx
	}
	var upstream net.Conn
	var err error
	if p.connectRDS == nil {
		upstream, err = p.dialer.Dial(ctx, p.instance)
	} else {
		upstream, err = p.connectRDS(ctx, client)
	}
	if dial != nil && p.generation.endDial(dial) {
		_ = client.Close()
		if err == nil && upstream != nil {
			_ = upstream.Close()
		}
		p.ended(StepEndedInDial, peer, err)
		return
	}
	if err != nil {
		_ = client.Close()
		p.logf("sessionproxy: could not dial %s for a connection: %v", p.instance, err)
		return
	}
	if upstream == nil {
		_ = client.Close()
		return
	}
	p.step(StepDialed, peer)
	tracked, ended := p.beginForward(dial, client, upstream)
	if ended {
		p.ended(StepEndedBeforeForward, peer, nil)
	}
	if !tracked {
		return
	}
	defer p.untrack(client)
	p.step(StepForwarding, peer)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = client.Close()
			_ = upstream.Close()
		})
	}
	var copies sync.WaitGroup
	copies.Add(1)
	go func() {
		defer copies.Done()
		defer stop()
		_, _ = io.Copy(upstream, client)
	}()
	_, _ = io.Copy(client, upstream)
	stop()
	copies.Wait()
}

// beginForward commits a dialed connection to forwarding: it moves both ends to the set Close
// drains, unless the proxy is closing or, for a writer connection, its generation ended after the
// dial, and then it closes both ends and reports ended. A writer connection commits under its
// generation's lock, so End either finds it forwarding, to drain, or keeps it from any copy.
func (p *Proxy) beginForward(dial *reservation, client, upstream net.Conn) (tracked, ended bool) {
	if dial == nil {
		return p.track(client, upstream), false
	}
	g := p.generation
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended {
		_ = client.Close()
		_ = upstream.Close()
		return false, true
	}
	return p.track(client, upstream), false
}

// admitted reads and admits the process that connected, and says whether its connection is a
// writer one, which the generation bounds. A connection whose process cannot be read is refused
// where Admit is set, and is a writer one where it is not.
func (p *Proxy) admitted(client net.Conn) (peer Peer, writer, ok bool) {
	if p.admit == nil && p.generation == nil {
		return Peer{}, false, true
	}
	peer, err := readPeer(client)
	switch {
	case err != nil && p.admit == nil:
		return Peer{}, true, true
	case err != nil:
		_ = client.Close()
		p.logf("sessionproxy: refused a connection to %s from a process whose pid could not be read: %v", p.instance, err)
		return Peer{}, false, false
	}
	if p.admit != nil {
		if err := p.admit(peer); err != nil {
			command := peerCommand(peer.PID)
			_ = client.Close()
			p.logf("sessionproxy: refused a connection to %s from pid %d (%s): %v", p.instance, peer.PID, command, err)
			return peer, false, false
		}
	}
	return peer, p.generation != nil && peer.PID != p.self, true
}

func (p *Proxy) step(step Step, peer Peer) {
	if p.onStep != nil {
		p.onStep(step, peer)
	}
}

// ended logs why a writer connection's generation stopped it, then reports that step.
func (p *Proxy) ended(step Step, peer Peer, dialErr error) {
	switch {
	case step == StepEndedBeforeDial:
		p.logf("sessionproxy: refused a connection to %s from pid %d: its generation ended before its dial", p.instance, peer.PID)
	case step == StepEndedInDial && dialErr != nil:
		p.logf("sessionproxy: closed a connection to %s from pid %d: its generation ended during its dial, which returned: %v", p.instance, peer.PID, dialErr)
	case step == StepEndedInDial:
		p.logf("sessionproxy: closed a connection to %s from pid %d and the connection its dial returned: its generation ended during that dial", p.instance, peer.PID)
	case step == StepEndedBeforeForward:
		p.logf("sessionproxy: closed a connection to %s from pid %d and its dialed connection: its generation ended before forwarding began", p.instance, peer.PID)
	}
	p.step(step, peer)
}

// Step is a point a connection reaches on its way through the proxy, which Config.OnStep is told of.
type Step string

const (
	// StepAdmitted: Admit, where set, accepted the connection, and its dial is not yet committed.
	StepAdmitted Step = "admitted"
	// StepDialed: the connection's dial returned a connection, and forwarding is not yet committed.
	StepDialed Step = "dialed"
	// StepForwarding: both ends are in the set Close drains, and no byte has been copied yet.
	StepForwarding Step = "forwarding"
	// StepEndedBeforeDial: the writer connection's generation had ended, so no dial started for it.
	StepEndedBeforeDial Step = "ended-before-dial"
	// StepEndedInDial: the generation ended during the writer connection's dial, End cancelled that
	// dial, and the proxy closed the client and any connection the dial still returned.
	StepEndedInDial Step = "ended-in-dial"
	// StepEndedBeforeForward: the generation ended after the writer connection's dial returned and
	// before forwarding was committed, and the proxy closed both ends without a copy.
	StepEndedBeforeForward Step = "ended-before-forward"
)

// Generation is the lifetime of one launcher generation's writer connections. The launcher makes it
// with NewGeneration before it starts the generation's proxy, and ends it once the generation stops,
// is replaced, is abandoned during its start or exits, before it closes the proxy.
type Generation struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	ended   bool
	dialing map[*reservation]struct{}
}

// reservation is one writer connection's dial, from its commit until the dial returns.
type reservation struct {
	ctx       context.Context
	cancel    context.CancelFunc
	client    net.Conn
	cancelled bool
}

func NewGeneration() *Generation {
	ctx, cancel := context.WithCancel(context.Background())
	return &Generation{ctx: ctx, cancel: cancel, dialing: make(map[*reservation]struct{})}
}

// Context is done once the generation ends. An admission that waits for the generation's agent
// waits on it as well.
func (g *Generation) Context() context.Context { return g.ctx }

// End retires the generation. No writer dial starts after it. It cancels each writer dial in
// flight and closes that dial's client, and a writer connection whose dial has returned is closed
// before its first byte unless it is already forwarding. A writer connection already forwarding
// drains until the proxy's Close. A second End does nothing.
func (g *Generation) End() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended {
		return
	}
	g.ended = true
	g.cancel()
	for dial := range g.dialing {
		dial.cancelled = true
		dial.cancel()
		_ = dial.client.Close()
	}
	clear(g.dialing)
}

// beginDial commits a writer connection's dial, or returns nil once the generation has ended. The
// dial's context is ctx's child, which End cancels while the dial is in flight.
func (g *Generation) beginDial(ctx context.Context, client net.Conn) *reservation {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended {
		return nil
	}
	dial := &reservation{client: client}
	dial.ctx, dial.cancel = context.WithCancel(ctx)
	g.dialing[dial] = struct{}{}
	return dial
}

// endDial takes back a dial that returned, and says whether End cancelled it first.
func (g *Generation) endDial(dial *reservation) (cancelled bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.dialing, dial)
	return dial.cancelled
}

func peerCommand(pid int) string {
	comm, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	if err != nil {
		return "?"
	}
	return fmt.Sprintf("%q", strings.TrimSuffix(string(comm), "\n"))
}

func (p *Proxy) logf(format string, args ...any) {
	if p.log == nil {
		return
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	_, _ = fmt.Fprintf(p.log, format+"\n", args...)
}

type connectorDialer struct {
	dialer *cloudsqlconn.Dialer
}

// Dial opens no socket for a context that is already done: a writer dial that its generation's End
// cancelled before the connector began returns at once.
func (c connectorDialer) Dial(ctx context.Context, instance string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.dialer.Dial(ctx, instance)
}

func (c connectorDialer) Close() error { return c.dialer.Close() }

func newConnectorDialer(ctx context.Context, signer Signer, startCurl procgroup.Starter) (Dialer, error) {
	opts, err := connectorOptions(ctx, signer, googleEndpoints{}, startCurl)
	if err != nil {
		return nil, err
	}
	dialer, err := cloudsqlconn.NewDialer(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return connectorDialer{dialer: dialer}, nil
}

const (
	sqlAdminScope      = "https://www.googleapis.com/auth/sqlservice.admin"
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	sqlLoginScope      = "https://www.googleapis.com/auth/sqlservice.login"
)

const writerTokenEarlyRefresh = 5 * time.Minute

const writerCallTimeout = 30 * time.Second

type googleEndpoints struct {
	iam         http.RoundTripper
	stsURL      string
	tlsTimeouts tlstimeout.Recorder
}

func connectorOptions(ctx context.Context, signer Signer, google googleEndpoints, startCurl procgroup.Starter) ([]cloudsqlconn.Option, error) {
	opts := make([]cloudsqlconn.Option, 0, 4)
	opts = append(opts,
		cloudsqlconn.WithIAMAuthN(),
		cloudsqlconn.WithDefaultDialOptions(cloudsqlconn.WithPrivateIP()),
		cloudsqlconn.WithBuiltInMetrics(false),
	)
	account := signer.Account
	if account == "" {
		return opts, nil
	}
	var iam []option.ClientOption
	switch {
	case signer.WriterAudience != "":
		tlsTimeouts := google.tlsTimeouts
		tlsTimeouts.Client, tlsTimeouts.Start = "legion", startCurl
		if tlsTimeouts.Stderr == nil {
			tlsTimeouts.Stderr = os.Stderr
		}
		exchange := context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: writerCallTimeout, Transport: tlstimeout.Transport(http.DefaultTransport, &tlsTimeouts)})
		federated, err := externalaccount.NewTokenSource(exchange, externalaccount.Config{
			Audience:         signer.WriterAudience,
			SubjectTokenType: JWTTokenType,
			TokenURL:         cmp.Or(google.stsURL, STSTokenURL),
			Scopes:           []string{cloudPlatformScope},
			CredentialSource: &externalaccount.CredentialSource{File: signer.WriterTokenFile},
		})
		if err != nil {
			return nil, fmt.Errorf("exchange the writer token to impersonate %s: %w", account, err)
		}
		iam = []option.ClientOption{option.WithHTTPClient(&http.Client{Timeout: writerCallTimeout, Transport: &oauth2.Transport{
			Source: oauth2.ReuseTokenSourceWithExpiry(nil, federated, writerTokenEarlyRefresh),
			Base:   tlstimeout.Transport(google.iam, &tlsTimeouts),
		}})}
	case google.iam != nil:
		iam = []option.ClientOption{option.WithHTTPClient(&http.Client{Transport: google.iam})}
	}
	api, err := impersonate.CredentialsTokenSource(ctx, impersonate.CredentialsConfig{
		TargetPrincipal: account,
		Scopes:          []string{sqlAdminScope, cloudPlatformScope},
	}, iam...)
	if err != nil {
		return nil, fmt.Errorf("impersonate %s for the Admin API: %w", account, err)
	}
	login, err := impersonate.CredentialsTokenSource(ctx, impersonate.CredentialsConfig{
		TargetPrincipal: account,
		Scopes:          []string{sqlLoginScope},
	}, iam...)
	if err != nil {
		return nil, fmt.Errorf("impersonate %s for the database login: %w", account, err)
	}
	return append(opts, cloudsqlconn.WithIAMAuthNTokenSources(api, login)), nil
}
