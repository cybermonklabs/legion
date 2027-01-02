package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/roundtrip"
)

const wireProxyAddress = "proxy.example.test:80"

type wireProbeCall struct {
	method, path, profile string
	status                int
}

type wireProbeStand struct {
	mu          sync.Mutex
	broker      map[string]int
	grants      int
	gitHub      []wireProbeCall
	unexpected  []string
	direct      []string
	metadata    *atomic.Int64
	grantStatus func(int) int
	readStatus  func(string, string) int
}

func (s *wireProbeStand) serveBroker(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path
	shown := path
	if strings.HasSuffix(path, ":generateIdToken") {
		shown = "{account}:generateIdToken"
	}
	s.mu.Lock()
	s.broker[r.Method+" "+shown]++
	s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && path == "/v1/settings":
		fmt.Fprint(w, `{"google_exchange_audience":"probe-stand"}`)
	case r.Method == http.MethodPost && strings.HasSuffix(path, ":generateIdToken"):
		fmt.Fprint(w, `{"token":"fixture-id-token"}`)
	case r.Method == http.MethodPost && path == "/v1/oauth/token":
		fmt.Fprint(w, `{"access_token":"fixture-access-token","token_type":"DPoP","expires_in":900,"credential_id":"fixture-credential"}`)
	case r.Method == http.MethodPost && (path == "/v1/enrollments" || path == "/v1/enrollments/fixture/renew"):
		fmt.Fprintf(w, `{"enrollment_id":"fixture","lease_expires_at":%q}`, time.Now().Add(15*time.Minute).Format(time.RFC3339Nano))
	case r.Method == http.MethodPost && path == "/v1/requests":
		s.mu.Lock()
		s.grants++
		call, status := s.grants, s.grantStatus
		s.mu.Unlock()
		switch status(call) {
		case http.StatusOK:
			fmt.Fprint(w, `{"request_id":"fixture","state":"granted","grant_id":"fixture"}`)
		case http.StatusForbidden:
			fmt.Fprint(w, `{"request_id":"fixture","state":"denied","detail":"requester-not-listed"}`)
		default:
			http.Error(w, `{"code":"UNAVAILABLE"}`, http.StatusServiceUnavailable)
		}
	case r.Method == http.MethodPost && path == "/v1/grants/fixture/values":
		names := make([]string, 0, len(brokertokens.Profiles))
		for _, profile := range brokertokens.Profiles {
			names = append(names, fmt.Sprintf(`%q:{"value":%q}`, profile, profile))
		}
		fmt.Fprintf(w, `{"airlock":{"proxy_password":"fixture-password","names":{%s}}}`, strings.Join(names, ","))
	default:
		http.NotFound(w, r)
	}
}

func (s *wireProbeStand) serveProxy(server net.Conn) error {
	defer server.Close()
	req, err := http.ReadRequest(bufio.NewReader(server))
	if err != nil {
		return fmt.Errorf("proxy received an invalid request: %w", err)
	}
	profile, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	repo, ok := strings.CutPrefix(req.URL.Path, "/repos/")
	recorder := httptest.NewRecorder()
	if req.Method != http.MethodGet || !ok || !req.URL.IsAbs() || !slices.Contains(brokertokens.Profiles, profile) {
		s.mu.Lock()
		s.unexpected = append(s.unexpected, fmt.Sprintf("%s %s profile %q", req.Method, req.URL.Path, profile))
		s.mu.Unlock()
		recorder.WriteHeader(http.StatusBadRequest)
	} else {
		recorder.WriteHeader(s.readStatus(repo, profile))
	}
	response := recorder.Result()
	s.mu.Lock()
	s.gitHub = append(s.gitHub, wireProbeCall{method: req.Method, path: req.URL.Path, profile: profile, status: response.StatusCode})
	s.mu.Unlock()
	response.Close = true
	if err := response.Write(server); err != nil {
		return fmt.Errorf("proxy could not answer: %w", err)
	}
	return nil
}

func (s *wireProbeStand) counts() (wireCounts, []string, []string, map[string]int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := wireCounts{other: map[string]int{}}
	for _, call := range s.gitHub {
		counts.add(call.method, call.path, call.status)
	}
	return counts, slices.Clone(s.direct), slices.Clone(s.unexpected), maps.Clone(s.broker), s.grants
}

func withWireProbeStand(t *testing.T, run func(*testing.T, *wireProbeStand, bootConfig, *auth.AppConfig)) {
	t.Helper()
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	boot, app := brokerBoot(rig, mergebot.ModeLand), brokerApp(t)
	var metadataReads atomic.Int64
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/token" || r.Header.Get("Metadata-Flavor") != "Google" {
			http.NotFound(w, r)
			return
		}
		metadataReads.Add(1)
		w.Header().Set("Connection", "close")
		w.Header().Set("Metadata-Flavor", "Google")
		fmt.Fprint(w, `{"access_token":"fixture-metadata-token","expires_in":3600,"token_type":"Bearer"}`)
	}))
	t.Cleanup(metadata.Close)
	t.Setenv("GCE_METADATA_HOST", metadata.Listener.Addr().String())
	boot.GitHubAPIBase = "http://" + brokerGitHubHost
	boot.MergeBotBroker.BrokerURL = "https://broker.example.test"
	boot.MergeBotBroker.IAMCredentialsURL = "https://iam.example.test"
	boot.MergeBotBroker.ProxyURL = "http://proxy.example.test"
	synctest.Test(t, func(t *testing.T) {
		stand := &wireProbeStand{
			broker:      map[string]int{},
			metadata:    &metadataReads,
			grantStatus: func(int) int { return http.StatusOK },
			readStatus:  func(string, string) int { return http.StatusOK },
		}
		boot.MergeBotBroker.HTTP = &http.Client{Transport: roundtrip.Handler(http.HandlerFunc(stand.serveBroker))}
		original := http.DefaultTransport
		transport := original.(*http.Transport).Clone()
		defer func() { http.DefaultTransport = original }()
		transport.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != wireProxyAddress {
				stand.mu.Lock()
				stand.direct = append(stand.direct, addr)
				stand.mu.Unlock()
				return nil, fmt.Errorf("unexpected proxy address %q", addr)
			}
			client, server := net.Pipe()
			go func() {
				if err := stand.serveProxy(server); err != nil {
					t.Error(err)
				}
			}()
			return client, nil
		}
		http.DefaultTransport = transport
		run(t, stand, boot, app)
	})
}

func wireWriterOptions() []githubapp.Option {
	counter := newDispatchGitHubCounter(io.Discard)
	counter.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	return []githubapp.Option{githubapp.WithRateCounter(counter), githubapp.WithConditionalReads(githubapp.NewConditionalReads())}
}

func TestMergeBotBrokerProbeStandCountsEveryRequestOnTheWire(t *testing.T) {
	withWireProbeStand(t, func(t *testing.T, stand *wireProbeStand, boot bootConfig, _ *auth.AppConfig) {
		proxied := http.DefaultTransport.(*http.Transport).Clone()
		proxied.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: wireProxyAddress})
		client := &http.Client{Transport: proxied}
		for _, sent := range []struct{ method, path string }{
			{http.MethodGet, "/repos/" + brokerBotRepo},
			{http.MethodPut, "/repos/" + brokerBotRepo + "/pulls/7/merge"},
			{http.MethodPost, "/app/installations/7/access_tokens"},
		} {
			request, err := http.NewRequestWithContext(t.Context(), sent.method, boot.GitHubAPIBase+sent.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+brokertokens.GITHUB_MERGE_BOT_LAND)
			response, err := client.Do(request)
			if err != nil {
				t.Fatalf("control: %s %s through the stand's proxy: %v", sent.method, sent.path, err)
			}
			_ = response.Body.Close()
		}
		unproxied := http.DefaultTransport.(*http.Transport).Clone()
		unproxied.Proxy = nil
		direct := &http.Client{Transport: unproxied}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, boot.GitHubAPIBase+"/repos/"+brokerBotRepo, nil)
		if err != nil {
			t.Fatal(err)
		}
		if response, err := direct.Do(request); err == nil {
			_ = response.Body.Close()
			t.Fatal("control: a request that skips the proxy reached an answer")
		}
		proxied.CloseIdleConnections()
		unproxied.CloseIdleConnections()
		synctest.Wait()
		counts, dialed, _, _, _ := stand.counts()
		if counts.total != 3 || counts.writes != 1 || counts.mints != 1 || len(dialed) != 1 {
			t.Errorf("control: a GET, a PUT and a token mint through the proxy and a direct dial counted as %s, direct %v; want 3 requests, 1 write, 1 mint and 1 direct dial", counts, dialed)
		}
	})
}

// Dispatch's merge-bot start and its writes, through the broker probe stand's proxy, send no more
// GitHub requests and broker grant requests than main in each outage of
// TestMergeBotBrokerProbeRequests. Main's counts are the least of 3 runs of this test at main.
func TestMergeBotBrokerProbeRequestsOnTheWire(t *testing.T) {
	for _, row := range []struct {
		name       string
		window     time.Duration
		grantDown  bool
		mainGitHub int
		mainGrants int
	}{
		{"broker-2h", 2 * time.Hour, true, 0, 132},
		{"github-2h", 2 * time.Hour, false, 131, 64},
		{"broker-25h", 25 * time.Hour, true, 0, 1584},
		{"github-25h", 25 * time.Hour, false, 1582, 789},
	} {
		t.Run(row.name, func(t *testing.T) {
			withWireProbeStand(t, func(t *testing.T, stand *wireProbeStand, boot bootConfig, app *auth.AppConfig) {
				if row.grantDown {
					stand.grantStatus = func(int) int { return http.StatusServiceUnavailable }
				} else {
					stand.readStatus = func(_, _ string) int { return http.StatusBadGateway }
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				type result struct {
					writer mergeBotWriter
					err    error
				}
				opened := make(chan result, 1)
				broker := brokerOf(t, boot)
				began := time.Now()
				go func() {
					writer, err := openMergeBotWriter(ctx, clock.Real(), boot, app, []string{brokerBotRepo}, broker, slog.New(slog.DiscardHandler), wireWriterOptions()...)
					opened <- result{writer, err}
				}()
				var bot *mergebot.Bot
				writes := 0
				openedAt := "never"
				for elapsed := time.Minute; elapsed < row.window; elapsed += 2 * time.Minute {
					time.Sleep(time.Minute)
					synctest.Wait()
					if opened != nil {
						select {
						case r := <-opened:
							if r.err != nil {
								t.Fatalf("the writer ended before the outage window: %v", r.err)
							}
							openedAt = time.Since(began).String()
							bot = newMergeBot(boot, nil, nil, core.Deps{}, nil, r.writer, nil)
							opened = nil
						default:
						}
					}
					if bot != nil {
						writes++
						if _, err := bot.Tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil {
							t.Error("a write acquired a grant during the outage")
						}
					}
					time.Sleep(time.Minute)
				}
				stop()
				if opened != nil {
					if r := <-opened; !errors.Is(r.err, context.Canceled) {
						t.Errorf("writer at the end of the window = %v, want startup canceled", r.err)
					}
				}
				synctest.Wait()
				counts, dialed, unexpected, brokerCalls, grants := stand.counts()
				t.Logf("WIRE path=%s window=%s github{%s} direct_dials=%d broker_grants=%d broker=%v metadata_reads=%d write_attempts=%d writer_opened=%s",
					row.name, row.window, counts, len(dialed), grants, brokerCalls, stand.metadata.Load(), writes, openedAt)
				if len(unexpected) > 0 || len(dialed) > 0 {
					t.Errorf("requests past the probe GETs: through the proxy %v, direct dials %v", unexpected, dialed)
				}
				if row.grantDown && grants == 0 || !row.grantDown && counts.total == 0 {
					t.Errorf("%s: the stand counted no request of the failing side, so this count says nothing", row.name)
				}
				if counts.total > row.mainGitHub || grants > row.mainGrants {
					t.Errorf("%s: %d GitHub requests and %d broker grant requests, want at most main's %d and %d", row.name, counts.total, grants, row.mainGitHub, row.mainGrants)
				}
			})
		})
	}
}

const wireStartOutage = 10

// TestManyRepositoryBrokerOutagesOnTheWire checks that Dispatch's merge-bot and label starts with
// many repositories, through the broker probe stand's proxy, send no more GitHub requests and
// broker grant requests than main on the review's two many-repository outages, with a write every
// minute: 30 land-mode repositories whose checks profile goes unanswered after the start's
// outage, and 40 gated repositories in a flapping label outage, where acme/a answers and acme/b
// does not until second 365, then acme/a stops answering and the rest answer. Main's counts are
// the least of 3 runs of this test at main, or, for the flapping rows' GitHub requests at 1 and 2
// hours, main's least from its longest waits, 77 and 137, which are lower. The recovery must go
// on too: each row needs the start's reads and at least one read for each 2 minutes after the
// writer opens, less one.
func TestManyRepositoryBrokerOutagesOnTheWire(t *testing.T) {
	const flip = 365 * time.Second
	for _, row := range []struct {
		name       string
		window     time.Duration
		labels     bool
		mainGitHub int
		mainGrants int
	}{
		{"checks-30-1h", time.Hour, false, 67, 44},
		{"checks-30-2h", 2 * time.Hour, false, 130, 75},
		{"flapping-40-485s", 485 * time.Second, true, 26, 5},
		{"flapping-40-1h", time.Hour, true, 77, 32},
		{"flapping-40-2h", 2 * time.Hour, true, 137, 64},
	} {
		t.Run(row.name, func(t *testing.T) {
			withWireProbeStand(t, func(t *testing.T, stand *wireProbeStand, boot bootConfig, app *auth.AppConfig) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				type result struct {
					write func() error
					err   error
				}
				opened := make(chan result, 1)
				broker := brokerOf(t, boot)
				start := time.Now()
				if row.labels {
					gated := []string{"acme/a", "acme/b"}
					for i := 1; i <= 38; i++ {
						gated = append(gated, fmt.Sprintf("acme/c%02d", i))
					}
					stand.readStatus = func(repo, _ string) int {
						flipped := time.Since(start) >= flip
						if repo == gated[0] && flipped || repo == gated[1] && !flipped {
							return http.StatusServiceUnavailable
						}
						return http.StatusOK
					}
					go func() {
						labels, err := newMergeWindowLabels(ctx, broker, app, boot.GitHubAPIBase, gated, wireWriterOptions()...)
						opened <- result{func() error {
							_, err := labels.AddHeld(ctx, gated[0], 7)
							return err
						}, err}
					}()
				} else {
					repos := []string{brokerBotRepo}
					for i := 1; i < 30; i++ {
						repo := fmt.Sprintf("acme/land-%02d", i)
						repos = append(repos, repo)
						boot.MergeBotModes[repo] = mergebot.ModeLand
					}
					stand.grantStatus = func(call int) int {
						if call <= wireStartOutage {
							return http.StatusServiceUnavailable
						}
						return http.StatusOK
					}
					stand.readStatus = func(_, profile string) int {
						if profile == brokertokens.GITHUB_DISPATCH_CHECKS {
							return http.StatusBadGateway
						}
						return http.StatusOK
					}
					go func() {
						writer, err := openMergeBotWriter(ctx, clock.Real(), boot, app, repos, broker, slog.New(slog.DiscardHandler), wireWriterOptions()...)
						bot := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil)
						opened <- result{func() error {
							_, err := bot.Tokens.StagingAccess(ctx, brokerBotRepo, false)
							return err
						}, err}
					}()
				}
				var write func() error
				writes := 0
				openedAt, openedIn := "never", row.window
				for at := time.Minute; at < row.window; at += time.Minute {
					time.Sleep(time.Until(start.Add(at)))
					synctest.Wait()
					if write == nil {
						select {
						case r := <-opened:
							if r.err != nil {
								t.Fatalf("the start ended before the outage window: %v", r.err)
							}
							write, openedIn = r.write, time.Since(start)
							openedAt = openedIn.String()
						default:
						}
					}
					if write != nil {
						writes++
						if err := write(); err == nil {
							t.Error("a write was sent during the outage")
						}
					}
				}
				time.Sleep(time.Until(start.Add(row.window)))
				synctest.Wait()
				counts, dialed, unexpected, brokerCalls, grants := stand.counts()
				stop()
				if write == nil {
					if r := <-opened; !errors.Is(r.err, context.Canceled) {
						t.Errorf("start at the end of the window = %v, want it canceled", r.err)
					}
				}
				synctest.Wait()
				t.Logf("WIRE path=%s window=%s github{%s} direct_dials=%d broker_grants=%d broker=%v write_attempts=%d opened=%s",
					row.name, row.window, counts, len(dialed), grants, brokerCalls, writes, openedAt)
				if len(unexpected) > 0 || len(dialed) > 0 {
					t.Errorf("requests past the probe GETs: through the proxy %v, direct dials %v", unexpected, dialed)
				}
				startReads := 0
				if row.labels {
					startReads = 2 * brokerStartupProbeCap
				}
				least := startReads + int((row.window-openedIn)/brokerRecoverySpacing) - 1
				if counts.total == 0 || grants == 0 || counts.total < least {
					t.Errorf("%s: the stand counted %d GitHub requests and %d grant requests, want at least %d: the start's %d reads and a read for each %s after the writer opened at %s, less one",
						row.name, counts.total, grants, least, startReads, brokerRecoverySpacing, openedAt)
				}
				if counts.total > row.mainGitHub || grants > row.mainGrants {
					t.Errorf("%s: %d GitHub requests and %d broker grant requests, want at most main's %d and %d", row.name, counts.total, grants, row.mainGitHub, row.mainGrants)
				}
			})
		})
	}
}
