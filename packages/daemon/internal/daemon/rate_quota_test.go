package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrateevents"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestGitHubQuotaMetricsObservesBootAndWorkflowResponses(t *testing.T) {
	allowSecondary := make(chan struct{})
	var startupReads atomic.Int32
	github := rateStandInWithAnswer(t, quotaFixtureInstallations(), func(w http.ResponseWriter, r *http.Request, installation rateInstallation, reset time.Time) bool {
		if installation.id != "77" {
			return false
		}
		switch r.URL.Path {
		case "/repos/acme/widgets":
			if startupReads.Add(1) != 1 {
				return false
			}
			counterHeaders(w, "core", 4100, reset)
			fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
		case "/repos/acme/widgets/pulls/71":
			counterHeaders(w, "core", 4685, reset.Add(2*time.Minute))
			fmt.Fprint(w, `{"number":71}`)
		case "/repos/acme/widgets/pulls/72":
			counterHeaders(w, "core", 1200, reset)
			fmt.Fprint(w, `{"number":72}`)
		case "/repos/acme/widgets/pulls/73":
			counterHeaders(w, "core", 1200, reset)
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		case "/graphql":
			counterHeaders(w, "graphql", 5000, reset)
			fmt.Fprint(w, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`)
		case "/repos/acme/widgets/actions/workflows":
			select {
			case <-allowSecondary:
			case <-r.Context().Done():
				return true
			}
			counterHeaders(w, "core", 1200, reset)
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
		default:
			return false
		}
		return true
	})
	cfg, o, runtime := quotaWorkflowFixture(t, github, "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR=127.0.0.1:0")
	seedQuotaBootRepository(t, cfg)
	o.listen = func(network, address string) (net.Listener, error) {
		if startupReads.Load() == 0 {
			t.Error("the fixture made no authenticated repository read before the API listener was taken")
		}
		return heldListen(network, address)
	}
	var logs testlog.Buffer
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))

	addresses := loggedMessages(t, logs.String(), "github quota metrics listening")
	if len(addresses) != 1 {
		t.Fatalf("quota listener startup messages = %v; want one with the bound address", addresses)
	}
	address, _ := addresses[0]["address"].(string)
	if address == "" || address == "127.0.0.1:0" {
		t.Fatalf("the quota listener did not report its bound address: %q", address)
	}
	if status, _ := quotaHTTP(t, d, address, "/healthz"); status != http.StatusNotFound {
		t.Errorf("healthz on quota listener = %d, want 404", status)
	}
	if status, _ := quotaHTTP(t, d, address, "/legion/v1/state"); status != http.StatusNotFound {
		t.Errorf("daemon API on quota listener = %d, want 404 even with the operator bearer", status)
	}
	if status, _ := quotaHTTP(t, d, address, "/./metrics"); status != http.StatusNotFound {
		t.Errorf("noncanonical quota route = %d, want 404", status)
	}
	if status, _ := d.request(http.MethodGet, "/metrics", nil, true); status != http.StatusNotFound {
		t.Errorf("metrics on daemon API = %d, want 404", status)
	}

	lease, err := runtime.apps.ReadToken(testwait.Context(t), appauth.Implement, "acme")
	if err != nil || lease.Installation != "77" {
		t.Fatalf("read token from the daemon's implement App = installation %q, %v; want 77", lease.Installation, err)
	}
	client := githubrest.Client{Token: lease.Token, API: github.url + "/repos/acme/widgets"}
	for _, pull := range []string{"/pulls/71", "/pulls/72"} {
		if err := client.Get(testwait.Context(t), pull, nil); err != nil {
			t.Fatalf("GET %s through the daemon's REST transport: %v", pull, err)
		}
	}
	var permission *githubrest.Answer
	if err := client.Get(testwait.Context(t), "/pulls/73", nil); !errors.As(err, &permission) || permission.Status != http.StatusForbidden || !strings.Contains(err.Error(), "Resource not accessible by integration") {
		t.Fatalf("ordinary permission refusal = %v, want the upstream 403 with its body", err)
	}
	text := scrapeDaemonQuota(t, d, address)
	for _, row := range []struct {
		slot                   string
		reset                  time.Time
		used, remaining, ratio float64
	}{
		{"0", github.start.Add(time.Hour), 4100, 900, 0.82},
		{"1", github.start.Add(time.Hour + 2*time.Minute), 4685, 315, 0.937},
	} {
		labels := []string{`installation="77"`, `resource="core"`, `source="response"`, `window_slot="` + row.slot + `"`}
		for family, want := range map[string]float64{
			"used": row.used, "remaining": row.remaining, "limit": 5000,
			"utilization_ratio": row.ratio, "reset_timestamp_seconds": float64(row.reset.Unix()),
		} {
			if got := quotaMetric(t, text, family, labels...); got != want {
				t.Errorf("%s in slot %s = %v, want %v", family, row.slot, got, want)
			}
		}
	}
	if strings.Contains(text, "github_api_rate_limit_last_refusal_timestamp_seconds{") {
		t.Errorf("ordinary permission 403 was reported as a quota refusal:\n%s", text)
	}

	queryClient := githubrest.Client{Token: lease.Token, API: githubrest.GraphQLEndpoint(github.url)}
	var refused *githubrest.Answer
	if err := queryClient.GraphQL(testwait.Context(t), "query { viewer { login } }", nil, nil); !errors.As(err, &refused) || !refused.RateLimited {
		t.Fatalf("typed GraphQL refusal = %v, want the client to report a rate limit", err)
	}
	text = scrapeDaemonQuota(t, d, address)
	if at := quotaMetric(t, text, "last_refusal_timestamp_seconds", `installation="77"`, `resource="graphql"`, `source="response"`, `class="primary"`); at < float64(github.start.Unix()) || at > float64(time.Now().Unix()) {
		t.Errorf("GraphQL refusal time = %v, want a timestamp from this boot", at)
	}

	close(allowSecondary)
	testwait.Eventually(t, "the rate reader to handle installation 77's secondary refusal", func() bool {
		for _, line := range rateLines(t, logs.String()) {
			if line.InstallationID == "77" && strings.Contains(line.Error, "secondary rate limit holds installation 77") {
				return true
			}
		}
		return false
	})
	if got := github.callsTo("77", "/rate_limit"); got != 0 {
		t.Errorf("the local hold let the reader make %d GET /rate_limit calls, want none", got)
	}
	text = scrapeDaemonQuota(t, d, address)
	if at := quotaMetric(t, text, "last_refusal_timestamp_seconds", `installation="77"`, `resource="core"`, `source="response"`, `class="secondary"`); at < float64(github.start.Unix()) || at > float64(time.Now().Unix()) {
		t.Errorf("secondary refusal time = %v, want a timestamp from this boot", at)
	}
	if got := strings.Count(text, "github_api_rate_limit_last_refusal_timestamp_seconds{"); got != 2 {
		t.Errorf("got %d quota refusal series, want the typed GraphQL refusal and the upstream secondary 403:\n%s", got, text)
	}

	d.stop()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err == nil {
		conn.Close()
		t.Fatal("the quota listener still accepts connections after its daemon stopped")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("dial after caller stop = %v, want connection refused", err)
	}
}

func TestAHeldBootServesItsGitHubQuotaReadsItsRatesAndPublishesThem(t *testing.T) {
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	github := rateStandInFor(t, quotaFixtureInstallations())
	url := workflowNATS(t)
	streams, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	readRateLane(t, streams)
	cfg := workflowConfig(t, url)
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: github.key},
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.githubAPI, o.appCalls = github.url, quickAppMints()
	o.environ = tmuxBootEnviron(cfg.StateDir, gitHubQuotaListenAddrVariable+"=127.0.0.1:0")
	tick := make(chan time.Time, 1)
	o.rateEventsFirstTick = tick
	held := make(chan struct{})
	o.holdCatchUp = func(ctx context.Context) {
		close(held)
		<-ctx.Done()
	}
	var logs testlog.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(&logs, nil)), bootEnviron(cfg, o)) }()
	defer func() {
		cancel()
		if err := testwait.Receive(t, "the daemon's run to return", done); err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	testwait.Receive(t, "the boot to reach its catch-up", held)

	addresses := loggedMessages(t, logs.String(), "github quota metrics listening")
	if len(addresses) != 1 {
		t.Fatalf("quota listener startup messages with the catch-up held = %v; want one with the bound address", addresses)
	}
	address, _ := addresses[0]["address"].(string)
	testwait.Eventually(t, "a github_rate_reading line for installation 77 with the catch-up held", func() bool {
		return slices.ContainsFunc(rateLines(t, logs.String()), func(line rateLine) bool { return line.InstallationID == "77" && line.Error == "" })
	})
	probe := daemon{t: t, base: "http://" + address, client: pollClient}
	status, body := probe.request(http.MethodGet, "/metrics", nil, false)
	if status != http.StatusOK || !strings.Contains(string(body), `installation="77"`) {
		t.Fatalf("GET /metrics with the catch-up held = %d, want 200 with installation 77's rate read:\n%s", status, body)
	}
	tick <- time.Now().Truncate(githubrateevents.Interval).Add(githubrateevents.Interval)
	const noneSubject = "notifications.envoy.github_rate._none.legion-daemon"
	testwait.Eventually(t, "a github_rate message on "+noneSubject+" with the catch-up held", func() bool {
		return len(onSubject(storedRates(t, streams), noneSubject)) > 0
	})
	select {
	case err := <-done:
		t.Fatalf("the daemon returned (%v) while its catch-up was held", err)
	default:
	}
}

func TestABootHeldOnARateLimitedKeyProofServesTheRefusal(t *testing.T) {
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	github := rateStandInFor(t, quotaFixtureInstallations())
	began := time.Now()
	github.spendLists(began.Add(time.Hour))
	cfg, o, _ := quotaWorkflowFixture(t, github, gitHubQuotaListenAddrVariable+"=127.0.0.1:0")
	var logs testlog.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(&logs, nil)), bootEnviron(cfg, o)) }()
	defer func() {
		cancel()
		if err := testwait.Receive(t, "the daemon's run to return", done); err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	testwait.Eventually(t, "the boot to wait out the key proof's rate limit", func() bool {
		return len(loggedLines(t, logs.String(), rateLimitWaitLine)) > 0
	})
	addresses := loggedMessages(t, logs.String(), "github quota metrics listening")
	if len(addresses) != 1 {
		t.Fatalf("quota listener startup messages while the key proof waits = %v; want one with the bound address", addresses)
	}
	address, _ := addresses[0]["address"].(string)
	probe := daemon{t: t, base: "http://" + address, client: pollClient}
	status, body := probe.request(http.MethodGet, "/metrics", nil, false)
	if status != http.StatusOK {
		t.Fatalf("GET /metrics while the key proof waits = %d: %s", status, body)
	}
	var refused []string
	for line := range strings.Lines(string(body)) {
		if strings.HasPrefix(line, "github_api_rate_limit_last_refusal_timestamp_seconds{") && strings.Contains(line, `resource="core"`) && strings.Contains(line, `class="primary"`) {
			refused = append(refused, line)
		}
	}
	if len(refused) != 1 {
		t.Fatalf("primary core refusal series while the key proof waits = %v, want the key proof's one:\n%s", refused, body)
	}
	_, value, _ := strings.Cut(strings.TrimSpace(refused[0]), "} ")
	if at, err := strconv.ParseFloat(value, 64); err != nil || at < float64(began.Unix()) || at > float64(time.Now().Unix()) {
		t.Errorf("the refusal's time = %q (%v), want a timestamp from this boot", value, err)
	}
}

func TestGitHubQuotaMetricsDoesNotListenUnlessConfigured(t *testing.T) {
	github := rateStandInFor(t, quotaFixtureInstallations())
	cfg, o, _ := quotaWorkflowFixture(t, github)
	var logs testlog.Buffer
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
	if status, _ := d.request(http.MethodGet, "/metrics", nil, true); status != http.StatusNotFound {
		t.Errorf("metrics on daemon API without quota config = %d, want 404", status)
	}
	if starts := loggedMessages(t, logs.String(), "github quota metrics listening"); len(starts) != 0 {
		t.Errorf("daemon opened a quota listener without an address: %v", starts)
	}
}

func TestGitHubQuotaMetricsRefusesStartupOnOccupiedPort(t *testing.T) {
	holding, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holding.Close() })
	address := holding.Addr().String()
	github := rateStandInFor(t, quotaFixtureInstallations())
	cfg, o, _ := quotaWorkflowFixture(t, github, "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR="+address)
	err = quotaBootUntilServing(t, cfg, o)
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR") || !strings.Contains(err.Error(), address) {
		t.Fatalf("boot with quota port occupied = %v; want address in use naming the setting and address", err)
	}
}

func TestGitHubQuotaMetricsReleasesItsPortAfterAPIBindFails(t *testing.T) {
	holding, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := holding.Addr().String()
	if err := holding.Close(); err != nil {
		t.Fatal(err)
	}
	github := rateStandInFor(t, quotaFixtureInstallations())
	cfg, o, _ := quotaWorkflowFixture(t, github, gitHubQuotaListenAddrVariable+"="+address)
	var apiBindAttempted bool
	o.listen = func(network, _ string) (net.Listener, error) {
		apiBindAttempted = true
		return net.Listen(network, address)
	}
	if err := quotaBootUntilServing(t, cfg, o); !apiBindAttempted || !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("API bind attempted=%t, err=%v; want the already-bound quota port to refuse it", apiBindAttempted, err)
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("quota port not released after the API bind failed: %v", err)
	}
	listener.Close()
}

func TestGitHubQuotaMetricsRefusesWithoutOwnedCountingTransport(t *testing.T) {
	t.Run("no workflow", func(t *testing.T) {
		cfg := testConfig(t)
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.environ = tmuxBootEnviron(cfg.StateDir, "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR=127.0.0.1:0")
		requireNoQuotaProducer(t, cfg, o)
	})
	t.Run("supplied token source", func(t *testing.T) {
		github := rateStandInFor(t, quotaFixtureInstallations())
		cfg, o, _ := quotaWorkflowFixture(t, github, "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR=127.0.0.1:0")
		o.workflowTokens = loginTokens{appauth.Implement: "fixture-implement[bot]", appauth.Review: "fixture-review[bot]"}
		requireNoQuotaProducer(t, cfg, o)
	})
}

func requireNoQuotaProducer(t *testing.T, cfg config.Config, o overrides) {
	t.Helper()
	if err := quotaBootUntilServing(t, cfg, o); err == nil || !strings.Contains(err.Error(), "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR") || !strings.Contains(err.Error(), "counting transport") {
		t.Fatalf("boot configured to scrape without a counting transport = %v; want a refusal", err)
	}
}

func quotaBootUntilServing(t *testing.T, cfg config.Config, o overrides) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	o.beforeServingLatched = func(context.Context) { cancel() }
	return run(ctx, cfg, quietLogger(), bootEnviron(cfg, o))
}

func quotaFixtureInstallations() map[string][]rateInstallation {
	return map[string][]rateInstallation{
		"1": {{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
		"2": {{id: "87", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
	}
}

func quotaWorkflowFixture(t *testing.T, github *rateGitHub, env ...string) (config.Config, overrides, *built) {
	t.Helper()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: github.key},
	}
	runtime := &built{}
	o := fakeRuntime(fake.NewRuntime(), runtime)
	o.githubAPI, o.appCalls = github.url, quickAppMints()
	o.environ = tmuxBootEnviron(cfg.StateDir, env...)
	return cfg, o, runtime
}

func seedQuotaBootRepository(t *testing.T, cfg config.Config) {
	t.Helper()
	issue := runningRoot(cfg.Project+"-1", phase.Held)
	issue.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
	putPreviousRun(t, cfg, previousRun{issues: []record.Issue{issue}})
	ctx := testwait.Context(t)
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if tag, err := st.Pool().Exec(ctx, `update issues set github_repo = '' where key = $1`, issue.Key); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the unnamed repository for boot: %v (%d rows)", err, tag.RowsAffected())
	}
}

func quotaHTTP(t *testing.T, d *daemon, address, path string) (int, string) {
	t.Helper()
	probe := daemon{t: t, base: "http://" + address, client: d.client}
	status, body := probe.request(http.MethodGet, path, nil, true)
	return status, string(body)
}

func scrapeDaemonQuota(t *testing.T, d *daemon, address string) string {
	t.Helper()
	status, text := quotaHTTP(t, d, address, "/metrics")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d: %s", status, text)
	}
	return text
}

func quotaMetric(t *testing.T, text, family string, want ...string) float64 {
	t.Helper()
	var samples []string
	for line := range strings.Lines(text) {
		labels, ok := strings.CutPrefix(line, "github_api_rate_limit_"+family+"{")
		if !ok {
			continue
		}
		labelSet, value, _ := strings.Cut(labels, "}")
		got := strings.Split(labelSet, ",")
		if len(got) == len(want) && !slices.ContainsFunc(want, func(label string) bool { return !slices.Contains(got, label) }) {
			samples = append(samples, strings.TrimSpace(value))
		}
	}
	if len(samples) != 1 {
		t.Fatalf("found %d %s samples for %v, want one:\n%s", len(samples), family, want, text)
	}
	value, err := strconv.ParseFloat(samples[0], 64)
	if err != nil {
		t.Fatalf("parse %s sample %q: %v", family, samples[0], err)
	}
	return value
}
