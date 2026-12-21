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

// deepProbeObjects is the number of objects in the shared clone's store, loose and packed, with an
// object two packs hold counted twice (count-objects -v: count + in-pack).
func deepProbeObjects(t *testing.T, h reviewHistoryFixture) int {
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

// deepProbeCommit adds to origin a commit on ref whose parent is parent, writing one new file.
func deepProbeCommit(t *testing.T, h reviewHistoryFixture, ref, parent, name string, when int) string {
	t.Helper()
	var stream strings.Builder
	reviewImportCommit(&stream, ref, 0, parent, when, name, "probe/"+name+".txt", name+"\n")
	h.importStream(t, stream.String())
	return h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", ref)
}

// One fetch of the missing endpoint receives the commits the clone lacks, not the history the
// clone already holds, whichever of the endpoints is missing and whatever the held one's place.
func TestDeepProbeNegotiatedFetchReceivesOnlyTheMissingCommits(t *testing.T) {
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
			next := deepProbeCommit(t, h, "refs/heads/next", h.tip, "next", commits+5)
			return next, h.base
		}},
		{"missing_head_forked_from_older_main", func(t *testing.T, h reviewHistoryFixture) (string, string) {
			fork := h.fixture.Run(h.origin, h.git, "--git-dir="+h.origin, "rev-parse", h.tip+"~50")
			head := deepProbeCommit(t, h, "refs/heads/older-fork", fork, "older", commits+6)
			return h.base, head
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newReviewHistoryFixture(t, commits, dirs)
			base, head := tc.pick(t, h)
			before := deepProbeObjects(t, h)
			run := &reviewCommandLog{Runner: h.run}
			err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, base, head, h.originRead())
			received := deepProbeObjects(t, h) - before
			var fetches [][]string
			for _, argv := range run.argv {
				if slices.Contains(argv, "fetch") {
					fetches = append(fetches, argv[len(argv)-4:])
				}
			}
			history := commits * (dirs + 2)
			t.Logf("PROBE %s: err=%v received=%d history>=%d fetches=%q", tc.name, err, received, history, fetches)
			if err != nil {
				t.Fatal(err)
			}
			if received >= history/4 {
				t.Errorf("preparation received %d objects, want under a quarter of the %d the clone's history holds", received, history)
			}
		})
	}
}

type deepProbeSlowTip struct {
	Runner
	tip  string
	hits int
}

func (r *deepProbeSlowTip) Run(ctx context.Context, command Command) (Result, error) {
	args := command.Argv
	if len(args) >= 3 && slices.Contains(args, "rev-list") && slices.Equal(args[len(args)-3:], []string{"--no-walk", r.tip, "--"}) {
		r.hits++
		return Result{TimedOut: true, ExitCode: -1}, nil
	}
	return r.Runner.Run(ctx, command)
}

// After the held endpoint's check times out, the missing base is fetched at depth one. Its
// parents the clone lacks must not cost a fetch each.
func TestDeepProbeTimedOutHeldTipFetchesTheBasesAncestryOnce(t *testing.T) {
	t.Parallel()
	const commits, dirs = 400, 4
	for _, generations := range []int{1, 12} {
		t.Run(fmt.Sprint("generations_", generations), func(t *testing.T) {
			t.Parallel()
			h := newReviewHistoryFixture(t, commits, dirs)
			parent := h.tip
			for i := range generations {
				parent = deepProbeCommit(t, h, "refs/heads/next", parent, fmt.Sprintf("next%d", i), commits+5+i)
			}
			base, head := parent, h.base
			log := &reviewCommandLog{Runner: h.run}
			run := &deepProbeSlowTip{Runner: log, tip: head}
			before := deepProbeObjects(t, h)
			err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, base, head, h.originRead())
			received := deepProbeObjects(t, h) - before
			fetches, listings, asked := 0, 0, 0
			for _, argv := range log.argv {
				if slices.Contains(argv, "fetch") {
					fetches++
				}
				if slices.Contains(argv, "rev-list") && (slices.Contains(argv, "--missing=print") || slices.Contains(argv, "--topo-order")) {
					listings++
					for _, arg := range argv {
						if n, ok := strings.CutPrefix(arg, "--max-count="); ok {
							v, _ := strconv.Atoi(n)
							asked += v
						}
					}
				}
			}
			t.Logf("PROBE generations=%d: err=%v timed_out_probes=%d fetches=%d ancestry_listings=%d max_count_sum=%d received=%d",
				generations, err, run.hits, fetches, listings, asked, received)
			if err != nil {
				t.Fatal(err)
			}
			if fetches > 2 {
				t.Errorf("preparation ran %d fetches for a base %d commits past the clone, want at most 2", fetches, generations)
			}
		})
	}
}

func TestReviewPreparationIgnoresCommitDateWhenFindingAnAdjacentBase(t *testing.T) {
	t.Parallel()
	const commits = 400
	h := newReviewHistoryFixture(t, commits, 1)
	head := deepProbeCommit(t, h, "refs/heads/old-date", h.base, "old-date", -1)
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
