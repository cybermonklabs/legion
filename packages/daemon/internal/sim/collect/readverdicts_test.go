package collect

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A run decides a read of a merge state on the head the read names, from git's verdict of that
// head against the base commit the run's own moment puts the base branch at (R2). The window
// built from a collection's directory holds every read a run decides: those the daemon's log
// holds, and, for a window whose log holds none, those its reader builds at the end of each
// stretch of an issue's recorded work. So the head of every read of the built window must hold
// git's verdict at each base commit of its chain whose paths meet its own, up to the tip the
// reading runs to: a read whose head holds none is one every run of the window answers from its
// conflict model, whatever git could have told it.
//
// This is what holds the collector to the reader: the two name the stretches, the pull request
// of an issue and the head standing at a moment from one reading of the record, and a head one
// of them names that the other does not shows here as a read with no verdict to read.
func TestEveryReadOfTheBuiltWindowNamesAHeadGitMerged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		build func(t *testing.T, out string) *fixture
		// built says whether the reads of the window are the ones its reader built, which a
		// window whose log holds none of its own is read with.
		built bool
	}{
		{name: "a window whose log holds the daemon's own reads", build: newFixture},
		{name: "a window whose log holds none, read with the reads its reader builds",
			build: newFixtureWithoutReads, built: true},
		{name: "a pull request only the issue's Dispatch links name for it",
			build: newFixtureLinkingItsPull, built: true},
		{name: "an issue whose work segments the reader reads from its Dispatch events",
			build: newFixtureBlocked, built: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := row.build(t, out)
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			w, err := raw.Build(out, raw.BuildOptions{})
			if err != nil {
				t.Fatalf("raw.Build of the collected raw directory: %v", err)
			}
			named := map[namedHead]bool{}
			for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
				for _, state := range w.Issues[key].Timeline.MergeStateReads {
					if state.Built != row.built {
						t.Errorf("%s's read of %s#%d at %s was built by the reader: %v, want %v",
							key, state.Repo, state.PullRequest, state.At, state.Built, row.built)
					}
					named[namedHead{repo: state.Repo, pull: state.PullRequest,
						sha: cmp.Or(state.HeadSHA, state.RecordedHead)}] = true
					checkReadHead(t, w, key, state)
				}
			}
			if len(named) == 0 {
				t.Fatal("the window holds no read of a merge state at all, so this test proves nothing of the " +
					"heads the collector merges")
			}
			// And no other head was merged: a head no read of the window names is one no run
			// reads the verdicts of, and the hours of merges that make them are hours thrown away.
			for _, name := range slices.Sorted(maps.Keys(w.Repositories)) {
				for _, pull := range w.Repositories[name].PullRequests {
					for _, head := range pull.Heads {
						read := namedHead{repo: name, pull: pull.Number, sha: head.SHA}
						if len(head.Verdicts) > 0 && !named[read] {
							t.Errorf("the collection merged %s#%d's head %s with %d base commits, and no read of "+
								"the window names that head", name, pull.Number, head.SHA, len(head.Verdicts))
						}
					}
				}
			}
		})
	}
}

// The window's parts are what the reader's own trace of the record stands on, and a part no
// `legion daemon started` line of the window's reach stands at is one no reading can place: the
// reader of the raw directory refuses such a directory. The collection refuses it too, at the
// start of its git phase, rather than merging for hours under a rule it read wrong: it stops
// with that error and writes no git file and no git record.
func TestACollectionStopsWhereTheWindowsPartsCannotBeResolved(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	cfg := fixture.cfg
	// The window's inputs end at 13:30 and its last boot line stands at 09:30.
	cfg.Parts = []raw.RawPart{{Start: at(t, "2001-03-05T13:20:00Z"), Release: "legion-v20.42.5",
		Commit: strings.Repeat("a", 40), Rule: "legion-v20.42.5"}}
	_, err := Collect(context.Background(), cfg)
	if err == nil {
		t.Fatal("the collection of a window whose parts stand at no boot line of its reach returned no error")
	}
	if !strings.Contains(err.Error(), "boot line") {
		t.Errorf("the collection failed with %v, which does not say that the part stands at no boot line", err)
	}
	for _, name := range []string{raw.RawGitDir, collectGitDir} {
		entries, read := os.ReadDir(filepath.Join(out, name))
		if read == nil && len(entries) > 0 {
			t.Errorf("the collection wrote %d files under %s, though it could place none of the window's parts",
				len(entries), name)
		}
	}
}

// namedHead is one head of one pull request of one repository, as a read of a merge state names
// it and as the window's reading of the repository holds it.
type namedHead struct {
	repo string
	pull int
	sha  string
}

// checkReadHead fails the test where the head the read names holds no verdict of each base
// commit of its chain whose paths meet its own, up to the tip its reading runs to.
func checkReadHead(t *testing.T, w window.Window, key string, state window.MergeStateRead) {
	t.Helper()
	named := fmt.Sprintf("%s's read of %s#%d at %s", key, state.Repo, state.PullRequest, state.At.Format("15:04:05"))
	repo := w.Repositories[state.Repo]
	if repo == nil {
		t.Errorf("%s names a repository the window holds nothing of", named)
		return
	}
	at := slices.IndexFunc(repo.PullRequests, func(pull window.PullRequest) bool {
		return pull.Number == state.PullRequest
	})
	if at < 0 {
		t.Errorf("%s names a pull request the repository holds nothing of", named)
		return
	}
	pull := repo.PullRequests[at]
	sha := cmp.Or(state.HeadSHA, state.RecordedHead)
	place := slices.IndexFunc(pull.Heads, func(head window.PRHead) bool { return head.SHA == sha })
	if place < 0 {
		t.Errorf("%s names the head %s, which the pull request holds none of; it holds %d heads",
			named, sha, len(pull.Heads))
		return
	}
	head := pull.Heads[place]
	if head.Tip == "" {
		t.Errorf("%s names the head %s, which git read nothing of", named, sha)
		return
	}
	want := touchingBases(t, w, repo, head)
	var got []int
	for _, verdict := range head.Verdicts {
		got = append(got, verdict.Base)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s names the head %s, whose reading holds git's verdict at the base commits %v; want %v, "+
			"each commit of its chain up to its tip %s whose paths meet its own",
			named, sha, basesNamed(repo, got), basesNamed(repo, want), head.Tip)
	}
}

// touchingBases is the place of each base commit of the head's chain whose paths meet the
// head's own: those after its merge base, up to the tip its reading runs to, oldest first.
func touchingBases(t *testing.T, w window.Window, repo *window.Repository, head window.PRHead) []int {
	t.Helper()
	place := func(sha string) int {
		return slices.IndexFunc(repo.BaseCommits, func(commit window.BaseCommit) bool { return commit.SHA == sha })
	}
	base, tip := place(head.MergeBase), place(head.Tip)
	if tip < 0 {
		t.Fatalf("the head %s was read against the tip %s, which the repository's chain holds nowhere", head.SHA, head.Tip)
	}
	var want []int
	for i := base + 1; i <= tip; i++ {
		if w.PathSetSharesPath(head.PathSet, repo.BaseCommits[i].PathSet) {
			want = append(want, i)
		}
	}
	return want
}

// basesNamed is the base commits at those places of the repository's chain, as a failure names
// them.
func basesNamed(repo *window.Repository, places []int) []string {
	named := make([]string, 0, len(places))
	for _, place := range places {
		if place < 0 || place >= len(repo.BaseCommits) {
			named = append(named, fmt.Sprintf("place %d, which the chain holds none at", place))
			continue
		}
		named = append(named, repo.BaseCommits[place].SHA)
	}
	return named
}
