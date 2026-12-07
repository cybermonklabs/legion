package secrets_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubmeter"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// meterStand is the GitHub stand-in on a plain service of its own, with the App installed on
// acme-org (installation 7), answering through AnswerCipherd, as cmd/dev-proxy-stands' plain
// github stand answers the broker's minter (BROKER_AIRLOCK_TEST_GITHUB_API_BASE): every call that
// reaches it is one of cipherd's own, which its windows count in cipherd_calls and
// cipherd_writes.
func meterStand(t *testing.T, answer proxyrulestest.GitHubAnswer) (*proxyrulestest.Service, *proxyrulestest.GitHubStand) {
	t.Helper()
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme-org": 7}, Answer: answer})
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(stand.AnswerCipherd)
	return service, stand
}

// ownTransport is a transport of the row's own, so no other test's server closing the default
// transport's idle connections reaches its calls
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
func ownTransport(t *testing.T) *http.Transport {
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

// meterLog is the log a row's meter writes its lines to, one JSON record a line.
type meterLog struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (l *meterLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

// meterLine is what a row reads of one github_rate_reading line.
type meterLine struct {
	Msg            string         `json:"msg"`
	InstallationID string         `json:"installation_id"`
	Final          bool           `json:"final"`
	Mints          *int           `json:"mints"`
	CoreOwn        map[string]int `json:"core_own"`
	CoreOwnWrites  map[string]int `json:"core_own_writes"`
}

// lines is every github_rate_reading line the meter logged, in order.
func (l *meterLog) lines(t *testing.T) []meterLine {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []meterLine
	scanner := bufio.NewScanner(bytes.NewReader(l.out.Bytes()))
	for scanner.Scan() {
		var line meterLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("the meter logged a line that is no JSON: %v", err)
		}
		if line.Msg == githubrate.Msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// newMeter is a meter with no source, so its lines name only the installations whose tokens its
// minters registered and no reading of it mints a token of its own, reading the stand at base.
func newMeter(t *testing.T, base string) (*githubmeter.Meter, *meterLog) {
	t.Helper()
	log := &meterLog{}
	return githubmeter.New(githubmeter.Options{Base: base, Transport: ownTransport(t), Log: slog.New(slog.NewJSONHandler(log, nil))}), log
}

// stopLine is the meter's stop pass, BeginLast and then its finish, as cipherd stops, and the one
// line it wrote, installation 7's.
func stopLine(t *testing.T, meter *githubmeter.Meter, log *meterLog) meterLine {
	t.Helper()
	meter.BeginLast()()
	lines := log.lines(t)
	if len(lines) != 1 || lines[0].InstallationID != "7" || !lines[0].Final {
		t.Fatalf("the stop pass wrote %+v; want one final line, installation 7's", lines)
	}
	return lines[0]
}

// refusedFirstDial is the minter's transport: its first POST …/access_tokens fails as a refused
// dial does, before a connection, so it reaches nothing; every other request, the GET
// /app/installations listing among them, goes on to next.
type refusedFirstDial struct {
	next    http.RoundTripper
	refused *atomic.Bool
}

func (d refusedFirstDial) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/access_tokens") && d.refused.CompareAndSwap(false, true) {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	return d.next.RoundTrip(request)
}

// TestMintsCountsEachAttemptThatMayHaveReachedGitHub: a GitHubApp with a Meter counts on it each
// access_tokens request that may have reached GitHub, each attempt of mintCall's loop among them,
// and no attempt that failed before a connection, which reached nothing; the meter's stop line
// carries the count as mints, which equals the token requests the stand answered. Each row has a
// meter of its own with no source, and ends with its stop pass. Rows: the stand's fail-once mode
// answers one token request 503, which the minter's Retry sends again, so mints 2 and the stand's
// 2; a token request whose dial alone is refused, then an ordinary mint on the same meter, which
// registers the installation, so mints 1 and the stand's 1, where counting the refused attempt
// reads 2; and one ordinary mint, mints 1.
func TestMintsCountsEachAttemptThatMayHaveReachedGitHub(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	value := githubAppValue(t, "123456", key)
	for _, tc := range []struct {
		name   string
		answer proxyrulestest.GitHubAnswer
		// retried has the minter retry under a Retry of its own, as cipherd's minters do.
		retried bool
		// refusedDial has the first token request's dial refused, and a second mint follow it.
		refusedDial bool
		want        int
	}{
		{name: "a 503 retried counts both requests", answer: proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensFailOnce}, retried: true, want: 2},
		{name: "a request whose dial was refused counts nothing", refusedDial: true, want: 1},
		{name: "an ordinary mint counts one", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, stand := meterStand(t, tc.answer)
			meter, log := newMeter(t, service.URL())
			var transport http.RoundTripper = ownTransport(t)
			if tc.refusedDial {
				transport = refusedFirstDial{next: transport, refused: &atomic.Bool{}}
			}
			app := secrets.GitHubApp{Base: service.URL(), HTTP: &http.Client{Transport: transport}, Meter: meter}
			if tc.retried {
				app.Retry, _, _ = testRetry(atTheBottom)
			}
			request := secrets.MintRequest{Value: value, GitHub: readScope("acme-org")}
			if tc.refusedDial {
				if _, err := app.Mint(t.Context(), request); err == nil {
					t.Fatal("the mint whose token request's dial was refused succeeded; want it failed")
				}
			}
			if _, err := app.Mint(t.Context(), request); err != nil {
				t.Fatalf("the mint: %v", err)
			}
			line := stopLine(t, meter, log)
			if line.Mints == nil {
				t.Errorf("the stop line holds no mints; want %d", tc.want)
			} else if *line.Mints != tc.want {
				t.Errorf("the stop line's mints %d; want %d", *line.Mints, tc.want)
			}
			if got := stand.Recorded()["7"].Mints; got != tc.want {
				t.Errorf("the stand answered %d token requests of installation 7; want %d", got, tc.want)
			}
		})
	}
}

// TestTheGiveBackIsCountedUnderCipherd: a GitHubApp with a Meter, its base the stand served
// through AnswerCipherd as the broker's minter reaches it, mints a release and gives its token
// back with a context that carries no caller (t.Context(): a context already tagged cipherd would
// pass a build that never tags the give-back). GiveBack sends one DELETE /installation/token,
// which goes out through the meter's Transport under the consumer cipherd, so the meter's stop
// line counts it as 1 call and 1 write under cipherd, and the stand's window reads cipherd_calls 1
// and cipherd_writes 1. A give-back sent without githubrate.WithCaller(ctx, "cipherd"), or past
// the meter's transport, fails it.
func TestTheGiveBackIsCountedUnderCipherd(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	service, stand := meterStand(t, proxyrulestest.GitHubAnswer{})
	meter, log := newMeter(t, service.URL())
	app := secrets.GitHubApp{Base: service.URL(), HTTP: &http.Client{Transport: ownTransport(t)}, Meter: meter}
	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), GitHub: readScope("acme-org")})
	if err != nil {
		t.Fatalf("the release: %v", err)
	}
	app.GiveBack(t.Context(), "GITHUB_APP", minted.Value, githubname.ValueInstallations)
	revokes := 0
	for _, seen := range service.Requests() {
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
			revokes++
		}
	}
	if revokes != 1 {
		t.Fatalf("GiveBack sent %d DELETE /installation/token; want one", revokes)
	}

	line := stopLine(t, meter, log)
	want := map[string]int{githubmeter.Cipherd: 1}
	if !maps.Equal(line.CoreOwn, want) || !maps.Equal(line.CoreOwnWrites, want) {
		t.Errorf("the stop line counts core calls %v and writes %v; want the give-back, %v and %v", line.CoreOwn, line.CoreOwnWrites, want, want)
	}
	var window *proxyrulestest.GitHubWindow
	for _, counted := range stand.Windows() {
		if counted.Installation == "7" && counted.Open {
			window = &counted
		}
	}
	if window == nil || window.Calls != 1 || window.Writes != 1 || window.CipherdCalls != 1 || window.CipherdWrites != 1 {
		t.Errorf("the stand's window of installation 7 is %+v; want 1 call and 1 write, each cipherd's", window)
	}
}
