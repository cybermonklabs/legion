package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

type labelStand struct {
	rig    *ciphertest.AccountSessionRig
	mu     sync.Mutex
	labels map[string][]string
	writes []string
}

func (s *labelStand) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	profile := s.rig.TokenProfile(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	if profile != brokertokens.GITHUB_MERGE_WINDOW_LABEL {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	}
	path := strings.TrimPrefix(req.URL.EscapedPath(), "/repos/")
	issue, rest, labelled := strings.Cut(path, "/labels")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case req.Method == http.MethodGet && !labelled:
		_ = json.NewEncoder(w).Encode(map[string]string{"full_name": path})
		return
	case req.Method == http.MethodPost && labelled && rest == "":
		var body struct {
			Labels []string `json:"labels"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, label := range body.Labels {
			if !slices.Contains(s.labels[issue], label) {
				s.labels[issue] = append(s.labels[issue], label)
			}
		}
	case req.Method == http.MethodDelete && labelled && rest == "/merge-window:held":
		at := slices.Index(s.labels[issue], mergewindow.HeldLabel)
		if at < 0 {
			http.Error(w, `{"message":"Label does not exist"}`, http.StatusNotFound)
			return
		}
		s.labels[issue] = slices.Delete(s.labels[issue], at, at+1)
	default:
		http.Error(w, "unexpected "+req.Method+" "+req.URL.Path, http.StatusBadRequest)
		return
	}
	s.writes = append(s.writes, req.Method+" "+issue)
	answer := make([]map[string]string, len(s.labels[issue]))
	for i, label := range s.labels[issue] {
		answer[i] = map[string]string{"name": label}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func labelRig(t *testing.T) (*ciphertest.AccountSessionRig, *labelStand, *brokertokens.Client) {
	t.Helper()
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	stand := &labelStand{rig: rig, labels: map[string][]string{"acme/widgets/issues/7": {"priority"}}}
	rig.Upstream("api.github.test", stand)
	return rig, stand, rigBroker(t, rig)
}

func rigBroker(t *testing.T, rig *ciphertest.AccountSessionRig) *brokertokens.Client {
	t.Helper()
	return brokerOf(t, bootConfig{MergeBotBroker: brokertokens.Config{
		BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, Account: rig.Account, IAMCredentialsURL: rig.IAMURL,
	}})
}

// The window's label writer adds and removes merge-window:held through the airlock proxy with the
// token of GITHUB_MERGE_WINDOW_LABEL, answers the labels GitHub holds after each write, and answers
// a removal of a label the pull request does not hold as mergewindow.ErrHeldLabelAbsent.
func TestMergeWindowLabelsWriteThroughTheLabelProfile(t *testing.T) {
	// Not parallel: ciphertest.NewAccountSessionRig points the metadata host at its stand with t.Setenv.
	_, stand, broker := labelRig(t)
	labels, err := newMergeWindowLabels(t.Context(), broker, brokerApp(t), "https://api.github.test", []string{"acme/widgets"})
	if err != nil {
		t.Fatalf("the label writer of a gated window: %v", err)
	}
	added, err := labels.AddHeld(t.Context(), "acme/widgets", 7)
	if err != nil || !slices.Equal(added, []string{"priority", mergewindow.HeldLabel}) {
		t.Fatalf("AddHeld = %v, %v; want [priority %s]", added, err, mergewindow.HeldLabel)
	}
	removed, err := labels.RemoveHeld(t.Context(), "acme/widgets", 7)
	if err != nil || !slices.Equal(removed, []string{"priority"}) {
		t.Fatalf("RemoveHeld = %v, %v; want [priority]", removed, err)
	}
	if _, err := labels.RemoveHeld(t.Context(), "acme/widgets", 7); !errors.Is(err, mergewindow.ErrHeldLabelAbsent) {
		t.Fatalf("RemoveHeld of a label the pull request does not hold = %v; want ErrHeldLabelAbsent", err)
	}
	stand.mu.Lock()
	defer stand.mu.Unlock()
	if want := []string{"POST acme/widgets/issues/7", "DELETE acme/widgets/issues/7"}; !slices.Equal(stand.writes, want) {
		t.Fatalf("GitHub took the writes %v; want %v", stand.writes, want)
	}
}

// A gated window needs the profile served: a deployment with no broker, and a broker that refuses
// GITHUB_MERGE_WINDOW_LABEL, stop the start naming what is missing; a broker that serves it does
// not. With no gated repository the start asks the broker nothing, and with no broker either there
// is no writer.
func TestMergeWindowLabelsNeedTheLabelProfileAtStart(t *testing.T) {
	// Not parallel: ciphertest.NewAccountSessionRig points the metadata host at its stand with t.Setenv.
	if _, err := newMergeWindowLabels(t.Context(), nil, brokerApp(t), "https://api.github.test", []string{"acme/widgets"}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_BROKER_URL") {
		t.Fatalf("a gate with no broker = %v; want a refusal naming DISPATCH_BROKER_URL", err)
	}
	if labels, err := newMergeWindowLabels(t.Context(), nil, brokerApp(t), "https://api.github.test", nil); labels != nil || err != nil {
		t.Fatalf("no gate and no broker = %v, %v; want no writer", labels, err)
	}
	rig, _, broker := labelRig(t)
	if labels, err := newMergeWindowLabels(t.Context(), broker, brokerApp(t), "https://api.github.test", nil); labels == nil || err != nil || rig.Trades() != 0 {
		t.Fatalf("no gate beside a broker = %v, %v after %d trades; want a writer and no trade", labels, err, rig.Trades())
	}
	if _, err := newMergeWindowLabels(t.Context(), broker, brokerApp(t), "https://api.github.test", []string{"acme/widgets"}); err != nil {
		t.Fatalf("a gate whose profile the broker serves = %v; want a writer", err)
	}
	asked := make(chan struct{}, 1)
	resume := rig.StopAnswering(func(w http.ResponseWriter) {
		select {
		case asked <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	go func() {
		<-asked
		resume()
	}()
	if _, err := newMergeWindowLabels(t.Context(), rigBroker(t, rig), brokerApp(t), "https://api.github.test", []string{"acme/widgets"}); err != nil {
		t.Fatalf("a gate whose broker answers only after the first ask = %v; want a writer", err)
	}
	rig.Refuse(brokertokens.GITHUB_MERGE_WINDOW_LABEL, "requester-not-listed")
	if _, err := newMergeWindowLabels(t.Context(), rigBroker(t, rig), brokerApp(t), "https://api.github.test", []string{"acme/widgets"}); err == nil ||
		!strings.Contains(err.Error(), brokertokens.GITHUB_MERGE_WINDOW_LABEL) || !strings.Contains(err.Error(), "requester-not-listed") {
		t.Fatalf("a gate whose profile the broker refuses = %v; want a refusal naming %s and the broker's reason", err, brokertokens.GITHUB_MERGE_WINDOW_LABEL)
	}
}

// The window's label writes are the window's calls to GitHub: each one counts on the process's
// Counter (envoy_dispatch_github_requests_total and the rate reading) under the caller kind of
// its context, the window's, and under the installation of App 5341240, whose token the profile
// holds, as the merge bot's writes through the broker do.
func TestMergeWindowLabelsCountAsTheWindowsGitHubCalls(t *testing.T) {
	// Not parallel: ciphertest.NewAccountSessionRig points the metadata host at its stand with t.Setenv.
	_, _, broker := labelRig(t)
	var mu sync.Mutex
	var calls []githubrate.Call
	counter := githubrate.NewCounter()
	counter.SetRecorder(func(call githubrate.Call) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call)
	})
	labels, err := newMergeWindowLabels(t.Context(), broker, brokerApp(t), "https://api.github.test", nil, githubapp.WithRateCounter(counter))
	if err != nil {
		t.Fatalf("the label writer: %v", err)
	}
	ctx := githubrate.WithCaller(t.Context(), mergewindow.GitHubCaller)
	if _, err := labels.AddHeld(ctx, "acme/widgets", 7); err != nil {
		t.Fatalf("AddHeld: %v", err)
	}
	if _, err := labels.RemoveHeld(ctx, "acme/widgets", 7); err != nil {
		t.Fatalf("RemoveHeld: %v", err)
	}
	installation := strconv.FormatInt(brokertokens.WriterInstallationID, 10)
	testwait.Until(t, "the counter to record both label writes", func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		counted := 0
		for _, call := range calls {
			if call.Caller == mergewindow.GitHubCaller && call.Installation == installation {
				counted++
			}
		}
		return fmt.Sprintf("the counter recorded %+v", calls), counted == 2
	})
}

// No error of a label write carries a credential of its grant, where the airlock proxy repeats the
// placeholder, the proxy password and the Basic credential in a refusal, in a server error or in a
// status line the client cannot read (echoingProxy): the add and the remove alike. Only the 4xx
// refusal is a write the window journals as not made (mergewindow.ErrHeldLabelNotWritten); after a
// server error or an unreadable answer GitHub may have made it. The control: each error says a
// credential was taken out of it, so the proxy's echo reached it.
func TestMergeWindowLabelWriteErrorsCarryNoGrantCredential(t *testing.T) {
	// Not parallel: ciphertest.NewAccountSessionRig points the metadata host at its stand with t.Setenv.
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	proxy := &echoingProxy{seen: map[string]bool{}}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	broker := brokerOf(t, bootConfig{MergeBotBroker: brokertokens.Config{
		BrokerURL: rig.BrokerURL, ProxyURL: server.URL, CAFile: rig.CAFile, Account: rig.Account, IAMCredentialsURL: rig.IAMURL,
	}})
	labels, err := newMergeWindowLabels(t.Context(), broker, brokerApp(t), "http://"+brokerGitHubHost, nil)
	if err != nil {
		t.Fatalf("the label writer: %v", err)
	}
	for _, mode := range []string{"refusal", "failure", "unreadable"} {
		proxy.mu.Lock()
		proxy.mode = mode
		proxy.mu.Unlock()
		for _, write := range []struct {
			name string
			do   func() ([]string, error)
		}{
			{"add the held label", func() ([]string, error) { return labels.AddHeld(t.Context(), brokerBotRepo, 7) }},
			{"remove the held label", func() ([]string, error) { return labels.RemoveHeld(t.Context(), brokerBotRepo, 7) }},
		} {
			proxy.mu.Lock()
			proxy.seen = map[string]bool{}
			proxy.mu.Unlock()
			_, err := write.do()
			if err == nil {
				t.Fatalf("%s with the proxy's %s answered no error", write.name, mode)
			}
			proxy.mu.Lock()
			seen := maps.Clone(proxy.seen)
			proxy.mu.Unlock()
			if len(seen) != 2 || seen[""] {
				t.Fatalf("the proxy repeated %d credentials, an empty one %t; want the placeholder, which is the rig's proxy password, and the Basic credential", len(seen), seen[""])
			}
			for credential := range seen {
				if strings.Contains(err.Error(), credential) {
					t.Fatalf("%s with the proxy's %s answered an error carrying a credential of its grant: %v", write.name, mode, err)
				}
			}
			if !strings.Contains(err.Error(), "[redacted]") {
				t.Fatalf("control: %s with the proxy's %s answered %v, which says nothing was taken out: the echo did not reach it", write.name, mode, err)
			}
			if notWritten := errors.Is(err, mergewindow.ErrHeldLabelNotWritten); notWritten != (mode == "refusal") {
				t.Fatalf("%s with the proxy's %s answered %v, not written %t; want not written for a 4xx refusal alone", write.name, mode, err, notWritten)
			}
		}
	}
}

// A label write is certainly not made where GitHub refused it with a 4xx other than 408, and where
// the shared rate limit held it, so it was never sent; after a 408, which GitHub can answer once it
// made the write, a server error or any other error, GitHub may have made it.
func TestMergeWindowLabelWriteNotMadeIsARefusalOrAHeldLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"a 422 refusal", &githubapp.StatusError{Status: http.StatusUnprocessableEntity}, true},
		{"a limit the shared rate limit held, never sent", fmt.Errorf("add: %w", &githubapp.RateLimitError{Held: true, Scope: "core", Recorded: time.Now()}), true},
		{"a limit GitHub answered with a 403", &githubapp.RateLimitError{Status: http.StatusForbidden, Scope: "core"}, true},
		{"a 408, which can follow the write", &githubapp.StatusError{Status: http.StatusRequestTimeout}, false},
		{"a 502", &githubapp.StatusError{Status: http.StatusBadGateway}, false},
		{"no answer", errors.New("context deadline exceeded"), false},
	} {
		if got := labelWriteNotMade(row.err); got != row.want {
			t.Errorf("labelWriteNotMade(%s) = %t; want %t", row.name, got, row.want)
		}
	}
}

func TestMergeBotAndLabelsShareTheStartProbeBudget(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(int) int { return http.StatusServiceUnavailable }
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		broker := brokerOf(t, boot)
		probes := newMergeBrokerProbes(broker, boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		startCtx, end := context.WithTimeout(ctx, 5*time.Minute)
		defer end()
		if _, err := openMergeBotWriterWith(startCtx, probes, boot, app, []string{brokerBotRepo}); err != nil {
			t.Fatalf("merge bot writer blocked startup at the shared cap: %v", err)
		}
		labels, err := newMergeWindowLabelsWith(startCtx, probes, app, []string{brokerBotRepo, "acme/label-only"})
		if err != nil {
			t.Fatalf("label writer blocked startup after the shared budget: %v", err)
		}
		probes.startRecovery(ctx)
		_, add := labels.AddHeld(ctx, brokerBotRepo, 7)
		_, remove := labels.RemoveHeld(ctx, "acme/label-only", 7)
		if !errors.Is(add, mergewindow.ErrHeldLabelNotWritten) || !errors.Is(remove, mergewindow.ErrHeldLabelNotWritten) || stand.grantCount() != 10 {
			t.Fatalf("parked labels = %v, %v after %d grant requests, want both not written and 10 requests", add, remove, stand.grantCount())
		}
	})
}

func TestParkedLabelRepositoriesRecoverInOneProbe(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(call int) int {
			if call <= brokerStartupProbeCap {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		gated := []string{brokerBotRepo, "acme/label-only"}
		if _, err := newMergeWindowLabelsWith(ctx, probes, app, gated); err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		if grants := stand.grantCount(); grants != brokerStartupProbeCap {
			t.Fatalf("control: the start sent %d grant requests, want the cap's %d", grants, brokerStartupProbeCap)
		}
		probes.startRecovery(ctx)
		time.Sleep(time.Hour + brokerRecoverySpacing)
		synctest.Wait()
		probes.mu.Lock()
		left := len(probes.parked)
		probes.mu.Unlock()
		if reads := stand.probeCalls(); left != 0 || stand.grantCount() != brokerStartupProbeCap+1 || len(reads) != len(gated) {
			t.Fatalf("the hourly try left %d repositories parked after %d grant requests and repository reads %v, want none parked after %d requests and %d reads, as main's one probe of the gated list",
				left, stand.grantCount(), reads, brokerStartupProbeCap+1, len(gated))
		}
	})
}

func parkedLabelRepositories(probes *mergeBrokerProbes) []string {
	probes.mu.Lock()
	defer probes.mu.Unlock()
	var repos []string
	for _, parked := range probes.parked {
		for _, repo := range parked.repos {
			if key := strings.ToLower(repo); !slices.Contains(repos, key) {
				repos = append(repos, key)
			}
		}
	}
	slices.Sort(repos)
	return repos
}

// TestAParkedLabelProbeStopsAtItsFirstFailure checks that a try of the parked label repositories
// is main's probe of the gated list: one grant, then a read of each repository in the configured
// order until one fails. A refusal ends the probe as main's does, and the gated list stays parked
// whole, whichever repository is refused.
func TestAParkedLabelProbeStopsAtItsFirstFailure(t *testing.T) {
	gated := []string{brokerBotRepo, "acme/label-only"}
	for i, refused := range gated {
		t.Run("refused "+refused, func(t *testing.T) {
			withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
				stand.grantStatus = func(call int) int {
					if call <= brokerStartupProbeCap {
						return http.StatusServiceUnavailable
					}
					return http.StatusOK
				}
				stand.readStatus = func(repo, _ string) int {
					if repo == refused {
						return http.StatusForbidden
					}
					return http.StatusOK
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
				if _, err := newMergeWindowLabelsWith(ctx, probes, app, gated); err != nil {
					t.Fatalf("label writer blocked startup at the cap: %v", err)
				}
				probes.startRecovery(ctx)
				time.Sleep(time.Hour + brokerRecoverySpacing + time.Second)
				synctest.Wait()
				var want []string
				for _, repo := range gated[:i+1] {
					want = append(want, "GET /repos/"+repo)
				}
				left, reads := parkedLabelRepositories(probes), repositoryReads(stand)
				if len(left) != len(gated) || stand.grantCount() != brokerStartupProbeCap+1 || !slices.Equal(reads, want) {
					t.Fatalf("after the hourly try with %s refused, parked %v after %d grant requests and reads %v, want the gated list parked after %d requests and reads %v",
						refused, left, stand.grantCount(), reads, brokerStartupProbeCap+1, want)
				}
			})
		})
	}
}

// TestAGroupedLabelProbeCountsAsATryOfEachRepository checks that a try of the parked label
// repositories is one try for all of them: an hourly try sends one grant request for both, and
// past the 24 hours, a write of one that brings a try makes a write of the other wait for the hour.
func TestAGroupedLabelProbeCountsAsATryOfEachRepository(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(int) int { return http.StatusServiceUnavailable }
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		labels, err := newMergeWindowLabelsWith(ctx, probes, app, []string{brokerBotRepo, "acme/label-only"})
		if err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		probes.startRecovery(ctx)
		parked := probes.parkedAt
		time.Sleep(time.Until(parked.Add(brokerHourlyRecovery + 30*time.Minute)))
		synctest.Wait()
		if got, want := stand.grantCount(), brokerStartupProbeCap+24; got != want {
			t.Fatalf("the 24 hourly tries of two repositories parked together sent %d grant requests with the start's, want %d: one for both each hour", got, want)
		}
		step := func(at time.Duration, repo string, want int, why string) {
			t.Helper()
			time.Sleep(time.Until(parked.Add(at)))
			if repo != "" {
				_, _ = labels.AddHeld(ctx, repo, 7)
			}
			synctest.Wait()
			if got := stand.grantCount(); got != want {
				t.Fatalf("at %s after the park, %d grant requests, want %d: %s", at, got, want, why)
			}
		}
		step(brokerHourlyRecovery+time.Hour+time.Second, brokerBotRepo, brokerStartupProbeCap+25, "a write an hour after the last try brings one")
		step(brokerHourlyRecovery+time.Hour+brokerRecoverySpacing+2*time.Second, "acme/label-only", brokerStartupProbeCap+25,
			"the other repository was tried with the first, so its write waits for its hour")
		step(brokerHourlyRecovery+2*time.Hour+5*time.Second, "", brokerStartupProbeCap+26, "the waiting write is tried at the end of its hour")
	})
}

func repositoryReads(stand *brokerProbeStand) []string {
	var reads []string
	for _, call := range stand.probeCalls() {
		reads = append(reads, call.what)
	}
	return reads
}

// TestAWriteDuringAGroupedLabelProbeKeepsItsTry checks that a write while a try of the gated list
// is in flight keeps its demand, as a write inside the recovery spacing does: when the try goes
// unanswered, the write is tried at the spacing's end.
func TestAWriteDuringAGroupedLabelProbeKeepsItsTry(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(call int) int {
			if call <= brokerStartupProbeCap {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		var hold atomic.Bool
		release := make(chan struct{})
		stand.readStatus = func(repo, _ string) int {
			switch {
			case repo == brokerBotRepo:
				return http.StatusBadGateway
			case hold.Load():
				<-release
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		labels, err := newMergeWindowLabelsWith(ctx, probes, app, []string{"acme/label-only", brokerBotRepo})
		if err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		probes.startRecovery(ctx)
		time.Sleep(brokerRecoverySpacing + time.Second)
		synctest.Wait()
		hold.Store(true)
		tried := make(chan struct{})
		go func() {
			defer close(tried)
			_, _ = labels.AddHeld(ctx, "acme/label-only", 7)
		}()
		synctest.Wait()
		if reads := repositoryReads(stand); len(reads) != 1 {
			t.Fatalf("control: the grouped probe sent reads %v before its first reply, want one waiting for its reply", reads)
		}
		_, _ = labels.AddHeld(ctx, brokerBotRepo, 7)
		hold.Store(false)
		close(release)
		<-tried
		grants := stand.grantCount()
		time.Sleep(brokerRecoverySpacing + time.Second)
		synctest.Wait()
		want := []string{"GET /repos/acme/label-only", "GET /repos/" + brokerBotRepo, "GET /repos/acme/label-only", "GET /repos/" + brokerBotRepo}
		if reads := repositoryReads(stand); stand.grantCount() != grants+1 || !slices.Equal(reads, want) {
			t.Fatalf("a write of %s during the grouped probe that went unanswered on it: %d grant requests after the probe's %d and reads %v, want its own try after %s: 1 more and reads %v",
				brokerBotRepo, stand.grantCount(), grants, reads, brokerRecoverySpacing, want)
		}
	})
}

// A grouped label probe reads the parked repositories in the configured order, as main's start
// does, so a repository that goes unanswered ends the probe before the repositories after it.
func TestAGroupedLabelProbeReadsInTheConfiguredOrder(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(call int) int {
			if call <= brokerStartupProbeCap {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		stand.readStatus = func(repo, _ string) int {
			if repo == "acme/label-only" {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		labels, err := newMergeWindowLabelsWith(ctx, probes, app, []string{"acme/label-only", brokerBotRepo})
		if err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		probes.startRecovery(ctx)
		time.Sleep(brokerRecoverySpacing + time.Second)
		_, _ = labels.AddHeld(ctx, brokerBotRepo, 7)
		synctest.Wait()
		want := []string{"GET /repos/acme/label-only"}
		if reads, left := repositoryReads(stand), parkedLabelRepositories(probes); !slices.Equal(reads, want) || stand.grantCount() != brokerStartupProbeCap+1 || len(left) != 2 {
			t.Fatalf("a write of %s with the unanswered acme/label-only first in the gate: reads %v after %d grant requests with %v parked, want reads %v after %d and both parked, as main's probe stops at its first read",
				brokerBotRepo, reads, stand.grantCount(), left, want, brokerStartupProbeCap+1)
		}
	})
}

// TestARefusedLabelRepositoryIsAskedAtMostOnceAnHour checks the named limit for a refusal after the
// start. When a start's outage ends in a refusal of a gated repository, the gated list stays
// parked and every write stays held, as main's start refuses to run, and Dispatch asks it again at
// most once an hour: 1 grant and at most one read of each gated repository, however many writes
// come. With 40 gated repositories and the last one refused, 3 hours of writes every minute bring
// 3 tries of 40 reads each, each try at least an hour after the one before.
func TestARefusedLabelRepositoryIsAskedAtMostOnceAnHour(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		gated := make([]string, 40)
		for i := range gated {
			gated[i] = fmt.Sprintf("acme/gated-%02d", i)
		}
		refused := gated[len(gated)-1]
		var mu sync.Mutex
		var triedAt []time.Time
		stand.grantStatus = func(call int) int {
			if call <= brokerStartupProbeCap {
				return http.StatusServiceUnavailable
			}
			mu.Lock()
			triedAt = append(triedAt, time.Now())
			mu.Unlock()
			return http.StatusOK
		}
		stand.readStatus = func(repo, _ string) int {
			if repo == refused {
				return http.StatusForbidden
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		labels, err := newMergeWindowLabelsWith(ctx, probes, app, gated)
		if err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		probes.startRecovery(ctx)
		capped := time.Now()
		const window = 3 * time.Hour
		for time.Since(capped) < window {
			if _, err := labels.AddHeld(ctx, gated[0], 7); !errors.Is(err, mergewindow.ErrHeldLabelNotWritten) {
				t.Fatalf("a label write %s after the cap = %v, want it not written while %s is refused", time.Since(capped), err, refused)
			}
			time.Sleep(time.Minute)
		}
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		tries, reads := stand.grantCount()-brokerStartupProbeCap, len(stand.probeCalls())
		if tries != 3 || len(triedAt) != tries || reads != tries*len(gated) || len(parkedLabelRepositories(probes)) != len(gated) {
			t.Fatalf("%s of writes after a refusal brought %d tries and %d reads with %d repositories parked, want 3 tries of %d reads, at most one an hour, and the gated list parked",
				window, tries, reads, len(parkedLabelRepositories(probes)), len(gated))
		}
		for i := 1; i < len(triedAt); i++ {
			if gap := triedAt[i].Sub(triedAt[i-1]); gap < time.Hour {
				t.Fatalf("try %d came %s after the try before it, want at least an hour after a refusal", i+1, gap)
			}
		}
	})
}

// TestARecoveryTryOutlivesTheWriteThatAskedForIt checks that a try runs under the recovery's own
// context, not under the context of the write that brought it. A write whose deadline ends while
// the try still reads a slow gated list is held, and the try reads the list to its end: it
// confirms the list when every repository answers, and when the last one is refused after the
// write's deadline, it keeps the refusal, so writes every minute bring no try for the next hour.
func TestARecoveryTryOutlivesTheWriteThatAskedForIt(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
				const readTakes, writeWaits = 2 * time.Second, 5 * time.Second
				gated := make([]string, 10)
				for i := range gated {
					gated[i] = fmt.Sprintf("acme/slow-%02d", i)
				}
				var slow atomic.Bool
				stand.grantStatus = func(call int) int {
					if call <= brokerStartupProbeCap {
						return http.StatusServiceUnavailable
					}
					return http.StatusOK
				}
				stand.readStatus = func(repo, _ string) int {
					if slow.Load() {
						time.Sleep(readTakes)
					}
					if refused && repo == gated[len(gated)-1] {
						return http.StatusForbidden
					}
					return http.StatusOK
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
				labels, err := newMergeWindowLabelsWith(ctx, probes, app, gated)
				if err != nil {
					t.Fatalf("label writer blocked startup at the cap: %v", err)
				}
				probes.startRecovery(ctx)
				time.Sleep(brokerRecoverySpacing + time.Second)
				synctest.Wait()
				slow.Store(true)
				grants, reads := stand.grantCount(), len(stand.probeCalls())
				write, cancel := context.WithTimeout(ctx, writeWaits)
				_, err = labels.AddHeld(write, gated[0], 7)
				cancel()
				if !errors.Is(err, mergewindow.ErrHeldLabelNotWritten) {
					t.Fatalf("a write whose %s deadline ends during the try = %v, want it held", writeWaits, err)
				}
				time.Sleep(time.Duration(len(gated)) * readTakes)
				synctest.Wait()
				if got := len(stand.probeCalls()) - reads; stand.grantCount() != grants+1 || got != len(gated) {
					t.Fatalf("the try sent %d grant requests and %d reads, want 1 and the whole gated list's %d: the try ends with the write's deadline", stand.grantCount()-grants, got, len(gated))
				}
				left := parkedLabelRepositories(probes)
				if !refused {
					if len(left) != 0 {
						t.Fatalf("%d repositories still parked after a try that read every repository answering, want none", len(left))
					}
					return
				}
				tried := stand.grantCount()
				for range 50 {
					time.Sleep(time.Minute)
					if _, err := labels.AddHeld(ctx, gated[0], 7); !errors.Is(err, mergewindow.ErrHeldLabelNotWritten) {
						t.Fatalf("a label write after the refusal = %v, want it not written", err)
					}
				}
				synctest.Wait()
				if got := stand.grantCount() - tried; got != 0 || len(left) != len(gated) {
					t.Fatalf("50 minutes of writes after a refusal that came past the write's deadline brought %d tries with %d repositories parked, want none and the gated list parked: the refusal was lost", got, len(left))
				}
			})
		})
	}
}

// TestAFlappingLabelOutageReadsNoMoreThanMainOverItsTrace runs the review's flapping trace with 40
// gated repositories and a label write every minute: acme/a answers and acme/b does not until
// second 365, then acme/a stops answering and the rest answer. A try reads the gated list as
// main's probe does and stops at its first failure, so it never reads past acme/a once it fails.
// Main waits at most 1, 2, 4, 8, 16, 32 and then 60 seconds between probes, so with immediate
// replies it probes at least at seconds 0, 1, 3, 7, 15, 31, 63, 123 and every 60 seconds after;
// each probe before second 365 reads acme/a and acme/b, and each after reads acme/a alone. Main's
// least reads are therefore 26 by second 485, 77 by the hour and 137 by 2 hours. A grant serves a
// minute, so main's grant requests are fewer than its probes: the test takes main's least grant
// requests on the wire (TestManyRepositoryBrokerOutagesOnTheWire), 5, 32 and 64. The recovery must
// go on too: head needs the start's reads and at least one read for each 2 minutes after the cap,
// less one.
func TestAFlappingLabelOutageReadsNoMoreThanMainOverItsTrace(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const first, second = "acme/a", "acme/b"
		gated := []string{first, second}
		for i := 1; i <= 38; i++ {
			gated = append(gated, fmt.Sprintf("acme/c%02d", i))
		}
		start := time.Now()
		flip := 365 * time.Second
		stand.readStatus = func(repo, _ string) int {
			flipped := time.Since(start) >= flip
			if repo == first && flipped || repo == second && !flipped {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		labels, err := newMergeWindowLabelsWith(ctx, probes, app, gated)
		if err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		probes.startRecovery(ctx)
		capped := time.Since(start)
		writeAt := start.Add(time.Minute)
		for _, check := range []struct {
			at                    time.Duration
			mainReads, mainGrants int
		}{
			{485 * time.Second, 26, 5},
			{time.Hour, 77, 32},
			{2 * time.Hour, 137, 64},
		} {
			for writeAt.Before(start.Add(check.at)) {
				time.Sleep(time.Until(writeAt))
				if _, err := labels.AddHeld(ctx, first, 7); !errors.Is(err, mergewindow.ErrHeldLabelNotWritten) {
					t.Fatalf("a label write at %s = %v, want it not written while the gated list is parked", time.Since(start), err)
				}
				writeAt = writeAt.Add(time.Minute)
			}
			time.Sleep(time.Until(start.Add(check.at)))
			synctest.Wait()
			reads, grants, left := len(stand.probeCalls()), stand.grantCount(), parkedLabelRepositories(probes)
			least := 2*brokerStartupProbeCap + int((check.at-capped)/brokerRecoverySpacing) - 1
			if reads < least || reads > check.mainReads || grants > check.mainGrants || len(left) != len(gated) {
				t.Fatalf("by %s head sent %d repository reads and %d grant requests with %d repositories parked, want at least %d reads, at most main's least %d and %d, and the gated list parked",
					check.at, reads, grants, len(left), least, check.mainReads, check.mainGrants)
			}
		}
	})
}

func TestTheBrokerProbeCapsKeepTheRulingsValues(t *testing.T) {
	t.Parallel()
	if brokerStartupProbeCap != 10 || brokerRecoverySpacing != 2*time.Minute || brokerHourlyRecovery != 24*time.Hour {
		t.Errorf("the start's probe cap %d, recovery spacing %s and hourly window %s, want the rulings' 10, 2m0s and 24h0m0s",
			brokerStartupProbeCap, brokerRecoverySpacing, brokerHourlyRecovery)
	}
}

func newMergeWindowLabels(ctx context.Context, broker *brokertokens.Client, app *auth.AppConfig, apiBase string, gated []string, options ...githubapp.Option) (mergewindow.LabelWrites, error) {
	probes := newMergeBrokerProbes(broker, apiBase, clock.Real(), slog.Default())
	labels, err := newMergeWindowLabelsWith(ctx, probes, app, gated, options...)
	if err == nil {
		probes.startRecovery(ctx)
	}
	return labels, err
}
