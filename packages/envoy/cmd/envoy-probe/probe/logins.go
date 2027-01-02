package probe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsdial"
	"github.com/sjawhar/envoy/natsurl"
)

// LoginInterval is how far apart two rounds of test logins begin.
const LoginInterval = 30 * time.Second

var errMailPathUnknown = errors.New("the broker cannot tell this session's mail path now")

type loginTry struct {
	list, server, kind string
	login              func(context.Context) (result string, err error)

	failing bool
	last    string
}

type logins struct {
	clock  clock.Clock
	log    *slog.Logger
	out    *output
	series *loginSeries
	tries  []*loginTry
}

func (p *Probe) newLogins(trading func(session string, paths ...string) (*cipherclient.Client, error)) (*logins, error) {
	l := &logins{clock: p.clock, log: p.log, out: p.out}
	var service natscred.TokenReader
	if p.settings.ServiceTokenFile != "" {
		service = natscred.ServiceFile(p.settings.ServiceTokenFile, ServiceTokenFileSetting)
	}
	for _, list := range []struct {
		setting, session, mailPath string
		urls, paths                []string
	}{
		{setting: LoginNATSURLsSetting, session: p.settings.SessionID, urls: p.settings.LoginNATSURLs},
		{setting: NativeLoginNATSURLsSetting, session: p.settings.NativeSessionID, mailPath: MailPathNative, urls: p.settings.NativeLoginNATSURLs, paths: []string{MailPathLegacy, MailPathNative}},
	} {
		if len(list.urls) == 0 {
			continue
		}
		client, err := trading(list.session, list.paths...)
		if err != nil {
			return nil, err
		}
		names := serverNames(list.urls)
		for i, connect := range p.loginConnects(list.urls) {
			l.tries = append(l.tries, &loginTry{list: list.setting, server: names[i], kind: LoginSession, login: sessionLogin(client, list.mailPath, connect)})
			if service != nil {
				l.tries = append(l.tries, &loginTry{list: list.setting, server: names[i], kind: LoginService, login: serviceLogin(service, connect)})
			}
		}
	}
	var servers []string
	for _, try := range l.tries {
		if !slices.Contains(servers, try.server) {
			servers = append(servers, try.server)
		}
	}
	l.series = newLoginSeries(p.registry, servers)
	return l, nil
}

func (p *Probe) loginServersAllowed() error {
	for _, list := range []struct {
		setting string
		urls    []string
	}{{LoginNATSURLsSetting, p.settings.LoginNATSURLs}, {NativeLoginNATSURLsSetting, p.settings.NativeLoginNATSURLs}} {
		if len(list.urls) == 0 {
			continue
		}
		option, keeper := natscred.Session(p.session)
		if _, err := bus.PrepareDial(pluginName, list.urls, p.lookup, bus.WithCredential(option, keeper)); err != nil {
			return fmt.Errorf("the servers %s names: %w", list.setting, err)
		}
	}
	return nil
}

func serverNames(urls []string) []string {
	names := make([]string, len(urls))
	for i, named := range natsurl.Named(urls) {
		if parsed, err := url.Parse(named); err == nil {
			names[i] = parsed.Host
		}
	}
	return names
}

type loginConnect func(ctx context.Context, credential nats.Option) error

type unreached struct{ error }

func (e unreached) Unwrap() error { return e.error }

type reachDialer struct {
	natsdial.Dialer
	reached atomic.Bool
}

func (d *reachDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, address)
	if err == nil {
		d.reached.Store(true)
	}
	return conn, err
}

func (p *Probe) loginConnects(urls []string) []loginConnect {
	asListed, through := dialAsListed(urls, p.lookup)
	connects := make([]loginConnect, len(urls))
	for i, server := range natsurl.Named(urls) {
		connects[i] = func(ctx context.Context, credential nats.Option) error {
			dialer := &reachDialer{Dialer: &net.Dialer{}}
			quiet := nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {})
			options := natsdial.Options{Dialer: dialer, NATS: slices.Concat([]nats.Option{nats.Name(pluginName + "-login"), quiet, credential}, asListed)}
			if through != "" {
				options.Resolver, dialer.Dialer = through, through
			}
			conn, err := natsdial.Connect(ctx, []string{server}, options)
			switch {
			case err != nil && !dialer.reached.Load():
				return unreached{err}
			case err != nil:
				return err
			}
			conn.Close()
			return nil
		}
	}
	return connects
}

func sessionLogin(client *cipherclient.Client, mailPath string, connect loginConnect) func(context.Context) (string, error) {
	credential, _ := natscred.Session(client)
	return func(ctx context.Context) (string, error) {
		token, err := client.Token(ctx)
		switch {
		case err != nil:
			return LoginNoToken, err
		case token.PathProblem == cipherclient.PathAnotherList:
			return "", nil
		case mailPath == "" || token.Path == mailPath:
		case token.Path == "" && token.PathProblem != "":
			return LoginNoToken, errMailPathUnknown
		default:
			return "", nil
		}
		if err := connect(ctx, credential); err != nil {
			if errors.Is(err, nats.ErrAuthorization) {
				client.Drop(token)
			}
			return loginFailure(err), err
		}
		return LoginAdmitted, nil
	}
}

func serviceLogin(reader natscred.TokenReader, connect loginConnect) func(context.Context) (string, error) {
	credential, _ := natscred.Service(reader)
	return func(ctx context.Context) (string, error) {
		if _, err := reader.Read(); err != nil {
			return LoginNoToken, err
		}
		if err := connect(ctx, credential); err != nil {
			return loginFailure(err), err
		}
		return LoginAdmitted, nil
	}
}

func loginFailure(err error) string {
	var away unreached
	var timeout interface{ Timeout() bool }
	switch {
	case errors.As(err, &away):
		return LoginNotConnected
	case errors.Is(err, nats.ErrAuthorization), errors.Is(err, nats.ErrAuthExpired), errors.Is(err, nats.ErrAuthRevoked), errors.Is(err, nats.ErrAccountAuthExpired):
		return LoginRefused
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, nats.ErrTimeout), errors.As(err, &timeout) && timeout.Timeout():
		return LoginTimedOut
	}
	return LoginFailed
}

func (l *logins) run(ctx context.Context) {
	for ctx.Err() == nil {
		next := l.clock.Now().Add(LoginInterval)
		results := make([]string, len(l.tries))
		var round sync.WaitGroup
		for i, try := range l.tries {
			round.Go(func() { results[i] = l.once(ctx, try) })
		}
		round.Wait()
		if ctx.Err() != nil {
			return
		}
		l.countRepeated(results)
		_ = l.clock.Sleep(ctx, next.Sub(l.clock.Now()))
	}
}

func (l *logins) once(ctx context.Context, try *loginTry) (result string) {
	attempt, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	result, err := try.login(attempt)
	if ctx.Err() != nil || result == "" {
		return ""
	}
	l.series.logins.Inc(try.server, try.kind, result)
	if result == try.last {
		return result
	}
	said, level := line{Event: "login", Server: try.server, Kind: try.kind, Result: result, At: new(l.clock.Now())}, slog.LevelInfo
	if result != LoginAdmitted {
		said.Detail, level = err.Error(), slog.LevelWarn
	}
	l.out.write(said)
	l.log.Log(context.Background(), level, "envoy-probe: a test login changed", "server", try.server, "kind", try.kind, "result", result, "detail", said.Detail)
	return result
}

func (l *logins) countRepeated(results []string) {
	reachable := map[string]bool{}
	for i, try := range l.tries {
		switch results[i] {
		case "", LoginNoToken, LoginNotConnected:
		default:
			reachable[try.list] = true
		}
	}
	for i, try := range l.tries {
		result := results[i]
		if result == "" {
			continue
		}
		failed := result != LoginAdmitted && try.last != LoginNotConnected
		if result == LoginNotConnected {
			failed = !reachable[try.list]
		}
		if failed && try.failing {
			l.series.repeated.Inc(try.server, try.kind, result)
		}
		try.failing, try.last = failed, result
	}
}

var loginFailures = []string{LoginRefused, LoginTimedOut, LoginFailed, LoginNotConnected, LoginNoToken}

type loginSeries struct{ logins, repeated *metrics.FixedCounter }

func newLoginSeries(registry *metrics.Registry, servers []string) *loginSeries {
	server := metrics.Label{Name: "server", Values: servers}
	kind := metrics.Label{Name: "kind", Values: []string{LoginSession, LoginService}}
	return &loginSeries{
		logins: registry.NewFixedCounter(LoginsMetric,
			"The probe's test logins, by server, by kind of login and by result", server, kind,
			metrics.Label{Name: "result", Values: append([]string{LoginAdmitted}, loginFailures...)}),
		repeated: registry.NewFixedCounter(LoginRepeatedFailuresMetric,
			"The test logins that failed right after another failure of the same kind at the same server, by reason; one without a connection counts only while no server of its list takes one", server, kind,
			metrics.Label{Name: "reason", Values: loginFailures}),
	}
}
