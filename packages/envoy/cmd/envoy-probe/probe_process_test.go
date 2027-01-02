package main

import (
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the probe serves now")

var servedSeriesFile = filepath.Join("testdata", "served-series.txt")

func TestTheProbeSendsEveryInterval(t *testing.T) {
	t.Parallel()
	s := startStack(t, "interval")
	p := startProbe(t, s.probeOn(t, probeBinary(t, true)))
	p.awaitSession(t)
	start := p.clock(t).Now
	first, second := start.Add(probe.DefaultInterval), start.Add(2*probe.DefaultInterval)
	sends := func(want int) {
		t.Helper()
		if got := p.matching(func(l probeLine) bool { return l.Event == "send" }); len(got) != want {
			t.Fatalf("by %s the probe made %d sends, want %d: %+v", p.clock(t).Now, len(got), want, got)
		}
	}
	interval := func(n int, at time.Time) {
		t.Helper()
		p.step(t, at)
		if line := p.await(t, "its send", sent(n)); line.Result != probe.ResultAccepted || line.SentAt == nil || !line.SentAt.Equal(at) {
			t.Fatalf("send %d is %+v, want accepted at %s", n, line, at)
		}
		p.await(t, "its receipt", received(n))
		sends(n)
		require(t, p.scrape(t), series(probe.LastSendMetric), unix(at))
	}

	p.setClock(t, first.Add(-time.Nanosecond))
	sends(0)
	interval(1, first)
	p.setClock(t, second.Add(-time.Nanosecond))
	sends(1)
	interval(2, second)
}

// Each of the two sessions has a broker credential of its own: the sender's goes to the listener alone and
// the other session's to the hub alone. The environment also names an nkey seed that is no seed, which a
// probe that took the hub's credential from there would refuse.
func TestTheProbeSendsAsOneSessionAndHoldsAnother(t *testing.T) {
	t.Parallel()
	s := startStack(t, "sender")
	options := s.probeOn(t, probeBinary(t, true))
	options.env = append(options.env, bus.NkeySeedEnvVar+"=not a seed")
	p := startProbe(t, options)
	p.awaitSession(t)
	p.step(t, p.clock(t).Now.Add(probe.DefaultInterval))
	if line := p.await(t, "its receipt", received(1)); line.SourceSession != s.sender {
		t.Errorf("the receipt names %q as its source, want the sender %s", line.SourceSession, s.sender)
	}
	if !s.presented(s.sender) || s.presented(s.session) {
		t.Errorf("the listener was presented a token of the sender: %t, and of the session that it sends to: %t, want the sender's alone", s.presented(s.sender), s.presented(s.session))
	}
	if !s.signedIn(s.session) || s.signedIn(s.sender) {
		t.Errorf("the sender signed in at the hub: %t, and the session that it sends to: %t, want that session alone", s.signedIn(s.sender), s.signedIn(s.session))
	}
}

func TestTheProbeUsesTheListenerAndTheHubOfItsSettingsAlone(t *testing.T) {
	t.Parallel()
	named, other := startStack(t, "named"), startStack(t, "other")
	p := startProbe(t, named.probeOn(t, probeBinary(t, true)))
	p.awaitSession(t)
	p.step(t, p.clock(t).Now.Add(probe.DefaultInterval))
	p.await(t, "its receipt", received(1))
	if presented := other.broker.Presented(); len(presented) != 0 {
		t.Errorf("the other listener was presented %+v, want nothing", presented)
	}
	if logins := other.logins(); logins != 0 {
		t.Errorf("%d sessions signed in at the other hub, want none", logins)
	}
}

func TestTheProbeEndsWhereTheBrokerRefusesItsSender(t *testing.T) {
	t.Parallel()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_target","error_description":"this machine holds no such session"}`)
	}))
	t.Cleanup(broker.Close)
	options := probeAlone(t, probeBinary(t, false), "unknown")
	options.env = tradesWith(t, broker.URL)
	code, output := endedProbe(t, options)
	if code != exitFailed || !strings.Contains(output, options.sender) || !strings.Contains(output, "invalid_target") || strings.Contains(output, `"event":"listening"`) {
		t.Fatalf("the probe exited %d and wrote:\n%s\nwant exit %d naming %s and invalid_target, and no listening line", code, output, exitFailed, options.sender)
	}
}

// Each # TYPE line of the probe's /metrics, and the series of each sample there that carries labels, its name
// and labels without its value, is a line of testdata/served-series.txt, and each line of the file is one that
// the probe serves, from its start, before any send. With -update the test writes the file.
func TestTheProbeServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	body := startProbe(t, probeAlone(t, probeBinary(t, false), "series")).scrape(t)
	served, err := metricstest.ServedSeries(body)
	if err != nil {
		t.Fatalf("read /metrics: %v\n%s", err, body)
	}
	if *update {
		if err := os.WriteFile(servedSeriesFile, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", servedSeriesFile, err)
		}
		return
	}
	const again = "go test -run '^TestTheProbeServesEverySeriesOfItsList$' ./cmd/envoy-probe/ -update writes it"
	raw, err := os.ReadFile(servedSeriesFile)
	if err != nil {
		t.Fatalf("read %s (%s): %v", servedSeriesFile, again, err)
	}
	var listed []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" {
			listed = append(listed, line)
		}
	}
	if !slices.Equal(listed, served) {
		t.Errorf("the probe's /metrics differs from %s (%s):\nlisted:\n%s\nserved:\n%s", servedSeriesFile, again, strings.Join(listed, "\n"), strings.Join(served, "\n"))
	}
}

// A probe built with the maximum gauge's window at 10 s serves a receipt's time as its maximum for 10 s of its
// clock and 0 from then on. A probe of the ordinary window, two minutes, still serves it then.
func TestTheMaxWindowTakesItsBuildValue(t *testing.T) {
	t.Parallel()
	largest := series(probe.SendToReceiptMetric + "_max")
	for _, row := range []struct {
		name   string
		builds []string
		after  float64
	}{
		{"short", []string{"github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=10s"}, 0},
		{"ordinary", nil, 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startStack(t, "window"+row.name)
			p := startProbe(t, s.probeOn(t, probeBinary(t, true, row.builds...)))
			p.awaitSession(t)
			p.controlDo(t, "/test/holds/next", map[string]string{"path": probe.PathNativeSession, "age": "5s"})
			sentAt := p.clock(t).Now.Add(probe.DefaultInterval)
			p.step(t, sentAt)
			p.await(t, "the hold of its first message", held(1))
			observed := sentAt.Add(5 * time.Second)
			p.step(t, observed)
			if line := p.await(t, "the held receipt", received(1)); line.Seconds == nil || *line.Seconds != 5 {
				t.Fatalf("the held receipt is %+v, want it 5 s after its send", line)
			}
			require(t, p.scrape(t), largest, 5)
			p.setClock(t, observed.Add(10*time.Second-time.Nanosecond))
			require(t, p.scrape(t), largest, 5)
			p.setClock(t, observed.Add(10*time.Second))
			require(t, p.scrape(t), largest, row.after)
		})
	}
}

func TestTheControlAddressIsLoopbackOnly(t *testing.T) {
	t.Parallel()
	options := probeAlone(t, probeBinary(t, true), "control")
	for _, addr := range []string{"0.0.0.0:0", "192.0.2.1:0", "localhost:0"} {
		refused := options
		refused.env = append(slices.Clone(options.env), probe.ControlAddrSetting+"="+addr)
		code, output := endedProbe(t, refused)
		if code != exitRefused || !strings.Contains(output, probe.ControlAddrSetting) || !strings.Contains(output, "loopback") || strings.Contains(output, `"event":"listening"`) {
			t.Errorf("the probe with its control at %s exited %d and wrote:\n%s\nwant exit %d naming %s and no listening line", addr, code, output, exitRefused, probe.ControlAddrSetting)
		}
	}
	options.observed = true
	served := startProbe(t, options)
	host, _, err := net.SplitHostPort(strings.TrimPrefix(served.control, "http://"))
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		t.Fatalf("the probe serves its control at %s, want a loopback address", served.control)
	}
	served.clock(t)
}

func TestTheNormalProbeHasNoTestClockRoute(t *testing.T) {
	t.Parallel()
	p := startProbe(t, probeAlone(t, probeBinary(t, false), "normal"))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		request, err := http.NewRequestWithContext(testwait.Context(t), method, p.metrics+"/test/clock", strings.NewReader(`{"advance":"15s"}`))
		if err != nil {
			t.Fatal(err)
		}
		response, err := p.client.Do(request)
		if err != nil {
			t.Fatalf("%s /test/clock: %v", method, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /test/clock on the normal probe answered %d, want no route", method, response.StatusCode)
		}
	}
	p.scrape(t)
	if lines := p.matching(func(l probeLine) bool { return l.Server == "control" }); len(lines) != 0 {
		t.Fatalf("the normal probe names a control server: %+v", lines)
	}
}

func TestTheNormalProbeRefusesTheControlSetting(t *testing.T) {
	t.Parallel()
	options := probeAlone(t, probeBinary(t, false), "refuses")
	options.observed = true
	code, output := endedProbe(t, options)
	if code != exitRefused || !strings.Contains(output, probe.ControlAddrSetting) || !strings.Contains(output, observationTag) || strings.Contains(output, `"event":"listening"`) {
		t.Fatalf("the normal probe given %s exited %d and wrote:\n%s\nwant exit %d naming the setting and the observation build, and no listening line", probe.ControlAddrSetting, code, output, exitRefused)
	}
}

// Even an empty query or fragment delimiter changes where concatenated /v1 paths go. The refusal names the
// setting and never the URL, which can hold a password.
func TestTheProbeRefusesListenerURLQueryAndFragmentDelimiters(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"?", "?query=value", "#", "#fragment"} {
		t.Run(suffix, func(t *testing.T) {
			t.Parallel()
			password := id.New()
			listener := url.URL{Scheme: "http", Host: "listener.example", User: url.UserPassword("probe", password)}
			code, output := endedProbe(t, probeOptions{
				binary: probeBinary(t, false), listenerURL: listener.String() + suffix, natsURL: "nats://127.0.0.1:4222",
				sender: "ses_probe_url_sender", session: "ses_probe_url",
			})
			if code != exitRefused || !strings.Contains(output, probe.ListenerURLSetting) ||
				strings.Contains(output, password) || strings.Contains(output, "listener.example") || strings.Contains(output, `"event":"listening"`) {
				t.Fatalf("the probe with delimiter %q exited %d and wrote:\n%s\nwant exit %d naming only %s, and no listening line", suffix, code, output, exitRefused, probe.ListenerURLSetting)
			}
		})
	}
}

func endedProbe(t *testing.T, options probeOptions) (code int, output string) {
	t.Helper()
	cmd := exec.Command(options.binary)
	cmd.Env = probeEnvironment(options)
	ended := cmdtest.Start(t, "the probe "+options.session, cmd)
	ended.WaitExit(t, "its refusal to start")
	return ended.Cmd.ProcessState.ExitCode(), ended.Output.String()
}
