package daemon

import (
	"bytes"
	"context"
	"encoding/json"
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
	w.watchRepositoryCache(t.Context(), js, repositoryCacheTestProject, func(name string) (*nats.Conn, error) {
		return nats.Connect("nats://"+bus.proxy.Addr, nats.Name(name))
	})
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

func TestRepositoryCacheRecoversAStoredNotice(t *testing.T) {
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
					change = func() { github.moveBranch("main", movedHead) }
					payload = `{"repository":"acme/widgets","branch":"main","before":"` + mainHead + `","after":"` + movedHead + `"}`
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
					payload = `{"repository":"acme/widgets","repository_id":"541","default_branch":"trunk"}`
				}
				bus := startRepositoryCacheTestBus(t, w)
				if got, unrelated := read(), readOther(); got != old || unrelated != other || count() != 2 {
					t.Fatalf("warm results = %q, %q with %d GETs, want %q, %q with 2", got, unrelated, count(), old, other)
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
				if got := read(); got != current || count() != 3 {
					t.Fatalf("lookup after sequence %d = %q with %d post-notice GETs, want %q with 1", sequence, got, count()-2, current)
				}
				if route == "cut" {
					bus.drain(t, bus.publish(t, notice))
				}
				if got, unrelated := read(), readOther(); got != current || unrelated != other || count() != 3 {
					t.Fatalf("cached values = %q, %q with %d post-notice GETs, want %q, %q with 1", got, unrelated, count()-2, current, other)
				}
				t.Logf("GitHub %s GETs: 2 warm-up, 0 during delivery, %d after delivery", endpoint, count()-2)
			})
		}
	}
}

func TestRepositoryCacheConfirmsTheNoticeAfterGitHubLag(t *testing.T) {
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
				var old, intermediate, current, payload string
				switch endpoint {
				case "head":
					github := newRoleFileGitHub(t, nil)
					files := newTestRoleFiles(github, nil, &bytes.Buffer{})
					files.now = now
					w.roleFiles = files
					old, intermediate, current = mainHead, movedHead, thirdHead
					set = func(sha string) { github.moveBranch("main", sha) }
					count = func() int { return len(github.branchReads()) }
					read = func() string {
						got, err := files.head(t.Context(), repo, files.branchKey(repo, "main"))
						if err != nil {
							t.Fatal(err)
						}
						return got
					}
					payload = `{"repository":"acme/widgets","branch":"main","before":"` + movedHead + `","after":"` + thirdHead + `"}`
				default:
					old, intermediate, current = "main", "intermediate", "trunk"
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
					payload = `{"repository":"acme/widgets","repository_id":"541","before":"intermediate","default_branch":"trunk"}`
				}
				if first == nil {
					first = read
				}
				bus := startRepositoryCacheTestBus(t, w)
				if got := read(); got != old || count() != 1 {
					t.Fatalf("warm value = %q with %d GETs, want %q with 1", got, count(), old)
				}
				firstAnswer, wantReads := current, 1
				if timing == "lagging" {
					firstAnswer, wantReads = intermediate, 2
				}
				set(firstAnswer)
				bus.drain(t, bus.publish(t, repositoryCacheMessage(t, payload)))
				got := first()
				if count() != 2 || got != firstAnswer && !(endpoint == "head" && timing == "lagging" && got == old) {
					t.Fatalf("first lookup = %q with %d post-notice GETs, GitHub served %q with 1", got, count()-1, firstAnswer)
				}
				for second := int64(1); second <= 60; second++ {
					seconds.Store(second)
					want := current
					if timing == "lagging" && second < 4 {
						want = got
					} else if second == 4 {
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
				seconds.Store(int64(defaultBranchTTL/time.Second) + 61)
				if got := read(); got != old || count() != wantReads+2 {
					t.Errorf("lookup after the ordinary expiry with no new notice = %q after %d total GETs, want %q after %d", got, count(), old, wantReads+2)
				}
			})
		}
	}
}

func TestRepositoryCacheDoesNotFanOutContentsForAnUnconfirmedHead(t *testing.T) {
	t.Parallel()
	const tester = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	const implementer = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	github := newRoleFileGitHub(t, map[string]string{
		tester + "@" + mainHead: "Original test rules.", implementer + "@" + mainHead: "Original implementation rules.",
		tester + "@" + movedHead: "Intermediate test rules.", implementer + "@" + movedHead: "Intermediate implementation rules.",
		tester + "@" + thirdHead: "Current test rules.", implementer + "@" + thirdHead: "Current implementation rules.",
	})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	origin := time.Now()
	var seconds atomic.Int64
	files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	w := &workflowRuntime{roleFiles: files}
	bus := startRepositoryCacheTestBus(t, w)
	repo := ghrepo.MustParse("acme/widgets")
	read := func(want string) {
		t.Helper()
		for _, row := range []struct {
			role   claim.Role
			suffix string
		}{{claim.RoleTester, " test rules."}, {claim.RoleImplementer, " implementation rules."}} {
			got, err := files.read(t.Context(), repo, "main", row.role)
			if err != nil || got.Text != want+row.suffix {
				t.Errorf("%s role = %q, %v, want %q", row.role, got.Text, err, want+row.suffix)
			}
		}
	}
	read("Original")
	github.moveBranch("main", movedHead)
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main","before":"`+movedHead+`","after":"`+thirdHead+`"}`)))
	read("Original")
	if got := len(github.contentsReads()); got != 2 {
		t.Errorf("unconfirmed head made %d contents GETs, want zero", got-2)
	}
	seconds.Store(4)
	github.moveBranch("main", thirdHead)
	read("Current")
	if heads, contents := len(github.branchReads()), len(github.contentsReads()); heads != 3 || contents != 4 {
		t.Errorf("GitHub received %d head and %d contents GETs, want 3 and 4", heads, contents)
	}
}

func TestRepositoryCacheReturnsToOrdinaryExpiryAfterOneLagRetry(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	origin := time.Now()
	var seconds atomic.Int64
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL,
		func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) })
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: branches})
	repo := ghrepo.MustParse("acme/widgets")
	read := func(branch string, reads int32) {
		t.Helper()
		got, err := branches.Named(t.Context(), repo)
		if err != nil || got.DefaultBranch != branch || github.reads.Load() != reads {
			t.Errorf("lookup at %ds = %+v, %v, after %d GETs, want %s after %d", seconds.Load(), got, err, github.reads.Load(), branch, reads)
		}
	}
	read("main", 1)
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541","before":"main","default_branch":"trunk"}`)))
	read("main", 2)
	seconds.Store(4)
	read("main", 3)
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	seconds.Store(303)
	read("main", 3)
	seconds.Store(304)
	read("main", 3)
	seconds.Store(604)
	read("main", 3)
	seconds.Store(24*60*60 + 4)
	read("trunk", 4)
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
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main","after":"0000000000000000000000000000000000000000"}`)))
	if got, err := files.head(t.Context(), repo, key); err == nil || got != "" || len(github.branchReads()) != 2 {
		t.Fatalf("deleted head = %q, %v after %d GETs, want the GitHub not-found result after 2", got, err, len(github.branchReads()))
	}
	github.moveBranch("main", thirdHead)
	if got, err := files.head(t.Context(), repo, key); err != nil || got != thirdHead || len(github.branchReads()) != 3 {
		t.Fatalf("recreated head = %q, %v, want %s", got, err, thirdHead)
	}
}

func TestRepositoryCacheRecoversARecentlyAcknowledgedHintAfterRestart(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	origin := time.Now()
	var seconds atomic.Int64
	newCache := func() *defaultBranches {
		return newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL,
			func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) })
	}
	w := &workflowRuntime{defaultBranches: newCache()}
	bus := startRepositoryCacheTestBus(t, w)
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541","before":"main","default_branch":"trunk"}`)))
	bus.subscriber.Close()
	restarted := &workflowRuntime{defaultBranches: newCache()}
	reconnect := testnats.Connect(t, "nats://"+bus.proxy.Addr)
	bus.watch(t, restarted, reconnect)
	repo := ghrepo.MustParse("acme/widgets")
	if got, err := restarted.defaultBranches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
		t.Fatalf("first lookup after restart = %+v, %v with %d GETs, want main with 1", got, err, github.reads.Load())
	}
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	seconds.Store(4)
	if got, err := restarted.defaultBranches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 2 {
		t.Fatalf("retry after restart = %+v, %v with %d GETs, want trunk with 2", got, err, github.reads.Load())
	}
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
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541","default_branch":"intermediate"}`)))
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
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/gadgets","repository_id":"541","default_branch":"trunk"}`)))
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

func TestRepositoryCacheDrainsAReplayBurstBeforeReadingGitHub(t *testing.T) {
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
	for i := range 100 {
		bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541","default_branch":"preview-`+strconv.Itoa(i)+`"}`))
	}
	tail := bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541","default_branch":"trunk"}`))
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	if got := github.reads.Load(); got != 1 {
		t.Fatalf("cut route and queued notices sent %d metadata GETs, want zero", got-1)
	}
	bus.restore(t)
	read("trunk")
	bus.drain(t, tail)
	read("trunk")
	if got := github.reads.Load(); got != 2 {
		t.Fatalf("post-replay lookups sent %d metadata GETs, want one", got-1)
	}
}

func TestRepositoryCacheMakesWarmEntriesDueWhenTheStreamIsReplaced(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	logs := &syncBuffer{}
	w := &workflowRuntime{defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now), log: grantLogger(logs)}
	bus := startRepositoryCacheTestBus(t, w)
	repo := ghrepo.MustParse("acme/widgets")
	if got, err := w.defaultBranches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
		t.Fatalf("warm value = %+v, %v after %d GETs, want main after 1", got, err, github.reads.Load())
	}
	bus.cut(t)
	if err := bus.js.DeleteStream(repositoryCacheTestStream); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.js.AddStream(&nats.StreamConfig{
		Name: repositoryCacheTestStream, Subjects: []string{listenerwire.GitHubRepositoryCacheSubject},
		Storage: nats.MemoryStorage, MaxAge: 72 * time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	bus.restore(t)
	testwait.Eventually(t, "the daemon to report lost retained history and verify the replacement", func() bool {
		logged := logs.String()
		return strings.Contains(logged, "repository cache retained history lost") &&
			strings.Count(logged, "repository cache catch-up verified") >= 2
	})
	if got := github.reads.Load(); got != 1 {
		t.Fatalf("stream replacement made %d metadata GETs, want zero", got-1)
	}
	for range 2 {
		if got, err := w.defaultBranches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 2 {
			t.Fatalf("lookup after history loss = %+v, %v after %d GETs, want trunk after 2", got, err, github.reads.Load())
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
	w.watchRepositoryCache(startup, js, repositoryCacheTestProject, nil)
	if logged := logs.String(); !strings.Contains(logged, "repository cache catch-up unverified") ||
		!strings.Contains(logged, "open repository cache durable") {
		t.Errorf("consumer grant refusal had no repository-cache diagnostic:\n%s", logged)
	}
	testwait.Eventually(t, "the NATS permission refusal for the exact filter", func() bool {
		return strings.Contains(logs.String(), create)
	})
	repo := ghrepo.MustParse("acme/widgets")
	for range 2 {
		if got, err := w.defaultBranches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 1 {
			t.Fatalf("lookup with refused consumer = %+v, %v after %d GETs, want trunk after 1", got, err, github.reads.Load())
		}
	}
}

func TestRepositoryCacheChecksGitHubAfterAnOutOfOrderPush(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, nil)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	key := files.branchKey(repo, "main")
	read := func(want string, reads int) {
		t.Helper()
		if got, err := files.head(t.Context(), repo, key); err != nil || got != want || len(github.branchReads()) != reads {
			t.Fatalf("head = %q, %v after %d GETs, want %q after %d", got, err, len(github.branchReads()), want, reads)
		}
	}
	publish := func(before, after string) {
		t.Helper()
		bus.drain(t, bus.publish(t, repositoryCacheMessage(t,
			`{"repository":"acme/widgets","branch":"main","before":"`+before+`","after":"`+after+`"}`)))
	}
	read(mainHead, 1)
	github.moveBranch("main", thirdHead)
	publish(movedHead, thirdHead)
	publish(mainHead, movedHead)
	read(thirdHead, 2)
	read(thirdHead, 2)
	github.moveBranch("main", movedHead)
	publish(thirdHead, movedHead)
	read(movedHead, 3)
}

func TestRepositoryCacheRetriesAColdGitHubErrorAfterTheBackoff(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, nil)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	origin := time.Now()
	var seconds atomic.Int64
	files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	key := files.branchKey(repo, "main")
	github.answer(http.StatusBadGateway)
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main","after":"`+movedHead+`"}`)))
	if got, err := files.head(t.Context(), repo, key); err == nil || got != "" || len(github.branchReads()) != 1 {
		t.Fatalf("first lookup = %q, %v with %d GETs, want a GitHub error with 1", got, err, len(github.branchReads()))
	}
	github.answer(http.StatusOK)
	github.moveBranch("main", movedHead)
	seconds.Store(1)
	if got, err := files.head(t.Context(), repo, key); err == nil || got != "" || len(github.branchReads()) != 1 {
		t.Fatalf("lookup during backoff = %q, %v after %d GETs, want the initial error and no new read", got, err, len(github.branchReads()))
	}
	seconds.Store(4)
	if got, err := files.head(t.Context(), repo, key); err != nil || got != movedHead || len(github.branchReads()) != 2 {
		t.Fatalf("lookup after GitHub recovers = %q, %v with %d GETs, want %q with 2", got, err, len(github.branchReads()), movedHead)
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
	sequence := bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541","before":"main","default_branch":"trunk"}`))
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
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 2 {
		t.Fatalf("lookup after retained sequence %d and durable recreation = %+v, %v after %d extra GETs, want trunk after one", sequence, got, err, github.reads.Load()-1)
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

func TestRepositoryCacheBoundsGitHubErrorReadsAfterLag(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{"head", "metadata"} {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()
			origin := time.Now()
			var seconds atomic.Int64
			now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			w := &workflowRuntime{}
			repo := ghrepo.MustParse("acme/widgets")
			var read func() (string, error)
			var count func() int
			var answer func(int)
			var lag func()
			var old, prior, payload string
			if endpoint == "head" {
				github := newRoleFileGitHub(t, nil)
				files := newTestRoleFiles(github, nil, &bytes.Buffer{})
				files.now = now
				w.roleFiles = files
				read = func() (string, error) { return files.head(t.Context(), repo, files.branchKey(repo, "main")) }
				count = func() int { return len(github.branchReads()) }
				answer = github.answer
				lag = func() { github.moveBranch("main", movedHead) }
				old, prior = mainHead, movedHead
				payload = `{"repository":"acme/widgets","branch":"main","before":"` + movedHead + `","after":"` + thirdHead + `"}`
			} else {
				github := newRepositoryGitHub(t, "main")
				branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
				w.defaultBranches = branches
				read = func() (string, error) {
					got, err := branches.Named(t.Context(), repo)
					return got.DefaultBranch, err
				}
				count = func() int { return int(github.reads.Load()) }
				answer = github.answer
				lag = func() {
					github.mu.Lock()
					github.defaultBranch = "intermediate"
					github.mu.Unlock()
				}
				old, prior = "main", "intermediate"
				payload = `{"repository":"acme/widgets","repository_id":"541","before":"intermediate","default_branch":"trunk"}`
			}
			bus := startRepositoryCacheTestBus(t, w)
			if got, err := read(); err != nil || got != old || count() != 1 {
				t.Fatalf("warm lookup = %q, %v after %d GETs", got, err, count())
			}
			lag()
			bus.drain(t, bus.publish(t, repositoryCacheMessage(t, payload)))
			held, err := read()
			if err != nil || held != old && held != prior || count() != 2 {
				t.Fatalf("first post-notice lookup = %q, %v after %d GETs", held, err, count()-1)
			}
			answer(http.StatusBadGateway)
			var bad int
			for second := int64(1); second < 60; second++ {
				seconds.Store(second)
				if got, err := read(); err != nil || got != held {
					bad++
				}
			}
			t.Logf("%s returned the held value on %d/59 lookups and made %d post-notice GETs", endpoint, 59-bad, count()-1)
			if bad != 0 || count() != 3 {
				t.Error("want the held value on all lookups and two post-notice GETs")
			}
		})
	}
}

func TestRepositoryCacheAcceptsGitHubAheadOfTheNotice(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, nil)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	origin := time.Now()
	var seconds atomic.Int64
	files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	bus := startRepositoryCacheTestBus(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	key := files.branchKey(repo, "main")
	if got, err := files.head(t.Context(), repo, key); err != nil || got != mainHead {
		t.Fatalf("warm head = %q, %v", got, err)
	}
	github.moveBranch("main", thirdHead)
	bus.drain(t, bus.publish(t, repositoryCacheMessage(t,
		`{"repository":"acme/widgets","branch":"main","before":"`+mainHead+`","after":"`+movedHead+`"}`)))
	for _, second := range []int64{0, 4, 304, 1799} {
		seconds.Store(second)
		if got, err := files.head(t.Context(), repo, key); err != nil || got != thirdHead || len(github.branchReads()) != 2 {
			t.Errorf("head at %ds = %q, %v after %d GETs, want current after one post-notice GET", second, got, err, len(github.branchReads()))
		}
	}
}

func TestRepositoryCacheRetainsTheTipOfReversedNotices(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{"head", "metadata"} {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()
			origin := time.Now()
			var seconds atomic.Int64
			now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			repo := ghrepo.MustParse("acme/widgets")
			w := &workflowRuntime{}
			var read func() (string, error)
			var count func() int
			var move func(string)
			var transition func(string, string) string
			old, intermediate, current := "main", "intermediate", "trunk"
			if endpoint == "head" {
				github := newRoleFileGitHub(t, nil)
				files := newTestRoleFiles(github, nil, &bytes.Buffer{})
				files.now = now
				w.roleFiles = files
				read = func() (string, error) { return files.head(t.Context(), repo, files.branchKey(repo, "main")) }
				count = func() int { return len(github.branchReads()) }
				move = func(head string) { github.moveBranch("main", head) }
				transition = func(before, after string) string {
					return `{"repository":"acme/widgets","branch":"main","before":"` + before + `","after":"` + after + `"}`
				}
				old, intermediate, current = mainHead, movedHead, thirdHead
			} else {
				github := newRepositoryGitHub(t, old)
				w.defaultBranches = newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
				read = func() (string, error) {
					got, err := w.defaultBranches.Named(t.Context(), repo)
					return got.DefaultBranch, err
				}
				count = func() int { return int(github.reads.Load()) }
				move = func(branch string) {
					github.mu.Lock()
					defer github.mu.Unlock()
					github.defaultBranch = branch
				}
				transition = func(before, after string) string {
					return `{"repository":"acme/widgets","repository_id":"541","before":"` + before + `","default_branch":"` + after + `"}`
				}
			}
			bus := startRepositoryCacheTestBus(t, w)
			if got, err := read(); err != nil || got != old || count() != 1 {
				t.Fatalf("warm lookup = %q, %v after %d GETs", got, err, count())
			}
			move(intermediate)
			bus.drain(t, bus.publish(t, repositoryCacheMessage(t, transition(intermediate, current))))
			bus.drain(t, bus.publish(t, repositoryCacheMessage(t, transition(old, intermediate))))
			if got, err := read(); err != nil || got != old && got != intermediate || count() != 2 {
				t.Fatalf("first post-notice lookup = %q, %v after %d GETs", got, err, count()-1)
			}
			move(current)
			for _, second := range []int64{4, 60} {
				seconds.Store(second)
				if got, err := read(); err != nil || got != current || count() != 3 {
					t.Errorf("lookup at %ds = %q, %v after %d post-notice GETs, want %q after 2", second, got, err, count()-1, current)
				}
			}
		})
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
			bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541","before":"main","default_branch":"trunk"}`)))
			for attempt := 1; attempt <= row.attempts; attempt++ {
				if got, err := branches.Named(t.Context(), repo); err == nil || !got.Name.IsZero() || github.reads.Load() != int32(attempt+1) {
					t.Errorf("HTTP %d lookup %d = %+v, %v after %d post-notice GETs, want the read error after %d", row.status, attempt, got, err, github.reads.Load()-1, attempt)
				}
			}
		})
	}
}

func TestRepositoryCacheRechecksTheColdRepositoryIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		oldName string
		oldID   uint64
		at      int64
	}{{"rename", "acme/widgets", 541, 4}, {"old ID after retry", "acme/gadgets", 542, 31}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var nowSeconds atomic.Int64
			var current atomic.Bool
			var reads atomic.Int32
			origin := time.Now()
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/repos/acme/gadgets" {
					githubtest.Unexpected(t, w, r)
					return
				}
				reads.Add(1)
				id, name := row.oldID, row.oldName
				if current.Load() {
					id, name = 541, "acme/gadgets"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": name, "default_branch": "main"})
			}})
			newCache := func() *defaultBranches {
				return newDefaultBranches(roleTokens{}, nil, api, defaultBranchTTL,
					func() time.Time { return origin.Add(time.Duration(nowSeconds.Load()) * time.Second) })
			}
			bus := startRepositoryCacheTestBus(t, &workflowRuntime{defaultBranches: newCache()})
			bus.drain(t, bus.publish(t, repositoryCacheMessage(t, `{"repository":"acme/gadgets","repository_id":"541","default_branch":"main"}`)))
			bus.subscriber.Close()
			restarted := &workflowRuntime{defaultBranches: newCache()}
			bus.watch(t, restarted, testnats.Connect(t, "nats://"+bus.proxy.Addr))
			repo := ghrepo.MustParse("acme/gadgets")
			read := func(at int64, wantID uint64, wantName string, wantReads int32) {
				t.Helper()
				nowSeconds.Store(at)
				got, err := restarted.defaultBranches.Named(t.Context(), repo)
				if err != nil || got.ID != wantID || got.Name.String() != wantName || reads.Load() != wantReads {
					t.Errorf("lookup at %ds = %+v, %v after %d GETs, want %d %s after %d", at, got, err, reads.Load(), wantID, wantName, wantReads)
				}
			}
			read(0, row.oldID, row.oldName, 1)
			if row.at == 31 {
				read(4, row.oldID, row.oldName, 2)
				current.Store(true)
				read(29, row.oldID, row.oldName, 2)
				if got, err := restarted.defaultBranches.Fresh(t.Context(), repo); err != nil || got.ID != row.oldID || reads.Load() != 2 {
					t.Errorf("fresh lookup during short expiry = %+v, %v after %d GETs, want the provisional identity with no new read", got, err, reads.Load())
				}
				read(31, 541, "acme/gadgets", 3)
			} else {
				current.Store(true)
				read(4, 541, "acme/gadgets", 2)
				read(31, 541, "acme/gadgets", 2)
			}
		})
	}
}
