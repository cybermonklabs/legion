package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func repositoryCacheMessage(t *testing.T, payload string) *nats.Msg {
	t.Helper()
	const topic = "notifications.github.repository_cache"
	envelope := listenerwire.Envelope{
		EventID: "cache-event", Source: "github", SourceEventID: "delivery",
		Topic: topic, DedupeKey: "github.repository-cache.delivery", IssuedAt: time.Now().UnixMilli(),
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
	_, url := testnats.StartInProcess(t)
	conn := testnats.Connect(t, url)
	w.watchRepositoryCache(conn)
	return func(msg *nats.Msg) {
		t.Helper()
		if err := conn.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
		handled := make(chan struct{})
		if err := conn.Barrier(func() { close(handled) }); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the repository cache subscriber to finish", handled)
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
