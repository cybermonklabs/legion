package daemon

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type repositoryGitHub struct {
	url           string
	reads         atomic.Int32
	mu            sync.Mutex
	status        int
	defaultBranch string
	fullName      string
	authorized    []string
	started       chan struct{}
	retryAfter    string
	release       chan struct{}
}

func newRepositoryGitHub(t *testing.T, defaultBranch string) *repositoryGitHub {
	t.Helper()
	g := &repositoryGitHub{status: http.StatusOK, defaultBranch: defaultBranch}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets" {
			githubtest.Unexpected(t, w, r)
			return
		}
		g.reads.Add(1)
		g.mu.Lock()
		g.authorized = append(g.authorized, r.Header.Get("Authorization"))
		status, branch, started, release, fullName, retryAfter := g.status, g.defaultBranch, g.started, g.release, g.fullName, g.retryAfter
		g.mu.Unlock()
		if started != nil {
			started <- struct{}{}
		}
		if release != nil {
			<-release
		}
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		if fullName == "" {
			fullName = "acme/widgets"
		}
		_, _ = io.WriteString(w, `{"id":541,"full_name":"`+fullName+`","default_branch":"`+branch+`"}`)
	}})
	return g
}

func (g *repositoryGitHub) answer(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status = status
}

func (g *repositoryGitHub) pauseNextRead(t *testing.T, status int, branch, retryAfter string) (<-chan struct{}, func()) {
	t.Helper()
	started, release := make(chan struct{}, 1), make(chan struct{})
	g.mu.Lock()
	g.status, g.defaultBranch, g.retryAfter = status, branch, retryAfter
	g.started, g.release = started, release
	g.mu.Unlock()
	resume := sync.OnceFunc(func() {
		g.mu.Lock()
		g.started, g.release = nil, nil
		g.mu.Unlock()
		close(release)
	})
	t.Cleanup(resume)
	return started, resume
}

func TestNamedDefaultBranchDoesNotReadAgainAfterTenMinutes(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "trunk")
	clock := time.Now()
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
	repo := ghrepo.MustParse("acme/widgets")

	for range 2 {
		got, err := branches.Named(t.Context(), repo)
		if err != nil || got.DefaultBranch != "trunk" {
			t.Fatalf("Named = %+v, %v; want trunk", got, err)
		}
		clock = clock.Add(11 * time.Minute)
	}
	if reads := github.reads.Load(); reads != 1 {
		t.Fatalf("two named reads eleven minutes apart asked GitHub %d times, want once", reads)
	}
}

func TestDefaultBranchesReadsGitHubOncePerTTL(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "release/v7.1")
	clock := time.Now()
	branches := newDefaultBranches(roleTokens{}, nil, github.url, 10*time.Minute, func() time.Time { return clock })
	widgets := ghrepo.MustParse("acme/widgets")

	for range 2 {
		if got, err := branches.Named(context.Background(), widgets); err != nil || got.DefaultBranch != "release/v7.1" {
			t.Fatalf("Named = %+v, %v; want release/v7.1", got, err)
		}
	}
	if reads := github.reads.Load(); reads != 1 {
		t.Fatalf("two reads within the TTL asked GitHub %d times, want once", reads)
	}
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	clock = clock.Add(10 * time.Minute)
	if got, err := branches.Named(context.Background(), widgets); err != nil || got.DefaultBranch != "trunk" {
		t.Fatalf("Named after the TTL = %+v, %v; want GitHub's trunk", got, err)
	}
	if reads := github.reads.Load(); reads != 2 {
		t.Fatalf("a read after the TTL left GitHub asked %d times, want twice", reads)
	}
	for _, authorization := range github.authorized {
		if authorization != "Bearer implement-app-token-for-acme" {
			t.Fatalf("a read was authorized as %q, want the implement App's token for acme", authorization)
		}
	}
}

func TestDefaultBranchesKeepsNoRefusal(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	github.answer(http.StatusInternalServerError)
	branches := newDefaultBranches(roleTokens{}, nil, github.url, 10*time.Minute, time.Now)
	widgets := ghrepo.MustParse("acme/widgets")

	if _, err := branches.Named(context.Background(), widgets); err == nil || !strings.Contains(err.Error(), "read the default branch of acme/widgets") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("Named on a 500 = %v, want GitHub's answer naming the repository", err)
	}
	github.answer(http.StatusOK)
	if got, err := branches.Named(context.Background(), widgets); err != nil || got.DefaultBranch != "main" {
		t.Fatalf("Named after the 500 = %+v, %v; want main", got, err)
	}
	if reads := github.reads.Load(); reads != 2 {
		t.Fatalf("GitHub was asked %d times, want twice: the refusal is not kept", reads)
	}
}

func TestDefaultBranchesNamesTheRepositoryAndKeepsTheLastRead(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "release/v7.1")
	github.fullName = "Acme/Widgets"
	clock := time.Now()
	branches := newDefaultBranches(roleTokens{}, nil, github.url, 10*time.Minute, func() time.Time { return clock })

	if _, ok := branches.Kept("acme/widgets"); ok {
		t.Fatal("Kept answered before any read")
	}
	named, err := branches.Named(context.Background(), ghrepo.MustParse("acme/widgets"))
	if err != nil || named.Name != ghrepo.MustParse("Acme/Widgets") || named.DefaultBranch != "release/v7.1" {
		t.Fatalf("Named = %+v, %v; want Acme/Widgets at release/v7.1", named, err)
	}
	if got, err := branches.Named(context.Background(), ghrepo.MustParse("Acme/Widgets")); err != nil || got != named {
		t.Fatalf("Named in GitHub's spelling = %+v, %v; want the same read %+v", got, err, named)
	}
	if reads := github.reads.Load(); reads != 1 {
		t.Fatalf("two spellings of one repository asked GitHub %d times, want once", reads)
	}
	clock = clock.Add(time.Hour)
	if kept, ok := branches.Kept("ACME/widgets"); !ok || kept != named {
		t.Fatalf("Kept an hour later = %+v, %v; want the read %+v", kept, ok, named)
	}
	if reads := github.reads.Load(); reads != 1 {
		t.Fatalf("Kept asked GitHub: %d reads", reads)
	}
}

func TestDefaultBranchesSharesOneReadInFlight(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "develop")
	github.release = make(chan struct{})
	branches := newDefaultBranches(roleTokens{}, nil, github.url, 10*time.Minute, time.Now)
	widgets := ghrepo.MustParse("acme/widgets")

	const readers = 5
	var wg sync.WaitGroup
	answers := make(chan string, readers)
	for range readers {
		wg.Go(func() {
			got, err := branches.Named(context.Background(), widgets)
			if err != nil {
				t.Errorf("Named: %v", err)
			}
			answers <- got.DefaultBranch
		})
	}
	deadline := time.After(10 * time.Second)
	for github.reads.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("no read reached GitHub")
		case <-time.After(time.Millisecond):
		}
	}
	close(github.release)
	testwait.Returns(t, "the overlapping reads to return", wg.Wait)
	close(answers)
	for got := range answers {
		if got != "develop" {
			t.Errorf("a reader got %q, want develop", got)
		}
	}
	if reads := github.reads.Load(); reads != 1 {
		t.Fatalf("%d overlapping reads asked GitHub %d times, want once", readers, reads)
	}
}

func TestDefaultBranchesKeepsAGoodReadThroughAnOverlappingRead(t *testing.T) {
	t.Parallel()
	type read struct {
		method  string
		status  int
		branch  string
		returns string
	}
	for _, tc := range []struct {
		name            string
		kept            bool
		first, second   read
		secondEndsFirst bool
	}{
		{name: "a later fresh read fails", first: read{"Fresh", http.StatusOK, "trunk", ""}, second: read{"Fresh", http.StatusBadGateway, "", ""}},
		{name: "a later fresh read fails over an older kept answer", kept: true,
			first: read{"Fresh", http.StatusOK, "trunk", ""}, second: read{"Fresh", http.StatusBadGateway, "", ""}},
		{name: "a fresh read fails during a named read", first: read{"Named", http.StatusOK, "trunk", ""}, second: read{"Fresh", http.StatusBadGateway, "", ""}},
		{name: "an earlier fresh read ends last with an older answer", secondEndsFirst: true,
			first: read{"Fresh", http.StatusOK, "main", ""}, second: read{"Fresh", http.StatusOK, "trunk", ""}},
		{name: "an earlier named read ends last with an older answer", secondEndsFirst: true,
			first: read{"Named", http.StatusOK, "main", "trunk"}, second: read{"Fresh", http.StatusOK, "trunk", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
			repo := ghrepo.MustParse("acme/widgets")
			var before int32
			if tc.kept {
				if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
					t.Fatalf("first lookup = %+v, %v; want main", got, err)
				}
				before = 1
			}
			type answer struct {
				branch string
				err    error
			}
			start := func(r read) (<-chan answer, func()) {
				t.Helper()
				started, resume := github.pauseNextRead(t, r.status, r.branch, "")
				lookup := branches.Fresh
				if r.method == "Named" {
					lookup = branches.Named
				}
				answered := make(chan answer, 1)
				go func() {
					got, err := lookup(t.Context(), repo)
					answered <- answer{got.DefaultBranch, err}
				}()
				testwait.Receive(t, "the "+r.method+" read to reach GitHub", started)
				return answered, resume
			}
			end := func(r read, answered <-chan answer, resume func()) {
				t.Helper()
				resume()
				got := testwait.Receive(t, "the "+r.method+" read to return", answered)
				want := r.branch
				if r.returns != "" {
					want = r.returns
				}
				if (got.err == nil) != (r.status == http.StatusOK) || got.branch != want {
					t.Fatalf("the %s read = %q, %v; want %q after GitHub's %d answer %q", r.method, got.branch, got.err, want, r.status, r.branch)
				}
			}
			firstAnswered, resumeFirst := start(tc.first)
			secondAnswered, resumeSecond := start(tc.second)
			if tc.secondEndsFirst {
				end(tc.second, secondAnswered, resumeSecond)
				end(tc.first, firstAnswered, resumeFirst)
			} else {
				end(tc.first, firstAnswered, resumeFirst)
				end(tc.second, secondAnswered, resumeSecond)
			}

			github.mu.Lock()
			github.status, github.defaultBranch = http.StatusOK, "later"
			github.mu.Unlock()
			got, err := branches.Named(t.Context(), repo)
			if reads := github.reads.Load(); err != nil || got.DefaultBranch != "trunk" || reads != before+2 {
				t.Fatalf("lookup after the overlapping reads = %+v, %v after %d GitHub reads; want the good read's trunk after %d", got, err, reads, before+2)
			}
		})
	}
}

func TestDefaultBranchesKeepsAHeldBranchOverAnOlderRead(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	repo := ghrepo.MustParse("acme/widgets")
	start := func(branch string) (<-chan string, func()) {
		t.Helper()
		started, resume := github.pauseNextRead(t, http.StatusOK, branch, "")
		answered := make(chan string, 1)
		go func() {
			got, err := branches.Fresh(t.Context(), repo)
			if err != nil {
				t.Errorf("fresh lookup: %v", err)
			}
			answered <- got.DefaultBranch
		}()
		testwait.Receive(t, "the fresh request to reach GitHub", started)
		return answered, resume
	}
	older, resumeOlder := start("main")
	newer, resumeNewer := start("trunk")
	resumeNewer()
	if got := testwait.Receive(t, "the newer fresh lookup", newer); got != "trunk" {
		t.Fatalf("newer fresh lookup = %q; want trunk", got)
	}
	branches.hold(repo, ghbranch.Repository{Name: repo, DefaultBranch: "release", ID: 541}, time.Now().Add(time.Hour))
	resumeOlder()
	if got := testwait.Receive(t, "the older fresh lookup", older); got != "main" {
		t.Fatalf("older fresh lookup = %q; want main", got)
	}
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "release" || github.reads.Load() != 2 {
		t.Fatalf("lookup during the hold = %+v, %v after %d reads; want the held release after two", got, err, github.reads.Load())
	}
}

func TestANamedLookupDoesNotWaitOnAReadOlderThanTheKeptAnswer(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	origin := time.Now()
	var elapsed atomic.Int64
	branches := newDefaultBranches(roleTokens{}, nil, github.url, 10*time.Minute, func() time.Time { return origin.Add(time.Duration(elapsed.Load())) })
	repo := ghrepo.MustParse("acme/widgets")

	started, resumeOlder := github.pauseNextRead(t, http.StatusOK, "main", "")
	older := make(chan string, 1)
	go func() {
		got, err := branches.Named(t.Context(), repo)
		if err != nil {
			t.Errorf("older named lookup: %v", err)
		}
		older <- got.DefaultBranch
	}()
	testwait.Receive(t, "the older named read to reach GitHub", started)
	started, resumeFresh := github.pauseNextRead(t, http.StatusOK, "trunk", "")
	fresh := make(chan string, 1)
	go func() {
		got, err := branches.Fresh(t.Context(), repo)
		if err != nil {
			t.Errorf("fresh lookup: %v", err)
		}
		fresh <- got.DefaultBranch
	}()
	testwait.Receive(t, "the fresh read to reach GitHub", started)
	github.mu.Lock()
	github.defaultBranch = "release"
	github.mu.Unlock()
	resumeFresh()
	if got := testwait.Receive(t, "the fresh lookup", fresh); got != "trunk" {
		t.Fatalf("fresh lookup = %q; want trunk", got)
	}

	elapsed.Store(int64(11 * time.Minute))
	lookup, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if got, err := branches.Named(lookup, repo); err != nil || got.DefaultBranch != "release" || github.reads.Load() != 3 {
		t.Fatalf("lookup after the kept answer's TTL = %+v, %v after %d reads; want its own third read, release, not the older read's answer", got, err, github.reads.Load())
	}
	resumeOlder()
	if got := testwait.Receive(t, "the older named lookup", older); got != "release" {
		t.Fatalf("older named lookup = %q; want release, the newer answer the cache keeps", got)
	}
}
