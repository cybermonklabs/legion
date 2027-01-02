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
	Staged                    bool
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
	staged     bool
	runCtx     context.Context
	mu         sync.Mutex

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
		instance: cfg.Instance,
		listener: listener,
		dialer:   dialer,
		admit:    cfg.Admit,
		cancel:   cancel,
		drain:    cfg.Drain,
		staged:   cfg.Staged,
		runCtx:   runCtx,
		conns:    make(map[net.Conn]net.Conn),
		log:      cfg.Log,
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
	go p.accept(runCtx, listener, cfg.Staged)
	return p, nil
}

// Relocate activates a staged proxy at the generation's final socket without another upstream proof.
func (p *Proxy) Relocate(path string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.connsMu.Lock()
	closing := p.closing
	p.connsMu.Unlock()
	if closing {
		return errors.New("sessionproxy: a closing proxy cannot be relocated")
	}
	if !p.staged {
		return errors.New("sessionproxy: only a staged proxy can be relocated")
	}
	if !filepath.IsAbs(path) || path == p.listener.Addr().String() {
		return fmt.Errorf("sessionproxy: relocation requires a different absolute socket path, got %q", path)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("sessionproxy: activate %s: %w", path, err)
	}
	listener.SetUnlinkOnClose(false)
	_ = p.listener.Close()
	p.listener = listener
	p.staged = false
	p.inFlight.Add(1)
	go p.accept(p.runCtx, listener, false)
	return nil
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
		p.mu.Lock()
		p.staged = false
		err := p.listener.Close()
		p.mu.Unlock()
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

func (p *Proxy) accept(ctx context.Context, listener net.Listener, staged bool) {
	defer p.inFlight.Done()
	for {
		client, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				p.logf("sessionproxy: stopped accepting connections for %s: %v", p.instance, err)
			}
			return
		}
		p.inFlight.Add(1)
		go func() {
			defer p.inFlight.Done()
			p.serve(ctx, client, staged)
		}()
	}
}

func (p *Proxy) serve(ctx context.Context, client net.Conn, staged bool) {
	if (staged || p.admit != nil) && !p.admitted(client, staged) {
		return
	}
	var upstream net.Conn
	var err error
	if p.connectRDS == nil {
		upstream, err = p.dialer.Dial(ctx, p.instance)
	} else {
		upstream, err = p.connectRDS(ctx, client)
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
	if !p.track(client, upstream) {
		return
	}
	defer p.untrack(client)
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

func (p *Proxy) admitted(client net.Conn, staged bool) bool {
	peer, err := readPeer(client)
	if err != nil {
		_ = client.Close()
		p.logf("sessionproxy: refused a connection to %s from a process whose pid could not be read: %v", p.instance, err)
		return false
	}
	if staged {
		if peer.PID == os.Getpid() {
			return true
		}
		err = errors.New("only the launcher can use a staged session proxy")
	} else {
		err = p.admit(peer)
	}
	if err != nil {
		command := peerCommand(peer.PID)
		_ = client.Close()
		p.logf("sessionproxy: refused a connection to %s from pid %d (%s): %v", p.instance, peer.PID, command, err)
		return false
	}
	return true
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

func (c connectorDialer) Dial(ctx context.Context, instance string) (net.Conn, error) {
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
