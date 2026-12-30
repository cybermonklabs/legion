package daemon

import (
	"bytes"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestRoleHeadTakesAPushedCommitWithoutReadingTheRef(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name string
		// pushedAt is the push's time relative to the warm read's start.
		pushedAt []time.Duration
		pushed   []string
		want     string
		refs     int
		contents int
	}{
		{name: "newer push", pushedAt: []time.Duration{time.Minute}, pushed: []string{movedHead}, want: "Rules B.", contents: 1},
		{name: "push GitHub could still hide from the warm read", pushedAt: []time.Duration{-29 * time.Second}, pushed: []string{movedHead}, want: "Rules B.", contents: 1},
		{name: "push older than the warm read", pushedAt: []time.Duration{-31 * time.Second}, pushed: []string{movedHead}, want: "Rules A."},
		{name: "older push delivered after a newer one", pushedAt: []time.Duration{2 * time.Minute, time.Minute},
			pushed: []string{thirdHead, movedHead}, want: "Rules C.", contents: 1},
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
			for i, commit := range tc.pushed {
				files.pushedHead(repo, "main", commit, origin.Add(tc.pushedAt[i]))
			}
			got := read()
			refs, contents := len(github.branchReads())-1, len(github.contentsReads())-1
			if got != tc.want || refs != tc.refs || contents != tc.contents {
				t.Fatalf("after the push: %q with %d ref and %d contents GETs, want %q with %d and %d", got, refs, contents, tc.want, tc.refs, tc.contents)
			}
		})
	}
}

func TestRoleHeadReadInFlightTakesANewerPush(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	repo := ghrepo.MustParse("acme/widgets")
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: "Rules A.", path + "@" + movedHead: "Rules B."})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	// GitHub still answers with the old head while the push is delivered during the read.
	github.duringHeadRead = func() { files.pushedHead(repo, "main", movedHead, time.Now()) }
	for i := range 2 {
		got, err := files.read(t.Context(), repo, "main", claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		if got.Text != "Rules B." || len(github.branchReads()) != 1 || len(github.contentsReads()) != 1 {
			t.Fatalf("lookup %d = %q with %d ref and %d contents GETs, want Rules B. with 1 and 1",
				i+1, got.Text, len(github.branchReads()), len(github.contentsReads()))
		}
	}
}

func TestDefaultBranchTakesARepositoryEventWithoutReadingGitHub(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name     string
		at       time.Duration
		changed  ghbranch.Repository
		want     ghbranch.Repository
		wantRead int32
	}{
		{name: "default branch edit", at: time.Minute,
			changed: ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541},
			want:    ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541}},
		{name: "rename", at: time.Minute,
			changed: ghbranch.Repository{Name: ghrepo.MustParse("acme/gadgets"), DefaultBranch: "main", ID: 541},
			want:    ghbranch.Repository{Name: ghrepo.MustParse("acme/gadgets"), DefaultBranch: "main", ID: 541}},
		{name: "event older than the read", at: -31 * time.Second,
			changed: ghbranch.Repository{Name: repo, DefaultBranch: "trunk", ID: 541},
			want:    ghbranch.Repository{Name: repo, DefaultBranch: "main", ID: 541}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRepositoryGitHub(t, "main")
			origin := time.Now()
			clock := origin
			branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return clock })
			if got, err := branches.Named(t.Context(), repo); err != nil || got.DefaultBranch != "main" {
				t.Fatalf("warm read = %+v, %v", got, err)
			}
			clock = clock.Add(5 * time.Minute)
			branches.changedTo(tc.changed, origin.Add(tc.at))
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
			branches.changedTo(changed, time.Now())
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
