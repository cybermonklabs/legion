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
	return slices.Sorted(maps.Keys(probes.parked))
}

// A probe of the parked label repositories together keeps each repository's reply: the one that
// GitHub refuses stays parked, and the one it serves is confirmed, whichever is read first.
func TestAGroupedLabelProbeKeepsEachRepositorysResult(t *testing.T) {
	for _, refused := range []string{"acme/label-only", brokerBotRepo} {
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
				gated := []string{brokerBotRepo, "acme/label-only"}
				if _, err := newMergeWindowLabelsWith(ctx, probes, app, gated); err != nil {
					t.Fatalf("label writer blocked startup at the cap: %v", err)
				}
				probes.startRecovery(ctx)
				time.Sleep(time.Hour + brokerRecoverySpacing + time.Second)
				synctest.Wait()
				left, reads := parkedLabelRepositories(probes), stand.probeCalls()
				if !slices.Equal(left, []string{refused}) || stand.grantCount() != brokerStartupProbeCap+1 || len(reads) != len(gated) {
					t.Fatalf("after the hourly try with %s refused, parked %v after %d grant requests and reads %v, want only %s parked after %d requests and %d reads",
						refused, left, stand.grantCount(), reads, refused, brokerStartupProbeCap+1, len(gated))
				}
			})
		})
	}
}

// A probe of the parked label repositories together is a try of each of them: an hourly try
// sends one grant request for both, and past the 24 hours, a write of one that brings a try makes
// a write of the other wait for its own hour.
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

// A grouped label probe is a try only of the repositories that it read: when a read before a
// repository's goes unanswered, that repository keeps its own clock. Past the 24 hours, a grouped
// probe reads only the repositories whose own hour has passed.
func TestAGroupedLabelProbeIsATryOnlyOfTheRepositoriesItRead(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(call int) int {
			if call <= brokerStartupProbeCap+24 {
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
		parked := probes.parkedAt
		time.Sleep(time.Until(parked.Add(brokerHourlyRecovery + 30*time.Minute)))
		synctest.Wait()
		if got, reads := stand.grantCount(), repositoryReads(stand); got != brokerStartupProbeCap+24 || len(reads) != 0 {
			t.Fatalf("control: the start and the 24 hourly tries sent %d grant requests and reads %v, want %d and none", got, reads, brokerStartupProbeCap+24)
		}
		time.Sleep(time.Until(parked.Add(brokerHourlyRecovery + time.Hour + time.Second)))
		_, _ = labels.AddHeld(ctx, "acme/label-only", 7)
		synctest.Wait()
		time.Sleep(time.Until(parked.Add(brokerHourlyRecovery + time.Hour + brokerRecoverySpacing + 2*time.Second)))
		_, _ = labels.AddHeld(ctx, brokerBotRepo, 7)
		synctest.Wait()
		want := []string{"GET /repos/acme/label-only", "GET /repos/" + brokerBotRepo}
		if reads, left := repositoryReads(stand), parkedLabelRepositories(probes); !slices.Equal(reads, want) || stand.grantCount() != brokerStartupProbeCap+26 || !slices.Equal(left, []string{"acme/label-only"}) {
			t.Fatalf("after an unanswered read of acme/label-only and then a write of %s, reads %v after %d grant requests with %v parked, want reads %v after %d and only acme/label-only parked",
				brokerBotRepo, reads, stand.grantCount(), left, want, brokerStartupProbeCap+26)
		}
	})
}

// A write of a repository while a grouped label probe that reads it is in flight keeps its own
// try, as a write inside the recovery spacing does: it is tried at the spacing's end.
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
				return http.StatusForbidden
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
		want := []string{"GET /repos/acme/label-only", "GET /repos/" + brokerBotRepo, "GET /repos/" + brokerBotRepo}
		if reads := repositoryReads(stand); stand.grantCount() != grants+1 || !slices.Equal(reads, want) {
			t.Fatalf("a write of %s during the grouped probe that refused it: %d grant requests after the probe's %d and reads %v, want its own try after %s: 1 more and reads %v",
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

// A later answer ends the outage that the last read saw: when a grouped label probe reads one
// repository and then goes unanswered on the next, past the 24 hours and with no write demand,
// an answer for another parked repository queues that repository's try for the end of its hour.
func TestAnAnswerAfterAGroupsUnansweredReadQueuesThatRepository(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const other = "acme/other"
		start := time.Now()
		window := brokerHourlyRecovery + 2*time.Hour
		stand.grantStatus = func(int) int {
			if time.Since(start) < window {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		stand.readStatus = func(repo, _ string) int {
			if repo == "acme/label-only" && time.Since(start) < window+time.Minute {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		labels, err := newMergeWindowLabelsWith(ctx, probes, app, []string{brokerBotRepo, "acme/label-only"})
		if err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		probes.mu.Lock()
		probes.park(other, brokertokens.GITHUB_MERGE_BOT_STAGE)
		probes.mu.Unlock()
		probes.startRecovery(ctx)
		time.Sleep(time.Until(start.Add(window)))
		_, _ = labels.AddHeld(ctx, brokerBotRepo, 7)
		synctest.Wait()
		if left := parkedLabelRepositories(probes); !slices.Equal(left, []string{"acme/label-only", other}) {
			t.Fatalf("control: after the grouped probe read %s and then went unanswered on acme/label-only, parked %v, want acme/label-only and %s", brokerBotRepo, left, other)
		}
		time.Sleep(brokerRecoverySpacing + time.Second)
		synctest.Wait()
		if left := parkedLabelRepositories(probes); !slices.Equal(left, []string{"acme/label-only"}) {
			t.Fatalf("control: the first answer did not bring %s's try within %s: parked %v", other, brokerRecoverySpacing, left)
		}
		time.Sleep(time.Until(start.Add(window + time.Hour + 5*time.Second)))
		synctest.Wait()
		if left := parkedLabelRepositories(probes); len(left) != 0 {
			t.Fatalf("%s's answer after acme/label-only's unanswered read did not queue its try for the end of its hour: parked %v after %d grant requests and reads %v",
				other, left, stand.grantCount(), repositoryReads(stand))
		}
	})
}

// A flapping label outage, the review's trace: the first repository answers and the second does
// not until second 365, then the first stops answering and the rest answer. Head confirms the
// first repository in its first recovery probe and does not read it again, so its next probe reads
// the rest of the group where main's probes stop at the first repository: by second 485 head has
// confirmed every repository with at most 33 repository reads, where main sends at most 28. Over
// the trace's 2 hours head sends no more than main's least count: main sleeps at most 1, 2, 4, 8,
// 16, 32 and then 60 seconds after each probe, so with immediate replies it starts at least 125
// probes in 2 hours, each reading the first repository, as it probes until every repository
// answers at once.
func TestAFlappingLabelOutageReadsNoMoreThanMainOverItsTrace(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const first, second = "acme/a", "acme/b"
		gated := []string{first, second}
		for i := 1; i <= 10; i++ {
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
		time.Sleep(time.Until(start.Add(364 * time.Second)))
		_, _ = labels.AddHeld(ctx, first, 7)
		synctest.Wait()
		if reads, left := len(stand.probeCalls()), parkedLabelRepositories(probes); reads < 2*brokerStartupProbeCap+2 || slices.Contains(left, first) || len(left) != len(gated)-1 {
			t.Fatalf("control: after the start and the write of %s at 364s, %d reads with %v parked, want at least %d and every repository but %s parked",
				first, reads, left, 2*brokerStartupProbeCap+2, first)
		}
		time.Sleep(time.Until(start.Add(485 * time.Second)))
		synctest.Wait()
		if reads, left := len(stand.probeCalls()), parkedLabelRepositories(probes); reads > 33 || len(left) != 0 {
			t.Fatalf("by 485s head sent %d repository reads with %v parked, want every repository confirmed with at most the named 33 (main at most 28)", reads, left)
		}
		const window, mainLeast = 2 * time.Hour, 125
		time.Sleep(time.Until(start.Add(window)))
		synctest.Wait()
		if reads, left := len(stand.probeCalls()), parkedLabelRepositories(probes); reads > mainLeast || len(left) != 0 {
			t.Fatalf("over %s head sent %d repository reads with %v parked, want every repository confirmed and at most main's least %d",
				window, reads, left, mainLeast)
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
