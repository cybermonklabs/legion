package probe

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/roundtrip"
)

const loginServer = "hub-0.example:4222"

type loginRig struct {
	*logins
	registry *metrics.Registry
	said     *logtest.Buffer
}

func newLoginRig(tries ...*loginTry) *loginRig {
	registry, said := metrics.New(), &logtest.Buffer{}
	var servers []string
	for _, try := range tries {
		if !slices.Contains(servers, try.server) {
			servers = append(servers, try.server)
		}
	}
	return &loginRig{registry: registry, said: said, logins: &logins{
		clock: clock.Real(), log: slog.New(slog.DiscardHandler), out: &output{w: said}, series: newLoginSeries(registry, servers), tries: tries,
	}}
}

func (r *loginRig) count(t *testing.T, name, server, kind, label, value string) float64 {
	t.Helper()
	series := fmt.Sprintf(`%s{server=%q,kind=%q,%s=%q}`, name, server, kind, label, value)
	got, served := bodySeriesValue(string(r.registry.Text(name)), series)
	if !served {
		t.Fatalf("%s is not served:\n%s", series, r.registry.Text(name))
	}
	return got
}

func (r *loginRig) repeated(t *testing.T, server, kind string) map[string]float64 {
	t.Helper()
	counts := map[string]float64{}
	for _, reason := range append(slices.Clone(loginFailures), metrics.Other) {
		if n := r.count(t, LoginRepeatedFailuresMetric, server, kind, "reason", reason); n != 0 {
			counts[reason] = n
		}
	}
	return counts
}

func TestEachFailureRightAfterAFailureIsCountedUnderItsReason(t *testing.T) {
	t.Parallel()
	const none = ""
	for _, row := range []struct {
		name     string
		results  []string
		repeated map[string]float64
		said     []string
	}{
		{"admitted each time", []string{LoginAdmitted, LoginAdmitted, LoginAdmitted}, nil, []string{LoginAdmitted}},
		{"one failure between two admitted logins", []string{LoginAdmitted, LoginRefused, LoginAdmitted}, nil, []string{LoginAdmitted, LoginRefused, LoginAdmitted}},
		{"every second one fails", []string{LoginRefused, LoginAdmitted, LoginRefused, LoginAdmitted}, nil, []string{LoginRefused, LoginAdmitted, LoginRefused, LoginAdmitted}},
		{"two in a row, the first ones", []string{LoginRefused, LoginRefused}, map[string]float64{LoginRefused: 1}, []string{LoginRefused}},
		{"three in a row", []string{LoginAdmitted, LoginTimedOut, LoginTimedOut, LoginTimedOut}, map[string]float64{LoginTimedOut: 2}, []string{LoginAdmitted, LoginTimedOut}},
		{"two in a row for two reasons", []string{LoginFailed, LoginNoToken}, map[string]float64{LoginNoToken: 1}, []string{LoginFailed, LoginNoToken}},
		{"two in a row with a round between them that tried none", []string{LoginRefused, none, LoginRefused}, map[string]float64{LoginRefused: 1}, []string{LoginRefused}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				var rounds []time.Duration
				failing := &loginTry{server: loginServer, kind: LoginSession, login: func(context.Context) (string, error) {
					rounds = append(rounds, time.Since(began))
					result := row.results[len(rounds)-1]
					if result == LoginAdmitted || result == none {
						return result, nil
					}
					return result, errors.New("why " + result)
				}}
				beside := &loginTry{server: loginServer, kind: LoginService, login: func(context.Context) (string, error) { return LoginAdmitted, nil }}
				r := newLoginRig(failing, beside)
				ctx, stop := context.WithCancel(t.Context())
				ended := make(chan struct{})
				go func() { defer close(ended); r.run(ctx) }()
				time.Sleep(time.Duration(len(row.results))*LoginInterval - time.Second)
				stop()
				<-ended

				var want []time.Duration
				for i := range row.results {
					want = append(want, time.Duration(i)*LoginInterval)
				}
				if !slices.Equal(rounds, want) {
					t.Errorf("the logins came at %v, want %v", rounds, want)
				}
				if got := r.repeated(t, loginServer, LoginSession); !maps.Equal(got, row.repeated) {
					t.Errorf("the repeated failures are %v, want %v", got, row.repeated)
				}
				if got := r.repeated(t, loginServer, LoginService); len(got) != 0 {
					t.Errorf("the other kind of login at the same server counts %v, want none", got)
				}
				if got := r.count(t, LoginsMetric, loginServer, LoginService, "result", LoginAdmitted); got != float64(len(row.results)) {
					t.Errorf("the other kind of login was admitted %v times, want %d", got, len(row.results))
				}
				if got := saidOf(t, r.said, LoginSession); !slices.Equal(got, row.said) {
					t.Errorf("standard output says %v of the logins, want each change once: %v", got, row.said)
				}
			})
		})
	}
}

// A server that takes no connection is away, as one that restarts is, so that counts as a failure only in a round
// in which no server of its list takes one, and the first login after it does not count either. A server that
// takes the connection and admits nobody counts alone.
func TestAServerThatIsAwayCountsOnlyWithItsWholeList(t *testing.T) {
	t.Parallel()
	const today, second, other = "hub-0.example:4222", "hub-1.example:4222", "native-0.example:4222"
	const away, none = LoginNotConnected, ""
	for _, row := range []struct {
		name     string
		rounds   [][3]string
		repeated map[string]map[string]float64
	}{
		{"one server of a list for four rounds", [][3]string{{LoginAdmitted, away, LoginAdmitted}, {LoginAdmitted, away, LoginAdmitted}, {LoginAdmitted, away, LoginAdmitted}, {LoginAdmitted, away, LoginAdmitted}}, nil},
		{"the servers of a list one after the other", [][3]string{{LoginAdmitted, away, LoginAdmitted}, {LoginAdmitted, away, LoginAdmitted}, {away, LoginAdmitted, LoginAdmitted}, {away, LoginAdmitted, LoginAdmitted}}, nil},
		{"a whole list for one round", [][3]string{{LoginAdmitted, LoginAdmitted, LoginAdmitted}, {away, away, LoginAdmitted}, {LoginAdmitted, away, LoginAdmitted}}, nil},
		{"a whole list for two rounds", [][3]string{{away, away, LoginAdmitted}, {away, away, LoginAdmitted}}, map[string]map[string]float64{today: {away: 1}, second: {away: 1}}},
		{"the one server of the other list for two rounds", [][3]string{{LoginAdmitted, LoginAdmitted, away}, {LoginAdmitted, LoginAdmitted, away}}, map[string]map[string]float64{other: {away: 1}}},
		{"a whole list, where one server had no login to try", [][3]string{{away, none, LoginAdmitted}, {away, LoginNoToken, LoginAdmitted}}, map[string]map[string]float64{today: {away: 1}}},
		{"one server that refuses while the other is away", [][3]string{{LoginRefused, away, LoginAdmitted}, {LoginRefused, away, LoginAdmitted}}, map[string]map[string]float64{today: {LoginRefused: 1}}},
		{"a failure before and after a round away", [][3]string{{LoginAdmitted, LoginFailed, LoginAdmitted}, {LoginAdmitted, away, LoginAdmitted}, {LoginAdmitted, LoginRefused, LoginAdmitted}, {LoginAdmitted, LoginAdmitted, LoginAdmitted}}, nil},
		{"a server that came back and admits nobody", [][3]string{{LoginAdmitted, away, LoginAdmitted}, {LoginAdmitted, LoginRefused, LoginAdmitted}, {LoginAdmitted, LoginRefused, LoginAdmitted}}, nil},
		{"a server that came back and still admits nobody after a minute", [][3]string{{LoginAdmitted, away, LoginAdmitted}, {LoginAdmitted, LoginRefused, LoginAdmitted}, {LoginAdmitted, LoginRefused, LoginAdmitted}, {LoginAdmitted, LoginRefused, LoginAdmitted}}, map[string]map[string]float64{second: {LoginRefused: 1}}},
		{"a whole list that came back", [][3]string{{away, away, LoginAdmitted}, {away, away, LoginAdmitted}, {LoginRefused, LoginAdmitted, LoginAdmitted}, {LoginRefused, LoginAdmitted, LoginAdmitted}}, map[string]map[string]float64{today: {away: 1}, second: {away: 1}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var tries []*loginTry
				for i, at := range []struct{ list, server string }{{LoginNATSURLsSetting, today}, {LoginNATSURLsSetting, second}, {NativeLoginNATSURLsSetting, other}} {
					round := 0
					tries = append(tries, &loginTry{list: at.list, server: at.server, kind: LoginSession, login: func(context.Context) (string, error) {
						result := row.rounds[round][i]
						if round++; result == LoginAdmitted || result == none {
							return result, nil
						}
						return result, errors.New("why " + result)
					}})
				}
				r := newLoginRig(tries...)
				ctx, stop := context.WithCancel(t.Context())
				ended := make(chan struct{})
				go func() { defer close(ended); r.run(ctx) }()
				time.Sleep(time.Duration(len(row.rounds))*LoginInterval - time.Second)
				stop()
				<-ended
				for _, server := range []string{today, second, other} {
					if got, want := r.repeated(t, server, LoginSession), row.repeated[server]; !maps.Equal(got, want) {
						t.Errorf("the repeated failures at %s are %v, want %v", server, got, want)
					}
				}
			})
		})
	}
}

func saidOf(t *testing.T, said *logtest.Buffer, kind string) []string {
	t.Helper()
	var results []string
	for text := range strings.Lines(said.String()) {
		var l line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatalf("read the line %q: %v", text, err)
		}
		if l.Event != "login" || l.Kind != kind {
			continue
		}
		if l.Server == "" || l.At == nil || (l.Result != LoginAdmitted) != (l.Detail != "") {
			t.Errorf("the line %+v names no server or no time, or gives a detail where there is none", l)
		}
		results = append(results, l.Result)
	}
	return results
}

// A server that takes the connection and says nothing holds its own login until the bound of one try, and no
// login at another server.
func TestAServerThatSaysNothingDelaysNoOtherLogin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var silent, other []time.Duration
		r := newLoginRig(
			&loginTry{server: "silent.example:4222", kind: LoginSession, login: func(ctx context.Context) (string, error) {
				silent = append(silent, time.Since(began))
				<-ctx.Done()
				return loginFailure(ctx.Err()), ctx.Err()
			}},
			&loginTry{server: loginServer, kind: LoginSession, login: func(context.Context) (string, error) {
				other = append(other, time.Since(began))
				return LoginAdmitted, nil
			}},
		)
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); r.run(ctx) }()
		time.Sleep(3*LoginInterval - time.Second)
		stop()
		<-ended
		want := []time.Duration{0, LoginInterval, 2 * LoginInterval}
		if !slices.Equal(silent, want) || !slices.Equal(other, want) {
			t.Errorf("the silent server was asked at %v and the other at %v, want both at %v", silent, other, want)
		}
		if got := r.repeated(t, "silent.example:4222", LoginSession); len(got) != 1 || got[LoginTimedOut] != 2 {
			t.Errorf("the silent server's repeated failures are %v, want 2 that timed out", got)
		}
	})
}

func TestALoginEndedByTheProbesStopIsNoFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newLoginRig(&loginTry{server: loginServer, kind: LoginSession, login: func(ctx context.Context) (string, error) {
			<-ctx.Done()
			return LoginNotConnected, ctx.Err()
		}})
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); r.run(ctx) }()
		synctest.Wait()
		stop()
		<-ended
		if got := r.count(t, LoginsMetric, loginServer, LoginSession, "result", LoginNotConnected); got != 0 || r.said.String() != "" {
			t.Errorf("the stop counts %v failures and says %q, want nothing", got, r.said)
		}
	})
}

func serviceHub(t *testing.T, token string) (*testnats.Server, string) {
	t.Helper()
	return testnats.StartConfig(t, fmt.Sprintf("authorization { users: [{user: %q, password: %q}] }\n", natscred.ServiceUser, token), nil, false)
}

func silentServer(t *testing.T) string {
	t.Helper()
	return rawServer(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) })
}

func rawServer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); serve(conn) }()
		}
	}()
	return listener.Addr().String()
}

func TestAServicesLoginSaysWhatTheServerDid(t *testing.T) {
	t.Parallel()
	_, url := serviceHub(t, "the-token")
	token := func(text string) string {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, row := range []struct {
		name, url, token, proxy, want string
	}{
		{"with its token", url, token("the-token\n"), "", LoginAdmitted},
		{"with another token", url, token("another-token\n"), "", LoginRefused},
		{"with no token file", url, filepath.Join(t.TempDir(), "absent"), "", LoginNoToken},
		{"at a port where nothing listens", "nats://" + testport.Refused(t), token("the-token\n"), "", LoginNotConnected},
		{"at a server to which no connection comes in time", url, token("the-token\n"), silentServer(t), LoginNotConnected},
		{"at a server that closes the connection", "nats://" + rawServer(t, func(net.Conn) {}), token("the-token\n"), "", LoginFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := &Probe{lookup: func(name string) (string, bool) {
				return row.proxy, row.proxy != "" && name == natscred.SOCKS5ProxyEnvVar
			}}
			login := serviceLogin(natscred.ServiceFile(row.token, ServiceTokenFileSetting), p.loginConnects([]string{row.url})[0])
			bound := testwait.Context(t)
			if row.proxy != "" {
				var cancel context.CancelFunc
				bound, cancel = context.WithTimeout(bound, 200*time.Millisecond)
				defer cancel()
			}
			got, err := login(bound)
			if got != row.want || (err == nil) != (row.want == LoginAdmitted) {
				t.Errorf("the login is %q with the error %v, want %q", got, err, row.want)
			}
			if err != nil && strings.Contains(err.Error(), "the-token") {
				t.Errorf("the error %q holds the token", err)
			}
		})
	}
}

type passedDeadline struct {
	context.Context
	passed <-chan struct{}
}

func (d passedDeadline) Done() <-chan struct{} { return d.passed }

func (d passedDeadline) Err() error {
	select {
	case <-d.passed:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// The deadline passes once the server has read the login, so no slow machine ends the login before it has a
// connection.
func TestALoginThatTheServerLeavesUnansweredTimedOut(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{})
	server := rawServer(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, `INFO {"server_id":"silent","version":"2.12.0","proto":1,"max_payload":1048576,"auth_required":true}`+"\r\n")
		if line, err := bufio.NewReader(conn).ReadString('\n'); err == nil && strings.HasPrefix(line, "CONNECT ") {
			close(asked)
		}
		_, _ = io.Copy(io.Discard, conn)
	})
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("the-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &Probe{lookup: noProxy}
	login := serviceLogin(natscred.ServiceFile(path, ServiceTokenFileSetting), p.loginConnects([]string{"nats://" + server})[0])
	if got, err := login(passedDeadline{testwait.Context(t), asked}); got != LoginTimedOut || err == nil {
		t.Errorf("the login is %q with the error %v, want %q", got, err, LoginTimedOut)
	}
}

// A test login leaves no connection behind at the server that admitted it.
func TestATestLoginEndsItsConnection(t *testing.T) {
	t.Parallel()
	server, url := serviceHub(t, "the-token")
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("the-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &Probe{lookup: noProxy}
	login := serviceLogin(natscred.ServiceFile(path, ServiceTokenFileSetting), p.loginConnects([]string{url})[0])
	for range 3 {
		if got, err := login(testwait.Context(t)); got != LoginAdmitted {
			t.Fatalf("the login is %q: %v", got, err)
		}
	}
	testwait.Eventually(t, "the server to hold no connection of a test login", func() bool {
		open, err := server.Connz()
		return err == nil && open.NumConns == 0
	})
}

func TestATestLoginGoesThroughTheProxyByTheServersName(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	through := testsocks5.Start(t, strings.TrimPrefix(url, "nats://"))
	p := &Probe{lookup: func(name string) (string, bool) {
		if name == natscred.SOCKS5ProxyEnvVar {
			return through.Addr, true
		}
		return "", false
	}}
	if err := p.loginConnects([]string{"nats://hub.example:4222"})[0](testwait.Context(t), nil); err != nil {
		t.Fatalf("the login through the proxy: %v", err)
	}
	if requests := through.Requests(); len(requests) != 1 || requests[0].Address != "hub.example:4222" {
		t.Errorf("the proxy was asked for %+v, want hub.example:4222 by its name", requests)
	}
}

func stubClient(t *testing.T, broker *stubBroker, session string, paths ...string) *cipherclient.Client {
	t.Helper()
	identity := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(identity, []byte("an identity the stub reads not\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New("http://broker.example"), Key: key, Subject: cipherclient.NewProjectedToken(identity), Session: session,
		NoLauncherCredential: true, Paths: paths, HTTP: &http.Client{Transport: roundtrip.Handler(broker)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestTheSessionsLoginFollowsWhatTheBrokerNames(t *testing.T) {
	t.Parallel()
	errRefused := fmt.Errorf("the server's answer: %w", nats.ErrAuthorization)
	for _, row := range []struct {
		name, mailPath string
		status         int
		answer         map[string]any
		dial           error
		want           string
		dials          int
	}{
		{"the probe's own session", "", http.StatusOK, nil, nil, LoginAdmitted, 1},
		{"the probe's own session, refused by the server", "", http.StatusOK, nil, errRefused, LoginRefused, 1},
		{"no token from the broker", "", http.StatusForbidden, map[string]any{"error": "invalid_grant"}, nil, LoginNoToken, 0},
		{"on the native path", MailPathNative, http.StatusOK, offeredNative(), nil, LoginAdmitted, 1},
		{"on the native path, refused by the server", MailPathNative, http.StatusOK, offeredNative(), errRefused, LoginRefused, 1},
		{"not yet on the native path", MailPathNative, http.StatusOK, map[string]any{"envoy_path": "legacy"}, nil, "", 0},
		{"with another list of projects than the login that runs", MailPathNative, http.StatusOK, anotherList(), nil, "", 0},
		{"while the broker cannot tell its path", MailPathNative, http.StatusOK, map[string]any{"envoy_path_problem": cipherclient.PathTryAgain}, nil, LoginNoToken, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := stubClient(t, &stubBroker{status: row.status, answer: row.answer}, nativeID, MailPathLegacy, MailPathNative)
			dials := 0
			login := sessionLogin(client, row.mailPath, func(context.Context, nats.Option) error { dials++; return row.dial })
			got, err := login(testwait.Context(t))
			if got != row.want || dials != row.dials || (err != nil) != (row.want != LoginAdmitted && row.want != "") {
				t.Errorf("the login is %q after %d dials with the error %v, want %q after %d", got, dials, err, row.want, row.dials)
			}
		})
	}
}

// A token that the client kept can be older than a move of its session or a change of its projects, and the
// server refuses it then. Only the refusal of a new token says something about the server.
func TestOnlyANewTokensRefusalIsARepeatedFailure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		later    map[string]any
		results  []string
		repeated map[string]float64
	}{
		{"the session moved back to the old path", map[string]any{"envoy_path": MailPathLegacy}, []string{LoginAdmitted, LoginRefused, "", ""}, nil},
		{"the session's list of projects changed", anotherList(), []string{LoginAdmitted, LoginRefused, "", ""}, nil},
		{"the server refuses a new token too", offeredNative(), []string{LoginAdmitted, LoginRefused, LoginRefused, LoginRefused}, map[string]float64{LoginRefused: 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				broker := &stubBroker{status: http.StatusOK, answer: offeredNative()}
				var refusal error
				login := sessionLogin(stubClient(t, broker, nativeID, MailPathLegacy, MailPathNative), MailPathNative, func(context.Context, nats.Option) error { return refusal })
				var results []string
				r := newLoginRig(&loginTry{server: loginServer, kind: LoginSession, login: func(ctx context.Context) (string, error) {
					result, err := login(ctx)
					results = append(results, result)
					return result, err
				}})
				ctx, stop := context.WithCancel(t.Context())
				ended := make(chan struct{})
				go func() { defer close(ended); r.run(ctx) }()
				time.Sleep(LoginInterval / 2)
				broker.says(http.StatusOK, row.later)
				refusal = nats.ErrAuthorization
				time.Sleep(time.Duration(len(row.results)-1) * LoginInterval)
				stop()
				<-ended
				if !slices.Equal(results, row.results) {
					t.Errorf("the logins are %q, want %q", results, row.results)
				}
				if got := r.repeated(t, loginServer, LoginSession); !maps.Equal(got, row.repeated) {
					t.Errorf("the repeated failures are %v, want %v", got, row.repeated)
				}
			})
		})
	}
}

func TestTheSettingsRefuseLoginsThatCannotRun(t *testing.T) {
	t.Parallel()
	const today, second, native = "nats://hub-0.example:4222", "nats://hub-1.example:4222", "nats://native-0.example:4222"
	base := map[string]string{
		ListenerURLSetting: "http://listener.example", NATSURLsSetting: "nats://127.0.0.1:4222", SessionSetting: "ses_holder", SenderSetting: "ses_sender",
		RoleSetting: "probe", MetricsAddrSetting: "127.0.0.1:0",
	}
	address := func(host string, user *url.Userinfo) string {
		return (&url.URL{Scheme: "nats", User: user, Host: host}).String()
	}
	for _, row := range []struct {
		name    string
		set     map[string]string
		refusal []string
	}{
		{"none", nil, nil},
		{"today's servers", map[string]string{LoginNATSURLsSetting: today + " , " + second}, nil},
		{"today's servers, as a service too", map[string]string{LoginNATSURLsSetting: today, ServiceTokenFileSetting: "/a/token"}, nil},
		{"both sets", map[string]string{LoginNATSURLsSetting: today, NativeLoginNATSURLsSetting: native, NativeSessionSetting: "ses_native"}, nil},
		{"the new servers alone", map[string]string{NativeLoginNATSURLsSetting: native, NativeSessionSetting: "ses_native"}, nil},
		{"a list of no server", map[string]string{LoginNATSURLsSetting: ","}, []string{LoginNATSURLsSetting}},
		{"an unreadable URL", map[string]string{LoginNATSURLsSetting: today + ",nats://hub-1.example:4222/a@b"}, []string{LoginNATSURLsSetting, "URL 2"}},
		{"a URL with a user", map[string]string{LoginNATSURLsSetting: today + "," + address("hub-1.example:4222", url.UserPassword("someone", "hunter2"))}, []string{LoginNATSURLsSetting, "URL 2"}},
		{"a URL with a token, of the new servers", map[string]string{NativeLoginNATSURLsSetting: address("native-0.example:4222", url.User("hunter2")), NativeSessionSetting: "ses_native"}, []string{NativeLoginNATSURLsSetting, "URL 1"}},
		{"one server twice", map[string]string{LoginNATSURLsSetting: today + "," + today}, []string{LoginNATSURLsSetting}},
		{"one server in both sets", map[string]string{LoginNATSURLsSetting: today, NativeLoginNATSURLsSetting: today, NativeSessionSetting: "ses_native"}, []string{NativeLoginNATSURLsSetting}},
		{"the new servers without their session", map[string]string{NativeLoginNATSURLsSetting: native}, []string{NativeLoginNATSURLsSetting, NativeSessionSetting}},
		{"a service at no server", map[string]string{ServiceTokenFileSetting: "/a/token"}, []string{ServiceTokenFileSetting}},
		{"beside a bearer file", map[string]string{LoginNATSURLsSetting: today, TokenFileSetting: "/a/bearer"}, []string{LoginNATSURLsSetting, TokenFileSetting}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadSettings(func(name string) string {
				if value, set := row.set[name]; set {
					return value
				}
				return base[name]
			})
			if row.refusal == nil {
				if err != nil {
					t.Errorf("LoadSettings refused %v: %v", row.set, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("LoadSettings took %v, want it refused", row.set)
			}
			for _, word := range row.refusal {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("LoadSettings refused with %q, want it to name %s", err, word)
				}
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the refusal %q holds the password of the URL", err)
			}
		})
	}
}

func TestTheLoginServersTakeTheRulesOfTheProbesOwn(t *testing.T) {
	t.Parallel()
	const elsewhere, unreadable = "nats://hub.example:4222", "nats://127.0.0.1:4222/a@b"
	for _, allowed := range []bool{false, true} {
		for _, setting := range []string{LoginNATSURLsSetting, NativeLoginNATSURLsSetting} {
			t.Run(fmt.Sprintf("%s, another machine's allowed %t", setting, allowed), func(t *testing.T) {
				t.Parallel()
				r := newNativeRig(t, newStubListener(t))
				p, want := r.probe, bus.ErrRemoteNATS
				p.session = r.client
				p.lookup = noProxy
				if allowed {
					want = bus.ErrUnreadableNATSURL
					p.lookup = func(name string) (string, bool) { return "1", name == bus.AllowRemoteEnvVar }
				}
				p.settings.NATSURLs = []string{unreadable}
				if setting == LoginNATSURLsSetting {
					p.settings.LoginNATSURLs = []string{elsewhere}
				} else {
					p.settings.NativeLoginNATSURLs = []string{elsewhere}
				}
				err := p.Run(t.Context())
				if named := err != nil && strings.Contains(err.Error(), setting); !errors.Is(err, want) || named == allowed {
					t.Errorf("Run ended with %v, want %v, and %s named only where its own server is refused", err, want, setting)
				}
			})
		}
	}
}

// Each server admits the one token that its list's session trades for, and none of the probe's own client.
func TestEachListsServersSeeItsOwnSession(t *testing.T) {
	t.Parallel()
	tokenOf := func(session string) string { return "token-of-" + session }
	for path, native := range map[string]string{MailPathNative: LoginAdmitted, MailPathLegacy: ""} {
		t.Run("the second list's session has its mail path "+path, func(t *testing.T) {
			t.Parallel()
			brokers := map[string]*stubBroker{}
			trading := func(session string, paths ...string) (*cipherclient.Client, error) {
				broker := &stubBroker{status: http.StatusOK, answer: map[string]any{"access_token": tokenOf(session)}}
				if slices.Contains(paths, MailPathNative) {
					broker.answer["envoy_path"] = path
				}
				brokers[session] = broker
				return stubClient(t, broker, session, paths...), nil
			}
			r := newNativeRig(t, newStubListener(t))
			p := r.probe
			p.session, p.lookup = r.client, noProxy
			p.settings.LoginNATSURLs = []string{oneTokenServer(t, tokenOf(stateSession)), oneTokenServer(t, tokenOf("somebody-else"))}
			p.settings.NativeLoginNATSURLs = []string{oneTokenServer(t, tokenOf(nativeID))}
			l, err := p.newLogins(trading)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				var results []string
				for _, try := range l.tries {
					result, _ := try.login(testwait.Context(t))
					results = append(results, result)
				}
				if want := []string{LoginAdmitted, LoginRefused, native}; !slices.Equal(results, want) {
					t.Errorf("the logins at the first list's two servers and at the second list's are %q, want %q", results, want)
				}
			}
			if asked := r.broker.trades(); asked != 0 {
				t.Errorf("the test logins made %d trades with the probe's own client, want none", asked)
			}
			if len(brokers) != 2 {
				t.Errorf("the test logins trade for %d sessions, want the two of the lists", len(brokers))
			}
		})
	}
}

func oneTokenServer(t *testing.T, token string) string {
	t.Helper()
	return "nats://" + rawServer(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, `INFO {"server_id":"one-token","version":"2.12.0","proto":1,"max_payload":1048576,"auth_required":true,"nonce":"a-nonce"}`+"\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		var login struct {
			Token string `json:"auth_token"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "CONNECT ")), &login); err != nil || login.Token != token {
			_, _ = io.WriteString(conn, "-ERR 'Authorization Violation'\r\n")
			return
		}
		_, _ = io.WriteString(conn, "PONG\r\n")
		_, _ = io.Copy(io.Discard, conn)
	})
}
