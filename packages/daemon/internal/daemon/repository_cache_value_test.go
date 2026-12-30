package daemon

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func testPush(commit, before string, at time.Time) repositoryRolePush {
	return repositoryRolePush{repositoryCacheChange: repositoryCacheChange{at: at, received: at}, commit: commit, before: before}
}

func TestRoleHeadTakesAPushWithoutReadingTheRef(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	repo := ghrepo.MustParse("acme/widgets")
	type push struct {
		// at is the push's time after the warm read's start.
		at             time.Duration
		commit, before string
	}
	for _, tc := range []struct {
		name     string
		pushes   []push
		want     string
		contents int
	}{
		{name: "push after the read", pushes: []push{{time.Minute, movedHead, mainHead}}, want: "Rules B.", contents: 1},
		{name: "push from the kept commit while GitHub could still hide it", pushes: []push{{-29 * time.Second, movedHead, mainHead}}, want: "Rules B.", contents: 1},
		{name: "push GitHub showed before the read", pushes: []push{{-31 * time.Second, movedHead, mainHead}}, want: "Rules A."},
		{name: "push from another commit while the read ran", pushes: []push{{-time.Second, thirdHead, movedHead}}, want: "Rules A."},
		{name: "push from another commit after the read", pushes: []push{{time.Minute, thirdHead, movedHead}}, want: "Rules C.", contents: 1},
		{name: "older push delivered after a newer one", pushes: []push{{2 * time.Minute, thirdHead, movedHead}, {time.Minute, movedHead, mainHead}},
			want: "Rules C.", contents: 1},
		{name: "deleted branch", pushes: []push{{time.Minute, "", mainHead}}, want: "Rules A."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRoleFileGitHub(t, map[string]string{
				path + "@" + mainHead: "Rules A.", path + "@" + movedHead: "Rules B.", path + "@" + thirdHead: "Rules C.",
			})
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			origin := time.Now()
			clock := origin
			files.now = func() time.Time { return clock }
			read := func() string {
				t.Helper()
				got, err := files.read(t.Context(), repo, "main", claim.RoleTester)
				if err != nil {
					t.Fatal(err)
				}
				return got.Text
			}
			if got := read(); got != "Rules A." {
				t.Fatalf("warm read = %q, want Rules A.", got)
			}
			clock = clock.Add(5 * time.Minute)
			for _, p := range tc.pushes {
				files.pushedHead(repo, "main", testPush(p.commit, p.before, origin.Add(p.at)))
			}
			got := read()
			refs, contents := len(github.branchReads())-1, len(github.contentsReads())-1
			if tc.name == "deleted branch" {
				// A deleted branch keeps no head, so its next lookup reads the ref, which the fixture
				// still answers.
				refs--
			}
			if got != tc.want || refs != 0 || contents != tc.contents {
				t.Fatalf("after the push: %q with %d ref and %d contents GETs, want %q with 0 and %d", got, refs, contents, tc.want, tc.contents)
			}
		})
	}
}

func TestRoleHeadReadInFlightTakesAPushOnlyOverAnOlderAnswer(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name           string
		served         string
		commit, before string
		want           string
	}{
		{name: "GitHub answers the commit the push moved from", served: mainHead, commit: movedHead, before: mainHead, want: "Rules B."},
		{name: "GitHub answers the pushed commit", served: movedHead, commit: movedHead, before: mainHead, want: "Rules B."},
		{name: "GitHub answers a commit pushed after it", served: thirdHead, commit: movedHead, before: mainHead, want: "Rules C."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: "Rules A.", path + "@" + movedHead: "Rules B.", path + "@" + thirdHead: "Rules C."})
			github.moveBranch("main", tc.served)
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			github.duringHeadRead = func() { files.pushedHead(repo, "main", testPush(tc.commit, tc.before, time.Now())) }
			for i := range 2 {
				got, err := files.read(t.Context(), repo, "main", claim.RoleTester)
				if err != nil {
					t.Fatal(err)
				}
				if got.Text != tc.want || len(github.branchReads()) != 1 || len(github.contentsReads()) != 1 {
					t.Fatalf("lookup %d = %q with %d ref and %d contents GETs, want %q with 1 and 1",
						i+1, got.Text, len(github.branchReads()), len(github.contentsReads()), tc.want)
				}
			}
		})
	}
}

func TestDefaultBranchTakesARepositoryEventWithoutReadingGitHub(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	main := ghbranch.Repository{Name: repo, DefaultBranch: "main", ID: 541}
	for _, tc := range []struct {
		name     string
		at       time.Duration
		changed  ghbranch.Repository
		previous string
		want     ghbranch.Repository
	}{
		{name: "default branch edit", at: time.Minute, previous: "main",
			changed: ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541},
			want:    ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541}},
		{name: "rename", at: time.Minute,
			changed: ghbranch.Repository{Name: ghrepo.MustParse("acme/gadgets"), DefaultBranch: "main", ID: 541},
			want:    ghbranch.Repository{Name: ghrepo.MustParse("acme/gadgets"), DefaultBranch: "main", ID: 541}},
		{name: "event GitHub showed before the read", at: -31 * time.Second, previous: "main",
			changed: ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541}, want: main},
		{name: "edit from another branch while the read ran", at: -time.Second, previous: "middle",
			changed: ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541}, want: main},
		{name: "another repository's event", at: time.Minute, previous: "main",
			changed: ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 999}, want: main},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			origin := time.Now()
			clock := origin
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
			if got, err := branches.Named(t.Context(), repo); err != nil || got != main {
				t.Fatalf("warm read = %+v, %v", got, err)
			}
			clock = clock.Add(5 * time.Minute)
			at := origin.Add(tc.at)
			branches.changedTo(defaultBranchChange{repositoryCacheChange: repositoryCacheChange{at: at, received: at}, repository: tc.changed, previous: tc.previous})
			got, err := branches.Named(t.Context(), repo)
			if err != nil || got != tc.want || github.reads.Load() != 1 {
				t.Fatalf("after the event: %+v, %v with %d GETs, want %+v with 1", got, err, github.reads.Load(), tc.want)
			}
		})
	}
}

func TestDefaultBranchReadInFlightTakesANewerRepositoryEvent(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"Named", "Fresh"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			repo := ghrepo.MustParse("acme/widgets")
			github := newRepositoryGitHub(t, "main")
			github.started, github.release = make(chan struct{}, 1), make(chan struct{})
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
			lookup := branches.Named
			if method == "Fresh" {
				lookup = branches.Fresh
			}
			type answer struct {
				repository ghbranch.Repository
				err        error
			}
			done := make(chan answer, 1)
			go func() {
				got, err := lookup(t.Context(), repo)
				done <- answer{got, err}
			}()
			<-github.started
			changed := ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541}
			now := time.Now()
			branches.changedTo(defaultBranchChange{repositoryCacheChange: repositoryCacheChange{at: now, received: now}, repository: changed, previous: "main"})
			close(github.release)
			if got := <-done; got.err != nil || got.repository != changed {
				t.Fatalf("%s across the event = %+v, %v, want %+v", method, got.repository, got.err, changed)
			}
			if got, err := branches.Named(t.Context(), repo); err != nil || got != changed || github.reads.Load() != 1 {
				t.Fatalf("next lookup = %+v, %v with %d GETs, want %+v with 1", got, err, github.reads.Load(), changed)
			}
		})
	}
}

// scriptedFacts answers each Dispatch read of repository facts from its script, in order, and then
// with its last answer.
type scriptedFacts struct {
	mu      sync.Mutex
	answers []func() (dispatch.RepositoryFacts, error)
	asked   []dispatch.RepositoryFactsQuery
	done    chan struct{}
}

func (s *scriptedFacts) RepositoryFacts(_ context.Context, project string, query dispatch.RepositoryFactsQuery) (dispatch.RepositoryFacts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, query)
	answer := s.answers[min(len(s.asked), len(s.answers))-1]
	if len(s.asked) == len(s.answers) && s.done != nil {
		close(s.done)
	}
	return answer()
}

func (s *scriptedFacts) asks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.asked)
}

func TestRepositoryCacheFactsAskAgainUntilDispatchHoldsTheNoticesDelivery(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	issued := time.Now()
	older := &dispatch.RepositoryBranchFact{Name: "main", Commit: mainHead, Delivery: "older", ReceivedAt: issued.Add(-time.Minute).UnixMilli()}
	held := &dispatch.RepositoryBranchFact{Name: "main", Commit: movedHead, Before: mainHead, Delivery: "d-1", ReceivedAt: issued.Add(-time.Millisecond).UnixMilli()}
	reader := &scriptedFacts{done: make(chan struct{}), answers: []func() (dispatch.RepositoryFacts, error){
		func() (dispatch.RepositoryFacts, error) {
			return dispatch.RepositoryFacts{}, errors.New("Dispatch is restarting")
		},
		func() (dispatch.RepositoryFacts, error) {
			return dispatch.RepositoryFacts{Repository: "acme/widgets", Branch: older}, nil
		},
		func() (dispatch.RepositoryFacts, error) {
			return dispatch.RepositoryFacts{Repository: "acme/widgets", Branch: held}, nil
		},
	}}
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/tester.md@" + mainHead: "Rules A."})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	if _, err := files.read(t.Context(), repo, "main", claim.RoleTester); err != nil {
		t.Fatal(err)
	}
	facts := &repositoryCacheFacts{reader: reader, project: "ACME", roles: files, life: t.Context(), log: quietLogger(),
		waits: []time.Duration{0, time.Millisecond, time.Millisecond, time.Millisecond}, now: time.Now, asking: map[repositoryFactsKey]repositoryCacheNotice{}}
	notice := repositoryCacheNotice{repo: repo, branch: "main", delivery: "d-1", issued: issued}
	facts.learn(notice)
	facts.learn(notice)
	<-reader.done
	waitForRepositoryFactsAsks(t, facts)
	commit, err := files.head(t.Context(), repo, files.branchKey(repo, "main"))
	if err != nil || commit != movedHead || len(github.branchReads()) != 1 {
		t.Fatalf("head = %q, %v with %d ref GETs, want %s with the warm read's 1", commit, err, len(github.branchReads()), movedHead)
	}
	if reader.asks() != 3 {
		t.Fatalf("Dispatch asked %d times, want 3: one ask serves both notices and ends once Dispatch holds the delivery", reader.asks())
	}
}

func TestRepositoryCacheFactsStopAskingAnOlderDispatch(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	reader := &scriptedFacts{answers: []func() (dispatch.RepositoryFacts, error){
		func() (dispatch.RepositoryFacts, error) {
			return dispatch.RepositoryFacts{}, &dispatch.Error{Status: 404, Code: "NO_ROUTE", Message: "no route for GET /api/v2/projects/ACME/repository-facts"}
		},
	}}
	facts := &repositoryCacheFacts{reader: reader, project: "ACME", life: t.Context(), log: quietLogger(),
		waits: []time.Duration{0, time.Millisecond}, now: time.Now, asking: map[repositoryFactsKey]repositoryCacheNotice{}}
	facts.learn(repositoryCacheNotice{repo: repo, branch: "main", delivery: "d-1", issued: time.Now()})
	waitForRepositoryFactsAsks(t, facts)
	facts.learn(repositoryCacheNotice{repo: repo, branch: "main", delivery: "d-2", issued: time.Now()})
	waitForRepositoryFactsAsks(t, facts)
	if reader.asks() != 1 {
		t.Fatalf("Dispatch asked %d times, want 1: a Dispatch with no route is not asked again for %s", reader.asks(), repositoryFactsNoRouteWait)
	}
}

func waitForRepositoryFactsAsks(t *testing.T, facts *repositoryCacheFacts) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		facts.mu.Lock()
		asking := len(facts.asking)
		facts.mu.Unlock()
		if asking == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the ask of Dispatch did not end")
		}
		time.Sleep(time.Millisecond)
	}
}
