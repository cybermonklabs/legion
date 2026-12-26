package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func reviewStoredObjectCount(t *testing.T, h reviewHistoryFixture) int {
	t.Helper()
	total := 0
	for _, line := range strings.Split(h.fixture.Out(h.ws.Clone, h.git, "count-objects", "-v"), "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok || (key != "count" && key != "in-pack") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			t.Fatalf("count-objects line %q: %v", line, err)
		}
		total += n
	}
	return total
}

func addReviewOriginCommit(t *testing.T, h reviewHistoryFixture, ref, parent, name string, when int) string {
	t.Helper()
	var stream strings.Builder
	reviewImportCommit(&stream, ref, 0, parent, when, name, "probe/"+name+".txt", name+"\n")
	h.importStream(t, stream.String())
	return h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", ref)
}

func TestReviewFetchDoesNotResendSharedHistoryForDivergentTips(t *testing.T) {
	t.Parallel()
	const commits, dirs = 400, 4
	for _, tc := range []struct {
		name string
		pick func(t *testing.T, h reviewHistoryFixture) (base, head string)
	}{
		{"control_missing_head_child_of_held_base", func(t *testing.T, h reviewHistoryFixture) (string, string) {
			return h.base, h.head
		}},
		{"missing_base_held_head_on_clone_tip", func(t *testing.T, h reviewHistoryFixture) (string, string) {
			next := addReviewOriginCommit(t, h, "refs/heads/next", h.tip, "next", commits+5)
			return next, h.base
		}},
		{"missing_head_forked_from_older_main", func(t *testing.T, h reviewHistoryFixture) (string, string) {
			fork := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", h.tip+"~50")
			head := addReviewOriginCommit(t, h, "refs/heads/older-fork", fork, "older", commits+6)
			return h.base, head
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newReviewHistoryFixture(t, commits, dirs)
			base, head := tc.pick(t, h)
			before := reviewStoredObjectCount(t, h)
			run := &reviewCommandLog{Runner: h.run}
			err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, base, head, h.originRead())
			received := reviewStoredObjectCount(t, h) - before
			var fetches [][]string
			for _, argv := range run.argv {
				if slices.Contains(argv, "fetch") {
					fetches = append(fetches, argv[len(argv)-4:])
				}
			}
			history := commits * (dirs + 2)
			t.Logf("%s: received %d objects; fetches: %q", tc.name, received, fetches)
			if err != nil {
				t.Fatal(err)
			}
			if received <= 0 || received >= history/4 {
				t.Errorf("preparation received %d objects, want some and fewer than a quarter of the %d in history", received, history)
			}
		})
	}
}

func TestReviewPreparationRepairsMissingAncestryInABatchAfterTipTimeout(t *testing.T) {
	t.Parallel()
	const commits, dirs = 400, 4
	for _, generations := range []int{1, 12} {
		t.Run(fmt.Sprint("generations_", generations), func(t *testing.T) {
			t.Parallel()
			h := newReviewHistoryFixture(t, commits, dirs)
			parent := h.tip
			for i := range generations {
				parent = addReviewOriginCommit(t, h, "refs/heads/next", parent, fmt.Sprintf("next%d", i), commits+5+i)
			}
			base, head := parent, h.base
			run := &reviewSlowTip{Runner: h.run, tip: head}
			err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, base, head, h.originRead())
			fetches := len(run.fetches)
			t.Logf("%d missing generations: %d fetches, %d timed-out negotiation checks", generations, fetches, run.hits)
			if err != nil {
				t.Fatal(err)
			}
			if run.hits != 1 || fetches == 0 || fetches > 2 {
				t.Errorf("preparation ran %d fetches for a base %d commits past the clone, want one timed-out probe and no more than two fetches", fetches, generations)
			}
		})
	}
}

func TestReviewPreparationChecksTheRepairTipOnlyOnceAcrossDepthIncreases(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 50, 1)
	base := h.tip
	for i := range 33 {
		base = addReviewOriginCommit(t, h, "refs/heads/next", base, fmt.Sprintf("next%d", i), 60+i)
	}
	cloneTip := &reviewSlowTip{Runner: h.run, tip: h.tip}
	heldTip := &reviewSlowTip{Runner: cloneTip, tip: h.base}
	if err := PrepareReviewObjects(t.Context(), heldTip, h.ws.Dir, base, h.base, h.originRead()); err != nil {
		t.Fatal(err)
	}
	if len(heldTip.fetches) < 3 || heldTip.hits != 1 || cloneTip.hits != 1 {
		t.Fatalf("%d fetches and %d held-tip and %d clone-tip timeouts; want multiple repairs and one timeout for each tip",
			len(heldTip.fetches), heldTip.hits, cloneTip.hits)
	}
}

func TestReviewPreparationIgnoresCommitDateWhenFindingAnAdjacentBase(t *testing.T) {
	t.Parallel()
	const commits = 400
	h := newReviewHistoryFixture(t, commits, 1)
	head := addReviewOriginCommit(t, h, "refs/heads/old-date", h.base, "old-date", -1)
	h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", head)

	gitDir := filepath.Join(h.ws.Clone, ".git")
	pack := filepath.Join(gitDir, "objects", "pack")
	control := filepath.Join(t.TempDir(), "date-order")
	ids := h.fixture.With("GIT_TRACE_PACK_ACCESS="+control).Run(h.ws.Clone, h.git, "--git-dir="+gitDir,
		"-c", "core.commitGraph=false", "rev-list", "--max-count=16", h.base, head, "--")
	if slices.Contains(strings.Fields(ids), head) || packReads(t, control, pack) == 0 {
		t.Fatalf("control did not omit the older-dated head on a packed history: %q", ids)
	}

	run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}
	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.base, head, ReviewOrigin{}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	for i := range run.argv {
		reads += packReads(t, run.trace(i), pack)
	}
	if reads >= commits/4 {
		t.Errorf("prepare read %d packed objects for adjacent commits, want fewer than %d", reads, commits/4)
	}
}

func TestReviewFetchDoesNotReadOldHistoryForABackdatedMissingBase(t *testing.T) {
	t.Parallel()
	const commits = 400
	for _, tc := range []struct {
		name string
		date int
	}{
		{"ordinary_date", commits + 2},
		{"backdated", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newReviewHistoryFixture(t, commits, 1)
			missing := addReviewOriginCommit(t, h, "refs/heads/divergent-base", h.tip, "divergent-base", tc.date)
			gitDir := filepath.Join(h.ws.Clone, ".git")
			pack := filepath.Join(gitDir, "objects", "pack")
			control := filepath.Join(t.TempDir(), "whole-history")
			h.fixture.With("GIT_TRACE_PACK_ACCESS="+control).Run(h.ws.Clone, h.git, "--git-dir="+gitDir,
				"-c", "core.commitGraph=false", "rev-list", "--objects", "--quiet", h.tip, "--")
			if reads := packReads(t, control, pack); reads < commits {
				t.Fatalf("full-history control read %d pack entries, want at least %d", reads, commits)
			}
			run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}
			if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, missing, h.base, h.originRead()); err != nil {
				t.Fatal(err)
			}
			reads, fetches := 0, 0
			for i, argv := range run.argv {
				if slices.Contains(argv, "fetch") {
					reads += packReads(t, run.trace(i), pack)
					fetches++
				}
			}
			t.Logf("%d fetches read %d old pack entries", fetches, reads)
			if fetches != 1 || reads >= commits/4 {
				t.Errorf("want one fetch reading fewer than %d old pack entries", commits/4)
			}
		})
	}
}

func TestReviewPreparationStopsAtAnAsymmetricMergeBase(t *testing.T) {
	t.Parallel()
	const commits = 400
	for _, tc := range []struct {
		name  string
		fork  bool
		depth int
	}{
		{"adjacent", false, 1},
		{"two_commits_past_base", false, 2},
		{"older_fork", true, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newReviewHistoryFixture(t, commits, 1)
			from := h.base
			if tc.fork {
				from = h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", h.tip+"~20")
			}
			head := from
			for i := range tc.depth {
				head = addReviewOriginCommit(t, h, "refs/heads/asymmetric", head, fmt.Sprintf("change%d", i), commits+10+i)
			}
			h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", head)
			gitDir := filepath.Join(h.ws.Clone, ".git")
			pack := filepath.Join(gitDir, "objects", "pack")
			control := filepath.Join(t.TempDir(), "full-history")
			h.fixture.With("GIT_TRACE_PACK_ACCESS="+control).Run(h.ws.Clone, h.git, "--git-dir="+gitDir,
				"-c", "core.commitGraph=false", "rev-list", "--topo-order", "--max-count=2", h.base, head, "--")
			if reads := packReads(t, control, pack); reads < commits {
				t.Fatalf("full-history control read %d pack entries, want at least %d", reads, commits)
			}
			run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}
			if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.base, head, ReviewOrigin{}); err != nil {
				t.Fatal(err)
			}
			reads := 0
			for i := range run.argv {
				reads += packReads(t, run.trace(i), pack)
			}
			t.Logf("%s: preparation read %d old pack entries", tc.name, reads)
			if reads >= commits/2 {
				t.Errorf("read %d old pack entries, want fewer than %d", reads, commits/2)
			}
		})
	}
}

func TestReviewPreparationStopsAtASideMergeAbovePackedHistory(t *testing.T) {
	t.Parallel()
	const commits = 400
	h := newReviewHistoryFixture(t, commits, 1)
	o := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", h.tip+"~50")
	d := addReviewOriginCommit(t, h, "refs/heads/side-d", o, "d", commits+10)
	c := addReviewOriginCommit(t, h, "refs/heads/side-c", d, "c", commits+11)
	s := addReviewOriginCommit(t, h, "refs/heads/side-s", o, "s", commits+12)
	tree := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", c+"^{tree}")
	base := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin,
		"-c", "user.name=Fixture", "-c", "user.email=fixture@example.com",
		"commit-tree", tree, "-m", "base", "-p", c, "-p", s)
	h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "update-ref", "refs/heads/side-base", base)
	head := addReviewOriginCommit(t, h, "refs/heads/side-head", c, "head", commits+13)
	h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", base, head)
	gitDir := filepath.Join(h.ws.Clone, ".git")
	pack := filepath.Join(gitDir, "objects", "pack")
	control := filepath.Join(t.TempDir(), "full-history")
	h.fixture.With("GIT_TRACE_PACK_ACCESS="+control).Run(h.ws.Clone, h.git, "--git-dir="+gitDir,
		"-c", "core.commitGraph=false", "rev-list", "--quiet", "--objects", h.tip, "--")
	if reads := packReads(t, control, pack); reads < commits {
		t.Fatalf("full-history control read %d pack entries, want at least %d", reads, commits)
	}
	run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}
	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, base, head, ReviewOrigin{}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	for i := range run.argv {
		reads += packReads(t, run.trace(i), pack)
	}
	t.Logf("side_merge: preparation read %d old pack entries", reads)
	if reads >= commits/2 {
		t.Errorf("read %d old pack entries, want fewer than %d", reads, commits/2)
	}
}

func addReviewOriginMerge(t *testing.T, h reviewHistoryFixture, ref, from, merge, name string, when int) string {
	t.Helper()
	var s strings.Builder
	fmt.Fprintf(&s, "commit %s\ncommitter Fixture <fixture@example.com> %d +0000\ndata %d\n%s\nfrom %s\nmerge %s\n", ref, 1_700_000_000+when, len(name), name, from, merge)
	fmt.Fprintf(&s, "M 100644 inline probe/%s.txt\ndata %d\n%s\n", name, len(name)+1, name+"\n")
	h.importStream(t, s.String())
	return h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", ref)
}

func TestReviewPreparationRepairsHolesLeftByAnEarlierDepthLimitedFetch(t *testing.T) {
	t.Parallel()
	const commits = 2000
	for _, tc := range []struct {
		name      string
		moved     int
		fork      int
		headChild bool
	}{
		{"control_41_no_hole", 41, 0, false},
		{"hole_41_forked_35", 41, 35, false},
		{"control_121_no_hole", 121, 0, false},
		{"hole_121_forked_81", 121, 81, false},
		{"hole_121_forked_81_head_child", 121, 81, true},
		{"hole_121_forked_101", 121, 101, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newReviewHistoryFixture(t, commits, 1)
			pack := filepath.Join(h.ws.Clone, ".git", "objects", "pack")
			var main strings.Builder
			for i := range tc.moved {
				parent := ""
				if i == 0 {
					parent = h.base
				}
				name := fmt.Sprintf("n%d", i+1)
				reviewImportCommit(&main, "refs/heads/main", 0, parent, commits+10+i, name, "probe/"+name+".txt", name+"\n")
			}
			h.importStream(t, main.String())
			tipNew := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", "refs/heads/main")
			if tc.fork != 0 {
				from := fmt.Sprintf("refs/heads/main~%d", tc.moved-tc.fork)
				fork := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", from)
				head1 := addReviewOriginCommit(t, h, "refs/heads/review-1", fork, "review1", commits+200)
				if err := PrepareReviewObjects(t.Context(), h.run, h.ws.Dir, tipNew, head1, h.originRead()); err != nil {
					t.Fatalf("review 1: %v", err)
				}
			} else {
				h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", tipNew)
			}
			fork := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", h.tip+"~50")
			side := fork
			for i := range 3 {
				side = addReviewOriginCommit(t, h, "refs/heads/side", side, fmt.Sprintf("side%d", i), commits+210+i)
			}
			head := addReviewOriginMerge(t, h, "refs/heads/review-2", side, tipNew, "head-merge", commits+220)
			base := addReviewOriginCommit(t, h, "refs/heads/main", tipNew, "next", commits+221)
			if tc.headChild {
				child := addReviewOriginCommit(t, h, "refs/heads/review-2", head, "head-child", commits+222)
				checkReviewRangeAfterShallowRepair(t, h, base, child, head)
				return
			}
			run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}
			err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, base, head, h.originRead())
			reads := 0
			for i := range run.argv {
				reads += packReads(t, run.trace(i), pack)
			}
			t.Logf("%s: err=%v pack_reads=%d", tc.name, err, reads)
			if err != nil {
				t.Fatal(err)
			}
			if reads >= commits/2 {
				t.Errorf("review 2 read %d packed objects, want fewer than %d", reads, commits/2)
			}
		})
	}
}

type reviewCommitListings struct {
	Runner
	outputs []string
}

func (r *reviewCommitListings) Run(ctx context.Context, command Command) (Result, error) {
	result, err := r.Runner.Run(ctx, command)
	if slices.Contains(command.Argv, "rev-list") && !slices.Contains(command.Argv, "--no-walk") {
		output := result.Stdout
		if command.stdoutLimit != 0 {
			output = string(result.stdoutBytes)
		}
		r.outputs = append(r.outputs, output)
	}
	return result, err
}

func checkReviewRangeAfterShallowRepair(t *testing.T, h reviewHistoryFixture, base, head, merge string) {
	t.Helper()
	trace := &reviewCommandLog{Runner: h.run}
	listed := &reviewCommitListings{Runner: trace}
	store, err := openReviewObjectStore(t.Context(), listed, h.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	if err := store.prepare(t.Context(), base, head, h.originRead()); err != nil {
		t.Fatal(err)
	}

	var shallowFetch, repairedMerge bool
	for _, args := range trace.argv {
		if slices.Contains(args, "fetch") && slices.ContainsFunc(args, func(arg string) bool {
			return strings.HasPrefix(arg, "--depth=")
		}) {
			shallowFetch = true
			repairedMerge = repairedMerge || slices.Contains(args, merge)
		}
		if shallowFetch && slices.Contains(args, "--ancestry-path") {
			t.Errorf("speculative ancestry listing ran after a shallow fetch: %v", args)
		}
	}
	if !repairedMerge {
		t.Fatalf("preparation did not repair missing review merge %s with a shallow fetch", merge)
	}

	gitDir := "--git-dir=" + h.origin
	bases := strings.Fields(h.fixture.Run(h.origin, h.git, gitDir, "merge-base", "--all", base, head))
	if len(bases) == 0 {
		t.Fatal("Git found no merge bases for the fixture")
	}
	revisions := []string{head}
	for _, id := range bases {
		revisions = append(revisions, "^"+id)
	}
	revisions = append(revisions, "--")
	countArgs := append([]string{h.git, gitDir, "rev-list", "--count"}, revisions...)
	wantCount, err := strconv.Atoi(h.fixture.Run(h.origin, countArgs...))
	if err != nil || wantCount <= 0 {
		t.Fatalf("Git review range count = %d, %v; want a nonempty range", wantCount, err)
	}
	listArgs := append([]string{h.git, gitDir, "rev-list"}, revisions...)
	want := strings.Fields(h.fixture.Run(h.origin, listArgs...))
	if len(want) != wantCount {
		t.Fatalf("Git listed %d commits in the fixture, count was %d", len(want), wantCount)
	}
	if len(listed.outputs) != 1 {
		t.Fatalf("preparation made %d commit listings, want exactly one for the review range", len(listed.outputs))
	}
	got := slices.DeleteFunc(strings.Fields(listed.outputs[0]), func(id string) bool {
		return strings.HasPrefix(id, "-") || strings.HasPrefix(id, "?")
	})
	if len(got) != wantCount || !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("preparation listed %v, want Git's %d review commits %v", got, wantCount, want)
	}
	for _, id := range want {
		if _, verified := store.commits[id]; !verified {
			t.Errorf("preparation did not verify review commit %s", id)
		}
	}
	t.Logf("Git's review range contains %d commits, and preparation listed %d", wantCount, len(got))
}

type reviewSlowSnapshot struct {
	Runner
	tip     string
	short   int
	budgets []time.Duration
}

func (r *reviewSlowSnapshot) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "--no-walk") && slices.Contains(command.Argv, r.tip) {
		r.budgets = append(r.budgets, command.Timeout)
		if command.Timeout <= r.Runner.Timeout() {
			r.short++
			return Result{TimedOut: true, ExitCode: -1}, nil
		}
	}
	return r.Runner.Run(ctx, command)
}

func TestReviewPreparationAllowsALargerBudgetForFinalSnapshotVerification(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 5, 1)
	run := &reviewSlowSnapshot{Runner: h.run, tip: h.base}
	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.head, h.base, h.originRead()); err != nil {
		t.Fatalf("prepare with a consistently slow snapshot = %v (verification budgets %v)", err, run.budgets)
	}
	if run.short != 1 || len(run.budgets) < 2 {
		t.Fatalf("snapshot check budgets = %v (%d timed out), want a timed-out negotiation check and successful verification", run.budgets, run.short)
	}
}
