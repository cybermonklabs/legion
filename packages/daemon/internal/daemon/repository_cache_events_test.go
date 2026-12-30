package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var repositoryCacheFixtureID atomic.Uint64

func repositoryCacheMessage(t *testing.T, payload string) *nats.Msg {
	t.Helper()
	const topic = "notifications.github.repository_cache"
	delivery := strconv.FormatUint(repositoryCacheFixtureID.Add(1), 10)
	envelope := listenerwire.Envelope{
		EventID: "cache-event-" + delivery, Source: "github", SourceEventID: delivery,
		Topic: topic, DedupeKey: "github.repository-cache." + delivery, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: "GitHub repository cache invalidation", Payload: payload, TraceID: "cache-trace",
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return &nats.Msg{Subject: topic, Data: data}
}

func publishRepositoryCacheEvents(t *testing.T, w *workflowRuntime) func(*nats.Msg) {
	t.Helper()
	bus := startRepositoryCacheTestBus(t, w)
	return func(msg *nats.Msg) {
		t.Helper()
		bus.drain(t, bus.publish(t, msg))
	}
}

func TestBranchPushRefreshesOnlyItsRepositoryAndExactBranch(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{
		path + "@" + mainHead: "Original rules.", path + "@" + movedHead: "New rules.",
		path + "@" + releaseHead: "Release rules.", path + "@" + thirdHead: "New release rules.",
	})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	w := &workflowRuntime{roleFiles: files}
	publish := publishRepositoryCacheEvents(t, w)
	repo := ghrepo.MustParse("acme/widgets")
	read := func(branch, want string) {
		t.Helper()
		got, err := files.read(t.Context(), repo, branch, claim.RoleTester)
		if err != nil || got.Text != want {
			t.Fatalf("%s role = %q, %v; want %q", branch, got.Text, err, want)
		}
	}
	read("main", "Original rules.")
	read("release/v7.1", "Release rules.")
	github.moveBranch("main", movedHead)
	github.moveBranch("release/v7.1", thirdHead)
	publish(repositoryCacheMessage(t, `{"repository":"other/widgets","branch":"main"}`))
	read("main", "Original rules.")
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
	if reads := len(github.branchReads()); reads != 2 {
		t.Fatalf("push made a GitHub request without a reader: %d reads, want two", reads)
	}
	read("main", "New rules.")
	read("release/v7.1", "Release rules.")
	read("main", "New rules.")
	if heads, contents := len(github.branchReads()), len(github.contentsReads()); heads != 3 || contents != 3 {
		t.Fatalf("GitHub answered %d head and %d file reads, want three of each", heads, contents)
	}
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"release/v7.1"}`))
	read("release/v7.1", "New release rules.")
	read("main", "New rules.")
	if heads, contents := len(github.branchReads()), len(github.contentsReads()); heads != 4 || contents != 4 {
		t.Fatalf("GitHub answered %d head and %d file reads, want four of each", heads, contents)
	}
}

func TestRepositoryEventRefreshesTheNamedDefaultBranch(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	w := &workflowRuntime{defaultBranches: branches}
	publish := publishRepositoryCacheEvents(t, w)
	repo := ghrepo.MustParse("acme/widgets")
	read := func(want string) {
		t.Helper()
		got, err := branches.Named(t.Context(), repo)
		if err != nil || got.DefaultBranch != want {
			t.Fatalf("default branch = %+v, %v; want %s", got, err, want)
		}
	}
	read("main")
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	publish(repositoryCacheMessage(t, `{"repository":"Acme/Widgets","repository_id":"541"}`))
	if reads := github.reads.Load(); reads != 1 {
		t.Fatalf("repository event made a GitHub request without a reader: %d reads, want one", reads)
	}
	read("trunk")
	read("trunk")
	if reads := github.reads.Load(); reads != 2 {
		t.Fatalf("GitHub answered %d metadata reads, want two", reads)
	}

	github.mu.Lock()
	github.fullName = "acme/gadgets"
	github.mu.Unlock()
	publish(repositoryCacheMessage(t, `{"repository":"acme/gadgets","repository_id":"541"}`))
	got, err := branches.Named(t.Context(), repo)
	if err != nil || got.Name.String() != "acme/gadgets" || github.reads.Load() != 3 {
		t.Fatalf("named read through the old name = %+v, %v after %d reads; want acme/gadgets after three reads", got, err, github.reads.Load())
	}
}

func TestRoleHeadDoesNotKeepTheOldCommitAfterAPush(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{
		path + "@" + mainHead: "Original rules.", path + "@" + movedHead: "New rules.",
	})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	clock := time.Now()
	files.now = func() time.Time { return clock }
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	read := func(want string) {
		t.Helper()
		got, err := files.read(t.Context(), repo, "main", claim.RoleTester)
		if err != nil || got.Text != want {
			t.Fatalf("main role = %q, %v; want %q", got.Text, err, want)
		}
	}

	read("Original rules.")
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
	read("Original rules.")
	github.moveBranch("main", movedHead)
	read("Original rules.")
	if got := len(github.branchReads()); got != 2 {
		t.Errorf("another launch immediately after the push made %d total head reads, want two", got)
	}
	clock = clock.Add(5 * time.Second)
	read("New rules.")
	read("New rules.")
	if got := len(github.branchReads()); got != 3 {
		t.Errorf("five launches made %d total head reads, want three", got)
	}
}

func TestRoleHeadRechecksAnIntermediateCommitAfterTwoPushes(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{
		path + "@" + mainHead:  "Original rules.",
		path + "@" + movedHead: "Intermediate rules.",
		path + "@" + thirdHead: "Final rules.",
	})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	clock := time.Now()
	files.now = func() time.Time { return clock }
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	read := func(want string) {
		t.Helper()
		got, err := files.read(t.Context(), repo, "main", claim.RoleTester)
		if err != nil || got.Text != want {
			t.Fatalf("main role = %q, %v; want %q", got.Text, err, want)
		}
	}

	read("Original rules.")
	for range 2 {
		publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
	}
	github.moveBranch("main", movedHead)
	read("Intermediate rules.")
	github.moveBranch("main", thirdHead)
	clock = clock.Add(5 * time.Second)
	read("Final rules.")
}

func TestFirstRoleHeadReadRechecksAfterAPush(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{
		path + "@" + mainHead: "Original rules.", path + "@" + movedHead: "New rules.",
	})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	clock := time.Now()
	files.now = func() time.Time { return clock }
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	read := func(want string) {
		t.Helper()
		got, err := files.read(t.Context(), repo, "main", claim.RoleTester)
		if err != nil || got.Text != want {
			t.Fatalf("main role = %q, %v; want %q", got.Text, err, want)
		}
	}

	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
	if got := len(github.branchReads()); got != 0 {
		t.Fatalf("push before the first launch made %d head reads, want zero", got)
	}
	read("Original rules.")
	github.moveBranch("main", movedHead)
	clock = clock.Add(2 * time.Second)
	read("Original rules.")
	clock = clock.Add(3 * time.Second)
	read("New rules.")
	if got := len(github.branchReads()); got != 2 {
		t.Errorf("GitHub answered %d head reads, want two", got)
	}
}

func TestDefaultBranchRechecksAnOldAnswerAfterARepositoryEvent(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"Named", "Fresh"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			clock := time.Now()
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
			publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
			repo := ghrepo.MustParse("acme/widgets")
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
				t.Fatalf("default branch before the event = %+v, %v; want main", got, err)
			}
			publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
			readAfterEvent := branches.Named
			if method == "Fresh" {
				readAfterEvent = branches.Fresh
			}
			if got, err := readAfterEvent(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
				t.Fatalf("first read after the event = %+v, %v; want main while GitHub is behind", got, err)
			}

			github.mu.Lock()
			github.defaultBranch = "trunk"
			github.mu.Unlock()
			clock = clock.Add(2 * time.Second)
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 2 {
				t.Fatalf("lookup within three seconds = %+v, %v after %d reads; want main after two reads", got, err, github.reads.Load())
			}
			clock = clock.Add(3 * time.Second)
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" {
				t.Fatalf("lookup after GitHub caught up = %+v, %v; want trunk", got, err)
			}
			clock = clock.Add(5 * time.Second)
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 3 {
				t.Fatalf("lookup after seeing the new branch = %+v, %v after %d reads; want trunk after three reads", got, err, github.reads.Load())
			}
		})
	}
}

func TestRoleHeadReadCrossingEventWindowRechecks(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, nil)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	origin := time.Now()
	var seconds atomic.Int64
	files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	key := files.branchKey(repo, "main")
	read := func(want string) {
		t.Helper()
		if got, err := files.head(t.Context(), repo, key); err != nil || got != want {
			t.Fatalf("main head = %q, %v; want %q", got, err, want)
		}
	}

	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
	seconds.Store(29)
	github.mu.Lock()
	github.duringHeadRead = func() {
		seconds.Store(31)
		github.heads["main"] = movedHead
	}
	github.mu.Unlock()
	read(mainHead)
	seconds.Store(35)
	read(movedHead)
}

func TestDefaultBranchReadCrossingEventWindowRechecks(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	origin := time.Now()
	var seconds atomic.Int64
	now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
	repo := ghrepo.MustParse("acme/widgets")

	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
	seconds.Store(29)
	started, resume := github.pauseNextRead(t, http.StatusOK, "main", "")
	read := make(chan ghbranch.Repository, 1)
	go func() {
		got, err := branches.Named(t.Context(), repo)
		if err != nil {
			t.Errorf("first lookup: %v", err)
		}
		read <- got
	}()
	testwait.Receive(t, "the first default-branch read to reach GitHub", started)
	seconds.Store(31)
	publish(repositoryCacheMessage(t, `{"repository":"other/widgets","repository_id":"900"}`))
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	resume()
	if got := testwait.Receive(t, "the delayed GitHub response", read); got.DefaultBranch != "main" {
		t.Fatalf("delayed lookup = %+v; want the original main response", got)
	}
	seconds.Store(35)
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" {
		t.Fatalf("lookup after the delayed response = %+v, %v; want trunk", got, err)
	}
}

func TestDefaultBranchRechecksAcrossConflictingRepositoryAliases(t *testing.T) {
	t.Parallel()
	var branch atomic.Value
	branch.Store("main")
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets" && r.URL.Path != "/repos/acme/old-widgets" {
			githubtest.Unexpected(t, w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 541, "full_name": "acme/widgets", "default_branch": branch.Load()})
	}})
	clock := time.Now()
	branches := newDefaultBranches(roleTokens{}, nil, github, defaultBranchTTL, func() time.Time { return clock })
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
	repo, alias := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("acme/old-widgets")
	read := func(name ghrepo.Repository, want string) {
		t.Helper()
		if got, err := branches.Named(t.Context(), name); err != nil || got.DefaultBranch != want {
			t.Fatalf("lookup of %s = %+v, %v; want %s", name, got, err, want)
		}
	}

	read(alias, "main")
	branch.Store("release")
	read(repo, "release")
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
	read(alias, "release")
	branch.Store("trunk")
	clock = clock.Add(5 * time.Second)
	read(alias, "trunk")
}

func TestFreshDefaultBranchSurvivesAnUnrelatedRepositoryEvent(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
	repo := ghrepo.MustParse("acme/widgets")
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
		t.Fatalf("first lookup = %+v, %v; want main", got, err)
	}

	started, resume := github.pauseNextRead(t, http.StatusOK, "trunk", "")
	fresh := make(chan string, 1)
	go func() {
		got, err := branches.Fresh(t.Context(), repo)
		if err != nil {
			t.Errorf("fresh lookup: %v", err)
		}
		fresh <- got.DefaultBranch
	}()
	testwait.Receive(t, "the fresh request to reach GitHub", started)
	publish(repositoryCacheMessage(t, `{"repository":"other/widgets","repository_id":"900"}`))
	resume()
	if got := testwait.Receive(t, "the fresh lookup", fresh); got != "trunk" {
		t.Fatalf("fresh lookup returned %q; want trunk", got)
	}
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" {
		t.Fatalf("named lookup after fresh lookup = %+v, %v; want trunk", got, err)
	}
	if got := github.reads.Load(); got != 2 {
		t.Errorf("GitHub answered %d metadata reads, want two", got)
	}
}

func TestFirstDefaultBranchReadDoesNotKeepAnAnswerFromBeforeARename(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
	oldName := ghrepo.MustParse("acme/widgets")
	started, resume := github.pauseNextRead(t, http.StatusOK, "main", "")
	first := make(chan ghbranch.Repository, 1)
	go func() {
		got, err := branches.Named(t.Context(), oldName)
		if err != nil {
			t.Errorf("first lookup: %v", err)
		}
		first <- got
	}()
	testwait.Receive(t, "the first request to reach GitHub", started)
	publish(repositoryCacheMessage(t, `{"repository":"acme/gadgets","repository_id":"541"}`))
	resume()
	if got := testwait.Receive(t, "the first lookup", first); got.Name != oldName || got.DefaultBranch != "main" {
		t.Fatalf("first lookup = %+v; want the answer from before the rename", got)
	}

	github.mu.Lock()
	github.fullName, github.defaultBranch = "acme/gadgets", "trunk"
	github.mu.Unlock()
	if got, err := branches.Named(t.Context(), oldName); err != nil || got.Name.String() != "acme/gadgets" || got.DefaultBranch != "trunk" {
		t.Fatalf("lookup after rename = %+v, %v; want acme/gadgets at trunk", got, err)
	}
}

func TestOutsideTaskLaunchKeepsItsBranchWhenARepositoryEventOverlapsARateLimit(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			clock := time.Now()
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
			holds := make(chan limitedRead, 2)
			branches.onHold = func(read limitedRead, _ ghbranch.Repository) { holds <- read }
			w := &workflowRuntime{defaultBranches: branches}
			publish := publishRepositoryCacheEvents(t, w)
			snapshot := dispatch.WorkflowSnapshot{Issue: "ACME-1"}
			attempt := dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{Repository: "acme/widgets"}}
			launch := func() (string, error) {
				spec, err := w.selectedTaskLaunchSpec(t.Context(), snapshot, attempt, "OTHER-7", report.Placement{})
				return spec.DefaultBranch, err
			}
			if got, err := launch(); err != nil || got != "main" {
				t.Fatalf("initial outside launch = %q, %v; want main", got, err)
			}

			clock = clock.Add(25 * time.Hour)
			started, resume := github.pauseNextRead(t, status, "", "60")
			launched := make(chan string, 1)
			go func() {
				got, err := launch()
				if err != nil {
					t.Errorf("outside launch refused after repository event and HTTP %d: %v", status, err)
				}
				launched <- got
			}()
			testwait.Receive(t, "the outside launch's request to reach GitHub", started)
			publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
			resume()
			if got := testwait.Receive(t, "the outside task launch spec", launched); got != "main" {
				t.Errorf("overlapping outside launch used branch %q; want main", got)
			}
			select {
			case hold := <-holds:
				if hold.answer.Status != status || !hold.until.Equal(clock.Add(time.Minute)) {
					t.Errorf("hold after GitHub HTTP %d = %+v; want a one-minute hold", status, hold)
				}
			default:
				t.Error("no GitHub hold recorded")
			}
			github.answer(http.StatusInternalServerError)
			if got, err := launch(); err != nil || got != "main" {
				t.Errorf("another outside launch during the hold = %q, %v; want main", got, err)
			}
			if got := github.reads.Load(); got != 2 {
				t.Errorf("GitHub received %d requests, want the initial read and the refusal only", got)
			}
		})
	}
}

const repositoryCacheTestStream = "ENVOY_NOTIFICATIONS"
const repositoryCacheTestProject = "ACME"

type repositoryCacheTestBus struct {
	js         nats.JetStreamContext
	subscriber *nats.Conn
	proxy      *testnats.CutProxy
}

func startRepositoryCacheTestBus(t *testing.T, w *workflowRuntime) repositoryCacheTestBus {
	t.Helper()
	_, url := testnats.StartInProcess(t)
	publisher := testnats.Connect(t, url)
	js, err := publisher.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{
		Name: repositoryCacheTestStream, Subjects: []string{listenerwire.GitHubRepositoryCacheSubject},
		Storage: nats.MemoryStorage, MaxAge: 72 * time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	proxy := testnats.NewCutProxy(t, strings.TrimPrefix(url, "nats://"))
	subscriber := testnats.Connect(t, "nats://"+proxy.Addr, nats.ReconnectWait(20*time.Millisecond), nats.MaxReconnects(-1))
	bus := repositoryCacheTestBus{js: js, subscriber: subscriber, proxy: proxy}
	bus.watch(t, w, subscriber)
	return bus
}

func (bus repositoryCacheTestBus) watch(t *testing.T, w *workflowRuntime, conn *nats.Conn) {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	w.watchRepositoryCache(conn)
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	w.watchRetainedRepositoryCache(t.Context(), js, repositoryCacheTestProject)
}

func (bus repositoryCacheTestBus) publish(t *testing.T, msg *nats.Msg) uint64 {
	t.Helper()
	ack, err := bus.js.PublishMsg(msg)
	if err != nil || ack.Stream != repositoryCacheTestStream || ack.Sequence == 0 {
		t.Fatalf("store cache notice: ack = %+v, err = %v", ack, err)
	}
	t.Logf("JetStream stored repository cache sequence %d", ack.Sequence)
	return ack.Sequence
}

func (bus repositoryCacheTestBus) drain(t *testing.T, sequence uint64) {
	t.Helper()
	name := consumernames.DaemonConsumerName(repositoryCacheTestProject, consumernames.DaemonRepositoryCache)
	testwait.Eventually(t, "the repository cache durable to acknowledge the published sequence", func() bool {
		info, err := bus.js.ConsumerInfo(repositoryCacheTestStream, name, nats.MaxWait(time.Second))
		return err == nil && info.AckFloor.Stream >= sequence && info.NumAckPending == 0
	})
	if !bus.subscriber.IsClosed() {
		drainRepositoryCacheLiveSubscription(t, bus.subscriber)
	}
}

func drainRepositoryCacheLiveSubscription(t *testing.T, conn *nats.Conn) {
	t.Helper()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	handled := make(chan struct{})
	if err := conn.Barrier(func() { close(handled) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the live repository cache subscriber to finish", handled)
}

func (bus repositoryCacheTestBus) cut(t *testing.T) {
	t.Helper()
	bus.proxy.Cut()
	testwait.Eventually(t, "the repository cache connection to drop", bus.subscriber.IsReconnecting)
}

func (bus repositoryCacheTestBus) restore(t *testing.T) {
	t.Helper()
	bus.proxy.Restore()
	testwait.Eventually(t, "the repository cache connection to return", bus.subscriber.IsConnected)
}

func TestRepositoryCacheAcknowledgesAStoredNoticeAndRefreshesOnLiveDelivery(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{"head", "metadata"} {
		for _, route := range []string{"uninterrupted", "cut"} {
			t.Run(endpoint+"/"+route, func(t *testing.T) {
				t.Parallel()
				repo := ghrepo.MustParse("acme/widgets")
				w := &workflowRuntime{}
				var read, readOther func() string
				var change func()
				var count func() int
				var contentsReads func() int
				var old, current, other, payload string
				switch endpoint {
				case "head":
					const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
					old, current, other = "Original rules.", "New rules.", "Release rules."
					github := newRoleFileGitHub(t, map[string]string{
						path + "@" + mainHead: old, path + "@" + movedHead: current, path + "@" + releaseHead: other,
					})
					w.roleFiles = newTestRoleFiles(github, nil, &bytes.Buffer{})
					readRole := func(branch string) string {
						got, err := w.roleFiles.read(t.Context(), repo, branch, claim.RoleTester)
						if err != nil {
							t.Fatal(err)
						}
						return got.Text
					}
					read, readOther = func() string { return readRole("main") }, func() string { return readRole("release/v7.1") }
					count = func() int { return len(github.branchReads()) }
					contentsReads = func() int { return len(github.contentsReads()) }
					change = func() { github.moveBranch("main", movedHead) }
					payload = `{"repository":"acme/widgets","branch":"main"}`
				case "metadata":
					old, current, other = "main", "trunk", "release"
					var branch atomic.Value
					var reads atomic.Int32
					branch.Store(old)
					api := githubtest.Server(t, githubtest.Spec{Handle: func(response http.ResponseWriter, request *http.Request) {
						reads.Add(1)
						switch request.Method + " " + request.URL.Path {
						case "GET /repos/acme/widgets":
							_ = json.NewEncoder(response).Encode(map[string]any{"id": 541, "full_name": "acme/widgets", "default_branch": branch.Load()})
						case "GET /repos/acme/other":
							_ = json.NewEncoder(response).Encode(map[string]any{"id": 542, "full_name": "acme/other", "default_branch": other})
						default:
							githubtest.Unexpected(t, response, request)
						}
					}})
					w.defaultBranches = newDefaultBranches(roleTokens{}, nil, api, defaultBranchTTL, time.Now)
					launch := func(name string) string {
						spec, err := w.selectedTaskLaunchSpec(t.Context(), dispatch.WorkflowSnapshot{Issue: "ACME-1"},
							dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{Repository: name}}, "OTHER-7", report.Placement{})
						if err != nil {
							t.Fatal(err)
						}
						return spec.DefaultBranch
					}
					read, readOther = func() string { return launch("acme/widgets") }, func() string { return launch("acme/other") }
					count = func() int { return int(reads.Load()) }
					change = func() { branch.Store(current) }
					payload = `{"repository":"acme/widgets","repository_id":"541"}`
				}
				bus := startRepositoryCacheTestBus(t, w)
				if got, unrelated := read(), readOther(); got != old || unrelated != other || count() != 2 {
					t.Fatalf("warm results = %q, %q with %d GETs, want %q, %q with 2", got, unrelated, count(), old, other)
				}
				if contentsReads != nil && contentsReads() != 2 {
					t.Fatalf("warming two ref heads made %d contents GETs, want 2", contentsReads())
				}
				if route == "cut" {
					bus.cut(t)
				}
				notice := repositoryCacheMessage(t, payload)
				sequence := bus.publish(t, notice)
				change()
				if route == "cut" {
					bus.restore(t)
				}
				bus.drain(t, sequence)
				if got := count(); got != 2 {
					t.Fatalf("delivering the notice made %d GitHub GETs, want zero", got-2)
				}
				if contentsReads != nil && contentsReads() != 2 {
					t.Fatalf("delivery made %d additional contents GETs, want 0", contentsReads()-2)
				}
				if route == "cut" {
					if got := read(); got != old || count() != 2 {
						t.Fatalf("lookup after retained notice = %q with %d post-notice GETs, want %q with 0", got, count()-2, old)
					}
					bus.drain(t, bus.publish(t, notice))
				}
				if got, unrelated := read(), readOther(); got != current || unrelated != other || count() != 3 {
					t.Fatalf("cached values = %q, %q with %d post-notice GETs, want %q, %q with 1", got, unrelated, count()-2, current, other)
				}
				if contentsReads != nil {
					if got := contentsReads() - 2; got != 1 {
						t.Fatalf("contents GETs after %s delivery = %d, want 1", route, got)
					}
					t.Logf("warm role after %s delivery: %d ref GETs and 1 contents GET after warm-up", route, count()-2)
				}
				t.Logf("GitHub %s GETs: 2 warm-up, 0 during delivery, %d after delivery", endpoint, count()-2)
			})
		}
	}
}

func TestRepositoryCacheUsesBaseNoticePolicy(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{"head", "Named", "Fresh"} {
		for _, timing := range []string{"current", "lagging"} {
			t.Run(endpoint+"/"+timing, func(t *testing.T) {
				t.Parallel()
				origin := time.Now()
				var seconds atomic.Int64
				now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
				repo := ghrepo.MustParse("acme/widgets")
				w := &workflowRuntime{}
				var read, first func() string
				var set func(string)
				var count func() int
				var old, current, payload string
				switch endpoint {
				case "head":
					github := newRoleFileGitHub(t, nil)
					files := newTestRoleFiles(github, nil, &bytes.Buffer{})
					files.now = now
					w.roleFiles = files
					old, current = mainHead, thirdHead
					set = func(sha string) { github.moveBranch("main", sha) }
					count = func() int { return len(github.branchReads()) }
					read = func() string {
						got, err := files.head(t.Context(), repo, files.branchKey(repo, "main"))
						if err != nil {
							t.Fatal(err)
						}
						return got
					}
					payload = `{"repository":"acme/widgets","branch":"main"}`
				default:
					old, current = "main", "trunk"
					github := newRepositoryGitHub(t, old)
					branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
					w.defaultBranches = branches
					set = func(branch string) {
						github.mu.Lock()
						github.defaultBranch = branch
						github.mu.Unlock()
					}
					count = func() int { return int(github.reads.Load()) }
					readValue := func(fresh bool) string {
						method := branches.Named
						if fresh {
							method = branches.Fresh
						}
						got, err := method(t.Context(), repo)
						if err != nil {
							t.Fatal(err)
						}
						return got.DefaultBranch
					}
					read, first = func() string { return readValue(false) }, func() string { return readValue(endpoint == "Fresh") }
					payload = `{"repository":"acme/widgets","repository_id":"541"}`
				}
				if first == nil {
					first = read
				}
				bus := startRepositoryCacheTestBus(t, w)
				if got := read(); got != old || count() != 1 {
					t.Fatalf("warm value = %q with %d GETs, want %q with 1", got, count(), old)
				}
				firstAnswer, wantReads := current, 1
				lagging := timing == "lagging"
				if lagging {
					firstAnswer, wantReads = old, 2
				}
				set(firstAnswer)
				bus.drain(t, bus.publish(t, repositoryCacheMessage(t, payload)))
				got := first()
				if count() != 2 || got != firstAnswer {
					t.Fatalf("first lookup = %q with %d post-notice GETs, GitHub served %q with 1", got, count()-1, firstAnswer)
				}
				for _, second := range []int64{1, 2, 4, 7, 60} {
					seconds.Store(second)
					want := current
					if lagging && second < 4 {
						want = old
					}
					if second == 4 {
						set(current)
					}
					if got := read(); got != want {
						t.Errorf("lookup at %ds = %q, want %q", second, got, want)
						break
					}
				}
				if got := count() - 1; got != wantReads {
					t.Errorf("post-notice GitHub GETs = %d, want %d", got, wantReads)
				}
				t.Logf("GitHub %s GETs: 1 warm-up, %d in the minute after the notice", endpoint, count()-1)
				set(old)
				expiry := defaultBranchTTL
				if endpoint == "head" {
					expiry = repositoryRoleHeadMaxAge
				}
				if lagging {
					expiry += 4 * time.Second
				}
				seconds.Store(int64(expiry/time.Second) - 1)
				if got := read(); got != current || count() != wantReads+1 {
					t.Errorf("lookup before ordinary expiry = %q after %d total GETs, want %q", got, count(), current)
				}
				seconds.Store(int64(expiry / time.Second))
				if got := read(); got != old || count() != wantReads+2 {
					t.Errorf("lookup after the ordinary expiry with no new notice = %q after %d total GETs, want %q after %d", got, count(), old, wantReads+2)
				}
			})
		}
	}
}

func TestRepositoryCacheConfirmsRefDeletionWithGitHub(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, nil)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	key := files.branchKey(repo, "main")
	if got, err := files.head(t.Context(), repo, key); err != nil || got != mainHead {
		t.Fatalf("warm head = %q, %v, want %s", got, err, mainHead)
	}
	github.mu.Lock()
	delete(github.heads, "main")
	github.mu.Unlock()
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`)))
	if got, err := files.head(t.Context(), repo, key); err == nil || got != "" || len(github.branchReads()) != 2 {
		t.Fatalf("deleted head = %q, %v after %d GETs, want the GitHub not-found result after 2", got, err, len(github.branchReads()))
	}
	github.moveBranch("main", thirdHead)
	if got, err := files.head(t.Context(), repo, key); err != nil || got != thirdHead || len(github.branchReads()) != 3 {
		t.Fatalf("recreated head = %q, %v, want %s", got, err, thirdHead)
	}
}

func TestRepositoryCacheColdRestartDoesNotScheduleAnotherRead(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	roleGitHub := newRoleFileGitHub(t, map[string]string{
		path + "@" + mainHead: "old", path + "@" + movedHead: "new",
	})
	origin := time.Now()
	var seconds atomic.Int64
	now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	newWorkflow := func() *workflowRuntime {
		files := newTestRoleFiles(roleGitHub, nil, &bytes.Buffer{})
		files.now = now
		return &workflowRuntime{
			defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now),
			roleFiles:       files,
		}
	}
	bus := startRepositoryCacheTestBus(t, newWorkflow())
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/other","repository_id":"999"}`)))
	bus.subscriber.Close()
	bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
	sequence := bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
	restarted := newWorkflow()
	reconnect := testnats.Connect(t, "nats://"+bus.proxy.Addr)
	bus.watch(t, restarted, reconnect)
	bus.drain(t, sequence)
	repo := ghrepo.MustParse("acme/widgets")
	lookup := func(wantBranch, wantRole string, metadata, heads, contents int) {
		t.Helper()
		got, err := restarted.defaultBranches.Named(t.Context(), repo)
		if err != nil || got.DefaultBranch != wantBranch || int(github.reads.Load()) != metadata {
			t.Errorf("metadata = %+v, %v after %d GETs, want %q after %d", got, err, github.reads.Load(), wantBranch, metadata)
		}
		role, err := restarted.roleFiles.read(t.Context(), repo, "main", claim.RoleTester)
		if err != nil || role.Text != wantRole || len(roleGitHub.branchReads()) != heads || len(roleGitHub.contentsReads()) != contents {
			t.Errorf("role = %q, %v after %d ref and %d contents GETs, want %q after %d and %d",
				role.Text, err, len(roleGitHub.branchReads()), len(roleGitHub.contentsReads()), wantRole, heads, contents)
		}
	}
	lookup("main", "old", 1, 1, 1)
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	roleGitHub.moveBranch("main", movedHead)
	seconds.Store(4)
	lookup("main", "old", 1, 1, 1)
	seconds.Store(int64(repositoryRoleHeadMaxAge / time.Second))
	lookup("main", "new", 1, 2, 2)
	seconds.Store(int64(defaultBranchTTL / time.Second))
	lookup("trunk", "new", 2, 3, 2)
}

func TestRepositoryCacheDoesNotPromoteAReadAcrossANewerNotice(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches})
	repo := ghrepo.MustParse("acme/widgets")
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
		t.Fatalf("warm default branch = %+v, %v, want main", got, err)
	}
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`)))
	started, resume := github.pauseNextRead(t, http.StatusOK, "intermediate", "")
	finished := make(chan string, 1)
	go func() {
		got, err := branches.Named(t.Context(), repo)
		if err != nil {
			t.Errorf("lookup across notice: %v", err)
		}
		finished <- got.DefaultBranch
	}()
	testwait.Receive(t, "the first lookup to reach GitHub", started)
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/gadgets","repository_id":"541"}`)))
	resume()
	if got := testwait.Receive(t, "the first lookup to finish", finished); got != "intermediate" {
		t.Errorf("first lookup got %q, want the response already in flight", got)
	}
	github.mu.Lock()
	github.defaultBranch, github.fullName = "trunk", "acme/gadgets"
	github.mu.Unlock()
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 3 {
		t.Fatalf("lookup after rename = %+v, %v with %d GETs, want trunk with 3", got, err, github.reads.Load())
	}
}

func TestRepositoryCacheAcknowledgesAReplayBurstWithoutReadingGitHub(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches})
	repo := ghrepo.MustParse("acme/widgets")
	read := func(want string) {
		t.Helper()
		if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != want {
			t.Fatalf("default branch = %+v, %v, want %s", got, err, want)
		}
	}
	read("main")
	bus.cut(t)
	notice := `{"repository":"acme/widgets","repository_id":"541"}`
	var tail uint64
	for range 101 {
		tail = bus.publish(t, repositoryCacheMessage(t, notice))
	}
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	if got := github.reads.Load(); got != 1 {
		t.Fatalf("cut route and queued notices sent %d metadata GETs, want zero", got-1)
	}
	bus.restore(t)
	read("main")
	bus.drain(t, tail)
	read("main")
	if got := github.reads.Load(); got != 1 {
		t.Fatalf("post-replay lookups sent %d metadata GETs, want zero", got-1)
	}
}

func TestRepositoryCacheHistoryLossKeepsNormalExpiry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		replace bool
		held    bool
	}{
		{name: "stream replaced", replace: true},
		{name: "retained suffix with a missing prefix"},
		{name: "rate-limit hold", replace: true, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			logs := &syncBuffer{}
			origin := time.Now()
			var seconds atomic.Int64
			now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
			bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches, log: grantLogger(logs)})
			repo := ghrepo.MustParse("acme/widgets")
			warm, err := branches.Named(t.Context(), repo)
			if err != nil || warm.DefaultBranch != "main" || github.reads.Load() != 1 {
				t.Fatalf("warm value = %+v, %v after %d GETs, want main after 1", warm, err, github.reads.Load())
			}
			if tc.held {
				branches.hold(repo, warm, origin.Add(time.Minute))
			}

			bus.cut(t)
			if tc.replace {
				if err := bus.js.DeleteStream(repositoryCacheTestStream); err != nil {
					t.Fatal(err)
				}
				if _, err := bus.js.AddStream(&nats.StreamConfig{
					Name: repositoryCacheTestStream, Subjects: []string{listenerwire.GitHubRepositoryCacheSubject},
					Storage: nats.MemoryStorage, MaxAge: 72 * time.Hour,
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				missed := bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
				if err := bus.js.PurgeStream(repositoryCacheTestStream); err != nil {
					t.Fatal(err)
				}
				retained := bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/other","repository_id":"999"}`))
				info, err := bus.js.StreamInfo(repositoryCacheTestStream)
				if err != nil || info.State.FirstSeq != retained || retained != missed+1 {
					t.Fatalf("replay boundary after removing sequence %d = %+v, %v, want first retained %d", missed, info, err, retained)
				}
			}
			github.mu.Lock()
			github.defaultBranch = "trunk"
			github.mu.Unlock()

			bus.restore(t)
			testwait.Eventually(t, "the daemon to verify catch-up and report lost retained history", func() bool {
				logged := logs.String()
				return strings.Contains(logged, "repository cache retained history lost") &&
					strings.Count(logged, "repository cache catch-up verified") >= 2
			})
			if got := github.reads.Load(); got != 1 {
				t.Fatalf("catch-up made %d metadata GETs, want zero", got-1)
			}
			if tc.held {
				seconds.Store(59)
				if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
					t.Fatalf("lookup before reset = %+v, %v after %d GETs, want main without a read", got, err, github.reads.Load())
				}
				seconds.Store(60)
			} else {
				seconds.Store(int64(defaultBranchTTL/time.Second) - 1)
				if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
					t.Errorf("lookup before normal expiry = %+v, %v after %d GETs, want main after one", got, err, github.reads.Load())
				}
				seconds.Store(int64(defaultBranchTTL / time.Second))
			}
			for range 2 {
				if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 2 {
					t.Fatalf("eligible lookup after history loss = %+v, %v after %d GETs, want trunk after one new read", got, err, github.reads.Load())
				}
			}
		})
	}
}

func TestRepositoryCacheTracksLiveCoverageBeforeReconnect(t *testing.T) {
	t.Parallel()
	const unrelated = `{"repository":"other/widgets","repository_id":"999"}`
	const affected = `{"repository":"acme/widgets","repository_id":"541"}`
	const otherSubject = "notifications.github.acme.widgets.push.branch.main"
	for _, scenario := range []string{"acknowledged prefix removed", "durable deleted", "missing interior notice", "retained nonmatching notice", "live missing interior notice", "live missing interior notice before matching notice", "live retained nonmatching notice"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			logs := &syncBuffer{}
			origin := time.Now()
			var seconds atomic.Int64
			now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
			bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches, log: grantLogger(logs)})
			stream, err := bus.js.StreamInfo(repositoryCacheTestStream)
			if err != nil {
				t.Fatal(err)
			}
			stream.Config.Subjects = append(stream.Config.Subjects, otherSubject)
			if _, err := bus.js.UpdateStream(&stream.Config); err != nil {
				t.Fatal(err)
			}
			repo := ghrepo.MustParse("acme/widgets")
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
				t.Fatalf("warm lookup = %+v, %v after %d GETs, want main after one", got, err, github.reads.Load())
			}
			first := bus.publish(t, repositoryCacheMessage(t, unrelated))
			bus.drain(t, first)
			name := consumernames.DaemonConsumerName(repositoryCacheTestProject, consumernames.DaemonRepositoryCache)
			live := strings.HasPrefix(scenario, "live ")
			var js jetstream.JetStream
			if live {
				js, err = jetstream.New(bus.subscriber)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := js.PauseConsumer(t.Context(), repositoryCacheTestStream, name, time.Now().Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			} else {
				bus.cut(t)
			}
			scenario := strings.TrimPrefix(scenario, "live ")
			want, reads := "main", int32(1)
			var tail uint64
			switch scenario {
			case "acknowledged prefix removed":
				tail = bus.publish(t, repositoryCacheMessage(t, unrelated))
				if err := bus.js.DeleteMsg(repositoryCacheTestStream, first); err != nil {
					t.Fatal(err)
				}
				info, err := bus.js.StreamInfo(repositoryCacheTestStream)
				if err != nil || info.State.FirstSeq != tail {
					t.Fatalf("first retained sequence = %+v, %v, want %d", info, err, tail)
				}
			case "durable deleted":
				tail = bus.publish(t, repositoryCacheMessage(t, affected))
				if err := bus.js.DeleteConsumer(repositoryCacheTestStream, name); err != nil {
					t.Fatal(err)
				}
			case "missing interior notice", "missing interior notice before matching notice":
				missing := bus.publish(t, repositoryCacheMessage(t, unrelated))
				payload := unrelated
				if scenario == "missing interior notice before matching notice" {
					payload = affected
				}
				tail = bus.publish(t, repositoryCacheMessage(t, payload))
				if err := bus.js.DeleteMsg(repositoryCacheTestStream, missing); err != nil {
					t.Fatal(err)
				}
				info, err := bus.js.StreamInfo(repositoryCacheTestStream)
				if err != nil || info.State.FirstSeq != first || info.State.LastSeq != tail || info.State.Msgs != 2 {
					t.Fatalf("stream after removing %d = %+v, %v, want retained ends %d and %d", missing, info, err, first, tail)
				}
				if live && payload == affected {
					want, reads = "trunk", 2
				}
			case "retained nonmatching notice":
				ack, err := bus.js.Publish(otherSubject, nil)
				if err != nil || ack.Sequence != first+1 {
					t.Fatalf("store nonmatching notice = %+v, %v, want sequence %d", ack, err, first+1)
				}
				tail = bus.publish(t, repositoryCacheMessage(t, unrelated))
			}
			github.mu.Lock()
			github.defaultBranch = "trunk"
			github.mu.Unlock()
			if live {
				if _, err := js.ResumeConsumer(t.Context(), repositoryCacheTestStream, name); err != nil {
					t.Fatal(err)
				}
			} else {
				bus.restore(t)
			}
			bus.drain(t, tail)
			if live {
				if !bus.subscriber.IsConnected() || bus.subscriber.Stats().Reconnects != 0 {
					t.Fatal("live sequence test lost its NATS connection")
				}
			} else {
				testwait.Eventually(t, "the daemon to verify catch-up", func() bool {
					return strings.Count(logs.String(), "repository cache catch-up verified") >= 2
				})
			}
			if got := github.reads.Load(); got != 1 {
				t.Fatalf("catch-up made %d additional GETs, want zero", got-1)
			}
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != want || github.reads.Load() != reads {
				t.Errorf("lookup after catch-up = %+v, %v after %d GETs, want %s after %d", got, err, github.reads.Load(), want, reads)
			}
			seconds.Store(4)
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != want || github.reads.Load() != reads {
				t.Errorf("second lookup after catch-up = %+v, %v after %d GETs, want %s after %d", got, err, github.reads.Load(), want, reads)
			}
			if lost := strings.Contains(logs.String(), "repository cache retained history lost"); lost != strings.HasPrefix(scenario, "missing interior notice") {
				t.Errorf("history loss reported = %v:\n%s", lost, logs.String())
			}
			if scenario == "durable deleted" {
				info, err := bus.js.ConsumerInfo(repositoryCacheTestStream, name)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("recreated durable started at %d and acknowledged %d messages", info.Config.OptStartSeq, info.AckFloor.Consumer)
				if info.Config.OptStartSeq != tail || info.AckFloor.Consumer != 1 {
					t.Errorf("recreated durable started at %d and acknowledged %d messages, want start at %d and one acknowledgement", info.Config.OptStartSeq, info.AckFloor.Consumer, tail)
				}
			}
		})
	}
}

func TestRepositoryCacheRecoveryRetriesWithoutMakingARoleHeadDue(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, nil)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	origin := time.Now()
	var seconds atomic.Int64
	files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	logs := &syncBuffer{}
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{roleFiles: files, log: grantLogger(logs)})
	repo := ghrepo.MustParse("acme/widgets")
	key := files.branchKey(repo, "main")
	lookup := func(want string, reads int) {
		t.Helper()
		if got, err := files.head(t.Context(), repo, key); err != nil || got != want || len(github.branchReads()) != reads {
			t.Fatalf("head = %q, %v after %d GETs, want %q after %d", got, err, len(github.branchReads()), want, reads)
		}
	}
	lookup(mainHead, 1)
	bus.cut(t)
	if err := bus.js.DeleteStream(repositoryCacheTestStream); err != nil {
		t.Fatal(err)
	}
	bus.restore(t)
	testwait.Eventually(t, "the receiver to find the stream unavailable", func() bool {
		logged := logs.String()
		return strings.Contains(logged, "repository cache catch-up unverified") && strings.Contains(logged, "open notification stream")
	})
	bus.cut(t)
	if _, err := bus.js.AddStream(&nats.StreamConfig{
		Name: repositoryCacheTestStream, Subjects: []string{listenerwire.GitHubRepositoryCacheSubject},
		Storage: nats.MemoryStorage,
	}); err != nil {
		t.Fatal(err)
	}
	tail := bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
	github.moveBranch("main", movedHead)

	bus.restore(t)
	bus.drain(t, tail)
	testwait.Eventually(t, "the receiver to verify the replacement stream", func() bool {
		logged := logs.String()
		return strings.Contains(logged, "repository cache retained history lost") &&
			strings.Count(logged, "repository cache catch-up verified") >= 2
	})
	lookup(mainHead, 1)
	seconds.Store(int64(repositoryRoleHeadMaxAge/time.Second) - 1)
	lookup(mainHead, 1)
	seconds.Store(int64(repositoryRoleHeadMaxAge / time.Second))
	lookup(movedHead, 2)
}

func TestRepositoryCacheLossKeepsThePreviousRoleHead(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"notice pending", "two notices pending", "two notices with retained replay",
		"read pending", "recheck pending", "replay during pending recheck",
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			origin := time.Now()
			var seconds atomic.Int64
			github := newRoleFileGitHub(t, nil)
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			logs := &syncBuffer{}
			bus := startRepositoryCacheTestBus(t, &workflowRuntime{roleFiles: files, log: grantLogger(logs)})
			repo := ghrepo.MustParse("acme/widgets")
			key := files.branchKey(repo, "main")
			lookup := func(want string, reads int) {
				t.Helper()
				got, err := files.head(t.Context(), repo, key)
				if got != want || err != nil || len(github.branchReads()) != reads {
					t.Fatalf("head = %q, %v after %d GETs, want %q after %d", got, err, len(github.branchReads()), want, reads)
				}
			}
			lookup(mainHead, 1)
			const payload = `{"repository":"acme/widgets","branch":"main"}`
			reads := 1
			replay := scenario == "replay during pending recheck"
			retained := scenario == "two notices with retained replay"
			twoNotices := scenario == "two notices pending" || retained
			if scenario == "recheck pending" || replay {
				files.invalidateHead(repo, "main")
				reads++
				lookup(mainHead, reads)
				seconds.Store(3)
			} else {
				bus.drain(t, bus.publish(t, repositoryCacheMessage(t, payload)))
				if twoNotices {
					bus.drain(t, bus.publish(t, repositoryCacheMessage(t, payload)))
				}
			}

			var release chan struct{}
			var pending <-chan string
			if scenario != "notice pending" && !twoNotices {
				started := make(chan struct{})
				release = make(chan struct{})
				github.mu.Lock()
				github.duringHeadRead = func() {
					close(started)
					select {
					case <-release:
					case <-t.Context().Done():
					}
				}
				github.mu.Unlock()
				result := make(chan string, 1)
				pending = result
				go func() {
					commit, err := files.head(t.Context(), repo, key)
					if err != nil {
						t.Error(err)
					}
					result <- commit
				}()
				testwait.Receive(t, "the earlier ref lookup to reach GitHub", started)
				reads++
			}

			bus.cut(t)
			tail := bus.publish(t, repositoryCacheMessage(t, payload))
			if !replay {
				if err := bus.js.DeleteStream(repositoryCacheTestStream); err != nil {
					t.Fatal(err)
				}
				if _, err := bus.js.AddStream(&nats.StreamConfig{
					Name: repositoryCacheTestStream, Subjects: []string{listenerwire.GitHubRepositoryCacheSubject},
					Storage: nats.MemoryStorage,
				}); err != nil {
					t.Fatal(err)
				}
				if retained {
					tail = bus.publish(t, repositoryCacheMessage(t, payload))
				}
			}
			bus.restore(t)
			if replay || retained {
				bus.drain(t, tail)
			} else {
				testwait.Eventually(t, "the daemon to verify the replacement stream", func() bool {
					return strings.Count(logs.String(), "repository cache catch-up verified") >= 2
				})
			}
			if release != nil {
				close(release)
				if got := testwait.Receive(t, "the earlier ref lookup to return its old commit", pending); got != mainHead {
					t.Fatalf("earlier ref lookup = %q, want %q", got, mainHead)
				}
				lookup(mainHead, reads)
			} else {
				reads++
				lookup(mainHead, reads)
			}
			seconds.Add(4)
			github.moveBranch("main", movedHead)
			lookup(movedHead, reads+1)
		})
	}
}

func TestRepositoryCacheConsecutiveLiveGapsKeepUnrelatedMetadataWarm(t *testing.T) {
	t.Parallel()
	origin := time.Now()
	var seconds atomic.Int64
	now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
	logs := &syncBuffer{}
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches, log: grantLogger(logs)})
	repo := ghrepo.MustParse("acme/widgets")
	name := consumernames.DaemonConsumerName(repositoryCacheTestProject, consumernames.DaemonRepositoryCache)
	js, err := jetstream.New(bus.subscriber)
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(want string, reads int32) {
		t.Helper()
		got, err := branches.Named(t.Context(), repo)
		if err != nil || got.DefaultBranch != want || github.reads.Load() != reads {
			t.Fatalf("lookup = %+v, %v after %d GETs, want %s after %d", got, err, github.reads.Load(), want, reads)
		}
	}
	move := func(branch string) {
		github.mu.Lock()
		github.defaultBranch = branch
		github.mu.Unlock()
	}
	const changed = `{"repository":"other/widgets","repository_id":"999"}`
	const unrelated = `{"repository":"other/widgets","branch":"main"}`
	lose := func() {
		t.Helper()
		if _, err := js.PauseConsumer(t.Context(), repositoryCacheTestStream, name, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		missing := bus.publish(t, repositoryCacheMessage(t, changed))
		tail := bus.publish(t, repositoryCacheMessage(t, unrelated))
		if err := bus.js.DeleteMsg(repositoryCacheTestStream, missing); err != nil {
			t.Fatal(err)
		}
		if _, err := js.ResumeConsumer(t.Context(), repositoryCacheTestStream, name); err != nil {
			t.Fatal(err)
		}
		bus.drain(t, tail)
	}

	lookup("main", 1)
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, unrelated)))
	move("trunk")
	lose()
	lookup("main", 1)
	seconds.Store(1)
	lose()
	if got := strings.Count(logs.String(), "repository cache retained history lost"); got != 2 {
		t.Fatalf("receiver confirmed %d live losses, want 2", got)
	}
	lookup("main", 1)
	seconds.Store(int64(defaultBranchTTL / time.Second))
	move("release")
	lookup("release", 2)
}

func TestRepositoryCacheLossKeepsAnEarlierFreshRead(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	logs := &syncBuffer{}
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches, log: grantLogger(logs)})
	repo := ghrepo.MustParse("acme/widgets")
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
		t.Fatalf("warm default branch = %+v, %v, want main", got, err)
	}
	started, release := github.pauseNextRead(t, http.StatusOK, "main", "")
	fresh := make(chan string, 1)
	go func() {
		got, err := branches.Fresh(t.Context(), repo)
		if err != nil {
			t.Error(err)
		}
		fresh <- got.DefaultBranch
	}()
	testwait.Receive(t, "the earlier Fresh to reach GitHub", started)
	bus.cut(t)
	bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
	if err := bus.js.DeleteStream(repositoryCacheTestStream); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.js.AddStream(&nats.StreamConfig{
		Name: repositoryCacheTestStream, Subjects: []string{listenerwire.GitHubRepositoryCacheSubject},
		Storage: nats.MemoryStorage,
	}); err != nil {
		t.Fatal(err)
	}
	bus.restore(t)
	testwait.Eventually(t, "the daemon to verify the replacement stream", func() bool {
		return strings.Count(logs.String(), "repository cache catch-up verified") >= 2
	})
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	release()
	if got := testwait.Receive(t, "the earlier Fresh to return its old answer", fresh); got != "main" {
		t.Fatalf("Fresh = %s, want main", got)
	}
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 2 {
		t.Fatalf("lookup after loss = %+v, %v after %d GETs, want main after two", got, err, github.reads.Load())
	}
}

type repositoryCachePausedToken struct {
	roleTokens
	pause   atomic.Bool
	started chan struct{}
}

func (tokens *repositoryCachePausedToken) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	if tokens.pause.Swap(false) {
		close(tokens.started)
		<-ctx.Done()
		return appauth.Lease{}, ctx.Err()
	}
	return tokens.roleTokens.Token(ctx, role, owner)
}

func (tokens *repositoryCachePausedToken) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return tokens.Token(ctx, role, owner)
}

func TestRepositoryCacheCanceledLookupLeavesTheRecheckAvailable(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name                  string
		roleHead, duringToken bool
	}{
		{"role head/before admission", true, false},
		{"role head/during token lookup", true, true},
		{"default branch/before admission", false, false},
		{"default branch/during token lookup", false, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			origin := time.Now()
			var seconds atomic.Int64
			now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			repo := ghrepo.MustParse("acme/widgets")
			tokens := &repositoryCachePausedToken{started: make(chan struct{})}
			var read func(context.Context) (string, error)
			var notice, converge func()
			var count func() int
			old, current := mainHead, movedHead
			if scenario.roleHead {
				github := newRoleFileGitHub(t, nil)
				files := newTestRoleFiles(github, nil, &bytes.Buffer{})
				files.tokens = tokens
				files.now = now
				key := files.branchKey(repo, "main")
				read = func(ctx context.Context) (string, error) { return files.head(ctx, repo, key) }
				notice = func() { files.invalidateHead(repo, "main") }
				converge = func() { github.moveBranch("main", movedHead) }
				count = func() int { return len(github.branchReads()) }
			} else {
				old, current = "main", "trunk"
				github := newRepositoryGitHub(t, old)
				branches := newDefaultBranches(tokens, nil, github.url, defaultBranchTTL, now)
				read = func(ctx context.Context) (string, error) {
					got, err := branches.Named(ctx, repo)
					return got.DefaultBranch, err
				}
				notice = func() { branches.invalidate(repo, 541) }
				converge = func() {
					github.mu.Lock()
					github.defaultBranch = current
					github.mu.Unlock()
				}
				count = func() int { return int(github.reads.Load()) }
			}
			lookup := func(want string, reads int) {
				t.Helper()
				got, err := read(t.Context())
				if err != nil || got != want || count() != reads {
					t.Fatalf("lookup = %q, %v after %d GETs, want %q after %d", got, err, count(), want, reads)
				}
			}
			lookup(old, 1)
			notice()
			lookup(old, 2)
			seconds.Store(3)
			converge()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var err error
			if scenario.duringToken {
				tokens.pause.Store(true)
				result := make(chan error, 1)
				go func() {
					_, err := read(ctx)
					result <- err
				}()
				testwait.Receive(t, "the admitted recovery lookup to request a token", tokens.started)
				cancel()
				err = testwait.Receive(t, "the canceled lookup to finish", result)
			} else {
				cancel()
				_, err = read(ctx)
			}
			if !errors.Is(err, context.Canceled) || count() != 2 {
				t.Fatalf("canceled lookup = %v after %d GETs, want context cancellation after 2", err, count())
			}
			lookup(current, 3)
			lookup(current, 3)
		})
	}
}

func TestRepositoryCacheStaleFreshUsesItsOwnRecheckDeadline(t *testing.T) {
	t.Parallel()
	for _, retryKind := range []string{"overlap", "cancelled owner"} {
		t.Run(retryKind, func(t *testing.T) {
			t.Parallel()
			origin := time.Now()
			var seconds atomic.Int64
			now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			github := newRepositoryGitHub(t, "main")
			tokens := &repositoryCachePausedToken{started: make(chan struct{})}
			branches := newDefaultBranches(tokens, nil, github.url, defaultBranchTTL, now)
			bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches})
			repo := ghrepo.MustParse("acme/widgets")
			lookup := func(want string, reads int32) {
				t.Helper()
				got, err := branches.Named(t.Context(), repo)
				if err != nil || got.DefaultBranch != want || github.reads.Load() != reads {
					t.Fatalf("Named = %+v, %v after %d GETs, want %s after %d", got, err, github.reads.Load(), want, reads)
				}
			}
			lookup("main", 1)
			publishRepositoryCacheLiveTailAfterGap(t, bus, `{"repository":"acme/widgets","repository_id":"541"}`)
			lookup("main", 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var retry chan error
			if retryKind == "cancelled owner" {
				seconds.Store(3)
				tokens.pause.Store(true)
				retry = make(chan error, 1)
				go func() {
					_, err := branches.Named(ctx, repo)
					retry <- err
				}()
				testwait.Receive(t, "the retry to reserve a lookup without sending a GET", tokens.started)
			} else {
				seconds.Store(2)
			}
			started, release := github.pauseNextRead(t, http.StatusOK, "main", "")
			fresh := make(chan ghbranch.Repository, 1)
			go func() {
				got, err := branches.Fresh(t.Context(), repo)
				if err != nil {
					t.Error(err)
				}
				fresh <- got
			}()
			testwait.Receive(t, "Fresh to reach GitHub", started)
			seconds.Store(4)
			if retry != nil {
				cancel()
				if err := testwait.Receive(t, "the retry to cancel before its GET", retry); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled retry = %v", err)
				}
			}
			github.mu.Lock()
			github.defaultBranch = "trunk"
			github.mu.Unlock()
			release()
			if got := testwait.Receive(t, "Fresh to return the captured branch", fresh); got.DefaultBranch != "main" || github.reads.Load() != 3 {
				t.Fatalf("Fresh = %+v after %d GETs, want main after three", got, github.reads.Load())
			}
			lookup("main", 3)
			seconds.Store(6)
			lookup("main", 3)
			seconds.Store(7)
			lookup("trunk", 4)
			lookup("trunk", 4)
		})
	}
}

func publishRepositoryCacheLiveTailAfterGap(t *testing.T, bus repositoryCacheTestBus, payload string) {
	t.Helper()
	const unrelated = `{"repository":"other/widgets","branch":"main"}`
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, unrelated)))
	name := consumernames.DaemonConsumerName(repositoryCacheTestProject, consumernames.DaemonRepositoryCache)
	js, err := jetstream.New(bus.subscriber)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.PauseConsumer(t.Context(), repositoryCacheTestStream, name, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	missing := bus.publish(t, repositoryCacheMessage(t, unrelated))
	tail := bus.publish(t, repositoryCacheMessage(t, payload))
	if err := bus.js.DeleteMsg(repositoryCacheTestStream, missing); err != nil {
		t.Fatal(err)
	}
	if _, err := js.ResumeConsumer(t.Context(), repositoryCacheTestStream, name); err != nil {
		t.Fatal(err)
	}
	bus.drain(t, tail)
}

func TestRepositoryCacheLaterLookupCanRetry(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{"head", "metadata"} {
		for _, response := range []string{"502 then current", "lag then current"} {
			t.Run(endpoint+"/"+response, func(t *testing.T) {
				t.Parallel()
				origin := time.Now()
				var seconds atomic.Int64
				now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
				repo := ghrepo.MustParse("acme/widgets")
				w := &workflowRuntime{}
				var lookup func() (string, error)
				var move func()
				var answer func(int)
				var reads func() int
				old, current, payload := mainHead, movedHead, `{"repository":"acme/widgets","branch":"main"}`
				if endpoint == "head" {
					github := newRoleFileGitHub(t, nil)
					files := newTestRoleFiles(github, nil, &bytes.Buffer{})
					files.now = now
					w.roleFiles = files
					lookup = func() (string, error) { return files.head(t.Context(), repo, files.branchKey(repo, "main")) }
					move = func() { github.moveBranch("main", current) }
					answer = github.answer
					reads = func() int { return len(github.branchReads()) }
				} else {
					old, current, payload = "main", "trunk", `{"repository":"acme/widgets","repository_id":"541"}`
					github := newRepositoryGitHub(t, old)
					branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
					w.defaultBranches = branches
					lookup = func() (string, error) {
						got, err := branches.Named(t.Context(), repo)
						return got.DefaultBranch, err
					}
					move = func() {
						github.mu.Lock()
						github.defaultBranch = current
						github.mu.Unlock()
					}
					answer = github.answer
					reads = func() int { return int(github.reads.Load()) }
				}
				bus := startRepositoryCacheTestBus(t, w)
				check := func(want string, count int) {
					t.Helper()
					if got, err := lookup(); err != nil || got != want || reads() != count {
						t.Errorf("lookup at %ds = %q, %v after %d GETs, want %q after %d", seconds.Load(), got, err, reads(), want, count)
					}
				}
				check(old, 1)
				publishRepositoryCacheLiveTailAfterGap(t, bus, payload)
				check(old, 2)
				seconds.Store(3)
				if response == "502 then current" {
					answer(http.StatusBadGateway)
					if got, err := lookup(); err == nil || got != "" || reads() != 3 {
						t.Fatalf("failed retry = %q, %v after %d GETs, want the 502 after three", got, err, reads())
					}
					answer(http.StatusOK)
					seconds.Store(4)
				} else {
					check(old, 3)
					seconds.Store(7)
				}
				move()
				check(current, 4)
				check(current, 4)
			})
		}
	}
}

func TestRepositoryCacheReportsAConsumerGrantRefusal(t *testing.T) {
	t.Parallel()
	const create = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-repository-cache.notifications.github.repository_cache"
	seed, public := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	_, uri := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: public, Permissions: daemonGrantPermissions(t, natsgrant.Daemon(), []string{create})},
		testnats.NkeyUser{Public: adminPublic},
	)
	adminConn, err := natsauth.Connect([]string{uri}, adminSeed, t.Name()+" admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adminConn.Close)
	admin, err := jetstream.New(adminConn)
	if err != nil {
		t.Fatal(err)
	}
	createDaemonNotificationStream(t, admin)
	logs := &syncBuffer{}
	logger := grantLogger(logs)
	conn, err := natsauth.Connect([]string{uri}, seed, t.Name(), natsauth.LogEvents(logger))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	github := newRepositoryGitHub(t, "trunk")
	w := &workflowRuntime{defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now), log: logger}
	startup, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel()
	w.watchRepositoryCache(conn)
	w.watchRetainedRepositoryCache(startup, js, repositoryCacheTestProject)
	testwait.Eventually(t, "the durable refusal and NATS permission diagnostic", func() bool {
		logged := logs.String()
		return strings.Contains(logged, "repository cache catch-up unverified") &&
			strings.Contains(logged, "open repository cache durable") && strings.Contains(logged, create)
	})
	repo := ghrepo.MustParse("acme/widgets")
	for range 2 {
		if got, err := w.defaultBranches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 1 {
			t.Fatalf("lookup with refused consumer = %+v, %v after %d GETs, want trunk after 1", got, err, github.reads.Load())
		}
	}
	github.mu.Lock()
	github.defaultBranch = "release"
	github.mu.Unlock()
	if err := adminConn.PublishMsg(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`)); err != nil {
		t.Fatal(err)
	}
	if err := adminConn.Flush(); err != nil {
		t.Fatal(err)
	}
	drainRepositoryCacheLiveSubscription(t, conn)
	if got, err := w.defaultBranches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "release" || github.reads.Load() != 2 {
		t.Fatalf("live notice with refused durable = %+v, %v after %d GETs, want release after two", got, err, github.reads.Load())
	}
}

func TestRepositoryCacheReplaysFirstRetainedNoticeAfterDurableDeletion(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	logs := &syncBuffer{}
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches, log: grantLogger(logs)})
	repo := ghrepo.MustParse("acme/widgets")
	stream, err := bus.js.StreamInfo(repositoryCacheTestStream)
	if err != nil || stream.State.Msgs != 0 || stream.State.LastSeq != 0 {
		t.Fatalf("initial stream = %+v, %v, want no messages or sequences", stream, err)
	}
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
		t.Fatalf("warm branch = %+v, %v after %d GETs", got, err, github.reads.Load())
	}
	bus.cut(t)
	sequence := bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
	if sequence != 1 {
		t.Fatalf("stored sequence = %d, want 1", sequence)
	}
	notice, err := bus.js.GetMsg(repositoryCacheTestStream, sequence)
	if err != nil {
		t.Fatal(err)
	}
	name := consumernames.DaemonConsumerName(repositoryCacheTestProject, consumernames.DaemonRepositoryCache)
	if err := bus.js.DeleteConsumer(repositoryCacheTestStream, name); err != nil {
		t.Fatal(err)
	}
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	timer := time.NewTimer(time.Until(notice.Time.Add(31 * time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	bus.restore(t)
	testwait.Eventually(t, "the recreated durable's catch-up result", func() bool {
		return strings.Count(logs.String(), "repository cache catch-up verified") >= 2
	})
	if github.reads.Load() != 1 {
		t.Fatalf("reconnect made %d extra GitHub GETs", github.reads.Load()-1)
	}
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
		t.Fatalf("lookup after retained sequence %d = %+v, %v after %d GETs, want main after one", sequence, got, err, github.reads.Load())
	}
	bus.drain(t, sequence)
	info, err := bus.js.ConsumerInfo(repositoryCacheTestStream, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("recreated durable acknowledged consumer sequence %d at stream sequence %d", info.AckFloor.Consumer, info.AckFloor.Stream)
	if info.AckFloor.Consumer != 1 || info.AckFloor.Stream != 1 {
		t.Errorf("the new durable skipped the retained notice: acknowledgement position = %+v", info.AckFloor)
	}
	if strings.Contains(logs.String(), "repository cache retained history lost") {
		t.Errorf("the daemon reported a gap despite retaining sequence 1:\n%s", logs.String())
	}
}

func TestRepositoryCachePropagatesPermanentMetadataErrors(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ status, attempts int }{{404, 2}, {401, 1}, {403, 1}} {
		t.Run(strconv.Itoa(row.status), func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
			bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches})
			repo := ghrepo.MustParse("acme/widgets")
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
				t.Fatalf("warm lookup = %+v, %v", got, err)
			}
			github.answer(row.status)
			bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`)))
			for attempt := 1; attempt <= row.attempts; attempt++ {
				if got, err := branches.Named(t.Context(), repo); err == nil || !got.Name.IsZero() || github.reads.Load() != int32(attempt+1) {
					t.Errorf("HTTP %d lookup %d = %+v, %v after %d post-notice GETs, want the read error after %d", row.status, attempt, got, err, github.reads.Load()-1, attempt)
				}
			}
		})
	}
}
