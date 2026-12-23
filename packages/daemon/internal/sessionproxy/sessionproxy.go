// Package sessionproxy carries one generation's Oh My Pi session database traffic to Cloud SQL
// with cloud credentials, so that no database password is ever written into a pod. The proxy
// signs in as the pod's own identity, or as a Google service account that the deployment names
// (Config.ImpersonateServiceAccount). The pod's own credentials impersonate that account, or, with
// Config.WriterAudience, a token that only the launcher reads does, once Google's security token
// service has exchanged it. Config.Admit can refuse a connection by the process that made it
// (Peer) before the proxy dials anything for it.
// The agent's client (Bun's SQL client over a unix socket) sends a plain Postgres startup packet
// with a user and a database and no password; this proxy dials Cloud SQL for every accepted
// connection with automatic IAM database authentication and copies bytes both ways.
//
// Nothing here reads the Postgres wire protocol, and nothing here belongs to it: with automatic
// IAM database authentication the login token travels in the connector's ephemeral-certificate
// exchange, not in the startup packet, which is why Google's own cloud-sql-proxy is likewise a
// plain bidirectional copy over the connector's net.Conn.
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

// Google's security token service exchanges a projected ServiceAccount token for a federated
// token. Two exchanges use it: the proxy's writer token (connectorOptions), and the pod's
// Workload Identity token in the launcher's pod-local metadata endpoint. STSTokenURL is the
// service's token endpoint. JWTTokenType is the subject token type that both exchanges name,
// because a projected ServiceAccount token is a JWT.
const (
	STSTokenURL  = "https://sts.googleapis.com/v1/token"
	JWTTokenType = "urn:ietf:params:oauth:token-type:jwt"
)

// Dialer is the upstream the proxy dials for each accepted connection: the Cloud SQL connector in
// a pod, a fake over a local listener in a test. Close releases the dialer's own background work,
// the connector's refreshed certificate cache above all.
type Dialer interface {
	Dial(ctx context.Context, instance string) (net.Conn, error)
	Close() error
}

// Config is one proxy's whole configuration. A proxy serves exactly one generation, so every field
// is fixed for that generation's lifetime.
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
}

// Signer is the identity a proxy's dialer signs in to Cloud SQL as, and the credential that signs
// it in: the Config fields ImpersonateServiceAccount, WriterAudience and WriterTokenFile, which
// Start has checked. It is comparable, so a test can compare what its dialer factory got.
type Signer struct {
	Account                         string
	WriterAudience, WriterTokenFile string
}

// Peer is the process at the other end of a connection to the proxy's socket, as the kernel
// recorded it when that process connected (SO_PEERCRED). PID is in the proxy's own PID
// namespace, and a connection made from any thread of a process names that process's pid. UID is
// the process's user id.
type Peer struct {
	PID, UID int
}

// Proxy is a started session database proxy: a bound socket, a dialer whose credential path has
// been proven once, and an accept loop that runs until Close and nothing else. The context Start
// was given bounds only the start; its owner decides when the proxy goes by calling Close. The
// proxy keeps every connection it is copying for, the client and its upstream, so that Close can
// end those still open once the drain is over rather than wait on whoever holds them.
type Proxy struct {
	instance string
	listener net.Listener
	dialer   Dialer
	admit    func(Peer) error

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

// Start binds the socket, builds the dialer, proves the credential path with one upstream
// connection and then serves. The order matters in both directions: the socket is bound before
// anything is dialed, so a start that loses the address to something else costs no credential
// work, and the proof dial happens before Start returns, so the launcher never starts an agent
// against a proxy that cannot reach the database.
//
// ctx bounds the start alone: a start whose ctx ends before the proof dial succeeds fails and
// leaves nothing bound. The proof dial is bounded besides by cfg.ProofTimeout, so a start against
// an instance that never answers fails within that bound however long ctx lives, with an error
// naming the instance and the bound that wraps the dial's own (context.DeadlineExceeded). Once
// Start returns, ctx no longer matters: the proxy serves until Close, so its owner can keep it
// serving after ctx ends, as the launcher does through a child's stop grace when the container is
// told to stop.
func Start(ctx context.Context, cfg Config) (*Proxy, error) {
	if !filepath.IsAbs(cfg.Socket) {
		return nil, fmt.Errorf("sessionproxy: Socket %q is not an absolute path", cfg.Socket)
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
	if cfg.ProofTimeout <= 0 {
		return nil, fmt.Errorf("sessionproxy: ProofTimeout %s is not positive", cfg.ProofTimeout)
	}
	if cfg.Drain < 0 {
		return nil, fmt.Errorf("sessionproxy: Drain %s is negative", cfg.Drain)
	}

	listener, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		return nil, fmt.Errorf("sessionproxy: listen on %s: %w", cfg.Socket, err)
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
	listener.(*net.UnixListener).SetUnlinkOnClose(false)

	p := &Proxy{
		instance: cfg.Instance,
		listener: listener,
		dialer:   dialer,
		admit:    cfg.Admit,
		cancel:   cancel,
		drain:    cfg.Drain,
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
	go p.accept(runCtx)
	return p, nil
}

// Close stops accepting, releases the dialer, lets established connections finish for up to Drain,
// then closes those still open, and returns once every connection has ended. It is the only way a
// started proxy ends. It cancels every per-connection dial at once, so it waits on a client no
// longer than Drain so long as each dial honours that cancellation, as the Cloud SQL connector's
// does: a holder that never hangs up, inside the generation or outside it, cannot keep it from
// returning; a dial that ignored its cancelled context would hold Close until it returned. A second
// call is a no-op that returns nil. Close leaves the socket's file where it was, for its owner to
// remove with the directory that holds it (Start says why).
func (p *Proxy) Close() error {
	first := false
	p.closeOnce.Do(func() {
		first = true
		p.connsMu.Lock()
		p.closing = true
		p.connsMu.Unlock()
		err := p.listener.Close()
		if dialerErr := p.dialer.Close(); err == nil {
			err = dialerErr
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
	if p.admit != nil && !p.admitted(client) {
		return
	}
	upstream, err := p.dialer.Dial(ctx, p.instance)
	if err != nil {
		_ = client.Close()
		p.logf("sessionproxy: could not dial %s for a connection: %v", p.instance, err)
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

func (p *Proxy) admitted(client net.Conn) bool {
	peer, err := readPeer(client)
	if err != nil {
		_ = client.Close()
		p.logf("sessionproxy: refused a connection to %s from a process whose pid could not be read: %v", p.instance, err)
		return false
	}
	if err := p.admit(peer); err != nil {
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
