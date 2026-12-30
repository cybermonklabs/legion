package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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
	for _, tc := range []struct {
		name       string
		method     string
		laterFails bool
	}{
		{name: "Named", method: "Named"},
		{name: "Fresh", method: "Fresh"},
		{name: "Fresh with a later read that fails", method: "Fresh", laterFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			origin := time.Now()
			var seconds atomic.Int64
			now := func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
			publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
			repo := ghrepo.MustParse("acme/widgets")
			lookup := branches.Named
			if tc.method == "Fresh" {
				lookup = branches.Fresh
			}

			publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
			seconds.Store(29)
			started, resume := github.pauseNextRead(t, http.StatusOK, "main", "")
			read := make(chan ghbranch.Repository, 1)
			go func() {
				got, err := lookup(t.Context(), repo)
				if err != nil {
					t.Errorf("first lookup: %v", err)
				}
				read <- got
			}()
			testwait.Receive(t, "the first default-branch read to reach GitHub", started)
			resumeLater, failed := func() {}, make(chan error, 1)
			if tc.laterFails {
				seconds.Store(30)
				started, resumeLater = github.pauseNextRead(t, http.StatusBadGateway, "", "")
				go func() {
					_, err := branches.Fresh(t.Context(), repo)
					failed <- err
				}()
				testwait.Receive(t, "the later read to reach GitHub", started)
			}
			seconds.Store(31)
			publish(repositoryCacheMessage(t, `{"repository":"other/widgets","repository_id":"900"}`))
			if tc.laterFails {
				resumeLater()
				if err := testwait.Receive(t, "the later read", failed); err == nil {
					t.Fatal("the later read succeeded; want GitHub's 502")
				}
			}
			github.mu.Lock()
			github.status, github.defaultBranch = http.StatusOK, "trunk"
			github.mu.Unlock()
			resume()
			if got := testwait.Receive(t, "the delayed GitHub response", read); got.DefaultBranch != "main" {
				t.Fatalf("delayed lookup = %+v; want the original main response", got)
			}
			seconds.Store(35)
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" {
				t.Fatalf("lookup after the delayed response = %+v, %v; want trunk", got, err)
			}
		})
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

func TestDefaultBranchesKeepsNoOverlappingReadThatARepositoryEventCrossed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, event string }{
		{"the event names the repository and its ID", `{"repository":"acme/widgets","repository_id":"541"}`},
		{"the event names the repository with another ID", `{"repository":"acme/widgets","repository_id":"999"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			clock := time.Now()
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
			publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
			repo := ghrepo.MustParse("acme/widgets")
			var resumes []func()
			var answers []chan string
			for range 2 {
				started, resume := github.pauseNextRead(t, http.StatusOK, "main", "")
				answered := make(chan string, 1)
				go func() {
					got, err := branches.Fresh(t.Context(), repo)
					if err != nil {
						t.Errorf("fresh lookup: %v", err)
					}
					answered <- got.DefaultBranch
				}()
				testwait.Receive(t, "the fresh request to reach GitHub", started)
				resumes, answers = append(resumes, resume), append(answers, answered)
			}
			publish(repositoryCacheMessage(t, tc.event))
			github.mu.Lock()
			github.defaultBranch = "trunk"
			github.mu.Unlock()
			for i, resume := range resumes {
				resume()
				if got := testwait.Receive(t, "the fresh lookup", answers[i]); got != "main" {
					t.Fatalf("fresh lookup %d returned %q; want the main GitHub gave before the event", i+1, got)
				}
			}
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 3 {
				t.Fatalf("lookup after the event = %+v, %v after %d reads; want GitHub's trunk after three", got, err, github.reads.Load())
			}
		})
	}
}

func TestDefaultBranchesKeepsAnAnswerThatShowedTheEventsChangeOverALaterOldAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		laterFails bool
	}{
		{name: "the old answer comes alone"},
		{name: "a later read fails during the old answer", laterFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			clock := time.Now()
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
			publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
			repo := ghrepo.MustParse("acme/widgets")
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
				t.Fatalf("lookup before the event = %+v, %v; want main", got, err)
			}
			publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
			github.mu.Lock()
			github.defaultBranch = "trunk"
			github.mu.Unlock()
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" {
				t.Fatalf("lookup after the event = %+v, %v; want trunk", got, err)
			}

			started, resumeOld := github.pauseNextRead(t, http.StatusOK, "main", "")
			old := make(chan string, 1)
			go func() {
				got, err := branches.Fresh(t.Context(), repo)
				if err != nil {
					t.Errorf("fresh lookup: %v", err)
				}
				old <- got.DefaultBranch
			}()
			testwait.Receive(t, "the fresh read to reach GitHub", started)
			if tc.laterFails {
				started, resumeLater := github.pauseNextRead(t, http.StatusBadGateway, "", "")
				failed := make(chan error, 1)
				go func() {
					_, err := branches.Fresh(t.Context(), repo)
					failed <- err
				}()
				testwait.Receive(t, "the later fresh read to reach GitHub", started)
				resumeLater()
				if err := testwait.Receive(t, "the later fresh read", failed); err == nil {
					t.Fatal("the later fresh read succeeded; want GitHub's 502")
				}
			}
			resumeOld()
			if got := testwait.Receive(t, "the fresh lookup", old); got != "main" {
				t.Fatalf("fresh lookup = %q; want the old main a lagging GitHub gave", got)
			}

			github.mu.Lock()
			github.status, github.defaultBranch = http.StatusOK, "trunk"
			github.mu.Unlock()
			reads := github.reads.Load()
			clock = clock.Add(4 * time.Second)
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != reads {
				t.Fatalf("lookup after the old answer = %+v, %v after %d more reads; want the kept trunk after none", got, err, github.reads.Load()-reads)
			}
		})
	}
}

func TestANamedReadDoesNotReturnANewerAnswerAnEventCrossed(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	clock := time.Now()
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
	repo := ghrepo.MustParse("acme/widgets")

	started, resumeNamed := github.pauseNextRead(t, http.StatusOK, "trunk", "")
	named := make(chan string, 1)
	go func() {
		got, err := branches.Named(t.Context(), repo)
		if err != nil {
			t.Errorf("named lookup: %v", err)
		}
		named <- got.DefaultBranch
	}()
	testwait.Receive(t, "the named read to reach GitHub", started)
	started, resumeFresh := github.pauseNextRead(t, http.StatusOK, "main", "")
	fresh := make(chan string, 1)
	go func() {
		got, err := branches.Fresh(t.Context(), repo)
		if err != nil {
			t.Errorf("fresh lookup: %v", err)
		}
		fresh <- got.DefaultBranch
	}()
	testwait.Receive(t, "the fresh read to reach GitHub", started)
	resumeFresh()
	if got := testwait.Receive(t, "the fresh lookup", fresh); got != "main" {
		t.Fatalf("fresh lookup = %q; want main", got)
	}
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
	resumeNamed()
	if got := testwait.Receive(t, "the named lookup", named); got != "trunk" {
		t.Fatalf("named lookup = %q; want its own trunk, not the main the event crossed", got)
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
