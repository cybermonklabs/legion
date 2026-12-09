package collect

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A busy repository's git phase makes hundreds of thousands of merges of the heads a run reads
// with the base commits of their chains, and a run that moves no read asks one of each read's:
// the verdict at the last commit of the chain touching the head at or before the base the read
// stood at. With a cap (Config.Merges, a whole number N) the phase makes at most N of each head's
// merges, nearest the bases its reads stood at first: every read of the head gets that verdict
// before any read gets a second base, the earliest read first, and then each read in turn its
// next nearest. Here #20's head is read at the second base commit and at the fifth, so a cap of
// one keeps the earlier read's verdict, two keeps both reads', and three adds the earlier read's
// next nearest, the fourth; #10's head, read before any commit of its chain merged, gets its
// one merge, the nearest after the read, under each. Every merge past the cap is an input the
// window lacks of a reason of its own that names the cap, which the window built from the
// directory names under the pull request and the head.
func TestACappedCollectionMakesTheNearestMergesOfEachHeadFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		cap string
		// kept is the base commits whose merge with #20's head the collection makes, nearest
		// first, and cut those it names as merges past the cap.
		kept, cut []string
	}{
		{cap: "1", kept: []string{"base2"}, cut: []string{"base4", "base5", "base6", "base7"}},
		{cap: "2", kept: []string{"base2", "base5"}, cut: []string{"base4", "base6", "base7"}},
		{cap: "3", kept: []string{"base2", "base5", "base4"}, cut: []string{"base6", "base7"}},
	} {
		t.Run("a cap of "+row.cap, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixtureOfALongChain(t, out)
			cfg := fixture.cfg
			cfg.Merges = row.cap
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the collection under a cap of %s: %v", row.cap, err)
			}
			names := chainNames(fixture)
			lines := gitLines(t, filepath.Join(out, raw.RawGitDir, "acme__repo-1.jsonl"))

			kept, cut := headMerges(t, lines, fixture.head20, names)
			if want := slices.Sorted(slices.Values(row.kept)); !slices.Equal(kept, want) {
				t.Errorf("#20's head holds the verdicts of %v; want those of %v", kept, want)
			}
			var cutNames []string
			for _, line := range cut {
				cutNames = append(cutNames, names[line.Base])
				if !strings.Contains(line.Detail, "at most "+row.cap+" ") {
					t.Errorf("the merge of #20's head with %s past the cap says %q; want it to name the cap of %s",
						names[line.Base], line.Detail, row.cap)
				}
			}
			slices.Sort(cutNames)
			if want := slices.Sorted(slices.Values(row.cut)); !slices.Equal(cutNames, want) {
				t.Errorf("the collection names the merges of #20's head with %v past the cap; want %v", cutNames, want)
			}
			if kept, cut := headMerges(t, lines, fixture.head10, names); !slices.Equal(kept, []string{"base2"}) || len(cut) > 0 {
				t.Errorf("#10's head holds the verdicts of %v and names %+v past the cap; want the verdict of base2 "+
					"and nothing past the cap", kept, cut)
			}

			w, err := raw.Build(out, raw.BuildOptions{})
			if err != nil {
				t.Fatalf("raw.Build of the capped collection's directory: %v", err)
			}
			subject := "acme/repo-1#20@" + fixture.head20
			named := 0
			for _, input := range w.Unreadable {
				if input.Kind != "git" || input.Subject != subject {
					continue
				}
				named++
				if input.Reason != raw.GitMergeCapped || !strings.Contains(input.Detail, "at most "+row.cap+" ") {
					t.Errorf("the window names %s as %+v; want an input it lacks of the reason %s naming the cap of %s",
						subject, input, raw.GitMergeCapped, row.cap)
				}
			}
			if named != len(row.cut) {
				t.Errorf("the window names %d inputs of %s it lacks; want one for each of the %d merges past the cap",
					named, subject, len(row.cut))
			}
			repo := w.Repositories["acme/repo-1"]
			if repo == nil {
				t.Fatal("the window holds no repository acme/repo-1")
			}
			var held []string
			for _, verdict := range headOf(t, pullRequest(t, repo, 20), fixture.head20).Verdicts {
				held = append(held, names[repo.BaseCommits[verdict.Base].SHA])
			}
			slices.Sort(held)
			if !slices.Equal(held, kept) {
				t.Errorf("the window holds #20's head's verdicts of %v; want those of %v", held, kept)
			}
		})
	}
}

// A capped window is built and run while the merges past its cap wait, and a resume under a
// larger cap makes them: it reads again each block naming a merge past a smaller cap than its
// own, keeping in its memo the verdicts the directory holds, so it makes the merges its cap adds
// and no others. A resume under the same cap makes none, and the last of them, with every merge
// on, leaves the directory an uncapped collection leaves, byte for byte, as does one resume
// under a cap past every merge of the head.
func TestAResumeUnderALargerCapMakesTheMergesTheSmallerOneLeft(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, left, jump := filepath.Join(dirs, "whole"), filepath.Join(dirs, "left"), filepath.Join(dirs, "jump")
	fixture := newFixtureOfALongChain(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection that makes every merge: %v", err)
	}
	cfg := fixture.cfg
	cfg.Out, cfg.Merges = left, "1"
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection under a cap of 1: %v", err)
	}
	copyRawDir(t, left, jump)
	names := chainNames(fixture)

	cfg.Resume = true
	for _, step := range []struct {
		cap string
		// made is each base commit whose merge with #20's head the resume makes.
		made []string
	}{
		{cap: "1"},
		{cap: "2", made: []string{"base5"}},
		{cap: "3", made: []string{"base4"}},
		{cap: "4", made: []string{"base6"}},
		{cap: MergesAll, made: []string{"base7"}},
	} {
		cfg.Merges = step.cap
		mark := len(fixture.gitCommands())
		if _, err := Collect(context.Background(), cfg); err != nil {
			t.Fatalf("the resume under %s: %v", step.cap, err)
		}
		var made []string
		for _, pair := range mergedPairs(t, fixture.gitCommands()[mark:]) {
			if pair[1] != fixture.head20 {
				t.Errorf("the resume under %s merged %s with %s, which no cap left", step.cap, pair[0], pair[1])
				continue
			}
			made = append(made, names[pair[0]])
		}
		if !slices.Equal(made, step.made) {
			t.Errorf("the resume under %s merged #20's head with %v; want %v", step.cap, made, step.made)
		}
	}
	sameRawDirectories(t, whole, left)

	cfg.Out, cfg.Merges = jump, "9"
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume under a cap of 9: %v", err)
	}
	sameRawDirectories(t, whole, jump)
}

// A run of a capped window decides a read whose verdict the cap left by the model: the verdict
// at an earlier base is git's merge with a base the read does not stand at. It counts the read
// under the model and names it among the reads git could not answer, with the window's reason
// for the merge it lacks and the cap that left it. Under a cap that keeps the read's verdict,
// git answers the same read.
func TestARunOfACappedWindowCountsAReadPastTheCapUnderTheModel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		cap string
		cut bool
	}{
		{cap: "1", cut: true},
		{cap: "2", cut: false},
	} {
		t.Run("a cap of "+row.cap, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixtureOfALongChain(t, out)
			cfg := fixture.cfg
			cfg.Merges = row.cap
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the collection under a cap of %s: %v", row.cap, err)
			}
			w, err := raw.Build(out, raw.BuildOptions{})
			if err != nil {
				t.Fatalf("raw.Build of the capped collection's directory: %v", err)
			}
			result, err := sim.Run(w, sim.Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
			if err != nil {
				t.Fatalf("the run of the capped window: %v", err)
			}
			// The read on the fifth base commit, whose answer GitHub gave as unknown, so the run
			// asks git for it.
			fifth := fixture.later[1]
			var read []sim.ConflictDecision
			for _, decision := range result.Conflicts.Decisions {
				if decision.PullRequest == 20 && decision.With == 0 && decision.Base == fifth {
					read = append(read, decision)
				}
			}
			if len(read) != 1 {
				t.Fatalf("the run decided #20's read on the fifth base commit %d times: %+v; want once",
					len(read), result.Conflicts.Decisions)
			}
			var named []sim.UnansweredRead
			for _, unanswered := range result.Conflicts.Unanswered {
				if unanswered.PullRequest == 20 {
					named = append(named, unanswered)
				}
			}
			if !row.cut {
				if read[0].Source != sim.FromGitBase || len(named) > 0 {
					t.Errorf("the run decided the read as %+v and named %+v among the reads git could not answer; "+
						"want git's verdict, which the window holds, and none named", read[0], named)
				}
				return
			}
			if read[0].Source != sim.FromModel {
				t.Errorf("the run decided the read as %+v; want the model's", read[0])
			}
			if result.Conflicts.Counts[sim.FromModel] < 1 {
				t.Errorf("the run counts %d decisions under the model; want the read past the cap among them",
					result.Conflicts.Counts[sim.FromModel])
			}
			want := sim.UnansweredRead{
				Repo: "acme/repo-1", PullRequest: 20, Head: fixture.head20, Base: fifth,
				Reason: "no-verdict", Lacks: raw.GitMergeCapped,
			}
			if len(named) != 1 {
				t.Fatalf("the run named %+v among the reads git could not answer; want %+v", named, want)
			}
			detail := named[0].Detail
			named[0].Detail = ""
			if named[0] != want || !strings.Contains(detail, "at most 1 ") {
				t.Errorf("the run named %+v, saying %q; want %+v, naming the cap of 1", named[0], detail, want)
			}
		})
	}
}

// git-wants --merges-left under a cap names the merges a collection under that cap makes, so an
// operator counts a cap before choosing it: the merges of each head the cap keeps and each pair
// of heads, which no cap bounds. Under none it names no merge at all.
func TestGitWantsUnderACapNamesTheMergesACollectionUnderItMakes(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	left := filepath.Join(dirs, "left")
	fixture := newFixtureOfALongChain(t, left)
	cfg := fixture.cfg
	cfg.Merges = MergesNone
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection that makes no merge: %v", err)
	}
	for _, row := range []struct {
		cap          string
		heads, pairs int
	}{
		{cap: "1", heads: 2, pairs: 1},
		{cap: "3", heads: 4, pairs: 1},
		{cap: MergesNone},
	} {
		var said bytes.Buffer
		wants := fixture.cfg
		wants.Out, wants.Raw, wants.MergesLeft, wants.Merges, wants.Stderr = "", left, true, row.cap, &said
		wanted, err := GitWants(context.Background(), wants)
		if err != nil {
			t.Fatalf("GitWants --merges-left --merges %s: %v", row.cap, err)
		}
		var made [][2]string
		if row.cap != MergesNone {
			capped := cfg
			capped.Out, capped.Merges = filepath.Join(dirs, "cap-"+row.cap), row.cap
			if _, err := Collect(context.Background(), capped); err != nil {
				t.Fatalf("the collection under a cap of %s: %v", row.cap, err)
			}
			made = slices.SortedFunc(maps.Keys(merged(t, capped.Out)), comparePair)
		}
		if listed := mergeWants(wanted); !slices.Equal(listed, made) {
			t.Errorf("git-wants under %s named the merges\n%v\nand the collection under it made\n%v", row.cap, listed, made)
		}
		summary := fmt.Sprintf("collect: acme/repo-1: %d merges left of its git phase: %d of a head with a base commit "+
			"of its chain, %d of a pair of heads\n", row.heads+row.pairs, row.heads, row.pairs)
		if !strings.Contains(said.String(), summary) {
			t.Errorf("git-wants under %s said\n%s\nwant %q among it", row.cap, said.String(), summary)
		}
	}
}

// The cap is a whole number of at least one. A collection given any value but all, none or such
// a number refuses it before it reads anything, naming the three forms it takes.
func TestACollectionRefusesMergesOfNoFormItTakes(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	for _, given := range []string{"0", "-2", "+2", "1.5", "two", "all of them"} {
		cfg := fixture.cfg
		cfg.Merges = given
		mark := fixture.mark()
		_, err := Collect(context.Background(), cfg)
		if err == nil {
			t.Errorf("a collection given --merges %q ran", given)
			continue
		}
		for _, says := range []string{fmt.Sprintf("%q", given), `"all"`, `"none"`, "a whole number of at least 1"} {
			if !strings.Contains(err.Error(), says) {
				t.Errorf("a collection given --merges %q is refused with %q; want it to name %s", given, err, says)
			}
		}
		if served := fixture.since(mark); len(served) > 0 {
			t.Errorf("a collection given --merges %q sent %d requests before it refused it", given, len(served))
		}
	}
}

// chainNames is each base commit of a fixture of a long chain by the name these tests give it:
// base1 to base3 as every fixture has them, and base4 to base7 the four commits the branch took
// after #10's merge.
func chainNames(f *fixture) map[string]string {
	names := map[string]string{f.base1: "base1", f.base2: "base2", f.base3: "base3"}
	for at, sha := range f.later {
		names[sha] = fmt.Sprintf("base%d", at+4)
	}
	return names
}

// headMerges is what the git lines hold of the merges of one head: the base commits its reading
// holds a verdict of, by their names and sorted, and each line naming a merge of it past the cap.
// A line of any other input of the head the collection lacks fails the test.
func headMerges(t *testing.T, lines []raw.GitLine, head string, names map[string]string) ([]string, []raw.GitMissing) {
	t.Helper()
	var kept []string
	var cut []raw.GitMissing
	for _, line := range lines {
		switch {
		case line.Kind == raw.GitReadingLine && line.Head.SHA == head:
			for _, verdict := range line.Head.Verdicts {
				kept = append(kept, names[verdict.Base])
			}
		case line.Kind == raw.GitMissingLine && line.Missing.Head == head && line.Missing.Reason == raw.GitMergeCapped:
			cut = append(cut, line.Missing)
		case line.Kind == raw.GitMissingLine && line.Missing.Head == head:
			t.Errorf("the collection lacks %+v of the head %s", line.Missing, head)
		}
	}
	slices.Sort(kept)
	return kept, cut
}
