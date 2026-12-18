package collect

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The git phase of a busy repository takes hours of merges, and the window those merges are part
// of is wanted before they are. With no merges made (Config.Merges) the phase makes none of them:
// each head a run reads the merge state at gets its reading all the same — the paths it changes,
// its merge base and the tip its verdicts run to, which the pairs and the model's features are
// chosen by — and every merge it would have made is an input the window lacks of a reason of its
// own, which the window built from the directory names under the pull request and head of the
// read, and under the two pull requests of a pair.
func TestACollectionThatMakesNoMergeNamesEachMergeItLeft(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, left := filepath.Join(dirs, "whole"), filepath.Join(dirs, "left")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection that makes every merge: %v", err)
	}
	cfg := fixture.cfg
	cfg.Out, cfg.Merges = left, MergesNone
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection that makes no merge: %v", err)
	}
	if merges := mergeCommands(fixture.gitCommands()[mark:]); len(merges) > 0 {
		t.Errorf("the collection made %d merges: %v", len(merges), merges)
	}

	for _, line := range gitLines(t, filepath.Join(left, raw.RawGitDir, "acme__repo-1.jsonl")) {
		if line.Kind != raw.GitReadingLine {
			continue
		}
		if head := line.Head; head.Tip == "" || head.MergeBase == "" || len(head.Paths) == 0 ||
			len(head.Verdicts) > 0 {
			t.Errorf("#%d's head %s was read as %+v; want its tip, its merge base and its paths, with no verdict",
				line.PR, head.SHA, head)
		}
	}

	// What it left is what the collection that made every merge made, and nothing else.
	deferred := deferredMerges(t, left)
	made := slices.SortedFunc(maps.Keys(merged(t, whole)), comparePair)
	if len(made) == 0 {
		t.Fatal("the collection that makes every merge made none, so this test proves nothing of the merges left")
	}
	if names := slices.SortedFunc(maps.Keys(deferred), comparePair); !slices.Equal(names, made) {
		t.Errorf("the collection that makes no merge left\n%v\nand the merges of the window are\n%v", names, made)
	}

	w, err := raw.Build(left, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of the directory of the collection that made no merge: %v", err)
	}
	lacking := map[string]window.UnreadableInput{}
	for _, input := range w.Unreadable {
		lacking[input.Kind+" "+input.Subject] = input
	}
	for _, subject := range slices.Sorted(maps.Values(deferred)) {
		if input := lacking[subject]; input.Reason != raw.GitMergeDeferred {
			t.Errorf("the window names %s as %+v; want an input it lacks of the reason %s",
				subject, input, raw.GitMergeDeferred)
		}
	}
}

// A window collected with no merge made is built and run while those merges are made beside it,
// and the merges are then made by a resume with the merges on: it reads again every block and
// every pair line holding a merge left, as it does one git failed to give, keeping in its memo
// the verdicts those records hold. So it makes the merges the collection left and no others, and
// the directory it leaves is the one an uninterrupted collection leaves, byte for byte.
func TestAResumeMakesTheMergesTheCollectionLeft(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, left := filepath.Join(dirs, "whole"), filepath.Join(dirs, "left")
	fixture := newFixture(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	cfg := fixture.cfg
	cfg.Out, cfg.Merges = left, MergesNone
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection that makes no merge: %v", err)
	}
	deferred := slices.SortedFunc(maps.Keys(deferredMerges(t, left)), comparePair)
	if len(deferred) == 0 {
		t.Fatal("the collection that makes no merge left none, so this test proves nothing of a resume that makes them")
	}

	cfg.Merges, cfg.Resume = MergesAll, true
	mark := len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume that makes the merges left: %v", err)
	}
	made := mergedPairs(t, fixture.gitCommands()[mark:])
	slices.SortFunc(made, comparePair)
	if !slices.Equal(made, deferred) {
		t.Errorf("the resume made\n%v\nand the collection before it left\n%v", made, deferred)
	}
	sameRawDirectories(t, whole, left)
}

// deferredMerges is every merge the collection in the raw directory dir left to a resume, by the
// two commits it would have merged, each with the subject the window's reader writes that input
// under: a merge of a head with a base commit of its chain under the pull request and the head,
// and one of a pair of heads under the two pull requests.
func deferredMerges(t *testing.T, dir string) map[[2]string]string {
	t.Helper()
	left := map[[2]string]string{}
	for _, line := range gitLines(t, filepath.Join(dir, raw.RawGitDir, "acme__repo-1.jsonl")) {
		if line.Kind == raw.GitMissingLine && line.Missing.Reason == raw.GitMergeDeferred {
			left[[2]string{line.Missing.Base, line.Missing.Head}] =
				fmt.Sprintf("git acme/repo-1#%d@%s", line.Missing.PR, line.Missing.Head)
		}
	}
	for _, line := range pairVerdicts(t, dir) {
		if line.Kind == raw.GitPairMissingKind && line.Reason == raw.GitMergeDeferred {
			left[[2]string{line.Head1, line.Head2}] =
				fmt.Sprintf("git-pair acme/repo-1#%d+#%d", line.PR1, line.PR2)
		}
	}
	return left
}
