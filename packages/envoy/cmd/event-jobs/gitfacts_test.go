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
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/testexec"
)

// sharedText is shared.txt with its third line set to third.
func sharedText(third string) string { return "s1\ns2\n" + third + "\ns4\ns5\n" }

// factsHistory is the repository most git facts tests read, and its commits:
//
//	c0  main, day -20, before gitBackfillSince: base.txt, shared.txt
//	b1  main, day 1, "Add b1 (#10)": adds b1.txt
//	b2  main, day 2, "Merge pull request #11 from example/b2": shared.txt line 3 to base-2
//	#1  p1 on c0 (day 0.5) adds f1.txt; m1 (day 1.5) merges b1 into it, cleanly
//	#2  p2 on c0 (day 0.6) sets shared.txt line 3 to pr-2, which conflicts with b2
//	#3  p3 on c0 (day 0.7) sets shared.txt line 3 to pr-3; m3 (day 2.5) merges b2 into it, a
//	    conflict resolved to #3's side
//
// GitHub holds #1, #2 and #3 open; the store holds no item of them.
type factsHistory struct {
	*factsFixture
	c0, b1, b2, p1, m1, p2, p3, m3 string
}

func buildFactsHistory(t *testing.T) *factsHistory {
	t.Helper()
	h := &factsHistory{factsFixture: newFactsFixture(t)}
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

func TestGitFactsBackfillReadsEachPullRequestsMergesAndConflicts(t *testing.T) {
	h := buildFactsHistory(t)
	// The controls: the fixture's merges and heads differ where the job's rows must.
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
	// c0 is on the chain but before gitBackfillSince, so the backfill writes no row of it.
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
		// The backfill found the three open pull requests, and the store holds no item of them:
		// each run still reads each and writes its conflict row.
		if got := slices.Sorted(maps.Keys(h.store.conflictsAt(stamp))); !slices.Equal(got, []uint64{1, 2, 3}) {
			t.Fatalf("git_conflicts of the run at day %v = %v, want #1, #2 and #3", day, got)
		}
	}
	// The control: a list from the stored items alone holds none of them.
	items, _ := h.store.pullItems(context.Background(), survivalRepo)
	if got := runList(items, nil); len(got) != 0 {
		t.Fatalf("control: a list from the stored items alone = %+v, want none", got)
	}
}

func TestGitFactsReadsAForwardMergePushedAfterTheLastRunOfAPullRequestThatLanded(t *testing.T) {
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
	// The control: a chain cut at the merge base with the new tip finds no merge, since the tip
	// holds the head.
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
	h := buildFactsHistory(t)
	r := h.remote
	// #4 is stacked on #1's head, merges the base forward, and lands when #1 merges it and then
	// lands by its own merge commit.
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
	// #4's first-parent chain down to its merge base with the base before #1 landed: its own
	// forward merge, and #1's that it was stacked on.
	if got, want := h.store.mergesCurrent(survivalRepo, 4), slices.Sorted(slices.Values([]string{m4, h.m1})); !slices.Equal(got, want) {
		t.Fatalf("#4's current merges = %v, want %v", got, want)
	}
	// #1's first-parent chain holds its merge of #4 and its own forward merge. #4's forward merge
	// is on #1's history only through a second parent, so it is not #1's.
	if got, want := h.store.mergesCurrent(survivalRepo, 1), slices.Sorted(slices.Values([]string{m1c, h.m1})); !slices.Equal(got, want) {
		t.Fatalf("#1's current merges = %v, want %v", got, want)
	}
}

func TestGitFactsReadsAClosedPullRequestOnceMoreAndThenNoMore(t *testing.T) {
	h := buildFactsHistory(t)
	first := h.run(3)
	h.store.items = append(h.store.items, prItem(2, "closed", factsAt(3.2)))

	// A run stops after its merge rows, before its git_pr_runs rows.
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
		// The control: a view that keeps only the rows whose run_at equals the pull request's
		// newest run reads none, since the stopped run's rows replaced them.
		last := h.store.newestRuns(survivalRepo)[pr].RunAt
		if last != first || slices.ContainsFunc(slices.Collect(maps.Values(h.store.mergesFinal(survivalRepo, pr))), func(m gitMergeRow) bool { return m.RunAt == last }) {
			t.Fatalf("control: #%d's merges of its newest completed run %s still read with run_at equal to it", pr, last)
		}
	}
	// The control: a list of the pull requests closed since the last run, the stopped run
	// counting as a run, leaves #2 out.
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
	if got := runList(items, byRun); !slices.ContainsFunc(got, func(p pullState) bool { return p.number == 2 && p.state == "open" }) {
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
	if got := runList(items, nil); len(got) != 1 || got[0].number != 2 || got[0].state != "open" {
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
// after that state's source, the row's state_at, and an open row keeps its state_at.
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
		if got := runList(row.items, row.runs); !slices.Equal(got, row.want) {
			t.Errorf("%s: runList = %+v, want %+v", row.name, got, row.want)
		}
	}
}

func TestGitFactsCountsOnlyTheNewChainAfterAForcePush(t *testing.T) {
	h := buildFactsHistory(t)
	h.run(3)
	if got := h.store.mergesCurrent(survivalRepo, 1); !slices.Equal(got, []string{h.m1}) {
		t.Fatalf("control: #1's current merges = %v, want its forward merge", got)
	}
	// #1 is rebased on b1 and force-pushed: its head holds no merge.
	rebased := h.remote.commitOn(h.b1, factsAt(3.2), "first, rebased", map[string]string{"f1.txt": lines("f1", 1, 3)})
	h.remote.pull(1, rebased)
	h.store.items = append(h.store.items, prItem(1, "open", factsAt(3.2)))
	h.run(4)
	if got := h.store.mergesCurrent(survivalRepo, 1); len(got) != 0 {
		t.Fatalf("#1's current merges after the force-push = %v, want none", got)
	}
	// The control: a count over every row of events.git_merges, the union of the chains seen,
	// keeps the dropped merge.
	if got := h.store.mergesFinal(survivalRepo, 1); len(got) != 1 {
		t.Fatalf("control: every merge row of #1 = %v, want the dropped one", got)
	}
}

func TestGitFactsBisectsTheOnsetOfAConflict(t *testing.T) {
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
	// The control: h0..h1 changes two lines, both comments; a count that takes a comment for
	// production reads 2.
	if diff := r.git(r.work, nil, "diff", "-U0", h0, h1); strings.Count(diff, "\n-// note")+strings.Count(diff, "\n+// note") != 2 {
		t.Fatalf("control: h0..h1 = %q, want one comment line removed and one added", diff)
	}
	stamp := x.run(3)
	want := []gitReturnFixRow{
		{Repo: survivalRepo, PR: 5, ReviewID: 51, Reviewer: reviewerLogin, ReviewedAt: factsAt(0.9).Format(millisLayout),
			ReviewSHA: h0, NextSHA: h1, Comments: 2, RunAt: stamp},
		{Repo: survivalRepo, PR: 5, ReviewID: 52, Reviewer: reviewerLogin, ReviewedAt: factsAt(1.1).Format(millisLayout),
			ReviewSHA: h1, NextSHA: h2, Production: 2, Tests: 1, RunAt: stamp},
	}
	if !reflect.DeepEqual(x.store.fixes, want) {
		t.Fatalf("git_return_fixes = %+v, want %+v", x.store.fixes, want)
	}
	// The control: a classifier that knows no comment opener counts the fix after 51 as 2
	// production lines.
	saved := commentOpeners
	commentOpeners = nil
	read := &repoRead{repo: codeRepository{name: survivalRepo}, dir: filepath.Join(x.workDir, "git-facts", survivalRepo+".git")}
	mutant, ok, err := x.job(factsAt(3)).fixLines(context.Background(), read, h0, h1)
	commentOpeners = saved
	if err != nil || !ok || mutant.production != 2 {
		t.Fatalf("control: the mutant classifier read %+v, %v, %v; want 2 production lines", mutant, ok, err)
	}
}

func TestGitFactsLineClassesFollowTheirRules(t *testing.T) {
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
	x := newFactsFixture(t)
	r := x.remote
	c0 := r.commit(factsAt(-20), "base", map[string]string{"base.txt": "base\n"})
	r.push(c0)
	h6 := r.commitOn(c0, factsAt(0.4), "six", map[string]string{"six.txt": "6\n"})
	h7 := r.commitOn(c0, factsAt(2), "seven", map[string]string{"seven.txt": "7\n"})
	r.pull(6, h6)
	r.pull(7, h7)
	// #6 was approved before the store's first item, which is #6's second approval, and #7 after.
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
	// The controls: a writer that takes the first stored review item reads #6's 62, and one that
	// keeps the first approval it recorded reads #7's 71.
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
	// A later run reads the same reviews again and changes nothing: a dismissal outlives it.
	x.run(5)
	if got := x.store.approvalsFinal(survivalRepo)[61].Dismissed; got != 1 {
		t.Fatalf("61's dismissed = %d after a later run, want 1", got)
	}
}

func TestGitFactsPairsTheOpenPullRequestsOfATreeRoot(t *testing.T) {
	t.Run("PairsUnderOneRoot", func(t *testing.T) {
		h := buildFactsHistory(t)
		h.store.rootsAvailable = true
		h.store.roots = []pullRoot{{survivalRepo, 1, "EXAMPLE-1"}, {survivalRepo, 2, "EXAMPLE-1"}, {survivalRepo, 3, "EXAMPLE-1"},
			{"example-org/other", 4, "EXAMPLE-1"}}
		stamp := h.run(3)
		want := []gitPairConflictRow{
			{Repo: survivalRepo, Root: "EXAMPLE-1", RunAt: stamp, PRA: 1, PRB: 2, Files: []string{}, OpenPRs: 3},
			{Repo: survivalRepo, Root: "EXAMPLE-1", RunAt: stamp, PRA: 1, PRB: 3, Files: []string{}, OpenPRs: 3},
			{Repo: survivalRepo, Root: "EXAMPLE-1", RunAt: stamp, PRA: 2, PRB: 3, Conflicted: 1, Files: []string{"shared.txt"}, OpenPRs: 3},
		}
		if !reflect.DeepEqual(h.store.pairs, want) {
			t.Fatalf("git_pair_conflicts = %+v, want %+v", h.store.pairs, want)
		}
		if !h.remote.handMergeTree(h.p2, h.m3) || h.remote.handMergeTree(h.m1, h.p2) {
			t.Fatal("control: #2 and #3 do not conflict by hand, or #1 and #2 do")
		}
	})
	t.Run("ATreeOverTheLimitReadsUnknown", func(t *testing.T) {
		h := buildFactsHistory(t)
		h.store.rootsAvailable = true
		for n := 100; n <= 100+pairLimit; n++ {
			h.remote.pull(n, h.p1)
			h.github.addPull(n, factsAt(0.9), "open")
			h.store.roots = append(h.store.roots, pullRoot{survivalRepo, uint64(n), "EXAMPLE-2"})
		}
		stamp := h.run(3)
		want := []gitPairConflictRow{{Repo: survivalRepo, Root: "EXAMPLE-2", RunAt: stamp, Files: []string{}, OpenPRs: pairLimit + 1}}
		if !reflect.DeepEqual(h.store.pairs, want) {
			t.Fatalf("git_pair_conflicts = %+v, want one row over the limit", h.store.pairs)
		}
	})
	t.Run("NoTreeWritesNoPairs", func(t *testing.T) {
		h := buildFactsHistory(t)
		h.store.roots = []pullRoot{{survivalRepo, 2, "EXAMPLE-1"}, {survivalRepo, 3, "EXAMPLE-1"}}
		h.run(3)
		if len(h.store.pairs) != 0 || len(h.store.runs) != 1 || h.store.runs[0].OK != 1 {
			t.Fatalf("with no tree: pairs %+v, runs %+v; want no pair and an ok run", h.store.pairs, h.store.runs)
		}
	})
}

func TestGitFactsWritesNoPullRequestRunWhenItsMergesAreRefused(t *testing.T) {
	h := buildFactsHistory(t)
	h.store.refuse = "git_merges"
	var unconfirmed *unconfirmedInsert
	if err := h.job(factsAt(3)).run(context.Background()); !errors.As(err, &unconfirmed) || unconfirmed.table != "git_merges" {
		t.Fatalf("run = %v, want it stopped at the unconfirmed merges insert", err)
	}
	if !slices.Equal(h.store.sent, []string{"git_base_commits", "git_merges"}) || len(h.store.runRows) != 0 || len(h.store.runs) != 0 {
		t.Fatalf("inserts = %v, pull request runs %+v, runs %+v; want none after the refused merges", h.store.sent, h.store.runRows, h.store.runs)
	}
	// The control: the store takes the same run's merges, and its git_pr_runs rows follow them and
	// every other fact of the run.
	h.store.refuse = ""
	h.run(3)
	if got := h.store.sent[2:]; !slices.Equal(got, []string{"git_base_commits", "git_merges", "git_conflicts", "git_pr_runs", "git_runs"}) {
		t.Fatalf("control: inserts = %v, want git_pr_runs after git_merges and the other facts", got)
	}
}

func TestGitFactsRecordsAFailedRepositoryAndReadsTheNext(t *testing.T) {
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

func TestGitFactsBackfillsTheNamedPullRequests(t *testing.T) {
	h := buildFactsHistory(t)
	old := h.remote.commitOn(h.c0, factsAt(-19), "old", map[string]string{"old.txt": "old\n"})
	h.remote.pull(9, old)
	h.github.addPull(9, factsAt(-19), "merged")
	// The control: without the setting the backfill reads only the pull requests GitHub lists
	// as created since gitBackfillSince or open.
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

// TestGitHubClientWaitsOutARateLimit has GitHub refuse a read for its spent primary limit, then
// for a secondary limit, then answer it: the client waits as long as each answer says and reads
// again. The control: a 403 that names no rate limit fails at once.
func TestGitHubClientWaitsOutARateLimit(t *testing.T) {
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
	// One wait is at most maxReserveWait, whatever the answer says.
	now := time.Now()
	for _, header := range []http.Header{
		{"Retry-After": {"7200"}},
		{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(3*time.Hour).Unix(), 10)}},
	} {
		if d, limited := rateLimitWait(&http.Response{StatusCode: http.StatusTooManyRequests, Header: header}, now); !limited || d != maxReserveWait {
			t.Errorf("rateLimitWait(%v) = %v, %v; want the cap %v", header, d, limited, maxReserveWait)
		}
	}
}

// TestGitHubClientWaitsOnceForARefusedReadUnderTheReserve has GitHub refuse a read for its spent
// limit, then answer the read again and the next one without rate headers: the client with a
// reserve waits once, for the refusal, and the reserve does not wait again for the same reset.
func TestGitHubClientWaitsOnceForARefusedReadUnderTheReserve(t *testing.T) {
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

func TestGitFactsRefusesAStoreThatLacksWhatItUses(t *testing.T) {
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

var (
	gitGrant      = regexp.MustCompile(`(?m)^GRANT ([A-Z, ]+) ON events\.(\w+) TO events_git;$`)
	gitTestCreate = regexp.MustCompile(`(?m)^CREATE (?:TABLE IF NOT EXISTS|OR REPLACE VIEW) events\.(\w+)`)
)

// TestGitFactsTestSchemaHoldsWhatTheJobReadsAndWrites sends each read of the job's store to a
// recording server and checks that the test schema creates each object it reads and grants the
// job's login what it reads and writes, and no more.
func TestGitFactsTestSchemaHoldsWhatTheJobReadsAndWrites(t *testing.T) {
	text, err := os.ReadFile("testdata/git_facts_schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	created := map[string]bool{"code_repository_list": true}
	for _, match := range gitTestCreate.FindAllStringSubmatch(string(text), -1) {
		created[match[1]] = true
	}
	var reads, writes []string
	for _, match := range gitGrant.FindAllStringSubmatch(string(text), -1) {
		for privilege := range strings.SplitSeq(match[1], ",") {
			switch strings.TrimSpace(privilege) {
			case "SELECT":
				reads = append(reads, match[2])
			case "INSERT":
				writes = append(writes, match[2])
			default:
				t.Fatalf("the test schema grants events_git %q", privilege)
			}
		}
	}
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(body))
		mu.Unlock()
		if string(body) == mergeReplicas {
			fmt.Fprintln(w, `{"replicas":1}`)
		}
	}))
	t.Cleanup(server.Close)
	store := &clickhouseGitStore{client: telemetry.NewClient(server.URL, telemetry.Login{})}
	ctx, repo := context.Background(), survivalRepo
	calls := map[string]func() error{
		"columns":            func() error { _, err := store.columns(ctx, gitReadTables); return err },
		"readMergeQuorum":    func() error { return store.readMergeQuorum(ctx) },
		"listedRepositories": func() error { _, err := store.listedRepositories(ctx); return err },
		"reviewApps":         func() error { _, err := store.reviewApps(ctx); return err },
		"lastRun":            func() error { _, err := store.lastRun(ctx, repo); return err },
		"pullItems":          func() error { _, err := store.pullItems(ctx, repo); return err },
		"reviewItems":        func() error { _, err := store.reviewItems(ctx, repo); return err },
		"firstItem":          func() error { _, err := store.firstItem(ctx, repo); return err },
		"prRuns":             func() error { _, err := store.prRuns(ctx, repo); return err },
		"conflictStates":     func() error { _, err := store.conflictStates(ctx, repo); return err },
		"storedMerges":       func() error { _, err := store.storedMerges(ctx, repo); return err },
		"returnFixReviews":   func() error { _, err := store.returnFixReviews(ctx, repo); return err },
		"approvals":          func() error { _, err := store.approvals(ctx, repo); return err },
		"pullRoots":          func() error { _, _, err := store.pullRoots(ctx, "EXAMPLE", factsStamp(0)); return err },
	}
	storeType := reflect.TypeFor[gitStore]()
	for i := range storeType.NumMethod() {
		name := storeType.Method(i).Name
		if name == "insert" {
			continue
		}
		call, ok := calls[name]
		if !ok {
			t.Fatalf("gitStore.%s is a read this test does not send", name)
		}
		if err := call(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	read := map[string]bool{}
	for _, sql := range sent {
		for _, table := range eventsTable.FindAllStringSubmatch(sql, -1) {
			read[table[1]] = true
		}
	}
	// events.git_pull_roots is the deployment's tree view, which the job reads where the store has
	// it; the test schema leaves it out, so the container test runs a store with no tree.
	delete(read, "git_pull_roots")
	for table := range read {
		if !created[table] {
			t.Errorf("the store reads events.%s, which the test schema does not create", table)
		}
	}
	if got := slices.Sorted(maps.Keys(read)); !slices.Equal(got, slices.Sorted(slices.Values(gitReadTables))) ||
		!slices.Equal(got, slices.Sorted(slices.Values(reads))) {
		t.Errorf("the store reads %v; the job checks a store for %v; the test schema lets events_git read %v", got, gitReadTables, reads)
	}
	if got := slices.Sorted(maps.Keys(gitWrittenRows)); !slices.Equal(got, slices.Sorted(slices.Values(writes))) {
		t.Errorf("the job writes %v; the test schema lets events_git insert into %v", got, writes)
	}
}

// fixRow answers the events.git_return_fixes row of review id that the run at stamp wrote.
func (f *fakeGitStore) fixRow(stamp string, id uint64) (gitReturnFixRow, bool) {
	for _, row := range f.fixes {
		if row.RunAt == stamp && row.ReviewID == id {
			return row, true
		}
	}
	return gitReturnFixRow{}, false
}

// TestGitFactsKeepsABackfilledFixEndpointOnLaterRuns has a reviewer request changes and then
// approve, both before the store's first item, so the backfill reads both from GitHub. A later run
// with nothing new keeps the fix after the request ending at the approval's commit, as the
// backfill had it. The control: the head, where a run that forgot the approval would end the fix,
// changes production lines.
func TestGitFactsKeepsABackfilledFixEndpointOnLaterRuns(t *testing.T) {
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

// TestGitFactsReadsAClosedPullRequestAgainWhenItsLastFactsWereRefused closes a pull request after
// a fix pushed on a requested change, and has the store refuse the return fixes of the run that
// reads the close. That run writes no git_pr_runs row for it, so the next run reads it again and
// writes the fix. The control: the fix row from before the close ends at the old head.
func TestGitFactsReadsAClosedPullRequestAgainWhenItsLastFactsWereRefused(t *testing.T) {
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

// TestGitHubClientRetriesARateLimitedReadWithTheTokenItHoldsThen rewrites the token file while
// the client waits out a rate limit: the read it sends again carries the new token.
func TestGitHubClientRetriesARateLimitedReadWithTheTokenItHoldsThen(t *testing.T) {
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

// gitWrapper writes an executable that runs script's lines, then the real git with its arguments.
func gitWrapper(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "git")
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"+script+"\nexec git \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestGitFactsFetchesWithTheTokenTheFileHoldsAtEachFetch rewrites the token file between two runs
// of one job: each fetch carries the token the file holds when it starts.
func TestGitFactsFetchesWithTheTokenTheFileHoldsAtEachFetch(t *testing.T) {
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

// TestGitFactsFindsTheOnsetWhenAConflictComesBack has the base bring #1's conflict, revert it, and
// bring it again: the onset is the first commit that conflicts. The control: a bisection of the
// same commits lands on the last one, since the middle ones do not conflict.
func TestGitFactsFindsTheOnsetWhenAConflictComesBack(t *testing.T) {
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

// TestGitFactsFailsTheRepositoryWhenAReviewedCommitCannotBeFetched has the fetch of a reviewed
// commit that only the remote holds fail as a network failure does: the repository fails, so the
// next run reads it again. The control: a reviewed commit the remote does not have is skipped and
// the run is ok.
func TestGitFactsFailsTheRepositoryWhenAReviewedCommitCannotBeFetched(t *testing.T) {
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

// TestGitFactsCountsAFixWithALineLongerThanAnyBuffer has a fix add one line of 65 MiB, longer than
// the 64 MiB a line scanner held: the run reads it as one production line.
func TestGitFactsCountsAFixWithALineLongerThanAnyBuffer(t *testing.T) {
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

// TestGitFactsCountsACommentBehindLongIndentationAsAComment has a fix add one comment line whose
// indentation is longer than the 64 KiB chunk git's patch is read in, one whose `//` is split
// across the chunk's end, one indented with a no-break space (U+00A0, which strings.TrimSpace
// removes), and one whose no-break space a chunk's end splits: each counts as a comment, not
// production. The control: the same fix with code after the indentation counts as production.
func TestGitFactsCountsACommentBehindLongIndentationAsAComment(t *testing.T) {
	// The patch line is "+" and the file line; the reader's chunk is 64 KiB from the line's start,
	// so 64 KiB - 2 spaces put the next byte last in the first chunk.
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
