package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

func TestRepositoryCachePolicyUncachedRoleWhileGitHubLags(t *testing.T) {
	t.Parallel()
	const tester = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	const implementer = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	github := newRoleFileGitHub(t, map[string]string{
		tester + "@" + mainHead: "warm", implementer + "@" + mainHead: "A",
		implementer + "@" + movedHead: "B", implementer + "@" + thirdHead: "C",
	})
	origin := time.Now()
	var seconds atomic.Int64
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	if got, err := files.read(t.Context(), repo, "main", claim.RoleTester); err != nil || got.Text != "warm" {
		t.Fatalf("warm role = %q, %v", got.Text, err)
	}
	github.moveBranch("main", movedHead)
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main","before":"`+movedHead+`","after":"`+thirdHead+`"}`))
	for _, second := range []int64{0, 4} {
		seconds.Store(second)
		if second == 4 {
			github.moveBranch("main", thirdHead)
		}
		if got, err := files.read(t.Context(), repo, "main", claim.RoleImplementer); err != nil || got.Text != "B" {
			t.Errorf("uncached role at %ds = %q, %v, want B", second, got.Text, err)
		}
	}
	heads, contents := len(github.branchReads())-1, len(github.contentsReads())-1
	t.Logf("uncached role: %d head and %d contents GETs after warm-up", heads, contents)
	if heads != 1 || contents != 1 {
		t.Errorf("want one head and one contents GET")
	}
}

func TestRepositoryCachePolicyWarmRoleContentsAfterNotice(t *testing.T) {
	t.Parallel()
	for _, lagging := range []bool{false, true} {
		name := "current"
		if lagging {
			name = "lagging"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
			github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: "old", path + "@" + movedHead: "new"})
			origin := time.Now()
			var seconds atomic.Int64
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
			publish := publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files})
			repo := ghrepo.MustParse("acme/widgets")
			lookup := func(want string, heads, contents int) {
				t.Helper()
				got, err := files.read(t.Context(), repo, "main", claim.RoleTester)
				if err != nil || got.Text != want || len(github.branchReads()) != heads || len(github.contentsReads()) != contents {
					t.Fatalf("role = %q, %v with %d ref and %d contents GETs, want %q with %d and %d",
						got.Text, err, len(github.branchReads()), len(github.contentsReads()), want, heads, contents)
				}
			}
			lookup("old", 1, 1)
			if !lagging {
				github.moveBranch("main", movedHead)
			}
			lookup("old", 1, 1)
			publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
			wantHeads := 2
			if lagging {
				lookup("old", 2, 1)
				seconds.Store(4)
				github.moveBranch("main", movedHead)
				wantHeads++
			}
			lookup("new", wantHeads, 2)
			seconds.Store(5)
			lookup("new", wantHeads, 2)
			t.Logf("warm role after live notice: %d ref GETs and 1 contents GET after warm-up", wantHeads-1)
		})
	}
}

type repositoryCachePolicyFixture struct {
	publish func(*nats.Msg)
	read    func() (string, error)
	move    func(string)
	reads   func() int
	notice  func(string, string) string
	values  [4]string
}

func newRepositoryCachePolicyFixture(t *testing.T, endpoint string, now func() time.Time) repositoryCachePolicyFixture {
	t.Helper()
	repo := ghrepo.MustParse("acme/widgets")
	if endpoint == "head" {
		github := newRoleFileGitHub(t, nil)
		files := newTestRoleFiles(github, nil, &bytes.Buffer{})
		files.now = now
		return repositoryCachePolicyFixture{
			publish: publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files}),
			read:    func() (string, error) { return files.head(t.Context(), repo, files.branchKey(repo, "main")) },
			move:    func(value string) { github.moveBranch("main", value) },
			reads:   func() int { return len(github.branchReads()) },
			notice: func(before, after string) string {
				return `{"repository":"acme/widgets","branch":"main","before":"` + before + `","after":"` + after + `"}`
			},
			values: [4]string{mainHead, movedHead, thirdHead, releaseHead},
		}
	}
	github := newRepositoryGitHub(t, "A")
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, now)
	return repositoryCachePolicyFixture{
		publish: publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches}),
		read: func() (string, error) {
			got, err := branches.Named(t.Context(), repo)
			return got.DefaultBranch, err
		},
		move: func(value string) {
			github.mu.Lock()
			defer github.mu.Unlock()
			github.defaultBranch = value
		},
		reads: func() int { return int(github.reads.Load()) },
		notice: func(before, after string) string {
			return `{"repository":"acme/widgets","repository_id":"541","before":"` + before + `","default_branch":"` + after + `"}`
		},
		values: [4]string{"A", "B", "C", "D"},
	}
}

func TestRepositoryCachePolicyLookupSequences(t *testing.T) {
	t.Parallel()
	type step struct {
		at     int64
		github int
		value  int
		reads  int
	}
	for _, endpoint := range []string{"head", "metadata"} {
		for _, row := range []struct {
			name  string
			chain bool
			steps []step
		}{
			{"legacy near window end", false, []step{{0, 0, 0, 1}, {28, 0, 0, 2}, {30, 1, 0, 2}}},
			{"legacy catches up", false, []step{{0, 0, 0, 1}, {3, 0, 0, 2}, {7, 1, 1, 3}}},
			{"three reversed transitions", true, []step{{0, 1, 1, 1}, {4, 3, 3, 2}}},
		} {
			t.Run(endpoint+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				origin := time.Now()
				var seconds atomic.Int64
				fixture := newRepositoryCachePolicyFixture(t, endpoint, func() time.Time {
					return origin.Add(time.Duration(seconds.Load()) * time.Second)
				})
				if got, err := fixture.read(); err != nil || got != fixture.values[0] || fixture.reads() != 1 {
					t.Fatalf("warm lookup = %q, %v after %d GETs", got, err, fixture.reads())
				}
				if row.chain {
					for i := 3; i > 0; i-- {
						fixture.publish(repositoryCacheMessage(t, fixture.notice(fixture.values[i-1], fixture.values[i])))
					}
				} else if endpoint == "head" {
					fixture.publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main"}`))
				} else {
					fixture.publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
				}
				for _, step := range row.steps {
					seconds.Store(step.at)
					fixture.move(fixture.values[step.github])
					got, err := fixture.read()
					t.Logf("lookup at %ds: %q after %d post-notice GETs", step.at, got, fixture.reads()-1)
					if err != nil || got != fixture.values[step.value] || fixture.reads()-1 != step.reads {
						t.Errorf("lookup at %ds = %q, %v after %d post-notice GETs, want %q after %d", step.at, got, err, fixture.reads()-1, fixture.values[step.value], step.reads)
					}
				}
			})
		}
	}
}

func TestRepositoryCachePolicyHeadErrorsDoNotExtendAValue(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, nil)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	var seconds atomic.Int64
	origin := time.Now()
	seconds.Store(-20 * 60)
	files.now = func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) }
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{roleFiles: files})
	repo := ghrepo.MustParse("acme/widgets")
	key := files.branchKey(repo, "main")
	if got, err := files.head(t.Context(), repo, key); got != mainHead || err != nil {
		t.Fatalf("warm head = %q, %v", got, err)
	}
	seconds.Store(0)
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","branch":"main","before":"`+mainHead+`","after":"`+movedHead+`"}`))
	github.answer(http.StatusBadGateway)
	for _, second := range []int64{0, 4} {
		seconds.Store(second)
		if got, err := files.head(t.Context(), repo, key); err == nil || got != "" {
			t.Errorf("lookup at %ds = %q, %v, want the head read error", second, got, err)
		}
	}
	github.answer(http.StatusOK)
	github.moveBranch("main", movedHead)
	seconds.Store(10 * 60)
	if got, err := files.head(t.Context(), repo, key); err != nil || got != movedHead || len(github.branchReads()) != 4 {
		t.Errorf("lookup at original expiry = %q, %v after %d GETs, want B after 4", got, err, len(github.branchReads()))
	}
}

func TestRepositoryCachePolicyFailedColdRenameReadDoesNotExtendIdentity(t *testing.T) {
	t.Parallel()
	origin := time.Now()
	var seconds atomic.Int64
	var reads atomic.Int32
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/gadgets" {
			githubtest.Unexpected(t, w, r)
			return
		}
		reads.Add(1)
		second := seconds.Load()
		if second == 4 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		id := 542
		if second >= 31 {
			id = 541
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": "acme/gadgets", "default_branch": "main"})
	}})
	branches := newDefaultBranches(roleTokens{}, nil, api, defaultBranchTTL,
		func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) })
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
	publish(repositoryCacheMessage(t, `{"repository":"acme/gadgets","repository_id":"541","default_branch":"main"}`))
	repo := ghrepo.MustParse("acme/gadgets")
	if got, err := branches.Named(t.Context(), repo); err != nil || got.ID != 542 || reads.Load() != 1 {
		t.Fatalf("first read = %+v, %v after %d GETs, want 542 after one", got, err, reads.Load())
	}
	seconds.Store(4)
	if got, err := branches.Named(t.Context(), repo); err == nil || !got.Name.IsZero() || reads.Load() != 2 {
		t.Errorf("HTTP 502 read = %+v, %v after %d GETs, want the error after two", got, err, reads.Load())
	}
	seconds.Store(31)
	if got, err := branches.Named(t.Context(), repo); err != nil || got.ID != 541 || reads.Load() != 3 {
		t.Errorf("lookup at 31s = %+v, %v after %d GETs, want 541 after three", got, err, reads.Load())
	}
}

func TestRepositoryCachePolicyHoldEndsWithANewRead(t *testing.T) {
	t.Parallel()
	github := newRepositoryGitHub(t, "main")
	var seconds atomic.Int64
	origin := time.Now()
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL,
		func() time.Time { return origin.Add(time.Duration(seconds.Load()) * time.Second) })
	publish := publishRepositoryCacheEvents(t, &workflowRuntime{defaultBranches: branches})
	repo := ghrepo.MustParse("acme/widgets")
	warm, err := branches.Named(t.Context(), repo)
	if err != nil || warm.DefaultBranch != "main" {
		t.Fatalf("warm metadata = %+v, %v", warm, err)
	}
	branches.hold(repo, warm, origin.Add(time.Minute))
	publish(repositoryCacheMessage(t, `{"repository":"acme/widgets","repository_id":"541"}`))
	github.mu.Lock()
	github.defaultBranch = "trunk"
	github.mu.Unlock()
	seconds.Store(59)
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" || github.reads.Load() != 1 {
		t.Errorf("lookup under hold = %+v, %v after %d GETs, want main without a read", got, err, github.reads.Load())
	}
	seconds.Store(60)
	if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "trunk" || github.reads.Load() != 2 {
		t.Errorf("lookup at reset = %+v, %v after %d GETs, want trunk after one new read", got, err, github.reads.Load())
	}
}
