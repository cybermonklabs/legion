package main

import (
	"context"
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
		1: {Repo: survivalRepo, PR: 1, RunAt: stamp, HeadSHA: h.m1, State: "open"},
		2: {Repo: survivalRepo, PR: 2, RunAt: stamp, HeadSHA: h.p2, State: "open"},
		3: {Repo: survivalRepo, PR: 3, RunAt: stamp, HeadSHA: h.m3, State: "open"},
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
	if !slices.Equal(s.sent, []string{"git_base_commits", "git_merges", "git_pr_runs", "git_conflicts", "git_runs"}) {
		t.Errorf("inserts = %v, want base commits, merges, then pull request runs, conflicts, and the run last", s.sent)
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
	// The control: the store takes the same run's merges, and its git_pr_runs rows follow them.
	h.store.refuse = ""
	h.run(3)
	if i := slices.Index(h.store.sent, "git_pr_runs"); i < 0 || h.store.sent[i-1] != "git_merges" {
		t.Fatalf("control: inserts = %v, want git_pr_runs right after git_merges", h.store.sent)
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
	client.wait = func(_ context.Context, d time.Duration) error {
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
	// One wait is at most maxRateLimitWait, whatever the answer says.
	now := time.Now()
	for _, header := range []http.Header{
		{"Retry-After": {"7200"}},
		{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(3*time.Hour).Unix(), 10)}},
	} {
		if d, limited := rateLimitWait(&http.Response{StatusCode: http.StatusTooManyRequests, Header: header}, now); !limited || d != maxRateLimitWait {
			t.Errorf("rateLimitWait(%v) = %v, %v; want the cap %v", header, d, limited, maxRateLimitWait)
		}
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
