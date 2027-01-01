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

	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

func PrepareReviewObjects(ctx context.Context, run Runner, dir, base, head string, origin ReviewOrigin) error {
	store, err := openReviewPreparation(ctx, run, dir, base, head)
	if err != nil {
		return err
	}
	defer store.close()
	_, err = store.prepare(ctx, base, head, origin, true)
	return err
}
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
		name  string
		moved int
		fork  int
	}{
		{"control_41_no_hole", 41, 0},
		{"hole_41_forked_35", 41, 35},
		{"control_121_no_hole", 121, 0},
		{"hole_121_forked_81", 121, 81},
		{"hole_121_forked_101", 121, 101},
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

func TestReviewLaunchFetchesOnlyItsRecordedSnapshotsBeforeTheReaderRepairsHistory(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 20, 1)
	const reviewRef = "refs/heads/review-snapshots"
	common := addReviewOriginCommit(t, h, reviewRef, h.base, "fork", 30)
	baseParent := addReviewOriginCommit(t, h, "refs/heads/main", common, "base-parent", 31)
	base := addReviewOriginCommit(t, h, "refs/heads/main", baseParent, "new-base", 32)
	middle := addReviewOriginCommit(t, h, reviewRef, common, "middle", 33)
	head := addReviewOriginCommit(t, h, reviewRef, middle, "new-head", 34)
	if err := PrepareReviewSnapshots(t.Context(), h.run, h.ws.Dir, baseParent, middle, h.originRead()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{baseParent, middle} {
		h.fixture.Run(h.ws.Clone, h.git, "cat-file", "-e", id)
	}
	launch := &reviewCommandLog{Runner: h.run}
	if err := PrepareReviewSnapshots(t.Context(), launch, h.ws.Dir, base, head, h.originRead()); err != nil {
		t.Fatal(err)
	}
	for _, args := range launch.argv {
		if slices.Contains(args, "rev-list") && !slices.Contains(args, "--no-walk") ||
			slices.Contains(args, "fetch") && !slices.Contains(args, "--depth=1") {
			t.Fatalf("launch entered history: %v", args)
		}
	}
	for _, row := range []struct{ id, name string }{{base, "new-base"}, {head, "new-head"}} {
		if got := h.fixture.Run(h.ws.Clone, h.git, "show", row.id+":probe/"+row.name+".txt"); got != row.name {
			t.Fatalf("file at %s = %q, want %s", row.id, got, row.name)
		}
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", common); err == nil {
		t.Fatalf("launch fetched the deeper common ancestor %s", common)
	}

	read := &reviewCommandLog{Runner: h.run}
	listings := &reviewRangeListings{Runner: read}
	store, err := openReviewObjectStore(t.Context(), listings, h.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	diff, err := store.pullDiff(t.Context(), base, head, "", h.originRead())
	if err != nil || diff.From != common || !strings.Contains(string(diff.Patch), "+new-head") {
		t.Fatalf("diff after reader repair: %+v, %v, want the change from %s", diff, err, common)
	}
	repaired := false
	for _, args := range read.argv {
		if slices.Contains(args, "fetch") {
			repaired = repaired || slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "--depth=") })
		}
		if slices.Contains(args, "--ancestry-path") {
			t.Errorf("the reader ran a speculative listing after the launcher fetched shallow tips: %v", args)
		}
	}
	if !repaired {
		t.Fatal("the reader did not fetch the missing review history")
	}
	if len(listings.commits) != 1 {
		t.Fatalf("reader listed %d ranges, want exactly one after the shallow repair", len(listings.commits))
	}
	want := strings.Fields(h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-list", head, "^"+common))
	if len(want) != 2 {
		t.Fatalf("Git listed %v, want the two commits added to the reviewer side", want)
	}
	got := listings.commits[0]
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("reader listed %v, want Git's exact %d review commits %v", got, len(want), want)
	}
	for _, id := range want {
		if _, ok := store.commits[id]; !ok {
			t.Errorf("the read did not verify commit %s, which Git listed in the review range", id)
		}
	}
}

type reviewRangeListings struct {
	Runner
	commits [][]string
}

func (r *reviewRangeListings) Run(ctx context.Context, command Command) (Result, error) {
	result, err := r.Runner.Run(ctx, command)
	if slices.Contains(command.Argv, "--boundary") && !slices.Contains(command.Argv, "--ancestry-path") {
		entries := strings.Fields(string(result.stdoutBytes))
		commits := slices.DeleteFunc(entries, func(id string) bool {
			return strings.HasPrefix(id, "-") || strings.HasPrefix(id, "?")
		})
		r.commits = append(r.commits, commits)
	}
	return result, err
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

type reviewCutFetches struct {
	Runner
	cut     string
	cuts    int
	fetches int
}

func (r *reviewCutFetches) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "fetch") {
		r.fetches++
		if r.fetches <= r.cuts {
			command.Env = append(slices.Clone(command.Env), r.cut)
		}
	}
	return r.Runner.Run(ctx, command)
}

func prepareReviewSnapshotsOn(ctx context.Context, run Runner, clock Clock, log func(string), dir, base, head string, origin ReviewOrigin) error {
	store, err := openReviewPreparation(ctx, run, dir, base, head)
	if err != nil {
		return err
	}
	defer store.close()
	store.clock, store.log = clock, log
	_, err = store.prepare(ctx, base, head, origin, false)
	return err
}

func TestReviewPreparationRetriesAFetchGitCutShort(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 3, 1)
	run := &reviewCutFetches{Runner: h.run, cut: cutPackGitConfig(t), cuts: 1}
	clock := newTestClock()
	var logged []string

	err := prepareReviewSnapshotsOn(t.Context(), run, clock, func(line string) { logged = append(logged, line) }, h.ws.Dir, h.base, h.head, h.originRead())
	if err != nil {
		t.Fatalf("prepare after one fetch cut short: %v", err)
	}
	if run.fetches != 2 || !slices.Equal(clock.waits, fetchBackoff[:1]) {
		t.Fatalf("the preparation fetched %d times and waited %v, want 2 fetches and one wait of %s", run.fetches, clock.waits, fetchBackoff[0])
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "review fetch attempt 1 failed; retrying in 5s") || !strings.Contains(logged[0], "fatal: early EOF") {
		t.Fatalf("the preparation logged %q, want one retry of the review fetch that names git's early EOF", logged)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", h.head); err != nil {
		t.Fatalf("the shared clone lacks the head %s after the retried fetch: %v", h.head, err)
	}
}

func TestReviewPreparationFailsTheFetchOfAHeadOriginLacksAtOnce(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 3, 1)
	run := &reviewCutFetches{Runner: h.run}
	clock := newTestClock()
	var logged []string
	gone := strings.Repeat("cd", 20)

	err := prepareReviewSnapshotsOn(t.Context(), run, clock, func(line string) { logged = append(logged, line) }, h.ws.Dir, h.base, gone, h.originRead())
	if err == nil || !strings.Contains(err.Error(), gone) {
		t.Fatalf("prepare a head origin lacks = %v, want a failure naming %s", err, gone)
	}
	if run.fetches != 1 || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("the preparation fetched %d times, waited %v and logged %q; want one fetch, no wait, nothing logged", run.fetches, clock.waits, logged)
	}
}

func TestARefusedReviewFetchRetriesWithItsOriginalNegotiationTip(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 3, 1)
	run := &reviewCommandLog{Runner: h.run}
	ctx := t.Context()
	store, err := openReviewPreparation(ctx, run, h.ws.Dir, h.base, h.head)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	clock := newTestClock()
	var logged []string
	store.clock = clock
	store.log = func(line string) { logged = append(logged, line) }
	origin := ReviewOrigin{
		URL: "https://" + testport.Refused(t) + "/example/review.git",
		credential: func() (remote, error) {
			return remote{env: []string{"NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1"}}, nil
		},
	}

	_, err = store.prepare(ctx, h.base, h.head, origin, true)

	var fetches [][]string
	for _, argv := range run.argv {
		if slices.Contains(argv, "fetch") {
			fetches = append(fetches, argv)
		}
	}
	if len(fetches) != 5 {
		t.Fatalf("review preparation fetched %d times, want 5 attempts with the original tip and none without: %v", len(fetches), err)
	}
	for i, argv := range fetches {
		tipIndex := slices.IndexFunc(argv, func(arg string) bool { return strings.HasPrefix(arg, "--negotiation-tip=") })
		if !slices.Contains(argv, h.head) || tipIndex < 0 || argv[tipIndex] != "--negotiation-tip="+h.base {
			t.Errorf("fetch %d = %q, want head %s and original negotiation tip %s", i+1, argv, h.head, h.base)
		}
	}
	wantWaits := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}
	if !slices.Equal(clock.waits, wantWaits) {
		t.Errorf("review fetch waited %v, want %v", clock.waits, wantWaits)
	}
	if len(logged) != len(wantWaits) {
		t.Fatalf("review fetch logged %q, want 4 retry diagnostics", logged)
	}
	for i, line := range logged {
		want := fmt.Sprintf("review fetch attempt %d failed; retrying in %s: ", i+1, wantWaits[i])
		if !strings.HasPrefix(line, want) || !strings.Contains(line, "Failed to connect to") {
			t.Errorf("retry diagnostic %d = %q, want %q followed by Git's connection failure", i+1, line, want)
		}
	}
	const exhausted = "review fetch attempt 5 failed, and a review fetch is retried at most 4 times"
	if err == nil || !strings.Contains(err.Error(), "Failed to connect to") ||
		strings.Count(err.Error(), exhausted) != 1 || !strings.Contains(err.Error(), "--negotiation-tip="+h.base) {
		t.Errorf("review preparation returned %v, want the last refusal from the fetch with the original tip", err)
	}
}

func TestARejectedReviewNegotiationTipIsRetriedWithoutTheTip(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 3, 1)
	tip := "--negotiation-tip=" + h.base
	const rejection = "fatal: the offered object is not available for negotiation\n"
	run := &reviewCommandLog{Runner: answeringRunner{
		Runner: h.run,
		answer: func(command Command) (Result, bool) {
			if slices.Contains(command.Argv, "fetch") && slices.Contains(command.Argv, tip) {
				return Result{ExitCode: gitFatalExit, Stderr: rejection}, true
			}
			return Result{}, false
		},
	}}
	ctx := t.Context()
	store, err := openReviewPreparation(ctx, run, h.ws.Dir, h.base, h.head)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	clock := newTestClock()
	var logged []string
	store.clock = clock
	store.log = func(line string) { logged = append(logged, line) }

	if _, err := store.prepare(ctx, h.base, h.head, h.originRead(), true); err != nil {
		t.Fatalf("prepare after a rejected tip: %v", err)
	}
	var fetches [][]string
	for _, argv := range run.argv {
		if slices.Contains(argv, "fetch") {
			fetches = append(fetches, argv)
		}
	}
	if len(fetches) != 2 || !slices.Contains(fetches[0], h.head) || !slices.Contains(fetches[0], tip) ||
		!slices.Contains(fetches[1], h.head) || !slices.Contains(fetches[1], "fetch.negotiationAlgorithm=noop") ||
		slices.ContainsFunc(fetches[1], func(arg string) bool { return strings.HasPrefix(arg, "--negotiation-tip=") }) {
		t.Fatalf("fetches = %q, want one fetch of %s with tip %s and one without a tip", fetches, h.head, h.base)
	}
	if len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("nontransport rejection waited %v and logged %q, want immediate tipless fetch", clock.waits, logged)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", h.head); err != nil {
		t.Fatalf("tipless fetch left no head %s: %v", h.head, err)
	}
}
