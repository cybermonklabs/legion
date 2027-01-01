package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func sharedText(third string) string { return "s1\ns2\n" + third + "\ns4\ns5\n" }

type factsHistory struct {
	*factsFixture
	c0, b1, b2, p1, m1, p2, p3, m3 string
}

func buildFactsHistory(t *testing.T) *factsHistory {
	t.Helper()
	return newFactsFixture(t).history()
}

func (x *factsFixture) history() *factsHistory {
	x.t.Helper()
	h := &factsHistory{factsFixture: x}
	r := h.remote
	h.c0 = r.commit(factsAt(-20), "base", map[string]string{"base.txt": lines("base", 1, 3), "shared.txt": sharedText("s3")})
	h.b1 = r.commit(factsAt(1), "Add b1 (#10)", map[string]string{"b1.txt": "b1\n"})
	h.b2 = r.commit(factsAt(2), "Merge pull request #11 from example/b2", map[string]string{"shared.txt": sharedText("base-2")})
	r.push(h.b2)
	h.p1 = r.commitOn(h.c0, factsAt(0.5), "first", map[string]string{"f1.txt": lines("f1", 1, 3)})
	h.m1 = r.forwardMerge(factsAt(1.5), h.p1, h.b1)
	h.p2 = r.commitOn(h.c0, factsAt(0.6), "second", map[string]string{"shared.txt": sharedText("pr-2")})
	h.p3 = r.commitOn(h.c0, factsAt(0.7), "third", map[string]string{"shared.txt": sharedText("pr-3")})
	h.m3 = r.forwardMerge(factsAt(2.5), h.p3, h.b2)
	for number, head := range map[int]string{1: h.m1, 2: h.p2, 3: h.m3} {
		r.pull(number, head)
		h.github.addPull(number, factsAt(0.4+float64(number)/10), "open")
	}
	return h
}

func (r *survivalRemote) empty(format string) {
	r.t.Helper()
	for _, dir := range []string{r.bare, r.work} {
		if err := os.RemoveAll(dir); err != nil {
			r.t.Fatal(err)
		}
	}
	root := filepath.Dir(r.work)
	r.git(root, nil, "init", "-q", "--bare", "--initial-branch=main", "--object-format="+format, r.bare)
	r.git(root, nil, "init", "-q", "--initial-branch=main", "--object-format="+format, r.work)
}

func (x *factsFixture) keptClone() string {
	return filepath.Join(x.workDir, "git-facts", filepath.FromSlash(survivalRepo)+".git")
}

func TestGitFactsBackfillReadsEachPullRequestsMergesAndConflicts(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	if h.remote.handMergeTree(h.p1, h.b1) || !h.remote.handMergeTree(h.p3, h.b2) {
		t.Fatal("control: a hand merge-tree of #1's merge parents conflicts, or of #3's does not")
	}
	if !h.remote.handMergeTree(h.b2, h.p2) || h.remote.handMergeTree(h.b2, h.m1) || h.remote.handMergeTree(h.b2, h.m3) {
		t.Fatal("control: a hand merge-tree against the tip does not conflict for #2 alone")
	}
	stamp := h.run(3)
	s := h.store

	if want := []gitRunRow{{Repo: survivalRepo, RunAt: stamp, Tip: h.b2, OK: 1, BackfillFrom: gitBackfillSince.Format(millisLayout)}}; !reflect.DeepEqual(s.runs, want) {
		t.Errorf("git_runs = %+v, want %+v", s.runs, want)
	}
	wantRuns := map[uint64]gitPRRunRow{
		1: {Repo: survivalRepo, PR: 1, RunAt: stamp, HeadSHA: h.m1, State: "open", StateAt: stamp},
		2: {Repo: survivalRepo, PR: 2, RunAt: stamp, HeadSHA: h.p2, State: "open", StateAt: stamp},
		3: {Repo: survivalRepo, PR: 3, RunAt: stamp, HeadSHA: h.m3, State: "open", StateAt: stamp},
	}
	if got := s.runsAt(stamp); !reflect.DeepEqual(got, wantRuns) {
		t.Errorf("git_pr_runs = %+v, want %+v", got, wantRuns)
	}
	wantMerges := []gitMergeRow{
		{Repo: survivalRepo, PR: 1, SHA: h.m1, RunAt: stamp, HeadSHA: h.m1, CommittedAt: factsAt(1.5).Format(millisLayout),
			SecondParent: h.b1, SecondParentOnBase: 1, Conflicted: 0, ConflictFiles: []string{}},
		{Repo: survivalRepo, PR: 3, SHA: h.m3, RunAt: stamp, HeadSHA: h.m3, CommittedAt: factsAt(2.5).Format(millisLayout),
			SecondParent: h.b2, SecondParentOnBase: 1, Conflicted: 1, ConflictFiles: []string{"shared.txt"}},
	}
	if !reflect.DeepEqual(s.mergeRows, wantMerges) {
		t.Errorf("git_merges = %+v, want %+v", s.mergeRows, wantMerges)
	}
	wantConflicts := map[uint64]gitConflictRow{
		1: {RunAt: stamp, Repo: survivalRepo, PR: 1, HeadSHA: h.m1, BaseTip: h.b2, Files: []string{}},
		2: {RunAt: stamp, Repo: survivalRepo, PR: 2, HeadSHA: h.p2, BaseTip: h.b2, Conflicted: 1, Files: []string{"shared.txt"}},
		3: {RunAt: stamp, Repo: survivalRepo, PR: 3, HeadSHA: h.m3, BaseTip: h.b2, Files: []string{}},
	}
	if got := s.conflictsAt(stamp); !reflect.DeepEqual(got, wantConflicts) {
		t.Errorf("git_conflicts = %+v, want %+v", got, wantConflicts)
	}
	wantBase := []gitBaseCommitRow{
		{Repo: survivalRepo, SHA: h.b2, CommittedAt: factsAt(2).Format(millisLayout), PR: 11, Files: []string{"shared.txt"}, RunAt: stamp},
		{Repo: survivalRepo, SHA: h.b1, CommittedAt: factsAt(1).Format(millisLayout), PR: 10, Files: []string{"b1.txt"}, RunAt: stamp},
	}
	if !reflect.DeepEqual(s.baseRows, wantBase) {
		t.Errorf("git_base_commits = %+v, want %+v", s.baseRows, wantBase)
	}
	if !slices.Equal(s.sent, []string{"git_base_commits", "git_merges", "git_conflicts", "git_pr_runs", "git_runs"}) {
		t.Errorf("inserts = %v, want base commits, merges, conflicts, then pull request runs, and the run last", s.sent)
	}
}

func TestGitFactsRunsAfterTheBackfillAskGitHubNothing(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.run(3)
	asked := h.github.count()
	if h.github.requested("list all") != 1 || h.github.requested("list open") != 1 || h.github.requested("reviews ") != 3 {
		t.Fatalf("control: the backfill read %v from GitHub, want both lists and each pull request's reviews", h.github.requests)
	}
	for _, day := range []float64{4, 5} {
		stamp := h.run(day)
		if h.github.count() != asked {
			t.Fatalf("the run at day %v read %v from GitHub, want nothing after the backfill", day, h.github.requests[asked:])
		}
		if got := slices.Sorted(maps.Keys(h.store.conflictsAt(stamp))); !slices.Equal(got, []uint64{1, 2, 3}) {
			t.Fatalf("git_conflicts of the run at day %v = %v, want #1, #2 and #3", day, got)
		}
	}
	items, _ := h.store.pullItems(context.Background(), survivalRepo)
	if got := runList(items, nil, nil); len(got) != 0 {
		t.Fatalf("control: a list from the stored items alone = %+v, want none", got)
	}
}

func TestGitFactsReadsAForwardMergePushedAfterTheLastRunOfAPullRequestThatLanded(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.run(3)
	r := h.remote
	b3 := r.commitOn(h.b2, factsAt(3.1), "Add b3 (#12)", map[string]string{"b3.txt": "b3\n"})
	r.push(b3)
	m1b := r.forwardMerge(factsAt(3.2), h.m1, b3)
	r.pull(1, m1b)
	landed := r.merge(factsAt(3.5), b3, m1b)
	r.push(landed)
	h.store.items = append(h.store.items, prItem(1, "merged", factsAt(3.5)))
	base := r.git(r.work, nil, "merge-base", m1b, landed)
	if got := r.git(r.work, nil, "log", "--first-parent", "--merges", "--format=%H", m1b, "^"+base); got != "" {
		t.Fatalf("control: the chain cut at the merge base with the new tip holds %q, want none", got)
	}

	stamp := h.run(4)
	if got := h.store.runsAt(stamp)[1]; got.State != "merged" || got.HeadSHA != m1b {
		t.Fatalf("#1's git_pr_runs row = %+v, want merged at head %s", got, m1b)
	}
	if got, want := h.store.mergesCurrent(survivalRepo, 1), slices.Sorted(slices.Values([]string{h.m1, m1b})); !slices.Equal(got, want) {
		t.Fatalf("#1's current merges = %v, want both forward merges %v", got, want)
	}
	if got := h.store.mergesFinal(survivalRepo, 1)[m1b]; got.SecondParent != b3 || got.SecondParentOnBase != 1 || got.RunAt != stamp {
		t.Fatalf("#1's merge of b3 = %+v, want second parent %s on the base, found at %s", got, b3, stamp)
	}
}

func TestGitFactsReadsAStackedPullRequestThatLandsThroughAnother(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	r := h.remote
	p4 := r.commitOn(h.m1, factsAt(2.6), "fourth", map[string]string{"f4.txt": "f4\n"})
	m4 := r.forwardMerge(factsAt(2.7), p4, h.b2)
	r.pull(4, m4)
	h.github.addPull(4, factsAt(2.6), "open")
	h.run(3)
	m1c := r.merge(factsAt(3.2), h.m1, m4)
	r.pull(1, m1c)
	landed := r.merge(factsAt(3.5), h.b2, m1c)
	r.push(landed)
	h.store.items = append(h.store.items, prItem(1, "merged", factsAt(3.5)), prItem(4, "merged", factsAt(3.5)))
	base := r.git(r.work, nil, "merge-base", m4, landed)
	if got := r.git(r.work, nil, "log", "--first-parent", "--merges", "--format=%H", m4, "^"+base); got != "" {
		t.Fatalf("control: the chain cut at the merge base with the new tip holds %q, want none", got)
	}

	stamp := h.run(4)
	if got := h.store.runsAt(stamp)[4]; got.State != "merged" || got.HeadSHA != m4 {
		t.Fatalf("#4's git_pr_runs row = %+v, want merged at head %s", got, m4)
	}
	if got, want := h.store.mergesCurrent(survivalRepo, 4), slices.Sorted(slices.Values([]string{m4, h.m1})); !slices.Equal(got, want) {
		t.Fatalf("#4's current merges = %v, want %v", got, want)
	}
	if got, want := h.store.mergesCurrent(survivalRepo, 1), slices.Sorted(slices.Values([]string{m1c, h.m1})); !slices.Equal(got, want) {
		t.Fatalf("#1's current merges = %v, want %v", got, want)
	}
}

func TestGitFactsReadsAClosedPullRequestOnceMoreAndThenNoMore(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	first := h.run(3)
	h.store.items = append(h.store.items, prItem(2, "closed", factsAt(3.2)))

	h.store.refuse = "git_pr_runs"
	var unconfirmed *unconfirmedInsert
	if err := h.job(factsAt(3.5)).run(context.Background()); !errors.As(err, &unconfirmed) {
		t.Fatalf("the run whose git_pr_runs insert failed = %v, want it stopped at an unconfirmed insert", err)
	}
	stopped := factsStamp(3.5)
	if h.store.runsAt(stopped)[2].PR != 0 || len(h.store.runsAt(stopped)) != 0 || slices.Contains(h.store.sent[len(h.store.sent)-1:], "git_runs") {
		t.Fatalf("the stopped run wrote git_pr_runs rows %+v or a git_runs row", h.store.runsAt(stopped))
	}
	for _, pr := range []uint64{1, 3} {
		if got := h.store.mergesCurrent(survivalRepo, pr); len(got) != 1 {
			t.Fatalf("after the stopped run #%d's current merges = %v, want the last completed run's one", pr, got)
		}
		last := h.store.newestRuns(survivalRepo)[pr].RunAt
		if last != first || slices.ContainsFunc(slices.Collect(maps.Values(h.store.mergesFinal(survivalRepo, pr))), func(m gitMergeRow) bool { return m.RunAt == last }) {
			t.Fatalf("control: #%d's merges of its newest completed run %s still read with run_at equal to it", pr, last)
		}
	}
	if closedSince := factsAt(3.2).After(factsAt(3.5)); closedSince {
		t.Fatal("control: #2 closed after the stopped run")
	}

	h.store.refuse = ""
	stamp := h.run(4)
	if got := h.store.runsAt(stamp)[2]; got.State != "closed" || got.HeadSHA != h.p2 {
		t.Fatalf("#2's git_pr_runs row at the next run = %+v, want it read closed", got)
	}
	if got := slices.Sorted(maps.Keys(h.store.conflictsAt(stamp))); !slices.Equal(got, []uint64{1, 3}) {
		t.Fatalf("git_conflicts at the next run = %v, want the open #1 and #3 alone", got)
	}
	later := h.run(5)
	if got := slices.Sorted(maps.Keys(h.store.runsAt(later))); !slices.Equal(got, []uint64{1, 3}) {
		t.Fatalf("the run after = %v, want #1 and #3: #2 left the list once its close was read", got)
	}
}

// TestGitFactsReadsACloseTheStoreHeldOnlyAfterTheRunThatMissedIt has #2's close sent at day 3.2,
// before the run at day 3.5 stamped, and stored only after that run read the stored items. That run
// reads #2 open and keeps the backfill's state_at. The next run reads #2 closed, as of the close's
// send time, and the run after leaves #2 out. The control: runList over the same read, with the
// newest run's run_at in place of its state_at, as the job compared before, keeps #2 open, so no
// run would read the close.
func TestGitFactsReadsACloseTheStoreHeldOnlyAfterTheRunThatMissedIt(t *testing.T) {
	h := buildFactsHistory(t)
	backfill := h.run(3)
	missed := h.run(3.5)
	if got := h.store.runsAt(missed)[2]; got.State != "open" || got.StateAt != backfill {
		t.Fatalf("#2's git_pr_runs row of the run that missed the close = %+v, want open as of the backfill's stamp %s", got, backfill)
	}
	h.store.items = append(h.store.items, prItem(2, "closed", factsAt(3.2)))

	ctx := context.Background()
	items, _ := h.store.pullItems(ctx, survivalRepo)
	runs, _ := h.store.prRuns(ctx, survivalRepo)
	byRun := slices.Clone(runs)
	for i := range byRun {
		byRun[i].StateMillis = millisOf(t, missed)
	}
	if got := runList(items, byRun, nil); !slices.ContainsFunc(got, func(p pullState) bool { return p.number == 2 && p.state == "open" }) {
		t.Fatalf("control: runList against the newest run's run_at = %+v, want #2 open", got)
	}

	stamp := h.run(4)
	if got := h.store.runsAt(stamp)[2]; got.State != "closed" || got.HeadSHA != h.p2 || got.StateAt != factsStamp(3.2) {
		t.Fatalf("#2's git_pr_runs row at the next run = %+v, want it read closed as of %s", got, factsStamp(3.2))
	}
	if got := slices.Sorted(maps.Keys(h.store.conflictsAt(stamp))); !slices.Equal(got, []uint64{1, 3}) {
		t.Fatalf("git_conflicts at the next run = %v, want the open #1 and #3 alone", got)
	}
	later := h.run(5)
	if got := slices.Sorted(maps.Keys(h.store.runsAt(later))); !slices.Equal(got, []uint64{1, 3}) {
		t.Fatalf("the run after = %v, want #1 and #3: #2 left the list once its close was read", got)
	}
}

// TestGitFactsKeepsABackfilledStateAgainstAnOlderItemStoredLater has GitHub hold #2 closed when the
// backfill at day 3 reads it, and an open item of #2, sent at day 2.9, stored after the backfill.
// The runs after do not read #2: the item is older than the state the backfill read. The control:
// a list from the stored items alone reads #2 open. An item sent after the backfill, at day 4.5,
// reopens #2 at the next run.
func TestGitFactsKeepsABackfilledStateAgainstAnOlderItemStoredLater(t *testing.T) {
	h := buildFactsHistory(t)
	h.github.addPull(2, factsAt(0.6), "closed")
	backfill := h.run(3)
	if got := h.store.runsAt(backfill)[2]; got.State != "closed" || got.StateAt != backfill {
		t.Fatalf("#2's backfill row = %+v, want closed as of the backfill's stamp", got)
	}
	h.store.items = append(h.store.items, prItem(2, "open", factsAt(2.9)))
	items, _ := h.store.pullItems(context.Background(), survivalRepo)
	if got := runList(items, nil, nil); len(got) != 1 || got[0].number != 2 || got[0].state != "open" {
		t.Fatalf("control: a list from the stored items alone = %+v, want #2 open", got)
	}
	for _, day := range []float64{4, 4.4} {
		if got := slices.Sorted(maps.Keys(h.store.runsAt(h.run(day)))); !slices.Equal(got, []uint64{1, 3}) {
			t.Fatalf("the run at day %v read %v, want #1 and #3: #2 stays closed", day, got)
		}
	}
	h.store.items = append(h.store.items, prItem(2, "open", factsAt(4.5)))
	stamp := h.run(5)
	if got := h.store.runsAt(stamp)[2]; got.State != "open" || got.StateAt != factsStamp(4.5) {
		t.Fatalf("#2's git_pr_runs row after the newer item = %+v, want open as of %s", got, factsStamp(4.5))
	}
}

// TestGitFactsRunListComparesAnItemWithTheSourceOfTheRunsState holds runList to its rule: an item
// replaces the state of a pull request's newest git_pr_runs row only when the listener sent it
// after that state's source, the row's state_at, and an open row keeps its state_at, as does a row
// of a pull request with a review that the store holds no fact of.
func TestGitFactsRunListComparesAnItemWithTheSourceOfTheRunsState(t *testing.T) {
	at := func(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
	for _, row := range []struct {
		name  string
		items []pullItem
		runs  []prRun
		want  []pullState
	}{
		{"a close sent after the item of an open state", []pullItem{{Number: 2, State: "closed", ReceivedMillis: 2000}},
			[]prRun{{PR: 2, StateMillis: 1000, State: "open"}}, []pullState{{number: 2, state: "closed", stateAt: at(2000)}}},
		{"an open item sent before a backfill's closed state", []pullItem{{Number: 2, State: "open", ReceivedMillis: 1000}},
			[]prRun{{PR: 2, StateMillis: 3000, State: "closed"}}, nil},
		{"a close sent after a backfill's open state", []pullItem{{Number: 2, State: "closed", ReceivedMillis: 3500}},
			[]prRun{{PR: 2, StateMillis: 3000, State: "open"}}, []pullState{{number: 2, state: "closed", stateAt: at(3500)}}},
		{"a close sent in the millisecond of the open state's source", []pullItem{{Number: 2, State: "closed", ReceivedMillis: 2000}},
			[]prRun{{PR: 2, StateMillis: 2000, State: "open"}}, []pullState{{number: 2, state: "open", stateAt: at(2000)}}},
		{"the merge an earlier run read", []pullItem{{Number: 2, State: "closed", Merged: true, ReceivedMillis: 2000}},
			[]prRun{{PR: 2, StateMillis: 2000, State: "merged"}}, nil},
		{"an item of a pull request no run read", []pullItem{{Number: 4, State: "closed", ReceivedMillis: 1000}},
			nil, []pullState{{number: 4, state: "closed", stateAt: at(1000)}}},
		{"an open row with no item", nil, []prRun{{PR: 6, StateMillis: 3000, State: "open"}},
			[]pullState{{number: 6, state: "open", stateAt: at(3000)}}},
	} {
		if got := runList(row.items, row.runs, nil); !slices.Equal(got, row.want) {
			t.Errorf("%s: runList = %+v, want %+v", row.name, got, row.want)
		}
	}
	runs := []prRun{{PR: 2, StateMillis: 2000, State: "merged"}, {PR: 3, StateMillis: 1000, State: "closed"}}
	want := []pullState{{number: 2, state: "merged", stateAt: at(2000)}}
	if got := runList(nil, runs, map[uint64]bool{2: true, 4: true}); !slices.Equal(got, want) {
		t.Errorf("rows of #2, with a review the store holds no fact of, #3 and no row of the reviewed #4: runList = %+v, want %+v", got, want)
	}
}

func TestGitFactsCountsOnlyTheNewChainAfterAForcePush(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.run(3)
	if got := h.store.mergesCurrent(survivalRepo, 1); !slices.Equal(got, []string{h.m1}) {
		t.Fatalf("control: #1's current merges = %v, want its forward merge", got)
	}
	rebased := h.remote.commitOn(h.b1, factsAt(3.2), "first, rebased", map[string]string{"f1.txt": lines("f1", 1, 3)})
	h.remote.pull(1, rebased)
	h.store.items = append(h.store.items, prItem(1, "open", factsAt(3.2)))
	h.run(4)
	if got := h.store.mergesCurrent(survivalRepo, 1); len(got) != 0 {
		t.Fatalf("#1's current merges after the force-push = %v, want none", got)
	}
	if got := h.store.mergesFinal(survivalRepo, 1); len(got) != 1 {
		t.Fatalf("control: every merge row of #1 = %v, want the dropped one", got)
	}
}

func TestGitFactsBisectsTheOnsetOfAConflict(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.run(3)
	r := h.remote
	b3 := r.commitOn(h.b2, factsAt(3.1), "b3", map[string]string{"b3.txt": "b3\n"})
	b4 := r.commit(factsAt(3.2), "b4", map[string]string{"f1.txt": "the base's own f1\n"})
	b5 := r.commit(factsAt(3.3), "b5", map[string]string{"b5.txt": "b5\n"})
	r.push(b5)
	if r.handMergeTree(b3, h.m1) || !r.handMergeTree(b4, h.m1) {
		t.Fatal("control: #1 conflicts with b3 by hand, or not with b4")
	}
	stamp := h.run(4)
	if got := h.store.conflictsAt(stamp)[1]; got.Conflicted != 1 || !slices.Equal(got.Files, []string{"f1.txt"}) || got.OnsetSHA != b4 {
		t.Fatalf("#1's conflict row = %+v, want conflicted on f1.txt from onset %s", got, b4)
	}
	if got := h.store.conflictsAt(stamp)[2]; got.Conflicted != 1 || got.OnsetSHA != "" {
		t.Fatalf("#2's conflict row = %+v, want conflicted with no onset: it conflicted at the last run too", got)
	}
	again := h.run(5)
	if got := h.store.conflictsAt(again)[1]; got.Conflicted != 1 || got.OnsetSHA != "" {
		t.Fatalf("#1's conflict row at the run after = %+v, want conflicted with no onset: conflicted did not change", got)
	}
}

func TestGitFactsCountsTheLinesOfEachFixAfterARequestedChange(t *testing.T) {
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	h0 := r.commitOn(c0, factsAt(0.8), "code", map[string]string{"code.go": "package x\n\n// note one\nfunc a() {}\n"})
	h1 := r.commit(factsAt(1.0), "a comment", map[string]string{"code.go": "package x\n\n// note two\nfunc a() {}\n"})
	h2 := r.commit(factsAt(1.2), "code", map[string]string{"code.go": "package x\n\n// note two\nfunc a() { return }\n",
		"code_test.go": "package x\n"})
	r.pull(5, h2)
	x.github.addPull(5, factsAt(0.8), "open")
	x.store.items = []storedItem{
		reviewOf(5, 51, "submitted", "changes_requested", h0, reviewerLogin, factsAt(0.9)),
		reviewOf(5, 52, "submitted", "changes_requested", h1, reviewerLogin, factsAt(1.1)),
		reviewOf(5, 53, "submitted", "changes_requested", h1, "someone-else", factsAt(1.15)),
	}
	if diff := r.git(r.work, nil, "diff", "-U0", h0, h1); strings.Count(diff, "\n-// note")+strings.Count(diff, "\n+// note") != 2 {
		t.Fatalf("control: h0..h1 = %q, want one comment line removed and one added", diff)
	}
	stamp := x.run(3)
	want := []gitReturnFixRow{
		{Repo: survivalRepo, PR: 5, ReviewID: 51, Reviewer: reviewerLogin, ReviewedAt: factsAt(0.9).Format(millisLayout),
			ReviewSHA: h0, NextSHA: h1, Comments: 2, LineCountKind: exactLines, RunAt: stamp},
		{Repo: survivalRepo, PR: 5, ReviewID: 52, Reviewer: reviewerLogin, ReviewedAt: factsAt(1.1).Format(millisLayout),
			ReviewSHA: h1, NextSHA: h2, Production: 2, Tests: 1, LineCountKind: exactLines, RunAt: stamp},
	}
	if !reflect.DeepEqual(x.store.fixes, want) {
		t.Fatalf("git_return_fixes = %+v, want %+v", x.store.fixes, want)
	}
	saved := commentOpeners
	commentOpeners = nil
	read := &repoRead{repo: codeRepository{name: survivalRepo}, dir: filepath.Join(x.workDir, "git-facts", survivalRepo+".git")}
	mutant, ok, err := x.job(factsAt(3)).fixLines(context.Background(), read, h0, h1)
	commentOpeners = saved
	if err != nil || !ok || mutant.production != 2 {
		t.Fatalf("control: the mutant classifier read %+v, %v, %v; want 2 production lines", mutant, ok, err)
	}
}

func TestGitFactsCountsAnUpperBoundAfterARebaseOrAForcePush(t *testing.T) {
	t.Parallel()
	shared := func(top, bottom string) string {
		return "package x\n\nfunc " + top + "() {}\n" + lines("filler", 1, 6) + "func " + bottom + "() {}\n"
	}
	reviewed := map[string]string{"code.go": "package x\n\n// note\nfunc a() {}\n", "more.go": "package x\n\nfunc m() {}\n"}
	fix := map[string]string{"code.go": "package x\n\n// note, fixed\nfunc a() { return }\n", "code_test.go": "package x\n", "docs/code.md": "the fix\n"}
	with := func(sets ...map[string]string) map[string]string {
		files := map[string]string{}
		for _, set := range sets {
			maps.Copy(files, set)
		}
		return files
	}
	const fixLines = 6
	for name, row := range map[string]struct {
		review func(r *survivalRemote, c0, b2 string) string
		push   func(r *survivalRemote, c0, b2 string) string
	}{
		"a rebase onto a newer base": {
			review: func(r *survivalRemote, c0, _ string) string {
				return r.commitOn(c0, factsAt(0.5), "code", with(reviewed, map[string]string{"shared.go": shared("pr", "bottom")}))
			},
			push: func(r *survivalRemote, _, b2 string) string {
				r.commitOn(b2, factsAt(1.5), "code, rebased", with(reviewed, map[string]string{"shared.go": shared("pr", "base")}))
				return r.commit(factsAt(1.6), "the fix", fix)
			},
		},
		"a rebase onto an older base": {
			review: func(r *survivalRemote, _, b2 string) string {
				return r.commitOn(b2, factsAt(0.5), "code", with(reviewed, map[string]string{"shared.go": shared("pr", "base")}))
			},
			push: func(r *survivalRemote, c0, _ string) string {
				r.commitOn(c0, factsAt(1.5), "code, rebased", with(reviewed, map[string]string{"shared.go": shared("pr", "bottom")}))
				return r.commit(factsAt(1.6), "the fix", fix)
			},
		},
		"a force-push that rewrites the reviewed commits and adds the fix": {
			review: func(r *survivalRemote, c0, _ string) string {
				r.commitOn(c0, factsAt(0.5), "code", map[string]string{"code.go": reviewed["code.go"]})
				return r.commit(factsAt(0.55), "more", map[string]string{"more.go": reviewed["more.go"]})
			},
			push: func(r *survivalRemote, c0, _ string) string {
				r.commitOn(c0, factsAt(1.5), "code, rewritten", map[string]string{"code.go": reviewed["code.go"]})
				r.commit(factsAt(1.55), "more, rewritten", map[string]string{"more.go": reviewed["more.go"]})
				return r.commit(factsAt(1.6), "the fix", fix)
			},
		},
		"a force-push that squashes the reviewed commits with the fix": {
			review: func(r *survivalRemote, c0, _ string) string {
				r.commitOn(c0, factsAt(0.5), "code", map[string]string{"code.go": reviewed["code.go"]})
				return r.commit(factsAt(0.55), "more", map[string]string{"more.go": reviewed["more.go"]})
			},
			push: func(r *survivalRemote, c0, _ string) string {
				return r.commitOn(c0, factsAt(1.5), "code and more, with the fix", with(reviewed, fix))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFactsFixture(t)
			r := x.remote
			c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n", "shared.go": shared("top", "bottom")})
			r.commit(factsAt(0.2), "docs and tests (#10)", map[string]string{"docs/guide.md": lines("guide", 1, 3), "base_test.go": "package x\n\n// a test\n"})
			b2 := r.commit(factsAt(0.3), "code (#11)", map[string]string{"shared.go": shared("top", "base"), "base.go": "package x\n\n// b\nfunc b() {}\n"})
			r.push(b2)
			review := row.review(r, c0, b2)
			r.pull(5, review)
			x.github.addPull(5, factsAt(0.4), "open")
			x.store.items = []storedItem{reviewOf(5, 51, "submitted", "changes_requested", review, reviewerLogin, factsAt(0.6))}
			first := x.run(1)
			if got, ok := x.store.fixRow(first, 51); !ok || got.NextSHA != review || got.Documents+got.Comments+got.Tests+got.Production != 0 {
				t.Fatalf("control: the fix after review 51 before the push = %+v, %v; want no line, ending at the reviewed head", got, ok)
			}
			head := row.push(r, c0, b2)
			r.pull(5, head)
			stamp := x.run(2)
			got, ok := x.store.fixRow(stamp, 51)
			t.Logf("the fix after review 51 = %+v", got)
			if total := got.Documents + got.Comments + got.Tests + got.Production; !ok || got.NextSHA != head || got.LineCountKind != upperBoundLines || total < fixLines {
				t.Fatalf("the fix after review 51 = %+v, %v; want an upper bound of at least the fix's %d lines", got, ok, fixLines)
			}
		})
	}
}

func TestGitFactsCountsEveryFixCommitOfAPullRequestThatLandedByFastForward(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	reviewed := r.commitOn(c0, factsAt(0.5), "reviewed", map[string]string{"code.go": "package x\n"})
	r.commit(factsAt(0.6), "fix one", map[string]string{"one.md": "one\n"})
	fixed := r.commit(factsAt(0.7), "fix two", map[string]string{"two.md": "two\n"})
	r.push(fixed)
	r.pull(5, fixed)
	x.github.addPull(5, factsAt(0.4), "merged")
	x.store.items = []storedItem{reviewOf(5, 51, "submitted", "changes_requested", reviewed, reviewerLogin, factsAt(0.55))}
	stamp := x.run(3)
	if got, ok := x.store.fixRow(stamp, 51); !ok || got.NextSHA != fixed || got.LineCountKind != exactLines || got.Documents != 2 || got.Comments+got.Tests+got.Production != 0 {
		t.Fatalf("the fix after review 51 = %+v, %v; want exactly 2 document lines, one from each fix commit", got, ok)
	}
}

func TestGitFactsCountsAnUpperBoundWhenNeitherBaseHoldsTheOther(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ reviewedOn, fixedOn int }{"A to B": {0, 1}, "B to A": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFactsFixture(t)
			r := x.remote
			c0 := r.commit(factsAt(-20), "root", map[string]string{"base.txt": "base\n"})
			bases := []string{
				r.commitOn(c0, factsAt(0.1), "A (#10)", map[string]string{"base-a.md": "a\n"}),
				r.commitOn(c0, factsAt(0.2), "B (#11)", map[string]string{"base-b.md": "b\n"}),
			}
			r.push(r.forwardMerge(factsAt(0.3), bases[0], bases[1]))
			reviewed := r.commitOn(bases[row.reviewedOn], factsAt(0.5), "pr", map[string]string{"pr.md": "one\n"})
			r.pull(5, reviewed)
			x.github.addPull(5, factsAt(0.4), "open")
			x.store.items = []storedItem{reviewOf(5, 51, "submitted", "changes_requested", reviewed, reviewerLogin, factsAt(0.55))}
			x.run(1)
			r.commitOn(bases[row.fixedOn], factsAt(1.5), "pr on the other base", map[string]string{"pr.md": "one\n"})
			fixed := r.commit(factsAt(1.6), "the fix", map[string]string{"pr.md": "one\ntwo\n"})
			r.pull(5, fixed)
			stamp := x.run(2)
			got, ok := x.store.fixRow(stamp, 51)
			t.Logf("the fix after review 51 = %+v", got)
			if !ok || got.NextSHA != fixed || got.LineCountKind != upperBoundLines || got.Documents+got.Comments+got.Tests+got.Production < 1 {
				t.Fatalf("the fix after review 51 = %+v, %v; want an upper bound of at least the fix's 1 line", got, ok)
			}
		})
	}
}

func TestGitFactsCountsAnUpperBoundThatHoldsTheFixOfAPullRequestRebasedThroughAConflict(t *testing.T) {
	t.Parallel()
	doc := lines("doc", 1, 12)
	type commits = []map[string]string
	for name, row := range map[string]struct {
		oldBase, newBase  map[string]string
		reviewedOnNewBase bool
		reviewed, later   commits
		fixLines          uint32
	}{
		"modify/delete: the fix deletes a file the new base changed": {
			map[string]string{"shared.md": "old base\n"}, map[string]string{"shared.md": "new base\n"}, true,
			commits{{"pr.md": "PR code\n"}}, commits{{"shared.md": "", "pr.md": "PR code\n"}}, 1},
		"modify/delete: the fix restores a file the review deleted and the new base changed": {
			map[string]string{"shared.md": "old base\n"}, map[string]string{"shared.md": "new base\n"}, false,
			commits{{"shared.md": "", "pr.md": "PR code\n"}}, commits{{"pr.md": "PR code\n"}}, 1},
		"modify/modify: the fix changes the line the review and the new base changed": {
			map[string]string{"shared.md": "old base\n"}, map[string]string{"shared.md": "new base\n"}, false,
			commits{{"shared.md": "PR line\n"}}, commits{{"shared.md": "PR line, fixed\n"}}, 2},
		"a conflict inside a file the new base renamed: the fix restores the document the review deleted": {
			map[string]string{"a.md": "old\n" + doc}, map[string]string{"a.md": "", "b.md": "BASE\n" + doc}, true,
			commits{{"b.md": "", "pr.md": "PR code\n"}}, commits{{"a.md": "FIX\n" + doc, "pr.md": "PR code\n"}}, 13},
		"rename/delete: the fix deletes a file the new base renamed": {
			map[string]string{"a.md": doc}, map[string]string{"a.md": "", "b.md": doc}, true,
			commits{{"pr.md": "PR code\n"}}, commits{{"a.md": "", "pr.md": "PR code\n"}}, 12},
		"rename/rename: the fix renames a file the new base renamed elsewhere, and changes a line": {
			map[string]string{"a.md": doc}, map[string]string{"a.md": "", "b.md": doc}, true,
			commits{{"pr.md": "PR code\n"}}, commits{{"a.md": "", "c.md": lines("doc", 1, 11) + "doc-12, fixed\n", "pr.md": "PR code\n"}}, 2},
		"add/add: the fix adds a file the new base added": {
			nil, map[string]string{"new.md": "base version\n"}, true,
			commits{{"pr.md": "PR code\n"}}, commits{{"new.md": "PR version\n", "pr.md": "PR code\n"}}, 1},
		"directory/file: the fix adds a file where the new base added a directory": {
			nil, map[string]string{"dir/item.md": "item\n"}, true,
			commits{{"pr.md": "PR code\n"}}, commits{{"dir": "PR file\n", "pr.md": "PR code\n"}}, 1},
		"binary: the fix changes a binary file the new base changed, and a text line": {
			map[string]string{"blob.bin": "\x00old\n"}, map[string]string{"blob.bin": "\x00base\n"}, true,
			commits{{"pr.md": "PR code\n"}}, commits{{"blob.bin": "\x00fix\n", "pr.md": "PR code\nfixed\n"}}, 1},
		"a conflicted rebase over other base commits": {
			map[string]string{"shared.md": "old base\n", "code.go": "package x\n\nfunc a() {}\n"},
			map[string]string{"shared.md": "new base\n", "docs/guide.md": lines("guide", 1, 3), "base.go": "package x\n\nfunc b() {}\n"}, false,
			commits{{"shared.md": "PR line\n"}}, commits{{"shared.md": "PR line\n", "code.go": "package x\n\nfunc a() { return }\n"}}, 2},
		"a fix commit that undoes the new base's change in a file the conflict did not touch": {
			map[string]string{"shared.md": "old base\n", "target.md": "safe\n"}, map[string]string{"shared.md": "new base\n", "target.md": "unsafe\n"}, false,
			commits{{"shared.md": "PR content\n"}}, commits{{"shared.md": "PR content\n"}, {"target.md": "safe\n"}}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			x := newFactsFixture(t)
			r := x.remote
			files := map[string]string{"base.txt": "base\n"}
			maps.Copy(files, row.oldBase)
			oldBase := r.commit(factsAt(-20), "old base", files)
			newBase := r.commit(factsAt(0), "new base", row.newBase)
			r.push(newBase)
			reviewedOn, laterOn := oldBase, newBase
			if row.reviewedOnNewBase {
				reviewedOn, laterOn = newBase, oldBase
			}
			series := func(base string, at float64, changes commits) string {
				r.checkout(base)
				for i, files := range changes {
					base = r.commit(factsAt(at+float64(i)/10), fmt.Sprintf("commit %d", i+1), files)
				}
				return base
			}
			reviewed := series(reviewedOn, 1, row.reviewed)
			later := series(laterOn, 2, row.later)
			if !r.handMergeTree(reviewed, laterOn) && !r.handMergeTree(later, reviewedOn) {
				t.Fatal("control: neither commit merges with the other's base with a conflict")
			}
			r.pull(5, later)
			r.pull(6, reviewed)
			job := x.job(factsAt(3))
			read, err := job.fetch(ctx, codeRepository{name: survivalRepo}, []pullState{{number: 5}, {number: 6}})
			if err != nil {
				t.Fatal(err)
			}
			got, ok, err := job.fixLines(ctx, read, reviewed, later)
			t.Logf("fix lines = %+v", got)
			if total := got.documents + got.comments + got.tests + got.production; err != nil || !ok || got.kind != upperBoundLines || total < row.fixLines {
				t.Fatalf("fix lines = %+v, %v, %v; want an upper bound of at least the fix's %d lines", got, ok, err, row.fixLines)
			}
		})
	}
}

func (x *factsFixture) measureFix(reviewed, later string) (fixCount, bool, error) {
	x.t.Helper()
	x.remote.pull(5, later)
	x.remote.pull(6, reviewed)
	job := x.job(factsAt(3))
	read, err := job.fetch(context.Background(), codeRepository{name: survivalRepo}, []pullState{{number: 5}, {number: 6}})
	if err != nil {
		x.t.Fatal(err)
	}
	return job.fixLines(context.Background(), read, reviewed, later)
}

func TestGitFactsCountsAnUpperBoundThatHoldsTheFixAfterARewriteOrAMerge(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(r *survivalRemote, c0 string) (reviewed, later string, fixLines uint32){
		"repeated patches: the fix applies again a change the review had reverted": func(r *survivalRemote, c0 string) (string, string, uint32) {
			r.commitOn(c0, factsAt(0.1), "change", map[string]string{"target.md": "new\n"})
			reviewed := r.commit(factsAt(0.2), "revert the change", map[string]string{"target.md": "old\n"})
			r.commitOn(c0, factsAt(1.1), "change, rewritten", map[string]string{"target.md": "new\n"})
			r.commit(factsAt(1.2), "revert the change, rewritten", map[string]string{"target.md": "old\n"})
			return reviewed, r.commit(factsAt(1.3), "the fix", map[string]string{"target.md": "new\n"}), 2
		},
		"the later commit is an old head that the default branch merged before the review": func(r *survivalRemote, c0 string) (string, string, uint32) {
			oldHead := r.commitOn(c0, factsAt(0.1), "old head", map[string]string{"pr.md": "PR\n"})
			base := r.commitOn(r.merge(factsAt(0.2), c0, oldHead), factsAt(0.3), "base only (#10)", map[string]string{"base-only.md": lines("base", 1, 3)})
			r.push(base)
			return r.commit(factsAt(0.4), "reviewed", map[string]string{"reviewed.md": "reviewed\n"}), oldHead, 1
		},
		"the head moved back onto an older default-branch commit": func(r *survivalRemote, c0 string) (string, string, uint32) {
			r.push(r.commitOn(c0, factsAt(0.1), "base only (#10)", map[string]string{"base-only.md": lines("base", 1, 3)}))
			return r.commit(factsAt(0.2), "pr", map[string]string{"pr.md": "PR\n"}), c0, 1
		},
		"the fix drops a reviewed commit": func(r *survivalRemote, c0 string) (string, string, uint32) {
			kept := r.commitOn(c0, factsAt(0.1), "kept", map[string]string{"kept.md": "kept\n"})
			return r.commit(factsAt(0.2), "dropped", map[string]string{"dropped.md": "one\ntwo\n"}), kept, 2
		},
		"a topic branch merged into the pull request carries the fix": func(r *survivalRemote, c0 string) (string, string, uint32) {
			reviewed := r.commitOn(c0, factsAt(0.1), "pr", map[string]string{"pr.md": "PR\n"})
			topic := r.commit(factsAt(0.2), "the fix", map[string]string{"fix.md": "fix\n"})
			return reviewed, r.merge(factsAt(0.3), reviewed, topic), 1
		},
		"a forward merge after the fix": func(r *survivalRemote, c0 string) (string, string, uint32) {
			reviewed := r.commitOn(c0, factsAt(0.1), "pr", map[string]string{"pr.md": "PR\n"})
			fixed := r.commit(factsAt(0.2), "the fix", map[string]string{"fix.md": "fix\n"})
			base := r.commitOn(c0, factsAt(0.3), "base (#10)", map[string]string{"base.md": "base\n"})
			r.push(base)
			return reviewed, r.forwardMerge(factsAt(0.4), fixed, base), 1
		},
		"a fast-forward landing after a rebase": func(r *survivalRemote, c0 string) (string, string, uint32) {
			reviewed := r.commitOn(c0, factsAt(0.1), "pr", map[string]string{"pr.md": "PR\n"})
			base := r.commitOn(c0, factsAt(0.2), "base (#10)", map[string]string{"base.md": "base\n"})
			r.commitOn(base, factsAt(0.3), "pr, rebased", map[string]string{"pr.md": "PR\n"})
			fixed := r.commit(factsAt(0.4), "the fix", map[string]string{"fix.md": "fix\n"})
			r.push(fixed)
			return reviewed, fixed, 1
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFactsFixture(t)
			c0 := x.remote.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n", "target.md": "old\n"})
			x.remote.push(c0)
			reviewed, later, fixLines := build(x.remote, c0)
			got, ok, err := x.measureFix(reviewed, later)
			t.Logf("fix lines = %+v", got)
			if total := got.documents + got.comments + got.tests + got.production; err != nil || !ok || got.kind != upperBoundLines || total < fixLines {
				t.Fatalf("fix lines = %+v, %v, %v; want an upper bound of at least the fix's %d lines", got, ok, err, fixLines)
			}
		})
	}
}

func TestGitFactsUpperBoundMissesAChangeMadeInsideAMergeCommit(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	reviewed := r.commitOn(c0, factsAt(0.1), "pr", map[string]string{"pr.md": "PR\n"})
	base := r.commitOn(c0, factsAt(0.2), "base (#10)", map[string]string{"base.md": "base\n"})
	r.push(base)
	r.checkout(reviewed)
	r.git(r.work, dated(factsAt(0.3)), "merge", "-q", "--no-ff", "--no-commit", base)
	merged := r.commit(factsAt(0.3), "a forward merge that also adds the fix", map[string]string{"fix.md": "fix\n"})
	if parents := strings.Fields(r.git(r.work, nil, "rev-list", "--parents", "-n", "1", merged)); len(parents) != 3 {
		t.Fatalf("control: %s has parents %v, want a merge commit", merged, parents[1:])
	}
	got, ok, err := x.measureFix(reviewed, merged)
	if err != nil || !ok || got != (fixCount{lineCounts{documents: 1}, upperBoundLines}) {
		t.Fatalf("fix lines = %+v, %v, %v; want an upper bound of 1 document line, the base commit's: the merge commit's own fix.md line is not counted", got, ok, err)
	}
}

func TestGitFactsCountsAFixExactlyWhenTheLaterCommitDescendsWithoutAMerge(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(r *survivalRemote, c0 string) (reviewed, later string){
		"a plain fix push": func(r *survivalRemote, c0 string) (string, string) {
			reviewed := r.commitOn(c0, factsAt(0.1), "pr", map[string]string{"pr.md": "PR\n"})
			return reviewed, r.commit(factsAt(0.2), "the fix", map[string]string{"fix.md": "one\ntwo\n"})
		},
		"a fix the default branch already merged, with the later commit on top of it": func(r *survivalRemote, c0 string) (string, string) {
			reviewed := r.commitOn(c0, factsAt(0.1), "pr", map[string]string{"pr.md": "PR\n"})
			first := r.commit(factsAt(0.2), "the first fix", map[string]string{"one.md": "one\n"})
			r.push(r.merge(factsAt(0.3), c0, first))
			return reviewed, r.commitOn(first, factsAt(0.4), "the second fix", map[string]string{"two.md": "two\n"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFactsFixture(t)
			c0 := x.remote.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
			x.remote.push(c0)
			reviewed, later := build(x.remote, c0)
			if got, ok, err := x.measureFix(reviewed, later); err != nil || !ok || got != (fixCount{lineCounts{documents: 2}, exactLines}) {
				t.Fatalf("fix lines = %+v, %v, %v; want exactly the fix's 2 document lines", got, ok, err)
			}
		})
	}
}

func TestGitFactsLineClassesFollowTheirRules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		path, line string
		want       lineCounts
	}{
		{"docs/guide.md", "func a() {}", lineCounts{documents: 1}},
		{"notes.TXT", "x", lineCounts{documents: 1}},
		{"main.go", "  // a comment", lineCounts{comments: 1}},
		{"main.py", "# a comment", lineCounts{comments: 1}},
		{"query.sql", "-- a comment", lineCounts{comments: 1}},
		{"proof.v", "(* a comment *)", lineCounts{comments: 1}},
		{"doc.py", `"""a docstring`, lineCounts{comments: 1}},
		{"block.c", " * inside a block", lineCounts{comments: 1}},
		{"pkg/main_test.go", "x := 1", lineCounts{tests: 1}},
		{"tests/run.sh", "echo", lineCounts{tests: 1}},
		{"pkg/testdata/in.json", "{}", lineCounts{tests: 1}},
		{"test_a.py", "x = 1", lineCounts{tests: 1}},
		{"web/a.test.ts", "x", lineCounts{tests: 1}},
		{"web/a.e2e.ts", "x", lineCounts{tests: 1}},
		{"latest_news.go", "x := 1", lineCounts{production: 1}},
		{"main.go", "x := 1 // trailing", lineCounts{production: 1}},
	} {
		var got lineCounts
		got.classify(row.path, row.line)
		if got != row.want {
			t.Errorf("classify(%q, %q) = %+v, want %+v", row.path, row.line, got, row.want)
		}
	}
}

func TestGitFactsFirstApprovalReadsTheBackfilledOneUntilItIsDismissed(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	h6 := r.commitOn(c0, factsAt(0.4), "six", map[string]string{"six.txt": "6\n"})
	h7 := r.commitOn(c0, factsAt(2), "seven", map[string]string{"seven.txt": "7\n"})
	r.pull(6, h6)
	r.pull(7, h7)
	x.github.addPull(6, factsAt(0.4), "open")
	x.github.addPull(7, factsAt(2), "open")
	x.github.addReview(6, 61, "a-person", "APPROVED", h6, factsAt(1))
	x.github.addReview(6, 62, "a-person", "APPROVED", h6, factsAt(1.5))
	x.store.items = []storedItem{
		reviewOf(6, 62, "submitted", "approved", h6, "a-person", factsAt(1.5)),
		reviewOf(7, 71, "submitted", "approved", h7, "a-person", factsAt(2.1)),
		reviewOf(7, 71, "dismissed", "dismissed", h7, "a-person", factsAt(2.1)),
		reviewOf(7, 72, "submitted", "approved", h7, "a-person", factsAt(2.3)),
	}
	x.store.items[2].received = factsAt(2.2)
	x.run(3)
	if x.github.requested("reviews 6") != 1 || x.github.requested("reviews 7") != 0 {
		t.Fatalf("GitHub reads = %v, want #6's reviews alone: #7 was created after the store's first item", x.github.requests)
	}
	if got := x.store.firstApproval(survivalRepo, 6); got != 61 {
		t.Fatalf("#6's first approval = %d, want the backfilled 61", got)
	}
	if got := x.store.firstApproval(survivalRepo, 7); got != 72 {
		t.Fatalf("#7's first approval = %d, want 72, after 71's dismissal", got)
	}
	if first := x.store.items[0]; first.reviewID != 62 || x.store.items[1].reviewID != 71 {
		t.Fatal("control: the first stored approvals are not 62 and 71")
	}

	x.store.items = append(x.store.items, reviewOf(6, 61, "dismissed", "dismissed", h6, "a-person", factsAt(1)))
	x.store.items[len(x.store.items)-1].received = factsAt(3.5)
	asked := x.github.count()
	x.run(4)
	if got := x.store.firstApproval(survivalRepo, 6); got != 62 {
		t.Fatalf("#6's first approval after 61's dismissal = %d, want 62", got)
	}
	if x.github.count() != asked {
		t.Fatalf("the run after the backfill read %v from GitHub", x.github.requests[asked:])
	}
	x.run(5)
	if got := x.store.approvalsFinal(survivalRepo)[61].Dismissed; got != 1 {
		t.Fatalf("61's dismissed = %d after a later run, want 1", got)
	}
}

func TestAScheduledGitFactsRunTestsNoPairOfPullRequests(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	if !h.remote.handMergeTree(h.p2, h.m3) {
		t.Fatal("control: #2 and #3 do not conflict by hand, so a pair test would find nothing")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "it's")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	calls, wrapper := filepath.Join(dir, "git-calls"), filepath.Join(dir, "git")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\nexec " + shellQuote(real) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	h.git = wrapper
	stamp := h.run(3)

	heads := map[string]bool{}
	for _, row := range h.store.runsAt(stamp) {
		heads[row.HeadSHA] = true
	}
	if len(heads) != 3 || !heads[h.p2] || !heads[h.m3] {
		t.Fatalf("the run recorded the heads %v, want #1's, #2's and #3's", heads)
	}
	logged, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	mergeTrees := 0
	for line := range strings.Lines(string(logged)) {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "merge-tree" {
			continue
		}
		mergeTrees++
		if a, b := fields[len(fields)-2], fields[len(fields)-1]; heads[a] && heads[b] {
			t.Errorf("the scheduled run ran git merge-tree on %s and %s, two pull requests' heads", a, b)
		}
	}
	if mergeTrees == 0 {
		t.Fatal("control: the log holds no git merge-tree call, so it would not show a pair test either")
	}

	conflicts := h.store.conflictsAt(stamp)
	if len(conflicts) != 3 || conflicts[2].Conflicted != 1 || conflicts[1].Conflicted != 0 || conflicts[3].Conflicted != 0 {
		t.Errorf("git_conflicts of the run = %+v, want a row for each open pull request and only #2 conflicting with the base", conflicts)
	}
	if len(h.store.mergeRows) == 0 {
		t.Error("the run wrote no git_merges row: the other facts did not advance")
	}
	if len(h.store.runs) != 1 || h.store.runs[0].OK != 1 || h.store.runs[0].RunAt != stamp {
		t.Fatalf("git_runs = %+v, want one ok run at %s", h.store.runs, stamp)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func TestGitFactsWritesNoPullRequestRunWhenItsMergesAreRefused(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.store.refuse = "git_merges"
	var unconfirmed *unconfirmedInsert
	if err := h.job(factsAt(3)).run(context.Background()); !errors.As(err, &unconfirmed) || unconfirmed.table != "git_merges" {
		t.Fatalf("run = %v, want it stopped at the unconfirmed merges insert", err)
	}
	if !slices.Equal(h.store.sent, []string{"git_base_commits", "git_merges"}) || len(h.store.runRows) != 0 || len(h.store.runs) != 0 {
		t.Fatalf("inserts = %v, pull request runs %+v, runs %+v; want none after the refused merges", h.store.sent, h.store.runRows, h.store.runs)
	}
	h.store.refuse = ""
	h.run(3)
	if got := h.store.sent[2:]; !slices.Equal(got, []string{"git_base_commits", "git_merges", "git_conflicts", "git_pr_runs", "git_runs"}) {
		t.Fatalf("control: inserts = %v, want git_pr_runs after git_merges and the other facts", got)
	}
}

func TestGitFactsRecordsAFailedRepositoryAndReadsTheNext(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.store.listed = append([]listedRepository{{Project: "EXAMPLE", Repository: "example-org/a-missing-repo"}}, h.store.listed...)
	err := h.job(factsAt(3)).run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "git facts failed for example-org/a-missing-repo") {
		t.Fatalf("run = %v, want a failure naming the missing repository", err)
	}
	if len(h.store.runs) != 2 || h.store.runs[0].Repo != "example-org/a-missing-repo" || h.store.runs[0].OK != 0 ||
		!strings.Contains(h.store.runs[0].Error, "404") || h.store.runs[1].Repo != survivalRepo || h.store.runs[1].OK != 1 {
		t.Fatalf("git_runs = %+v, want the missing repository's failure, then an ok run of the next", h.store.runs)
	}
}

func TestGitFactsReadsARepositoryOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, origin, kept, interrupted string
		digits                          int
	}{
		{"a SHA-1 repository", "sha1", "", "", 40},
		{"a SHA-256 repository", "sha256", "", "", 64},
		{"a SHA-1 repository whose kept clone is of SHA-256", "sha1", "sha256", "", 40},
		{"a SHA-256 repository whose kept clone is of SHA-1", "sha256", "sha1", "", 64},
		{"a SHA-1 repository after the kept HEAD was removed", "sha1", "sha256", "HEAD", 40},
		{"a SHA-256 repository after the kept HEAD was removed", "sha256", "sha1", "HEAD", 64},
		{"a SHA-1 repository after the kept objects were removed", "sha1", "sha256", "objects", 40},
		{"a SHA-256 repository after the kept objects were removed", "sha256", "sha1", "objects", 64},
		{"a SHA-1 repository after the old clone was renamed", "sha1", "sha256", "renamed", 40},
		{"a SHA-256 repository after the old clone was renamed", "sha256", "sha1", "renamed", 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newFactsFixture(t)
			x.remote.empty(tc.origin)
			h := x.history()
			if len(h.b2) != tc.digits {
				t.Fatalf("control: the origin names its tip %s, want %d digits", h.b2, tc.digits)
			}
			if tc.kept != "" {
				h.remote.git(h.workDir, nil, "init", "-q", "--bare", "--object-format="+tc.kept, h.keptClone())
				switch tc.interrupted {
				case "HEAD", "objects":
					if err := os.RemoveAll(filepath.Join(h.keptClone(), tc.interrupted)); err != nil {
						t.Fatal(err)
					}
				case "renamed":
					if err := os.Rename(h.keptClone(), h.keptClone()+".replaced"); err != nil {
						t.Fatal(err)
					}
					if err := os.Remove(filepath.Join(h.keptClone()+".replaced", "HEAD")); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := h.job(factsAt(3)).run(context.Background()); err != nil {
				t.Fatalf("run = %v, with git_runs %+v", err, h.store.runs)
			}
			stamp := factsStamp(3)
			if len(h.store.runs) != 1 || h.store.runs[0].OK != 1 || h.store.runs[0].Tip != h.b2 {
				t.Errorf("git_runs = %+v, want one ok run at the tip %s", h.store.runs, h.b2)
			}
			heads := map[uint64]string{}
			for number, row := range h.store.runsAt(stamp) {
				heads[number] = row.HeadSHA
			}
			if want := map[uint64]string{1: h.m1, 2: h.p2, 3: h.m3}; !maps.Equal(heads, want) {
				t.Errorf("the pull requests' heads = %v, want %v", heads, want)
			}
			var merges [][2]string
			for _, row := range h.store.mergeRows {
				merges = append(merges, [2]string{row.SHA, row.SecondParent})
			}
			if want := [][2]string{{h.m1, h.b1}, {h.m3, h.b2}}; !slices.Equal(merges, want) {
				t.Errorf("the merges and their second parents = %v, want %v", merges, want)
			}
			if got := h.store.conflictsAt(stamp); len(got) != 3 || got[1].Conflicted != 0 || got[2].Conflicted != 1 || got[3].Conflicted != 0 {
				t.Errorf("git_conflicts = %+v, want #2 alone conflicting with the base", got)
			}
			if _, err := os.Stat(h.keptClone() + ".replaced"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the old clone remains after a successful replacement: %v", err)
			}

			mark := filepath.Join(h.keptClone(), "of-the-first-run")
			if err := os.WriteFile(mark, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			h.run(4)
			if _, err := os.Stat(mark); err != nil {
				t.Errorf("the next run did not keep the clone of the origin's format: %v", err)
			}
		})
	}
}

func TestGitFactsKeepsItsCloneWhenTheFormatReadFails(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.run(3)
	mark := filepath.Join(h.keptClone(), "keep-this-clone")
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	job := h.job(factsAt(4))
	job.git = gitWrapper(t, `case "$*" in *--show-object-format*) printf '%s\n' 'fatal: could not read configuration file' >&2; exit 128;; esac`)
	if err := job.run(context.Background()); err == nil {
		t.Fatal("the failed format read was accepted")
	}
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("the failed format read replaced the kept clone: %v", err)
	}
	if tip := h.remote.git(h.keptClone(), nil, "rev-parse", "refs/facts/base"); tip != h.b2 {
		t.Errorf("the failed read changed the kept tip to %s, want %s", tip, h.b2)
	}
}

func TestGitFactsSkipsAFixWhoseStoredCommitIsOfAnotherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			x := newFactsFixture(t)
			x.remote.empty(format)
			h := x.history()
			job := h.job(factsAt(3))
			read, err := job.fetch(context.Background(), codeRepository{name: survivalRepo}, nil)
			if err != nil {
				t.Fatal(err)
			}
			other := newFactsFixture(t)
			other.remote.empty(map[string]string{"sha1": "sha256", "sha256": "sha1"}[format])
			old := other.remote.commit(factsAt(-1), "a stored review before the format changed", map[string]string{"old.txt": "old\n"})
			if got, ok, err := job.fixLines(context.Background(), read, old, h.b2); err != nil || ok || got != (fixCount{}) {
				t.Fatalf("the unavailable stored fix was measured as %+v, %v, %v", got, ok, err)
			}
			if got, ok, err := job.fixLines(context.Background(), read, "abc", h.b2); err == nil || ok || got != (fixCount{}) {
				t.Fatalf("the malformed stored fix was measured as %+v, %v, %v, want an error rather than a skip", got, ok, err)
			}
			if got, ok, err := job.fixLines(context.Background(), read, h.c0, h.b1); err != nil || !ok || got.kind != exactLines || got.production != 0 || got.documents != 1 || got.tests != 0 || got.comments != 0 {
				t.Fatalf("the next available fix was measured as %+v, %v, %v, want exactly one added document line", got, ok, err)
			}
		})
	}
}

func TestGitFactsRefusesAnOriginThatNamesNoRef(t *testing.T) {
	t.Parallel()
	refused := func(x *factsFixture, days float64) {
		t.Helper()
		err := x.job(factsAt(days)).run(context.Background())
		if err == nil || !strings.Contains(err.Error(), "git facts failed for "+survivalRepo) {
			t.Fatalf("run = %v, want the repository failed", err)
		}
		if last := x.store.runs[len(x.store.runs)-1]; last.OK != 0 || last.RunAt != factsStamp(days) {
			t.Fatalf("git_runs = %+v, want a failed run at %s last", x.store.runs, factsStamp(days))
		}
	}

	x := newFactsFixture(t)
	refused(x, 3)
	if _, err := os.Stat(x.keptClone()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused run left a clone, whose format no id of the origin names: %v", err)
	}

	h := buildFactsHistory(t)
	h.run(3)
	h.remote.empty("sha1")
	refused(h.factsFixture, 4)
	if tip := h.remote.git(h.keptClone(), nil, "rev-parse", "refs/facts/base"); tip != h.b2 {
		t.Errorf("the refused run left the kept clone's base at %s, want %s", tip, h.b2)
	}
}

func TestGitFactsReadsTheOriginsFormatWithTheToken(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	log := filepath.Join(t.TempDir(), "listings")
	job := h.job(factsAt(3))
	job.git = gitWrapper(t, `[ "$1" = ls-remote ] && printf '%s\n' "$GIT_CONFIG_VALUE_0" >> '`+log+`'`)
	job.github = newTokenGitHubClient(h.github.server.URL, githubToken{value: "example-token"}, 0, h.github.server.Client().Transport)
	job.home = t.TempDir()
	if err := job.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("the run listed no ref of the origin: %v", err)
	}
	if want := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:example-token")) + "\n"; string(text) != want {
		t.Fatalf("the listing's header = %q, want the token's, once", text)
	}
}

func TestGitFactsBackfillsTheNamedPullRequests(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	old := h.remote.commitOn(h.c0, factsAt(-19), "old", map[string]string{"old.txt": "old\n"})
	h.remote.pull(9, old)
	h.github.addPull(9, factsAt(-19), "merged")
	h.run(3)
	if _, read := h.store.runsAt(factsStamp(3))[9]; read || h.store.runs[0].BackfillFrom != gitBackfillSince.Format(millisLayout) {
		t.Fatalf("control: without the setting #9 was read or backfill_from is %s", h.store.runs[0].BackfillFrom)
	}

	named := newFactsFixture(t)
	named.remote, named.github = h.remote, h.github
	job := named.job(factsAt(3))
	job.backfillPRs = map[string][]uint64{survivalRepo: {9}}
	if err := job.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := named.store.runsAt(factsStamp(3))[9]; got.State != "merged" || got.HeadSHA != old {
		t.Fatalf("#9's git_pr_runs row = %+v, want it read merged", got)
	}
	if got := named.store.runs[0].BackfillFrom; got != factsAt(-19).Format(millisLayout) {
		t.Fatalf("backfill_from = %s, want #9's creation", got)
	}
}

func TestGitHubClientWaitsOutARateLimit(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(90 * time.Second).Unix()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case r.URL.Query().Get("state") != "open":
			http.Error(w, "Resource not accessible by integration", http.StatusForbidden)
		case calls == 1:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
			http.Error(w, "API rate limit exceeded", http.StatusForbidden)
		case calls == 2:
			w.Header().Set("Retry-After", "7")
			http.Error(w, "You have exceeded a secondary rate limit", http.StatusTooManyRequests)
		default:
			fmt.Fprint(w, `[{"number": 1, "state": "open"}]`)
		}
	}))
	t.Cleanup(server.Close)
	client := newGitHubClient(server.URL, "", server.Client().Transport)
	var waits []time.Duration
	client.reserve.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	pulls, err := client.openPulls(context.Background(), survivalRepo)
	if err != nil || len(pulls) != 1 || calls != 3 {
		t.Fatalf("openPulls = %+v, %v after %d reads; want the one pull request on the third read", pulls, err, calls)
	}
	if len(waits) != 2 || waits[0] < 85*time.Second || waits[0] > 92*time.Second || waits[1] != 7*time.Second {
		t.Fatalf("waits = %v, want about 91s to the reset and then Retry-After's 7s", waits)
	}
	if _, err := client.pullsCreatedSince(context.Background(), survivalRepo, gitBackfillSince); err == nil || !strings.Contains(err.Error(), "403") || len(waits) != 2 {
		t.Fatalf("control: a 403 that names no rate limit = %v after waits %v; want a failure and no wait", err, waits)
	}
}

func TestRateLimitWaitReadsGitHubsAnswer(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	in := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	const secondary = `{"message":"You have exceeded a secondary rate limit.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits"}`
	const primary = `{"message":"API rate limit exceeded"}`
	const refused = `{"message":"Resource not accessible by integration"}`
	for _, row := range []struct {
		name    string
		status  int
		header  http.Header
		body    string
		wait    time.Duration
		limited bool
	}{
		{"a primary limit", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {in(90 * time.Second)}}, primary, 91 * time.Second, true},
		{"a primary limit answered 429", http.StatusTooManyRequests, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {in(90 * time.Second)}}, primary, 91 * time.Second, true},
		{"a primary limit whose reset is past", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {in(-time.Minute)}}, primary, time.Second, true},
		{"a primary limit three hours out", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {in(3 * time.Hour)}}, primary, maxRateLimitWait, true},
		{"a primary limit with no reset", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, primary, 0, false},
		{"a secondary limit's Retry-After", http.StatusForbidden, http.Header{"Retry-After": {"30"}}, secondary, 30 * time.Second, true},
		{"a secondary limit's reset", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"10"}, "X-Ratelimit-Reset": {in(2 * time.Minute)}}, secondary, 121 * time.Second, true},
		{"a secondary limit naming no wait", http.StatusForbidden, http.Header{}, secondary, 0, false},
		{"a 429 with Retry-After and a body of text", http.StatusTooManyRequests, http.Header{"Retry-After": {"7"}}, "You have exceeded a secondary rate limit", 7 * time.Second, true},
		{"a Retry-After of two hours", http.StatusTooManyRequests, http.Header{"Retry-After": {"7200"}}, "", maxRateLimitWait, true},
		{"a Retry-After past any duration", http.StatusTooManyRequests, http.Header{"Retry-After": {"10000000000"}}, "", maxRateLimitWait, true},
		{"a primary limit whose reset is past any duration", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {"1000000000000"}}, primary, maxRateLimitWait, true},
		{"a 403 naming no limit", http.StatusForbidden, http.Header{}, refused, 0, false},
		{"a 403 with requests left", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"10"}, "X-Ratelimit-Reset": {in(time.Minute)}}, refused, 0, false},
		{"a 503 with Retry-After", http.StatusServiceUnavailable, http.Header{"Retry-After": {"7"}}, "", 0, false},
	} {
		request := httptest.NewRequest(http.MethodGet, "/repos/"+survivalRepo+"/pulls", nil)
		err := github.CheckResponse(&http.Response{StatusCode: row.status, Header: row.header, Body: io.NopCloser(strings.NewReader(row.body)), Request: request})
		if wait, limited := rateLimitWait(err, now); wait != row.wait || limited != row.limited {
			t.Errorf("%s: rateLimitWait(%v) = %v, %t; want %v, %t", row.name, err, wait, limited, row.wait, row.limited)
		}
	}
	if wait, limited := rateLimitWait(context.DeadlineExceeded, now); limited {
		t.Errorf("control: a failure with no answer waits %v", wait)
	}
}

func TestGitHubClientStopsWaitingAtItsCaps(t *testing.T) {
	t.Parallel()
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		w.Header().Set("Retry-After", "3600")
		http.Error(w, "You have exceeded a secondary rate limit", http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)
	client := newGitHubClient(server.URL, "", server.Client().Transport)
	var waits []time.Duration
	client.reserve.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	for read := 1; read <= 2; read++ {
		_, err := client.openPulls(t.Context(), survivalRepo)
		if err == nil || !strings.Contains(err.Error(), "still rate limited after 3 waits") || sends.Load() != int32(4*read) || len(waits) != 3*read {
			t.Fatalf("read %d = %v after %d sends and the waits %v; want a failure at its fourth send, after its third wait of an hour", read, err, sends.Load(), waits)
		}
	}
	_, err := client.pullRequest(t.Context(), survivalRepo, 1)
	if err == nil || !strings.Contains(err.Error(), "cap of 6h0m0s") || sends.Load() != 9 || len(waits) != 6 {
		t.Fatalf("the read after six hours of waits = %v after %d sends and the waits %v; want a failure at its first refusal, with no wait", err, sends.Load(), waits)
	}
	for _, wait := range waits {
		if wait != time.Hour {
			t.Fatalf("the waits %v, want an hour each, Retry-After's", waits)
		}
	}
}

func TestGitHubClientReadsEveryPageOfAList(t *testing.T) {
	t.Parallel()
	list := "/repos/" + survivalRepo + "/pulls"
	var mu sync.Mutex
	var reads []string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads = append(reads, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		query := r.URL.Query()
		page, _ := strconv.Atoi(query.Get("page"))
		page = max(1, page)
		if page < 3 {
			query.Set("page", strconv.Itoa(page+1))
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, server.URL, r.URL.Path, query.Encode()))
		}
		if strings.HasSuffix(r.URL.Path, "/reviews") {
			fmt.Fprintf(w, `[{"id":%d,"state":"APPROVED"}]`, page)
			return
		}
		fmt.Fprintf(w, `[{"number":%d,"state":"open","created_at":%q}]`, page, factsAt(-float64(page)).Format(time.RFC3339))
	}))
	t.Cleanup(server.Close)
	client := newGitHubClient(server.URL, "", server.Client().Transport)
	open, err := client.openPulls(t.Context(), survivalRepo)
	if err != nil || len(open) != 3 || open[0].Number != 1 || open[2].Number != 3 {
		t.Fatalf("openPulls = %+v, %v; want #1, #2 and #3, one from each page", open, err)
	}
	reviews, err := client.pullReviews(t.Context(), survivalRepo, 7)
	if err != nil || len(reviews) != 3 || reviews[0].ID != 1 || reviews[2].ID != 3 {
		t.Fatalf("pullReviews = %+v, %v; want reviews 1, 2 and 3, one from each page", reviews, err)
	}
	since, err := client.pullsCreatedSince(t.Context(), survivalRepo, factsAt(-1.5))
	if err != nil || len(since) != 1 || since[0].Number != 1 {
		t.Fatalf("pullsCreatedSince = %+v, %v; want #1 alone, from the first page", since, err)
	}
	want := []string{
		list + "?per_page=100&state=open", list + "?page=2&per_page=100&state=open", list + "?page=3&per_page=100&state=open",
		list + "/7/reviews?per_page=100", list + "/7/reviews?page=2&per_page=100", list + "/7/reviews?page=3&per_page=100",
		list + "?direction=desc&per_page=100&sort=created&state=all", list + "?direction=desc&page=2&per_page=100&sort=created&state=all",
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(reads, want) {
		t.Fatalf("GitHub read %q, want %q: the list of creations stops at the page that reaches back past since", reads, want)
	}
}

func TestGitHubClientWaitsOnceForARefusedReadUnderTheReserve(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(time.Hour).Unix()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
			http.Error(w, "API rate limit exceeded", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(server.Close)
	client := newTokenGitHubClient(server.URL, githubToken{}, defaultGitHubReserve, server.Client().Transport)
	var waits []time.Duration
	client.reserve.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	for range 2 {
		if _, err := client.openPulls(context.Background(), survivalRepo); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 || len(waits) != 1 {
		t.Fatalf("after %d reads the client waited %v; want one wait, for the refused read", calls, waits)
	}
}

func TestGitFactsParsesTheNamedPullRequests(t *testing.T) {
	t.Parallel()
	got, err := parseBackfillPRs("Example-Org/Example-Repo#6417, example-org/other#5\nexample-org/example-repo#6417 example-org/other#7")
	if want := map[string][]uint64{survivalRepo: {6417}, "example-org/other": {5, 7}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("parseBackfillPRs = %v, %v; want %v", got, err, want)
	}
	if got, err := parseBackfillPRs(""); err != nil || len(got) != 0 {
		t.Fatalf("parseBackfillPRs of nothing = %v, %v; want none", got, err)
	}
	for _, bad := range []string{"example-org/example-repo", "example-repo#1", "example-org/example-repo#x", "example-org/example-repo#0", "a/b/c#1"} {
		if _, err := parseBackfillPRs(bad); err == nil || !strings.Contains(err.Error(), "EVENT_JOBS_GIT_BACKFILL_PRS") {
			t.Errorf("parseBackfillPRs(%q) = %v, want a refusal naming the setting", bad, err)
		}
	}
}

func TestGitFactsReadsTheBaseCommitsAfterTheLastRunsTip(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.run(3)
	b3 := h.remote.commitOn(h.b2, factsAt(3.1), "Revert x (#7) (#13)", map[string]string{"b3.txt": "b3\n", "b1.txt": ""})
	h.remote.push(b3)
	stamp := h.run(4)
	var got []gitBaseCommitRow
	for _, row := range h.store.baseRows {
		if row.RunAt == stamp {
			got = append(got, row)
		}
	}
	want := []gitBaseCommitRow{{Repo: survivalRepo, SHA: b3, CommittedAt: factsAt(3.1).Format(millisLayout), PR: 13, Files: []string{"b1.txt", "b3.txt"}, RunAt: stamp}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("base commits of the second run = %+v, want b3 alone, naming its last pull request", got)
	}
}

func TestGitFactsReadsPathsWithQuotesBackslashesTabsAndNewlinesExactly(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	odd := "odd \"quoted\" back\\slash\ttab\nline"
	doc := odd + ".md"
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n", doc: "doc\n"})
	b1 := r.commit(factsAt(1), "Change the odd document (#10)", map[string]string{doc: "doc, on the base\n"})
	r.push(b1)
	h0 := r.commitOn(c0, factsAt(0.5), "code", map[string]string{doc: "doc, in five\n", odd + " before.md": lines("moved", 1, 4)})
	h1 := r.commit(factsAt(0.6), "the fix", map[string]string{doc: "doc, in five\nand fixed\n", odd + "_test.go": "package x\n",
		"with space.md": "spaced\n", odd + " before.md": "", odd + " after.md": lines("moved", 1, 3) + "moved-4b\n"})
	m6 := r.forwardMerge(factsAt(1.5), r.commitOn(c0, factsAt(0.7), "six", map[string]string{doc: "doc, in six\n"}), b1)
	r.pull(5, h1)
	r.pull(6, m6)
	x.github.addPull(5, factsAt(0.4), "open")
	x.github.addPull(6, factsAt(0.45), "open")
	x.store.items = []storedItem{reviewOf(5, 51, "submitted", "changes_requested", h0, reviewerLogin, factsAt(0.55))}
	if names := r.git(r.work, nil, "diff", "--name-only", h0, h1); !strings.Contains(names, `\t`) {
		t.Fatalf("control: git quotes none of the odd names: %q", names)
	}
	stamp := x.run(3)
	files := []string{doc}
	if want := []gitBaseCommitRow{{Repo: survivalRepo, SHA: b1, CommittedAt: factsAt(1).Format(millisLayout), PR: 10, Files: files, RunAt: stamp}}; !reflect.DeepEqual(x.store.baseRows, want) {
		t.Errorf("git_base_commits = %#v, want %#v", x.store.baseRows, want)
	}
	if got := x.store.mergesFinal(survivalRepo, 6)[m6]; got.Conflicted != 1 || !slices.Equal(got.ConflictFiles, files) {
		t.Errorf("#6's forward merge = %#v, want it conflicted on %q", got, files)
	}
	if got := x.store.conflictsAt(stamp)[5]; got.Conflicted != 1 || !slices.Equal(got.Files, files) {
		t.Errorf("#5's conflict row = %#v, want it conflicted on %q", got, files)
	}
	if got, ok := x.store.fixRow(stamp, 51); !ok || got.LineCountKind != exactLines || got.Documents != 4 || got.Tests != 1 || got.Comments+got.Production != 0 {
		t.Errorf("the fix after review 51 = %+v, %v; want exactly 4 document lines and 1 test line", got, ok)
	}
}

func TestGitFactsCountsAFixThatTurnsAFileIntoASymlink(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	h0 := r.commitOn(c0, factsAt(0.5), "notes", map[string]string{"notes.md": lines("note", 1, 3)})
	link := filepath.Join(r.work, "notes.md")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("base.txt", link); err != nil {
		t.Fatal(err)
	}
	h1 := r.commit(factsAt(0.6), "a link", nil)
	if raw := r.git(r.work, nil, "diff", "--raw", h0, h1); !strings.Contains(raw, " T\tnotes.md") {
		t.Fatalf("control: git diff --raw = %q, want a type change of notes.md", raw)
	}
	r.pull(5, h1)
	x.github.addPull(5, factsAt(0.4), "open")
	x.store.items = []storedItem{reviewOf(5, 51, "submitted", "changes_requested", h0, reviewerLogin, factsAt(0.55))}
	stamp := x.run(3)
	if got, ok := x.store.fixRow(stamp, 51); !ok || got.LineCountKind != exactLines || got.Documents != 4 || got.Comments+got.Tests+got.Production != 0 {
		t.Fatalf("the fix after review 51 = %+v, %v; want exactly 4 document lines: the file's 3 lines removed and the link's target added", got, ok)
	}
}

func TestGitFactsRefusesAStoreThatLacksWhatItUses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		lacks []string
		want  []string
	}{
		{lacks: []string{"git_merges.second_parent_on_base"}, want: []string{"events.git_merges has no column second_parent_on_base, which the job writes"}},
		{lacks: []string{"github_pull_items"}, want: []string{"no events.github_pull_items"}},
		{lacks: []string{"git_pr_runs.state_at"}, want: []string{"events.git_pr_runs has no column state_at, which the job writes"}},
		{lacks: []string{"review_app_list.kind", "git_runs"}, want: []string{"events.review_app_list has no column kind", "no events.git_runs"}},
	} {
		t.Run(strings.Join(row.lacks, " "), func(t *testing.T) {
			t.Parallel()
			h := buildFactsHistory(t)
			h.store.lacks = row.lacks
			err := h.job(factsAt(3)).run(context.Background())
			for _, want := range row.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("run = %v, want a refusal that says %q", err, want)
				}
			}
			if len(h.store.sent) > 0 || h.github.count() > 0 {
				t.Errorf("the refused run wrote %v and read %v from GitHub", h.store.sent, h.github.requests)
			}
		})
	}
}

func TestGitFactsRunsWithoutProofSchema(t *testing.T) {
	t.Parallel()
	h := newFactsFixtureOf(t, proofRepo)
	h.store.lacks = []string{"git_merge_proofs", "github_pull_items.repository_id", "github_pull_items.merged_at"}
	const path = "Proof.lean"
	h.remote.commit(factsAt(-20), "Initial tree", map[string]string{path: "theorem ready : True := sorry\n"})
	tip := h.remote.commit(factsAt(1), "Complete the proof (#5)", map[string]string{path: "theorem ready : True := True.intro\n"})
	h.remote.push(tip)
	stamp := h.run(3)
	want := []gitBaseCommitRow{{Repo: proofRepo, SHA: tip, CommittedAt: factsStamp(1), PR: 5, Files: []string{path}, RunAt: stamp}}
	if !reflect.DeepEqual(h.store.baseRows, want) {
		t.Fatalf("base commits without the proof schema = %+v, want %+v", h.store.baseRows, want)
	}
	if runs := h.store.runs; len(runs) != 1 || runs[0].OK != 1 || runs[0].Tip != tip {
		t.Fatalf("runs without the proof schema = %+v, want one successful run at %s", runs, tip)
	}
}

func (f *fakeGitStore) fixRow(stamp string, id uint64) (gitReturnFixRow, bool) {
	for _, row := range f.fixes {
		if row.RunAt == stamp && row.ReviewID == id {
			return row, true
		}
	}
	return gitReturnFixRow{}, false
}

func TestGitFactsKeepsABackfilledFixEndpointOnLaterRuns(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	h0 := r.commitOn(c0, factsAt(0.2), "code", map[string]string{"code.go": "package x\n\n// note one\nfunc a() {}\n"})
	h1 := r.commit(factsAt(0.3), "a comment", map[string]string{"code.go": "package x\n\n// note two\nfunc a() {}\n"})
	h2 := r.commit(factsAt(0.5), "code", map[string]string{"code.go": "package x\n\n// note two\nfunc a() { return }\n"})
	r.pull(5, h2)
	x.github.addPull(5, factsAt(0.2), "open")
	x.github.addReview(5, 51, reviewerLogin, "CHANGES_REQUESTED", h0, factsAt(0.25))
	x.github.addReview(5, 52, reviewerLogin, "APPROVED", h1, factsAt(0.35))
	x.store.items = []storedItem{reviewOf(5, 59, "submitted", "commented", h2, "someone-else", factsAt(1))}
	first, second := x.run(3), x.run(4)
	for _, stamp := range []string{first, second} {
		got, ok := x.store.fixRow(stamp, 51)
		if !ok || got.NextSHA != h1 || got.Comments != 2 || got.Production != 0 {
			t.Fatalf("the fix after review 51 at %s = %+v, %v; want it to end at the approval's commit %s, 2 comment lines and no production line", stamp, got, ok, h1)
		}
	}
	read := &repoRead{repo: codeRepository{name: survivalRepo}, dir: filepath.Join(x.workDir, "git-facts", survivalRepo+".git")}
	if counts, ok, err := x.job(factsAt(4)).fixLines(context.Background(), read, h0, h2); err != nil || !ok || counts.production == 0 {
		t.Fatalf("control: h0..h2 = %+v, %v, %v; want production lines, which an endpoint at the head would read", counts, ok, err)
	}
}

func TestGitFactsReadsAClosedPullRequestAgainWhenItsLastFactsWereRefused(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.store.items = []storedItem{reviewOf(2, 21, "submitted", "changes_requested", h.p2, reviewerLogin, factsAt(0.65))}
	before := h.run(3)
	if got, ok := h.store.fixRow(before, 21); !ok || got.NextSHA != h.p2 {
		t.Fatalf("control: the fix after review 21 before the close = %+v, %v; want it to end at the old head", got, ok)
	}
	fixed := h.remote.commitOn(h.p2, factsAt(3.1), "second, fixed", map[string]string{"shared.txt": sharedText("pr-2b")})
	h.remote.pull(2, fixed)
	h.store.items = append(h.store.items, prItem(2, "closed", factsAt(3.2)))
	h.store.refuse = "git_return_fixes"
	var unconfirmed *unconfirmedInsert
	if err := h.job(factsAt(3.5)).run(context.Background()); !errors.As(err, &unconfirmed) {
		t.Fatalf("the run whose return fixes were refused = %v, want it stopped at an unconfirmed insert", err)
	}
	if got := h.store.runsAt(factsStamp(3.5)); len(got) != 0 {
		t.Fatalf("the run that lost its return fixes wrote git_pr_runs rows %+v", got)
	}
	h.store.refuse = ""
	stamp := h.run(4)
	if got := h.store.runsAt(stamp)[2]; got.State != "closed" || got.HeadSHA != fixed {
		t.Fatalf("#2's git_pr_runs row at the next run = %+v, want it read closed at %s", got, fixed)
	}
	if got, ok := h.store.fixRow(stamp, 21); !ok || got.NextSHA != fixed {
		t.Fatalf("the fix after review 21 at the next run = %+v, %v; want it to end at the fixed head %s", got, ok, fixed)
	}
}

func TestGitFactsReadsAClosedPullRequestAgainForAReviewStoredAfterItsLastRun(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	h0 := r.commitOn(c0, factsAt(0.2), "initial", map[string]string{"code.go": "package x\nfunc a() {}\n"})
	h1 := r.commit(factsAt(0.3), "fix", map[string]string{"code.go": "package x\nfunc a() { return }\n"})
	h2 := r.commit(factsAt(0.35), "test", map[string]string{"code_test.go": "package x\n"})
	r.pull(5, h2)
	x.github.addPull(5, factsAt(0.2), "closed")
	x.store.items = []storedItem{prItem(5, "closed", factsAt(1))}
	backfill := x.run(3)
	if got := x.store.runsAt(backfill)[5]; got.State != "closed" || got.HeadSHA != h2 || len(x.store.fixes) != 0 {
		t.Fatalf("control: the backfill's row of #5 = %+v with fixes %+v, want #5 read closed at %s with no fix", got, x.store.fixes, h2)
	}
	late := func(item storedItem, received float64) storedItem {
		item.received = factsAt(received)
		return item
	}

	x.store.items = append(x.store.items, late(reviewOf(5, 51, "submitted", "changes_requested", h0, reviewerLogin, factsAt(0.25)), 3.5))
	stamp := x.run(4)
	if got := x.store.runsAt(stamp)[5]; got.State != "closed" || got.HeadSHA != h2 || got.StateAt != backfill {
		t.Fatalf("#5's row at the run after the late review = %+v, want it read closed at %s as of %s", got, h2, backfill)
	}
	if got, ok := x.store.fixRow(stamp, 51); !ok || got.NextSHA != h2 || got.Production != 2 || got.Tests != 1 {
		t.Fatalf("the fix after the late review 51 = %+v, %v; want it to end at the head %s with 2 production lines and 1 test line", got, ok, h2)
	}

	x.store.items = append(x.store.items, late(reviewOf(5, 52, "submitted", "approved", h1, reviewerLogin, factsAt(0.32)), 4.5))
	approved := x.run(5)
	if got, ok := x.store.fixRow(approved, 51); !ok || got.NextSHA != h1 || got.Production != 2 || got.Tests != 0 {
		t.Fatalf("the fix after review 51 at the run after the late approval 52 = %+v, %v; want it to end at the approval's commit %s", got, ok, h1)
	}
	if got := x.store.firstApproval(survivalRepo, 5); got != 52 {
		t.Fatalf("#5's first approval = %d, want the late 52", got)
	}

	x.store.items = append(x.store.items,
		late(reviewOf(5, 53, "submitted", "commented", h2, reviewerLogin, factsAt(0.4)), 5.5),
		late(reviewOf(5, 54, "submitted", "changes_requested", h1, "someone-else", factsAt(0.4)), 5.5))
	for _, day := range []float64{6, 7} {
		if got := x.store.runsAt(x.run(day)); len(got) != 0 {
			t.Fatalf("the run at day %v read %v, want none: #5 has no review that a fix counts and the store lacks", day, slices.Sorted(maps.Keys(got)))
		}
	}
}

func TestGitHubClientRetriesARateLimitedReadWithTheTokenItHoldsThen(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(`{"token":"first-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if len(seen) == 1 {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Unix(), 10))
			http.Error(w, "API rate limit exceeded", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(server.Close)
	client := newTokenGitHubClient(server.URL, githubToken{file: file}, 0, server.Client().Transport)
	client.reserve.sleep = func(context.Context, time.Duration) error {
		return os.WriteFile(file, []byte(`{"token":"second-token"}`), 0o600)
	}
	if _, err := client.openPulls(context.Background(), survivalRepo); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Bearer first-token", "Bearer second-token"}; !slices.Equal(seen, want) {
		t.Fatalf("Authorization of each read = %v, want %v", seen, want)
	}
}

func gitWrapper(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "git")
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"+script+"\nexec git \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGitFactsFetchesWithTheTokenTheFileHoldsAtEachFetch(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("first-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fetches")
	job := h.job(factsAt(3))
	job.git = gitWrapper(t, `[ "$1" = fetch ] && printf '%s\n' "$GIT_CONFIG_VALUE_0" >> '`+log+`'`)
	job.github = newTokenGitHubClient(h.github.server.URL, githubToken{file: file}, 0, h.github.server.Client().Transport)
	job.home = t.TempDir()
	if err := job.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("second-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	job.now = func() time.Time { return factsAt(4) }
	if err := job.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	header := func(token string) string {
		return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	}
	if want := header("first-token") + "\n" + header("second-token") + "\n"; string(text) != want {
		t.Fatalf("the fetches' headers = %q, want the first token's, then the second's", text)
	}
}

func TestGitFactsFindsTheOnsetWhenAConflictComesBack(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	h.run(3)
	r := h.remote
	b3 := r.commitOn(h.b2, factsAt(3.1), "b3", map[string]string{"f1.txt": "the base's own f1\n"})
	b4 := r.commit(factsAt(3.2), "b4", map[string]string{"f1.txt": ""})
	b5 := r.commit(factsAt(3.3), "b5", map[string]string{"b5.txt": "b5\n"})
	b6 := r.commit(factsAt(3.4), "b6", map[string]string{"f1.txt": "the base's own f1 again\n"})
	r.push(b6)
	for sha, want := range map[string]bool{b3: true, b4: false, b5: false, b6: true} {
		if r.handMergeTree(sha, h.m1) != want {
			t.Fatalf("control: a hand merge-tree of %s and #1's head conflicts = %v, want %v", sha, !want, want)
		}
	}
	stamp := h.run(4)
	if got := h.store.conflictsAt(stamp)[1]; got.Conflicted != 1 || got.OnsetSHA != b3 {
		t.Fatalf("#1's conflict row = %+v, want conflicted from onset %s, the first conflicting commit, not %s", got, b3, b6)
	}
}

func TestGitFactsFailsTheRepositoryWhenAReviewedCommitCannotBeFetched(t *testing.T) {
	t.Parallel()
	h := buildFactsHistory(t)
	hidden := h.remote.commitOn(h.c0, factsAt(0.65), "a head the pull request no longer has", map[string]string{"x.txt": "x\n"})
	h.remote.git(h.remote.work, nil, "push", "-q", "--force", h.remote.bare, hidden+":refs/heads/other")
	h.store.items = []storedItem{reviewOf(2, 21, "submitted", "changes_requested", hidden, reviewerLogin, factsAt(0.66))}
	job := h.job(factsAt(3))
	job.git = gitWrapper(t, `for arg in "$@"; do [ "$arg" = `+hidden+` ] && { echo "fatal: unable to access 'https://example.invalid/': Could not resolve host: example.invalid" >&2; exit 128; }; done`)
	err := job.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "git facts failed for "+survivalRepo) {
		t.Fatalf("run = %v, want the repository failed", err)
	}
	if len(h.store.runs) != 1 || h.store.runs[0].OK != 0 || !strings.Contains(h.store.runs[0].Error, "Could not resolve host") || len(h.store.runRows) != 0 {
		t.Fatalf("git_runs = %+v, pull request runs %+v; want one failed run naming the fetch's failure and no pull request read", h.store.runs, h.store.runRows)
	}

	lacking := buildFactsHistory(t)
	lacking.store.items = []storedItem{reviewOf(2, 21, "submitted", "changes_requested", "1234567890123456789012345678901234567890", reviewerLogin, factsAt(0.66))}
	stamp := lacking.run(3)
	if _, ok := lacking.store.fixRow(stamp, 21); ok || len(lacking.store.runs) != 1 || lacking.store.runs[0].OK != 1 {
		t.Fatalf("control: a reviewed commit the remote lacks: fixes %+v, runs %+v; want no fix row and an ok run", lacking.store.fixes, lacking.store.runs)
	}
}

func TestGitFactsCountsAFixWithALineLongerThanAnyBuffer(t *testing.T) {
	t.Parallel()
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	h0 := r.commitOn(c0, factsAt(0.8), "code", map[string]string{"code.go": "package x\n"})
	h1 := r.commit(factsAt(1), "generated", map[string]string{"generated.go": strings.Repeat("x", 65<<20) + "\n"})
	r.pull(5, h1)
	x.github.addPull(5, factsAt(0.8), "open")
	x.store.items = []storedItem{reviewOf(5, 51, "submitted", "changes_requested", h0, reviewerLogin, factsAt(0.9))}
	stamp := x.run(3)
	if got, ok := x.store.fixRow(stamp, 51); !ok || got.Production != 1 || got.NextSHA != h1 {
		t.Fatalf("the fix after review 51 = %+v, %v; want one production line, ending at %s", got, ok, h1)
	}
}

func TestGitFactsCountsACommentBehindLongIndentationAsAComment(t *testing.T) {
	t.Parallel()
	edge := strings.Repeat(" ", 64<<10-2)
	for name, row := range map[string]struct {
		text        string
		want        lineCounts
		description string
	}{
		"indentation over a chunk":          {strings.Repeat(" ", 70<<10) + "// comment\n", lineCounts{comments: 1}, "a comment"},
		"opener split across chunks":        {edge + "// split\n", lineCounts{comments: 1}, "a comment"},
		"a no-break space before //":        {"\u00a0// comment\n", lineCounts{comments: 1}, "a comment"},
		"a no-break space split by a chunk": {edge + "\u00a0// split\n", lineCounts{comments: 1}, "a comment"},
		"control: code behind spaces":       {strings.Repeat(" ", 70<<10) + "x := 1\n", lineCounts{production: 1}, "production"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFactsFixture(t)
			r := x.remote
			c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
			r.push(c0)
			h0 := r.commitOn(c0, factsAt(0.8), "code", map[string]string{"code.go": "package x\n"})
			h1 := r.commit(factsAt(1), "indented", map[string]string{"indented.go": row.text})
			r.pull(5, h1)
			x.github.addPull(5, factsAt(0.8), "open")
			x.store.items = []storedItem{reviewOf(5, 51, "submitted", "changes_requested", h0, reviewerLogin, factsAt(0.9))}
			stamp := x.run(3)
			got, ok := x.store.fixRow(stamp, 51)
			if counts := (lineCounts{documents: got.Documents, comments: got.Comments, tests: got.Tests, production: got.Production}); !ok || counts != row.want {
				t.Fatalf("the fix after review 51 = %+v, %v; want the added line counted as %s", got, ok, row.description)
			}
		})
	}
}
