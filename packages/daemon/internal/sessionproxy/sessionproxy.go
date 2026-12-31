package sessionproxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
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
		if cfg.Admit == nil {
			return nil, errRDSAdmission
		}
		login, err := ompsessions.NewRDSLogin(ctx, cfg.RDS)
		if err != nil {
			return nil, err
		}
		return startRDS(ctx, cfg, login.Connect)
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

var errRDSAdmission = errors.New("sessionproxy: RDS IAM requires a Unix peer admission check")

type rdsSocket struct {
	database ompsessions.Database
	bound    time.Duration
	connect  func(context.Context, map[string]string) (*pgconn.PgConn, error)
	cancels  sync.Map
}

type rdsCancel struct {
	pid uint32
	key string
}

type rdsConn struct {
	net.Conn
	release func()
}

func (c *rdsConn) Close() error {
	c.release()
	return c.Conn.Close()
}

func startRDS(ctx context.Context, cfg Config, connect func(context.Context, map[string]string) (*pgconn.PgConn, error)) (*Proxy, error) {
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
	proofCtx, cancelProof := context.WithTimeout(ctx, cfg.ProofTimeout)
	proof, err := connect(proofCtx, nil)
	if err != nil {
		cancelProof()
		_ = listener.Close()
		return nil, fmt.Errorf("sessionproxy: prove RDS IAM login: %w", err)
	}
	_ = proof.Close(proofCtx)
	cancelProof()
	listener.SetUnlinkOnClose(false)

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	rds := &rdsSocket{database: cfg.RDS, bound: cfg.ProofTimeout, connect: connect}
	p := &Proxy{
		instance: cfg.RDS.Host, listener: listener, connectRDS: rds.open,
		admit: cfg.Admit, cancel: cancel, drain: cfg.Drain, log: cfg.Log,
		conns: make(map[net.Conn]net.Conn),
	}
	p.logf("sessionproxy: serving RDS IAM for %s on %s", p.instance, cfg.Socket)
	p.inFlight.Add(1)
	go p.accept(runCtx)
	return p, nil
}

func (s *rdsSocket) open(ctx context.Context, client net.Conn) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, s.bound)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = client.SetDeadline(time.Now()) })
	defer stop()

	message, err := readRDSStartup(client)
	if err != nil {
		return nil, err
	}
	switch request := message.(type) {
	case *pgproto3.CancelRequest:
		if upstream, ok := s.cancels.Load(rdsCancel{request.ProcessID, string(request.SecretKey)}); ok {
			return nil, upstream.(*pgconn.PgConn).CancelRequest(ctx)
		}
		return nil, nil
	case *pgproto3.StartupMessage:
		if request.ProtocolVersion != pgproto3.ProtocolVersion30 ||
			request.Parameters["user"] != s.database.User || request.Parameters["database"] != s.database.Name {
			return nil, errors.New("RDS IAM startup must name the configured database and user using PostgreSQL protocol 3.0")
		}
		delete(request.Parameters, "user")
		delete(request.Parameters, "database")
		return s.authenticate(ctx, client, request.Parameters, stop)
	default:
		return nil, errors.New("RDS IAM needs a PostgreSQL startup message on the local socket")
	}
}

func readRDSStartup(client net.Conn) (pgproto3.FrontendMessage, error) {
	var header [4]byte
	if _, err := io.ReadFull(client, header[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length < 8 || length > 10004 {
		return nil, errors.New("invalid PostgreSQL startup message length")
	}
	// The relay reads the socket directly after startup. Keep pgproto3 from buffering later messages.
	packet := io.MultiReader(bytes.NewReader(header[:]), io.LimitReader(client, int64(length)-4))
	return pgproto3.NewBackend(packet, client).ReceiveStartupMessage()
}

func (s *rdsSocket) authenticate(ctx context.Context, client net.Conn, params map[string]string, stop func() bool) (net.Conn, error) {
	conn, err := s.connect(ctx, params)
	if err != nil {
		return nil, err
	}
	if err := conn.SyncConn(ctx); err != nil {
		_ = conn.Close(ctx)
		return nil, errors.New("synchronize the authenticated RDS connection")
	}
	state, err := conn.Hijack()
	if err != nil {
		_ = conn.Close(ctx)
		return nil, errors.New("detach the authenticated RDS connection")
	}
	cancelConn, err := pgconn.Construct(state)
	if err != nil {
		_ = state.Conn.Close()
		return nil, errors.New("prepare cancellations for the authenticated RDS connection")
	}
	key := rdsCancel{state.PID, string(state.SecretKey)}
	upstream := &rdsConn{Conn: state.Conn, release: func() { s.cancels.CompareAndDelete(key, cancelConn) }}
	s.cancels.Store(key, cancelConn)
	backend := pgproto3.NewBackend(client, client)
	backend.Send(&pgproto3.AuthenticationOk{})
	for name, value := range state.ParameterStatuses {
		backend.Send(&pgproto3.ParameterStatus{Name: name, Value: value})
	}
	backend.Send(&pgproto3.BackendKeyData{ProcessID: state.PID, SecretKey: state.SecretKey})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: state.TxStatus})
	if err := backend.Flush(); err != nil {
		_ = upstream.Close()
		return nil, err
	}
	if !stop() {
		_ = upstream.Close()
		return nil, ctx.Err()
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		_ = upstream.Close()
		return nil, err
	}
	return upstream, nil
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
	if p.admit != nil && !p.admitted(client) {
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
