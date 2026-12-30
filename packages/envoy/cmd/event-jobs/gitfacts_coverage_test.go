package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	leanFile = "Example/Proof.lean"
	leanText = "theorem a : True := trivial\n"
)

func TestCoverageStopsAtTheSettledBound(t *testing.T) {
	t.Parallel()
	w := newCoverageWorld(t)
	w.land(1, 10)
	w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
	w.land(3, 50)
	w.mustRun(60)
	w.want("0..45 complete", "#1 ref_update no_lean_or_rocq_file | #2 ref_update complete")
	if last := w.newest().Segments[0]; w.names[last.Tip] != "#2" || w.names[last.Anchor] != "root" {
		t.Fatalf("the interval runs from %s to %s, want from root to the last settled merge #2", w.names[last.Anchor], w.names[last.Tip])
	}
	w.mustRun(120)
	w.want("0..105 complete", "#1 ref_update no_lean_or_rocq_file | #2 ref_update complete | #3 ref_update no_lean_or_rocq_file")
	if newest := w.newest(); newest.Seq != 2 || newest.BaseVersion != w.store.publications[0].Version || len(w.store.stored) != 3 {
		t.Fatalf("publication %d follows %q with %d facts stored; want number 2 after the first, and each fact written once", newest.Seq, newest.BaseVersion, len(w.store.stored))
	}

	w.land(4, 166)
	w.github.pull(4).mergedAt = minute(164)
	w.mustRun(180)
	if got := w.intervals(); got != "0..164 complete" {
		t.Fatalf("intervals = %s; want the bound at the time of the merge whose log entry is not settled", got)
	}
}

func TestCoverageStartsAtTheFirstLogEntry(t *testing.T) {
	t.Parallel()
	w := newCoverageWorld(t)
	w.land(1, 10)
	w.land(2, 20)
	w.github.activity = w.github.activity[1:]
	w.mustRun(60)
	w.want("0..10+1ms ref_log_gap | 10+1ms..45 complete", "#1 unproven incomplete? | #2 ref_update no_lean_or_rocq_file")
	w.mustRun(120)
	if got := w.intervals(); got != "0..10+1ms ref_log_gap | 10+1ms..105 complete" {
		t.Fatalf("intervals of the next run = %s", got)
	}
}

func TestCoverageListsEveryPullRequest(t *testing.T) {
	t.Parallel()
	four := func(t *testing.T) *coverageWorld {
		w := newCoverageWorld(t)
		w.github.pageSize = 2
		for n, updated := range []int{40, 38, 38, 37} {
			w.land(n+1, 10+5*n)
			w.github.pulls[n].updated = minute(updated)
		}
		return w
	}
	const all = "#1 ref_update no_lean_or_rocq_file | #2 ref_update no_lean_or_rocq_file | #3 ref_update no_lean_or_rocq_file | #4 ref_update no_lean_or_rocq_file"
	swap := func(w *coverageWorld) { w.github.pulls[1], w.github.pulls[2] = w.github.pulls[2], w.github.pulls[1] }
	t.Run("AnUpdateBetweenPagesHidesNone", func(t *testing.T) {
		t.Parallel()
		w := four(t)
		w.github.onRequest = func(kind string, requests int) {
			if kind == "pulls 2" && requests == 2 {
				swap(w)
			}
		}
		w.mustRun(60)
		w.want("0..45 complete", all)
	})
	t.Run("EqualCreationTimes", func(t *testing.T) {
		t.Parallel()
		w := four(t)
		for n := range w.github.pulls {
			w.github.pulls[n].created = minute(-900)
		}
		w.github.onRequest = func(kind string, requests int) {
			if kind == "pulls 2" && requests == 2 {
				swap(w)
			}
		}
		w.mustRun(60)
		w.want("0..45 complete", all)
	})
	t.Run("NeverStable", func(t *testing.T) {
		t.Parallel()
		w := four(t)
		for n := range w.github.pulls {
			w.github.pulls[n].created = minute(-900)
		}
		w.github.onRequest = func(kind string, _ int) {
			if kind == "pulls 2" {
				swap(w)
			}
		}
		w.mustRun(60)
		w.want("0..45 pulls_unstable", "")
	})
	t.Run("ShortLastPage", func(t *testing.T) {
		t.Parallel()
		w := four(t)
		w.github.reportLast = 3
		w.mustRun(60)
		w.want("0..45 pulls_unstable", "")
	})
	t.Run("PastTheLimit", func(t *testing.T) {
		t.Parallel()
		w := four(t)
		w.github.reportLast = maxPullPages + 1
		w.mustRun(60)
		w.want("0..45 pulls_past_limit", "")
	})
	t.Run("ServerErrorOnPageTwo", func(t *testing.T) {
		t.Parallel()
		w := four(t)
		w.github.refuse["pulls 2"] = http.StatusBadGateway
		if err := w.run(60); err == nil || len(w.store.publications) != 0 {
			t.Fatalf("run = %v with %d publications; want an error and none", err, len(w.store.publications))
		}
	})
}

func TestCoverageComparesEveryPassAfterASecondPage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		counts []int
		want   verdict
	}{
		{[]int{100}, verdict{}},
		{[]int{101, 101}, verdict{}},
		{[]int{101, 100, 100}, verdict{}},
		{[]int{101, 100, 101}, pullsUnstable},
		{[]int{101, 102, 103}, pullsUnstable},
	} {
		t.Run(fmt.Sprint(c.counts), func(t *testing.T) {
			t.Parallel()
			server := newCoverageGitHub(t, coverageRepo)
			var all []coveragePull
			for n := 1; n <= slices.Max(c.counts); n++ {
				all = append(all, coveragePull{number: n, base: "main", baseID: coverageID, sha: strconv.Itoa(n), created: minute(n), updated: minute(n), mergedAt: minute(n)})
			}
			passes := 0
			server.onRequest = func(request string, _ int) {
				if request == "pulls 1" {
					server.pulls = all[:c.counts[min(passes, len(c.counts)-1)]]
					passes++
				}
			}
			client := newGitHubClient(server.server.URL, "", server.server.Client().Transport)
			pulls, unread, err := client.allPulls(t.Context(), coverageRepo, minute(1000))
			if err != nil || unread != c.want || passes != len(c.counts) {
				t.Fatalf("allPulls = %d pull requests, %v, %v after %d passes; want %v after %d", len(pulls), unread, err, passes, c.want, len(c.counts))
			}
			if want := c.counts[len(c.counts)-1]; unread == (verdict{}) && len(pulls) != want {
				t.Fatalf("%d pull requests listed, want the %d of the last pass", len(pulls), want)
			}
		})
	}
}

func TestCoverageJoinsTheRefLogAcrossPages(t *testing.T) {
	t.Parallel()
	w := newCoverageWorld(t)
	w.github.pageSize = 2
	for n := range 4 {
		w.land(n+1, 10*(n+1))
	}
	w.github.activity = slices.Delete(w.github.activity, 2, 3)
	w.mustRun(60)
	w.want("0..10+1ms complete | 10+1ms..40 ref_log_gap | 40..45 complete",
		"#1 ref_update no_lean_or_rocq_file | #2 unproven incomplete? | #3 unproven incomplete? | #4 ref_update no_lean_or_rocq_file")
}

func (w *coverageWorld) pushMerge(name string, at int) (sha, head string) {
	w.t.Helper()
	before := w.tip
	sha, head = w.mergeCommit(name, at, map[string]string{"notes/" + name + ".md": "text\n"})
	w.enter(refPush, before, w.tip, at)
	w.write(w.source(w.tip, before, noProofs(), at+1))
	return w.tip, head
}

func TestCoverageInvalidatesAChangedMerge(t *testing.T) {
	t.Parallel()
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update no_lean_or_rocq_file"
	t.Run("Late", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		sha, head := w.pushMerge("pushed", 20)
		w.mustRun(60)
		w.want("0..45 complete", one)
		w.list(5, sha, 20).head = head
		w.mustRun(120)
		w.want("0..45 late_merge | 45..105 complete", one+" | pushed unproven incomplete?")
		w.mustRun(180)
		w.want("0..165 complete", one+" | pushed merge_commit no_lean_or_rocq_file")
	})
	t.Run("Moved", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.land(2, 20)
		w.mustRun(60)
		w.store.registry = append(w.store.registry, registration{Version: 2, Project: coverageProject, Repository: coverageRepo, FormerNames: []string{}, Start: stampOf(minute(0))})
		w.mustRun(120)
		w.want("0..45 complete | 45..105 complete", one+" | "+two)
		w.github.pull(2).mergedAt = minute(70)
		w.mustRun(180)
		w.want("0..45 merge_changed | 45..105 merge_changed | 105..165 complete", one+" | #2 unproven incomplete?")
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two)
	})
	t.Run("Missing", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.land(2, 20)
		w.land(3, 30)
		w.mustRun(60)
		w.github.pulls = slices.Delete(w.github.pulls, 1, 2)
		w.mustRun(120)
		w.want("0..45 merge_missing | 45..105 complete", one+" | #3 ref_update no_lean_or_rocq_file")
		w.mustRun(180)
		w.want("0..10+1ms complete | 10+1ms..30 pull_not_listed | 30..165 complete", one+" | #3 ref_update no_lean_or_rocq_file")
	})
	t.Run("StoredCloseDisagrees", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.land(2, 20)
		w.mustRun(60)
		w.store.closed = []storedClose{{Number: 1, SHA: w.github.pull(1).sha, Branch: "main", Merged: 1, MergedAt: stampOf(minute(10))}}
		w.mustRun(120)
		w.want("0..105 complete", one+" | "+two)
		w.store.closed = append(w.store.closed, storedClose{Number: 2, SHA: w.github.pull(1).sha, Branch: "main", Merged: 1, MergedAt: stampOf(minute(20))})
		w.mustRun(180)
		w.want("0..105 merge_changed | 105..165 complete", one+" | "+two)
		w.store.closed = []storedClose{{Number: 9, SHA: "elsewhere", Branch: "main", Merged: 1, MergedAt: stampOf(minute(30))}}
		w.mustRun(240)
		w.want("0..20+1ms complete | 20+1ms..105 pull_not_listed | 105..225 complete", one+" | "+two)
		w.store.closed = []storedClose{{Number: 9, SHA: "elsewhere", Branch: "main", Merged: 1, MergedAt: stampOf(minute(130))}}
		w.mustRun(300)
		w.want("0..105 complete | 105..225 late_merge | 225..285 complete", one+" | "+two)
	})
}

func TestCoverageDropsNoFactOfACompleteInterval(t *testing.T) {
	t.Parallel()
	const one, three = "#1 ref_update no_lean_or_rocq_file", "#3 ref_update no_lean_or_rocq_file"
	for name, c := range map[string]struct {
		second func(w *coverageWorld) string
		reason string
	}{
		"Merge": {func(w *coverageWorld) string { return w.land(2, 20) }, "pull_conflict"},
		"DirectPush": {func(w *coverageWorld) string {
			before := w.tip
			sha := w.commit("direct", 20, map[string]string{leanFile: leanText})
			w.enter(refPush, before, sha, 20)
			w.write(w.source(sha, before, provenFile(leanFile, 0, 1), 21))
			return sha
		}, "commit_unattributed"},
	} {
		t.Run("ASecondClaimOnA"+name, func(t *testing.T) {
			t.Parallel()
			w := newCoverageWorld(t)
			w.land(1, 10)
			sha := c.second(w)
			w.land(3, 30)
			w.mustRun(60)
			w.list(7, sha, 30).base = "dev"
			w.mustRun(120)
			w.want("0..45 merge_changed | 45..105 complete", one+" | "+three)
			for _, at := range []int{180, 240} {
				w.mustRun(at)
				w.want("0..10+1ms complete | 10+1ms..45 "+c.reason+" | 45.."+strconv.Itoa(at-15)+" complete", one+" | "+three)
			}
		})
	}
	t.Run("AnUpdateTheLogLost", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.mustRun(60)
		before := w.tip
		direct := w.commit("direct", 55, map[string]string{leanFile: leanText})
		w.enter(refPush, before, direct, 55)
		w.write(w.source(direct, before, provenFile(leanFile, 0, 1), 56))
		w.land(3, 108)
		w.github.activity = w.github.activity[len(w.github.activity)-1:]
		w.mustRun(120)
		w.want("0..45 complete", one)
		w.mustRun(180)
		w.want("0..45 complete | 45..165 ref_log_gap", one+" | #3 unproven incomplete?")
	})
	t.Run("AnUnsettledUpdateTheLogStartsWith", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		before := w.tip
		direct := w.commit("direct", 50, map[string]string{leanFile: leanText})
		w.enter(refPush, before, direct, 50)
		w.write(w.source(direct, before, provenFile(leanFile, 0, 1), 51))
		w.github.activity = w.github.activity[1:]
		w.mustRun(60)
		w.want("0..45 ref_log_gap", "")
		w.land(3, 70)
		w.github.activity = w.github.activity[1:]
		w.mustRun(120)
		w.want("0..70+1ms ref_log_gap | 70+1ms..105 complete", "#3 unproven incomplete?")
		w.mustRun(180)
		for _, s := range w.newest().Segments {
			if s.State == complete && s.holds(stampOf(minute(50))) {
				t.Fatalf("intervals = %s; want the time of the push that the log lost never complete", w.intervals())
			}
		}
	})
	t.Run("ACloseAtAnotherTimeThanItsCommit", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		before := w.land(2, 40)
		sha := w.commit("unlisted", 50, map[string]string{"notes.md": "text"})
		w.enter(refPush, before, sha, 50)
		w.store.closed = []storedClose{{Number: 9, SHA: sha, Branch: "main", Merged: 1, MergedAt: stampOf(minute(30))}}
		for _, at := range []int{120, 180, 240} {
			w.mustRun(at)
			for _, s := range w.newest().Segments {
				if s.State == complete && s.holds(stampOf(minute(30))) {
					t.Fatalf("intervals = %s; want the time of a close that GitHub does not list never complete", w.intervals())
				}
			}
		}
	})
}

func TestCoverageFollowsTheBranch(t *testing.T) {
	t.Parallel()
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update no_lean_or_rocq_file"
	t.Run("ForcePush", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		first := w.land(1, 10)
		second := w.land(2, 20)
		w.mustRun(60)
		w.tip = first
		rewritten := w.commit("rewritten", 70, map[string]string{"notes/rewritten.md": "text\n"})
		w.enter(refForcePush, second, rewritten, 70)
		w.mustRun(120)
		w.want("0..45 history_rewritten | 45..105 history_rewritten", one)
		w.land(4, 110)
		w.mustRun(180)
		w.want("0..10+1ms complete | 10+1ms..105 history_rewritten | 105..165 complete", one+" | #4 ref_update no_lean_or_rocq_file")
	})
	t.Run("DefaultBranchSwitched", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.mustRun(60)
		w.git("", "-C", w.bare, "update-ref", "refs/heads/dev", w.tip)
		w.github.branch = "dev"
		w.github.otherRefs = map[string][]refEntry{"refs/heads/dev": {{id: 900, kind: refCreated, before: noCommit, after: w.tip, at: minute(50)}}}
		w.mustRun(120)
		w.want("0..50+1ms ref_log_gap | 50+1ms..105 complete | 0..45 ref_changed", one)
		if newest := w.newest(); newest.Ref != "refs/heads/dev" || newest.Segments[2].Ref != mainRef {
			t.Fatalf("the publication names %s and its last interval %s", newest.Ref, newest.Segments[2].Ref)
		}
	})
	t.Run("AnotherRepository", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		before := w.tip
		first := w.land(1, 10)
		w.mustRun(60)
		w.github.id, w.id = coverageID+1, coverageID+1
		w.github.pulls[0].baseID = coverageID + 1
		w.mustRun(120)
		if got := w.intervals(); got != "0..45 repository_id_changed | 0..10 complete" {
			t.Fatalf("intervals = %s; want the walk to stop before the merge that has no row of its own repository", got)
		}
		w.write(under("example-org/former-proofs", w.source(first, before, noProofs(), 130)))
		w.store.registry[0].FormerNames = []string{"example-org/former-proofs"}
		w.mustRun(180)
		if got := w.intervals(); got != "0..45 repository_id_changed | 0..165 complete" {
			t.Fatalf("intervals = %s; want the whole time once the repository's own row is there", got)
		}
	})
	t.Run("Recreated", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.mustRun(60)
		w.enter(refDeleted, w.tip, noCommit, 70)
		w.enter(refCreated, noCommit, w.tip, 71)
		w.mustRun(120)
		w.want("0..45 ref_recreated | 45..105 ref_recreated", one)
		w.land(2, 110)
		w.mustRun(180)
		w.want("0..45 complete | 45..105 ref_recreated | 105..165 complete", one+" | "+two)
	})
}

func TestCoverageProvesTheChangeOfAPullRequest(t *testing.T) {
	t.Parallel()
	rebased := func(t *testing.T, kind string) (w *coverageWorld, root, first, last string) {
		w = newCoverageWorld(t)
		root = w.tip
		first = w.commit("a", 8, map[string]string{leanFile: leanText})
		last = w.commit("b", 9, map[string]string{"notes/b.md": "text\n"})
		w.enter(kind, root, last, 10)
		w.list(1, last, 10)
		w.write(w.source(first, root, provenFile(leanFile, 0, 1), 11))
		w.write(w.source(last, first, noProofs(), 11))
		w.land(2, 20)
		return w, root, first, last
	}
	t.Run("RebaseOfTwoCommits", func(t *testing.T) {
		t.Parallel()
		w, root, _, last := rebased(t, refPullMerge)
		w.mustRun(60)
		w.want("0..45 complete", "#2 ref_update no_lean_or_rocq_file | b ref_update incomplete?")
		w.write(w.source(last, root, provenFile(leanFile, 0, 1), 70))
		w.mustRun(120)
		w.want("0..45 proof_changed | 45..105 complete", "#2 ref_update no_lean_or_rocq_file | b ref_update complete")
		for _, f := range w.store.stored {
			if f.SHA == last && f.FirstParent != root {
				t.Errorf("the rebased pull request's change starts after %s, want after %s", w.names[f.FirstParent], w.names[root])
			}
		}
	})
	t.Run("RebaseWithoutABoundary", func(t *testing.T) {
		t.Parallel()
		w, _, _, _ := rebased(t, refPush)
		w.mustRun(60)
		w.want("0..20 change_boundary_unknown | 20..45 complete", "#2 ref_update no_lean_or_rocq_file | b unproven incomplete?")
		w.mustRun(120)
		w.want("0..20 change_boundary_unknown | 20..105 complete", "#2 ref_update no_lean_or_rocq_file | b unproven incomplete?")
	})
	queued := func(t *testing.T, extra bool) *coverageWorld {
		w := newCoverageWorld(t)
		root := w.tip
		for n, name := range []string{"x", "y"} {
			before := w.tip
			sha := w.commit(name, 9, map[string]string{"notes/" + name + ".md": "text\n"})
			w.list(n+1, sha, 10)
			w.write(w.source(sha, before, noProofs(), 11))
		}
		if extra {
			w.commit("z", 9, map[string]string{"notes/z.md": "text\n"})
		}
		w.enter(refQueueMerge, root, w.tip, 10)
		w.land(3, 20)
		return w
	}
	t.Run("QueueBatch", func(t *testing.T) {
		t.Parallel()
		w := queued(t, false)
		w.mustRun(60)
		w.want("0..45 complete", "#3 ref_update no_lean_or_rocq_file | x single_commit no_lean_or_rocq_file | y single_commit no_lean_or_rocq_file")
	})
	t.Run("QueueBatchWithAnUnnamedCommit", func(t *testing.T) {
		t.Parallel()
		w := queued(t, true)
		w.mustRun(60)
		w.want("0..20 change_boundary_unknown | 20..45 complete", "#3 ref_update no_lean_or_rocq_file | x unproven incomplete? | y unproven incomplete?")
	})
}

func TestCoverageKeepsOtherRefsApart(t *testing.T) {
	t.Parallel()
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update no_lean_or_rocq_file"
	for _, test := range []struct {
		name, intervals, facts string
		change                 func(w *coverageWorld)
	}{
		{"AnotherRef", "0..45 complete", one + " | " + two, func(w *coverageWorld) { w.list(7, "off-chain", 15).base = "dev" }},
		{"UnknownRef", "0..10+1ms complete | 10+1ms..20 pull_base_unknown | 20..45 complete", one + " | " + two,
			func(w *coverageWorld) { w.list(7, "off-chain", 15).base = "" }},
		{"ThisRefOffTheChain", "0..10+1ms complete | 10+1ms..20 merge_off_chain | 20..45 complete", one + " | " + two,
			func(w *coverageWorld) { w.list(7, "off-chain", 15) }},
		{"AnotherRefWithThisRefsMerge", "0..10+1ms complete | 10+1ms..45 pull_conflict", one, func(w *coverageWorld) { w.github.pull(2).base = "dev" }},
		{"TwoPullRequestsForOneCommit", "0..10+1ms complete | 10+1ms..45 pull_conflict", one, func(w *coverageWorld) { w.list(7, w.tip, 20) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newCoverageWorld(t)
			w.land(1, 10)
			w.land(2, 20)
			test.change(w)
			w.mustRun(60)
			w.want(test.intervals, test.facts)
		})
	}
}

func TestCoverageAttributesDirectPushes(t *testing.T) {
	t.Parallel()
	pushed := func(t *testing.T, name string, merge bool) *coverageWorld {
		w := newCoverageWorld(t)
		w.land(1, 10)
		before := w.tip
		text := map[string]string{leanFile: leanText}
		sha := ""
		if merge {
			sha, _ = w.mergeCommit(name, 20, text)
		} else {
			sha = w.commit(name, 20, text)
		}
		w.enter(refPush, before, sha, 20)
		w.write(w.source(sha, before, provenFile(leanFile, 0, 1), 21))
		w.land(3, 30)
		w.land(4, 40)
		return w
	}
	const merges = "#1 ref_update no_lean_or_rocq_file | #3 ref_update no_lean_or_rocq_file | #4 ref_update no_lean_or_rocq_file"
	for _, merge := range []bool{false, true} {
		w := pushed(t, "direct", merge)
		w.mustRun(60)
		w.want("0..45 complete", merges+" | direct push complete")
		w.mustRun(120)
		w.want("0..105 complete", merges+" | direct push complete")
	}
	w := pushed(t, "direct", false)
	w.github.activity = slices.Delete(w.github.activity, 3, 4)
	w.mustRun(60)
	w.want("0..10+1ms complete | 10+1ms..45 commit_unattributed", "#1 ref_update no_lean_or_rocq_file | #3 unproven incomplete? | #4 unproven incomplete?")
}

func TestCoverageFollowsTheRegistry(t *testing.T) {
	t.Parallel()
	const one, three = "#1 ref_update no_lean_or_rocq_file", "#3 ref_update no_lean_or_rocq_file"
	row := func(version uint32, repository string, start int, former ...string) registration {
		return registration{Version: version, Project: coverageProject, Repository: repository, FormerNames: append([]string{}, former...), Start: stampOf(minute(start))}
	}
	begin := func(t *testing.T) *coverageWorld {
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.mustRun(60)
		w.land(3, 50)
		return w
	}
	versions := func(w *coverageWorld) (versions []uint32) {
		for _, s := range w.newest().Segments {
			versions = append(versions, s.RegistrationVersion)
		}
		return versions
	}
	t.Run("UnrelatedEdit", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, row(2, coverageRepo, 0), row(2, "example-org/other", 5))
		w.mustRun(120)
		w.want("0..45 complete | 45..105 complete", one+" | "+three)
		if got := versions(w); !slices.Equal(got, []uint32{1, 2}) || w.newest().RegistrationVersion != 2 {
			t.Fatalf("intervals of registry versions %v; want each to keep the version of its own walk", got)
		}
	})
	t.Run("RemovedAndAddedBetweenRuns", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, row(2, "example-org/other", 5), row(3, coverageRepo, 0))
		w.mustRun(120)
		w.want("0..45 registration_changed | 45..105 complete", one+" | "+three)
	})
	t.Run("Removed", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, row(2, "example-org/other", 5))
		w.mustRun(120)
		w.want("0..45 registration_changed", one)
		if newest := w.newest(); newest.RepositoryID != nil || newest.Ref != "" || len(w.github.requests) != 0 {
			t.Fatalf("a removed repository names ID %v and ref %q after %d GitHub requests", newest.RepositoryID, newest.Ref, len(w.github.requests))
		}
		w.mustRun(180)
		if got := len(w.store.publications); got != 2 {
			t.Fatalf("%d publications; want none for a repository already invalidated", got)
		}
		w.store.registry = append(w.store.registry, row(3, coverageRepo, 0))
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+three)
	})
	t.Run("LaterStart", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, row(2, coverageRepo, 15))
		w.mustRun(120)
		w.want("15..45 registration_changed | 45..105 complete", three)
		w.mustRun(180)
		w.want("15..165 complete", three)
	})
	t.Run("LaterStartInsideAPush", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		before := w.tip
		direct := w.commit("direct", 15, map[string]string{leanFile: leanText})
		w.write(w.source(direct, before, provenFile(leanFile, 0, 1), 17))
		sha, merged := w.mergeCommit("#2", 14, map[string]string{"notes.md": "text"})
		w.list(2, sha, 14).head = merged
		w.write(w.source(sha, direct, noProofs(), 17))
		w.enter(refPush, before, sha, 16)
		w.mustRun(60)
		w.want("0..45 complete", "#2 merge_commit no_lean_or_rocq_file | direct push complete")
		w.store.registry = append(w.store.registry, row(2, coverageRepo, 15))
		w.mustRun(120)
		for _, at := range []int{180, 240} {
			w.mustRun(at)
			w.want("15.."+strconv.Itoa(at-15)+" complete", "direct push complete")
			if anchor := w.newest().Segments[0].Anchor; anchor != before {
				t.Fatalf("the interval starts after %s; want the commit before the push, as its direct commit is in the interval", w.names[anchor])
			}
		}
	})
	t.Run("LaterStartMovesTheAnchor", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, row(2, coverageRepo, 15))
		w.mustRun(120)
		for _, at := range []int{180, 240} {
			w.mustRun(at)
			w.want("15.."+strconv.Itoa(at-15)+" complete", three)
			if anchor := w.newest().Segments[0].Anchor; w.names[anchor] != "#1" {
				t.Fatalf("the interval starts after %s; want #1, the last merge before the new start", w.names[anchor])
			}
		}
	})
	for name, c := range map[string]struct {
		times  [2]int
		anchor string
		facts  string
	}{
		"FirstMergeBefore": {[2]int{14, 16}, "#1", "#2 single_commit complete"},
		"LastMergeBefore":  {[2]int{16, 14}, "root", "#1 single_commit complete"},
		"BothBefore":       {[2]int{13, 14}, "#2", ""},
	} {
		t.Run("LaterStartInsideAQueueBatch/"+name, func(t *testing.T) {
			t.Parallel()
			w := newCoverageWorld(t)
			before := w.tip
			for n, at := range c.times {
				parent := w.tip
				sha := w.commit("#"+strconv.Itoa(n+1), 16, map[string]string{leanFile: leanText + strconv.Itoa(n)})
				w.list(n+1, sha, at)
				w.write(w.source(sha, parent, provenFile(leanFile, 1, 1), 17))
			}
			w.enter(refQueueMerge, before, w.tip, 16)
			w.mustRun(60)
			w.store.registry = append(w.store.registry, row(2, coverageRepo, 15))
			w.mustRun(120)
			for _, at := range []int{180, 240, 300} {
				w.mustRun(at)
				w.want("15.."+strconv.Itoa(at-15)+" complete", c.facts)
				if anchor := w.newest().Segments[0].Anchor; w.names[anchor] != c.anchor {
					t.Fatalf("the interval starts after %s; want %s", w.names[anchor], c.anchor)
				}
			}
		})
	}
	t.Run("EarlierStart", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, row(2, coverageRepo, -30))
		w.mustRun(120)
		w.want("-30..0 registration_changed | 0..45 registration_changed | 45..105 complete", one+" | "+three)
		w.mustRun(180)
		w.want("-30..165 complete", one+" | "+three)
	})
	t.Run("ListedTwice", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, row(2, coverageRepo, 0), row(2, coverageRepo, 5))
		w.mustRun(120)
		w.want("0..45 registration_ambiguous | 45..105 registration_ambiguous", one)
	})
	const renamed = "example-org/renamed-proofs"
	rename := func(t *testing.T, w *coverageWorld) {
		t.Helper()
		w.rename(renamed)
	}
	t.Run("RenamedOnGitHubFirst", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.github.name = renamed
		w.mustRun(120)
		w.want("0..45 name_not_current | 45..105 name_not_current", one)
		rename(t, w)
		w.store.registry = append(w.store.registry, row(2, renamed, 0, coverageRepo))
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+three)
		if newest := w.newest(); newest.Repo != renamed || newest.Seq != 1 || newest.BaseVersion != w.store.publications[1].Version {
			t.Fatalf("publication %d of %s follows %q; want number 1 of the new name after the old name's newest", newest.Seq, newest.Repo, newest.BaseVersion)
		}
	})
	t.Run("RenamedWithAnUnusableBase", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		rename(t, w)
		w.store.registry = append(w.store.registry, row(2, renamed, 0, coverageRepo))
		w.store.fault = "facts_differ"
		w.mustRun(120)
		w.want("0..105 publication_unusable", one+" | "+three)
		if newest := w.newest(); newest.Repo != renamed || newest.Seq != 1 || newest.BaseVersion != "" {
			t.Fatalf("publication %d of %s follows %q; want number 1 of the new name as a new start", newest.Seq, newest.Repo, newest.BaseVersion)
		}
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+three)
	})
	t.Run("RenamedBack", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		rename(t, w)
		w.store.registry = append(w.store.registry, row(2, renamed, 0, coverageRepo))
		first, before := w.names[w.tip], w.tip
		w.mustRun(120)
		w.want("0..45 complete | 45..105 complete", one+" | "+three)
		again := w.store.sources[0][slices.IndexFunc(w.store.sources[0], func(s sourceRow) bool { return s.SHA == before })]
		again.RunAt = stampOf(minute(130))
		w.write(again)
		w.mustRun(180)
		w.github.asked, w.github.name = coverageRepo, coverageRepo
		w.store.registry = append(w.store.registry, row(3, coverageRepo, 0, renamed))
		w.mustRun(240)
		w.want("0..225 publication_unusable", one+" | "+three)
		newest := w.newest()
		if newest.Seq != 2 || newest.BaseVersion != "" {
			t.Fatalf("publication %d follows %q; want number 2 of the old name as a new start", newest.Seq, newest.BaseVersion)
		}
		for _, f := range newest.Facts {
			if n := slices.IndexFunc(w.store.stored, func(s storedFact) bool { return s.FactID == f.FactID }); w.store.stored[n].Version != newest.Version {
				t.Fatalf("the new start carries a fact of %s", w.store.stored[n].Version)
			}
		}
		w.forget(before)
		again.RunAt, again.proofResult = stampOf(minute(125)), provenFile(leanFile, 1, 1)
		w.write(again)
		wantRefusal(t, w.run(300), "proofs_conflict")
		if got := w.intervals(); !strings.Contains(got, "proofs_conflict") {
			t.Fatalf("intervals = %s; want a conflict for %s, whose result of minute 130 was published under the other name", got, first)
		}
		w.forget(before)
		again.RunAt = stampOf(minute(310))
		w.write(again)
		w.mustRun(360)
		w.mustRun(420)
		w.want("0..405 complete", one+" | #3 ref_update complete")
	})
	t.Run("RenamedWhileTheFormerNameIsPublished", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		rename(t, w)
		w.store.registry = append(w.store.registry, row(2, renamed, 0, coverageRepo))
		w.store.onCommit = func() {
			w.store.onCommit = nil
			next, claim := w.store.publications[0], w.store.claims[0]
			next.Seq, next.BaseVersion, next.Version = 2, next.Version, "00000000-0000-4000-8000-000000000002"
			claim.Seq, claim.BaseVersion, claim.Version = 2, next.BaseVersion, next.Version
			w.store.publications, w.store.claims = append(w.store.publications, next), append(w.store.claims, claim)
		}
		wantRefusal(t, w.run(120), "the former name has number 2")
		if len(w.store.publications) != 2 {
			t.Fatalf("%d publications; want none under the new name", len(w.store.publications))
		}
		w.mustRun(180)
		w.want("0..45 complete | 45..165 complete", one+" | "+three)
		if newest := w.newest(); newest.Seq != 1 || newest.BaseVersion != w.store.publications[1].Version {
			t.Fatalf("publication %d follows %q; want number 1 after the second one of the former name", newest.Seq, newest.BaseVersion)
		}
	})
	t.Run("AFormerNameThatIsNoLongerListed", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		rename(t, w)
		w.store.registry = append(w.store.registry, row(2, renamed, 0, coverageRepo))
		w.mustRun(120)
		w.want("0..45 complete | 45..105 complete", one+" | "+three)
		w.store.registry = append(w.store.registry, row(3, renamed, 0))
		w.job.coverage.repositories = []string{renamed}
		for _, again := range slices.Clone(w.store.sources[0]) {
			again.Repo, again.RunAt = renamed, stampOf(minute(130))
			w.write(again)
		}
		w.mustRun(180)
		w.want("0..45 registration_changed | 45..105 registration_changed | 105..165 complete", one+" | "+three)
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+three)
		if got := versions(w); !slices.Equal(got, []uint32{3}) {
			t.Fatalf("intervals of registry versions %v; want the walk under the newest one alone", got)
		}
	})
	t.Run("AnotherRepositoryTakesTheFormerName", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		rename(t, w)
		w.store.registry = append(w.store.registry, row(2, renamed, 0, coverageRepo))
		w.mustRun(120)
		w.store.registry = append(w.store.registry, row(3, renamed, 0, coverageRepo), row(3, coverageRepo, 5))
		w.job.coverage.repositories = []string{renamed}
		w.mustRun(180)
		w.want("0..45 complete | 45..105 complete | 105..165 complete", one+" | "+three)
	})
	t.Run("AnotherRepositoryUnderTheFormerName", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		rename(t, w)
		w.github.id = coverageID + 1
		w.store.registry = append(w.store.registry, row(2, renamed, 0, coverageRepo))
		w.mustRun(120)
		if newest := w.newest(); newest.BaseVersion != "" || *newest.Segments[0].RepositoryID != coverageID+1 {
			t.Fatalf("publication follows %q with ID %d; want a start of its own", newest.BaseVersion, *newest.Segments[0].RepositoryID)
		}
	})
}

func TestCoverageWithholdsARepositoryThatAnotherProjectNames(t *testing.T) {
	t.Parallel()
	const moved = "MOVED"
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	const refused = "0..165 published_elsewhere"
	for name, c := range map[string]struct {
		tied             bool
		intervals, facts string
	}{
		"OlderResult":  {false, "0..105 proofs_conflict | 105..165 complete", one + " | #2 ref_update incomplete?"},
		"TiedConflict": {true, "0..10+1ms complete | 10+1ms..165 proofs_conflict", one + " | #2 ref_update incomplete"},
	} {
		begin := func(t *testing.T) *coverageWorld {
			w := newCoverageWorld(t)
			lose := w.forget
			if c.tied {
				lose = func(string) { w.store.compact() }
			}
			w.losesTheNewestResult(t, c.tied, lose)
			return w
		}
		t.Run(name+"AfterAMove", func(t *testing.T) {
			t.Parallel()
			w := begin(t)
			w.store.registry = append(w.store.registry, w.registered(2, moved, w.repo))
			err := w.run(180)
			former := w.store.newest(coverageStream{coverageProject, w.repo})
			w.project = moved
			w.want(refused, "")
			if err != nil {
				t.Fatal(err)
			}
			if newest := w.newest(); newest.Seq != 1 || newest.BaseVersion != "" || newest.RepositoryID == nil {
				t.Fatalf("the new project's publication is number %d after %q for ID %v; want its first, for the repository", newest.Seq, newest.BaseVersion, newest.RepositoryID)
			}
			w.mustRun(240)
			w.want("0..225 published_elsewhere", "")
			if last := w.store.newest(coverageStream{coverageProject, w.repo}); last.Seq != former.Seq {
				t.Fatalf("the former project publishes number %d after %d; want nothing more of it", last.Seq, former.Seq)
			}
		})
		t.Run(name+"AfterAMoveWithANewName", func(t *testing.T) {
			t.Parallel()
			w := begin(t)
			const renamed = "example-org/moved"
			w.rename(renamed)
			w.store.registry = append(w.store.registry, w.registered(2, moved, renamed, w.repo))
			err := w.run(180)
			w.project = moved
			w.want(refused, "")
			if err != nil {
				t.Fatal(err)
			}
		})
		t.Run(name+"WhileBothRegisterIt", func(t *testing.T) {
			t.Parallel()
			w := begin(t)
			w.store.registry = []registration{w.registered(1, coverageProject, w.repo), w.registered(1, moved, w.repo)}
			wantRefusal(t, w.run(180), "proofs_conflict")
			w.mustRun(240)
			w.want("0..225 published_elsewhere", "")
			for version := uint32(2); version < 4; version++ {
				corrected := w.registered(version, coverageProject, w.repo)
				if version == 3 {
					corrected.Start = stampOf(minute(60))
				}
				w.store.registry = append(w.store.registry, corrected)
				w.mustRun(180 + 60*int(version))
				if got := w.intervals(); strings.Contains(got, complete) || !strings.Contains(got, "published_elsewhere") {
					t.Errorf("after version %d gives the repository to one project its intervals are %s, want none complete", version, got)
				}
			}
			w.project = moved
			if got := w.newest(); len(got.Segments) != 1 || got.Segments[0].Reason != "published_elsewhere" {
				t.Errorf("the other project publishes %+v, want one interval published_elsewhere", got.Segments)
			}
		})
		t.Run(name+"WithoutAMove", func(t *testing.T) {
			t.Parallel()
			w := begin(t)
			wantRefusal(t, w.run(180), "proofs_conflict")
			w.want(c.intervals, c.facts)
		})
	}
	begin := func(t *testing.T) *coverageWorld {
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
		w.mustRun(60)
		w.want("0..45 complete", one+" | "+two)
		return w
	}
	elsewhere := func(w *coverageWorld, id uint64) coverageFactRow {
		return coverageFactRow{Project: moved, RepositoryID: id, SHA: "another", Kind: kindConflict, Evidence: resultIncomplete}
	}
	t.Run("InBothProjects", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.registry = append(w.store.registry, w.registered(2, coverageProject, w.repo), w.registered(2, moved, w.repo))
		w.mustRun(120)
		w.mustRun(180)
		for _, w.project = range []string{coverageProject, moved} {
			w.want(refused, "")
		}
	})
	t.Run("AConflictThatNoPublicationNames", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.conflicts = append(w.store.conflicts, elsewhere(w, uint64(w.id)))
		w.mustRun(180)
		w.want(refused, "")
	})
	t.Run("AnotherRepositoryOfTheOtherProject", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.conflicts = append(w.store.conflicts, elsewhere(w, uint64(w.id)+1))
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two)
	})
	t.Run("AFormerRepositoryOfTheName", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.conflicts = append(w.store.conflicts, elsewhere(w, uint64(w.id)))
		w.id += 7
		w.github.id = w.id
		w.mustRun(180)
		w.want(refused, "")
	})
	t.Run("TheViewRefusesTheBase", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.fault = "published_elsewhere"
		w.mustRun(180)
		w.want(refused, "")
	})
	t.Run("TheViewRefusesTheBaseForAReasonThatTheJobDoesNotKnow", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.fault = "a_later_reason"
		w.mustRun(180)
		w.want("0..165 publication_unusable", one+" | "+two)
	})
	t.Run("AnUnreadStore", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.refuseNames = errors.New("no other project can be read")
		wantRefusal(t, w.run(180), "no other project can be read")
		if got := len(w.store.publications); got != 1 {
			t.Fatalf("%d publications; want none after the read that failed", got)
		}
	})
}

func TestCoverageNeverReadsARefusalAsZero(t *testing.T) {
	t.Parallel()
	const one, three = "#1 ref_update no_lean_or_rocq_file", "#3 ref_update no_lean_or_rocq_file"
	for _, test := range []struct {
		name, intervals string
		refuse          func(w *coverageWorld)
	}{
		{"Repository404", "0..45 repository_unreadable | 45..105 repository_unreadable", func(w *coverageWorld) { w.github.refuse["repository"] = http.StatusNotFound }},
		{"Pulls403", "0..45 complete | 45..105 pulls_unreadable", func(w *coverageWorld) { w.github.refuse["pulls"] = http.StatusForbidden }},
		{"RefLog404", "0..45 complete | 45..105 ref_log_unreadable", func(w *coverageWorld) { w.github.refuse["activity"] = http.StatusNotFound }},
		{"BranchGone", "0..45 chain_unreadable | 45..105 chain_unreadable", func(w *coverageWorld) { w.git("", "-C", w.bare, "update-ref", "-d", mainRef) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newCoverageWorld(t)
			w.land(1, 10)
			w.mustRun(60)
			w.land(3, 50)
			test.refuse(w)
			w.mustRun(120)
			if got := w.intervals(); got != test.intervals || !strings.Contains(w.facts(), one) {
				t.Fatalf("intervals = %s with facts %s, want %s", got, w.facts(), test.intervals)
			}
			clear(w.github.refuse)
			w.git("", "-C", w.bare, "update-ref", mainRef, w.tip)
			w.mustRun(180)
			w.want("0..165 complete", one+" | "+three)
		})
	}
	t.Run("FirstRun404", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.github.refuse["repository"] = http.StatusNotFound
		w.mustRun(60)
		w.want("0..45 repository_unreadable", "")
		if newest := w.newest(); newest.RepositoryID != nil || newest.Ref != "" {
			t.Fatalf("an unread repository has ID %v and ref %q", newest.RepositoryID, newest.Ref)
		}
		clear(w.github.refuse)
		w.mustRun(120)
		w.want("0..105 complete", one)
	})
	t.Run("EmptyListWithAMergeInTheLog", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.github.pulls = nil
		w.mustRun(60)
		w.want("0..45 pull_not_listed", "")
	})
	t.Run("ServerError", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.github.refuse["repository"] = http.StatusInternalServerError
		if err := w.run(60); err == nil || len(w.store.publications) != 0 {
			t.Fatalf("run = %v with %d publications; want an error and none", err, len(w.store.publications))
		}
	})
}

func TestCoverageTrustsNoUnverifiedLogEntry(t *testing.T) {
	t.Parallel()
	w := newCoverageWorld(t)
	w.job.coverage.verified = nil
	w.mustRun(60)
	w.want("0..45 ref_log_unsupported", "")
	w.land(1, 70)
	w.mustRun(120)
	w.want("0..105 ref_log_unsupported", "#1 unproven incomplete?")
	w.job.coverage.verified = map[string]bool{refCreated: true}
	w.mustRun(180)
	w.want("0..165 ref_log_unsupported", "#1 unproven incomplete?")
	if production := newMergeCoverage(nil, []string{coverageRepo}); len(production.verified) != 0 {
		t.Fatalf("production trusts the log entries %v, and none was verified on a scratch repository", production.verified)
	}
}

func TestCoverageCarriesOnlyWhatStillHolds(t *testing.T) {
	t.Parallel()
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	begin := func(t *testing.T) *coverageWorld {
		w := newCoverageWorld(t)
		w.land(1, 10)
		w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
		w.mustRun(60)
		return w
	}
	named := func(w *coverageWorld, number uint64) string {
		for _, fact := range w.newest().Facts {
			for _, f := range w.store.stored {
				if f.FactID == fact.FactID && f.PR != nil && *f.PR == number {
					return f.FactID
				}
			}
		}
		return ""
	}
	t.Run("RuleChanged", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		old := named(w, 2)
		for n := range w.store.stored {
			if w.store.stored[n].FactID == old {
				w.store.stored[n].ProofRule = "v4"
			}
		}
		wantRefusal(t, w.run(120), "proofs_conflict")
		w.want("0..45 proofs_conflict | 45..105 complete", one+" | #2 ref_update incomplete?")
		row := w.store.sources[0][1]
		row.RunAt = stampOf(minute(130))
		w.write(row)
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two)
		if named(w, 2) == old {
			t.Fatal("a fact of another proof rule was carried")
		}
	})
	t.Run("FactTheBaseDoesNotName", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		newest := &w.store.publications[0]
		stray := named(w, 2)
		newest.Facts = slices.DeleteFunc(newest.Facts, func(f namedFact) bool { return f.FactID == stray })
		w.mustRun(120)
		if got := named(w, 2); got == stray || got == "" {
			t.Fatalf("the publication names fact %q for #2; want a new fact, not the one %s that the base does not name", got, stray)
		}
	})
	startsAgain := func(t *testing.T, w *coverageWorld, at int) {
		t.Helper()
		w.mustRun(at)
		newest := w.newest()
		if newest.BaseVersion != "" {
			t.Fatalf("the publication follows %q; want a new start", newest.BaseVersion)
		}
		for _, named := range newest.Facts {
			n := slices.IndexFunc(w.store.stored, func(f storedFact) bool { return f.FactID == named.FactID })
			if got := w.store.stored[n].Version; got != newest.Version {
				t.Fatalf("the publication names a fact of %s; want only facts of its own version %s", got, newest.Version)
			}
		}
	}
	for name, spoil := range map[string]func(claim *publicationReceipt){
		"NoClaim":               func(claim *publicationReceipt) { claim.Version = "" },
		"ClaimOfAnotherNumber":  func(claim *publicationReceipt) { claim.Seq = 7 },
		"ClaimOfAnotherVersion": func(claim *publicationReceipt) { claim.Version = "another" },
	} {
		t.Run("SourceWith"+name, func(t *testing.T) {
			t.Parallel()
			w := begin(t)
			w.mustRun(120)
			spoil(&w.store.claims[0])
			startsAgain(t, w, 180)
			w.want("0..165 publication_unusable", one+" | "+two)
			w.mustRun(240)
			w.want("0..225 complete", one+" | "+two)
			if len(w.store.stored) != 4 {
				t.Fatalf("%d facts stored; want the 2 of the first run and the 2 of the new start", len(w.store.stored))
			}
		})
	}
	for name, spoil := range map[string]func(s *fakeCoverageStore){
		"NoClaim":            func(s *fakeCoverageStore) { s.claims[1].Version = "" },
		"AnotherBaseVersion": func(s *fakeCoverageStore) { s.publications[1].BaseVersion = "another" },
	} {
		t.Run("BaseWith"+name, func(t *testing.T) {
			t.Parallel()
			w := begin(t)
			w.mustRun(120)
			spoil(w.store)
			startsAgain(t, w, 180)
			w.want("0..165 publication_unusable", one+" | "+two)
			w.mustRun(240)
			w.want("0..225 complete", one+" | "+two)
		})
	}
	t.Run("UnusableBase", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.fault = "facts_differ"
		startsAgain(t, w, 120)
		w.want("0..105 publication_unusable", one+" | "+two)
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two)
	})
	t.Run("UnusableBaseWithoutAMerge", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		w.mustRun(60)
		w.want("0..45 complete", "")
		w.store.fault = "facts_differ"
		startsAgain(t, w, 120)
		w.want("0..105 publication_unusable", "")
		w.mustRun(180)
		w.want("0..165 complete", "")
	})
	t.Run("UnusableBaseAndALapsedLog", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.github.activity = w.github.activity[1:]
		w.store.fault = "facts_differ"
		startsAgain(t, w, 120)
		w.want("0..10+1ms ref_log_gap | 10+1ms..105 publication_unusable", "#1 unproven incomplete? | "+two)
	})
	t.Run("LogLapsed", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.land(3, 50)
		w.github.refuse["repository"] = http.StatusNotFound
		w.mustRun(120)
		clear(w.github.refuse)
		w.github.activity = w.github.activity[len(w.github.activity)-1:]
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two+" | #3 ref_update no_lean_or_rocq_file")
	})
}

func TestCoverageCopiesTheProofResult(t *testing.T) {
	t.Parallel()
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	begin := func(t *testing.T) (w *coverageWorld, first, second string) {
		w = newCoverageWorld(t)
		first = w.land(1, 10)
		second = w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
		w.mustRun(60)
		w.want("0..45 complete", one+" | "+two)
		return w, first, second
	}
	fails := func(t *testing.T, w *coverageWorld, at int, reason string) {
		t.Helper()
		if err := w.run(at); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("run = %v; want an error that names %s", err, reason)
		}
	}
	t.Run("ANewerRunMovesTheSourceTimeAlone", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 70))
		for _, at := range []int{120, 180} {
			w.mustRun(at)
			w.want("0.."+strconv.Itoa(at-15)+" complete", one+" | "+two)
			if stored := w.store.stored; len(stored) != 3 || stored[2].SHA != second || *stored[2].SourceRunAt != stampOf(minute(70)) {
				t.Fatalf("%d facts stored, the last at %v; want one more than the two of the first run, with the source's time of minute 70", len(stored), stored[len(stored)-1].SourceRunAt)
			}
		}
	})
	t.Run("AChangedResultBetweenTwoRuns", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 70))
		w.mustRun(120)
		for n := range w.store.sources {
			w.store.sources[n] = slices.DeleteFunc(w.store.sources[n], func(row sourceRow) bool { return row.SHA == second })
		}
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 65))
		wantRefusal(t, w.run(180), "proofs_conflict")
		w.want("0..105 proofs_conflict | 105..165 complete", one+" | #2 ref_update incomplete?")
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 69))
		wantRefusal(t, w.run(240), "proofs_conflict")
		if len(w.store.stored) != 4 || !strings.Contains(w.facts(), "#2 ref_update incomplete?") {
			t.Fatalf("%d facts stored, and %s named; want the one unknown result kept", len(w.store.stored), w.facts())
		}
	})
	t.Run("AnOlderResultAfterANewStart", func(t *testing.T) {
		t.Parallel()
		for name, firstParent := range map[string]func(first string) string{
			"OfTheSameRange": func(first string) string { return first },
			"OfAnotherRange": func(string) string { return "another-first-parent" },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w, first, second := begin(t)
				w.write(w.source(second, first, provenFile(leanFile, 1, 0), 70))
				w.mustRun(120)
				w.forget(second)
				w.write(w.source(second, firstParent(first), provenFile(leanFile, 1, 1), 65))
				w.store.fault = "facts_differ"
				wantRefusal(t, w.run(180), "proofs_conflict")
				w.want("0..10+1ms publication_unusable | 10+1ms..165 proofs_conflict", one+" | #2 ref_update incomplete?")
				for _, at := range []int{240, 300} {
					wantRefusal(t, w.run(at), "proofs_conflict")
					w.want("0..10+1ms complete | 10+1ms.."+strconv.Itoa(at-15)+" proofs_conflict", one+" | #2 ref_update incomplete?")
				}
				w.write(w.source(second, first, provenFile(leanFile, 1, 1), 310))
				w.mustRun(360)
				w.mustRun(420)
				w.want("0..405 complete", one+" | "+two)
			})
		}
	})
	t.Run("AnOlderResultBesideTheNewest", func(t *testing.T) {
		t.Parallel()
		const former = "example-org/former-proofs"
		w, first, second := begin(t)
		w.store.registry[0].FormerNames = []string{former}
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 70))
		w.mustRun(120)
		published := len(w.store.stored)
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 65))
		w.write(under(former, w.source(second, first, provenFile(leanFile, 1, 1), 66)))
		for _, at := range []int{180, 240} {
			w.mustRun(at)
			w.want("0.."+strconv.Itoa(at-15)+" complete", one+" | "+two)
		}
		if len(w.store.stored) != published {
			t.Fatalf("%d facts stored, %d before the older results; want none of them", len(w.store.stored), published)
		}
		w.store.fault = "facts_differ"
		w.mustRun(300)
		w.want("0..285 publication_unusable", one+" | "+two)
		if last := w.store.stored[len(w.store.stored)-1]; last.SHA != second || *last.SourceRunAt != stampOf(minute(70)) || *last.Files[0].After != 0 {
			t.Fatalf("the new start stores %+v for the second merge; want the result of minute 70", last)
		}
		w.forget(second)
		w.write(under(former, w.source(second, first, provenFile(leanFile, 1, 1), 66)))
		wantRefusal(t, w.run(360), "proofs_conflict")
		if got := w.intervals(); !strings.Contains(got, "proofs_conflict") || strings.Contains(got, "proof_changed") {
			t.Fatalf("intervals = %s; want the conflict alone", got)
		}
	})
	t.Run("ReplicasDifferAfterANewStart", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.store.sources[0] = append(w.store.sources[0], w.source(second, first, provenFile(leanFile, 1, 1), 70))
		w.store.fault = "facts_differ"
		for _, at := range []int{120, 180} {
			fails(t, w, at, "proofs_replicas_differ")
			if got := w.intervals(); !strings.HasSuffix(got, " | 10+1ms.."+strconv.Itoa(at-15)+" proofs_replicas_differ") {
				t.Fatalf("intervals = %s; want the difference from the merge on, as its result was published before", got)
			}
		}
	})
	t.Run("AnIdenticalRunOnOneReplica", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		again := w.source(second, first, provenFile(leanFile, 1, 0), 70)
		w.store.sources[0] = append(w.store.sources[0], again)
		fails(t, w, 120, "proofs_replicas_differ")
		w.want("0..45 proofs_replicas_differ | 45..105 complete", one+" | "+two)
		if len(w.store.stored) != 2 {
			t.Fatalf("%d facts stored; want no fact with a time that one replica alone has", len(w.store.stored))
		}
		w.store.sources[1] = append(w.store.sources[1], again)
		w.mustRun(180)
		if last := w.store.stored[len(w.store.stored)-1]; len(w.store.stored) != 3 || *last.SourceRunAt != again.RunAt {
			t.Fatalf("%d facts stored, the last of %s; want one more with the time that both replicas have", len(w.store.stored), last.SourceRunAt.time())
		}
		w.store.sources[1] = slices.DeleteFunc(w.store.sources[1], func(row sourceRow) bool { return row.SHA == second && row.RunAt == again.RunAt })
		fails(t, w, 240, "proofs_replicas_differ")
		w.want("0..165 proofs_replicas_differ | 165..225 complete", one+" | "+two)
	})
	t.Run("AChangedResultWithALaterRun", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 70))
		w.mustRun(120)
		w.want("0..45 proof_changed | 45..105 complete", one+" | "+two)
		if got := *w.store.stored[2].Files[0].After; got != 1 {
			t.Fatalf("the new fact counts %d after the merge, want 1", got)
		}
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two)
	})
	for name, at := range map[string]int{"EqualRun": 21, "EarlierRun": 15} {
		facts, stored := one+" | #2 ref_update incomplete?", 3
		if at == 21 {
			facts = one + " | #2 ref_update incomplete"
		}
		t.Run("AChangedResultWithAn"+name, func(t *testing.T) {
			t.Parallel()
			w, first, second := begin(t)
			for n := range w.store.sources {
				w.store.sources[n] = append(slices.Clone(w.store.sources[n][:1]), w.source(second, first, provenFile(leanFile, 1, 1), at))
			}
			for run := range 2 {
				fails(t, w, 120+60*run, "proofs_conflict")
				if got := w.intervals(); !strings.HasPrefix(got, "0..") || strings.HasPrefix(got, "0..45 complete") || !strings.Contains(got, "proofs_conflict") {
					t.Fatalf("intervals = %s", got)
				}
				if got := w.facts(); got != facts || len(w.store.stored) != stored {
					t.Fatalf("facts = %s of %d stored; want %s of %d, with no result that has no later run", got, len(w.store.stored), facts, stored)
				}
			}
			w.write(w.source(second, first, provenFile(leanFile, 1, 1), 200))
			w.mustRun(240)
			w.want("0..225 complete", one+" | "+two)
		})
	}
	t.Run("ThePublishedResultReturns", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.forget(second)
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 15))
		fails(t, w, 120, "proofs_conflict")
		w.want("0..45 proofs_conflict | 45..105 complete", one+" | #2 ref_update incomplete?")
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 21))
		w.mustRun(180)
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two)
	})
	t.Run("TwoResultsAtOneRun", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 21))
		fails(t, w, 120, "proofs_conflict")
		w.want("0..45 proofs_conflict | 45..105 complete", one+" | #2 ref_update incomplete")
		third := w.landFiles(3, 110, map[string]string{leanFile: leanText + "-- more\n"}, provenFile(leanFile, 0, 0))
		w.write(w.source(third, second, provenFile(leanFile, 0, 1), 111))
		fails(t, w, 180, "proofs_conflict")
		if got, facts := w.intervals(), w.facts(); !strings.Contains(got, "110") && !strings.HasSuffix(got, "proofs_conflict") || !strings.HasSuffix(facts, "#3 ref_update incomplete") {
			t.Fatalf("intervals = %s, facts = %s; want the new merge's own conflict and an unknown result", got, facts)
		}
	})
	for name, result := range map[string]proofResult{
		"OlderEvidence":      {Evidence: "complete", Files: []coverageFile{}},
		"IncompleteNoReason": {Evidence: resultIncomplete, Files: []coverageFile{{NewPath: leanFile, Status: "A"}}},
		"CompleteWithReason": {Evidence: resultComplete, Files: []coverageFile{{NewPath: leanFile, Status: "A", Complete: 1, Reason: "lean_timeout"}}},
	} {
		t.Run("NotV5"+name, func(t *testing.T) {
			t.Parallel()
			w := newCoverageWorld(t)
			w.land(1, 10)
			w.landFiles(2, 20, map[string]string{leanFile: leanText}, result)
			w.land(3, 30)
			fails(t, w, 60, "proofs_unsupported")
			w.want("0..10+1ms complete | 10+1ms..30 proofs_unsupported | 30..45 complete", one+" | #2 ref_update incomplete? | #3 ref_update no_lean_or_rocq_file")
		})
	}
	t.Run("AResultLeanCouldNotGive", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		before := w.tip
		sha := w.landFiles(1, 10, map[string]string{leanFile: leanText}, unreadFile(leanFile, "lean_build_failed"))
		w.mustRun(60)
		w.want("0..45 complete", "#1 ref_update incomplete")
		if f := w.store.stored[0]; f.Files[0].Reason != "lean_build_failed" || f.Files[0].After != nil || f.SourceRunAt == nil {
			t.Fatalf("the fact is %+v; want the row's reason, no count and its run", f)
		}
		w.write(w.source(sha, before, provenFile(leanFile, 0, 0), 70))
		w.mustRun(120)
		w.want("0..45 proof_changed | 45..105 complete", "#1 ref_update complete")
	})
	t.Run("ReplicasDifferAfterPublication", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.store.sources[0] = append(w.store.sources[0], w.source(second, first, provenFile(leanFile, 1, 1), 70))
		fails(t, w, 120, "proofs_replicas_differ")
		w.want("0..45 proofs_replicas_differ | 45..105 complete", one+" | "+two)
		w.store.sources[1] = append(w.store.sources[1], w.source(second, first, provenFile(leanFile, 1, 1), 70))
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two)
		if len(w.store.stored) != 3 {
			t.Fatalf("%d facts stored; want one new fact for the result both replicas give", len(w.store.stored))
		}
	})
	t.Run("ReplicasDifferBeforePublication", func(t *testing.T) {
		t.Parallel()
		w, _, second := begin(t)
		third := w.commit("#3", 50, map[string]string{leanFile: leanText + "-- more\n"})
		w.enter(refPullMerge, second, third, 50)
		w.list(3, third, 50)
		w.mustRun(120)
		w.want("0..50 complete", one+" | "+two)
		w.store.sources[0] = append(w.store.sources[0], w.source(third, second, provenFile(leanFile, 0, 0), 125))
		w.mustRun(180)
		w.want("0..50 complete", one+" | "+two)
		w.store.sources[1] = append(w.store.sources[1], w.source(third, second, provenFile(leanFile, 0, 0), 125))
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two+" | #3 ref_update complete")
	})
	t.Run("ARowTheWriterSkipped", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		for n := range w.store.sources {
			w.store.sources[n] = nil
		}
		w.landFiles(3, 50, map[string]string{leanFile: leanText + "-- more\n"}, noProofs())
		w.store.publications, w.store.stored = nil, nil
		fails(t, w, 120, "source_row_missing")
		w.want("0..10 complete", "")
		fails(t, w, 180, "source_row_missing")
		w.want("0..10 complete", "")
		w.write(w.source(second, first, unknownResult, 190))
		w.write(w.source(first, w.github.activity[0].after, noProofs(), 191))
		w.mustRun(240)
		w.want("0..225 complete", "#1 ref_update no_lean_or_rocq_file | #2 ref_update incomplete | #3 ref_update no_lean_or_rocq_file")
	})
	t.Run("UnreadableReplica", func(t *testing.T) {
		t.Parallel()
		w, _, _ := begin(t)
		w.store.unreadable = true
		fails(t, w, 120, "cannot be read")
		if len(w.store.publications) != 1 {
			t.Fatalf("%d publications; want none while a replica cannot be read", len(w.store.publications))
		}
	})
}

func TestCoverageStopsBeforeAMergeWithoutAResult(t *testing.T) {
	t.Parallel()
	const one, two, three = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete", "#3 ref_update no_lean_or_rocq_file"
	begin := func(t *testing.T) (w *coverageWorld, second, before string) {
		w = newCoverageWorld(t)
		before = w.land(1, 10)
		w.mustRun(60)
		w.want("0..45 complete", one)
		second = w.commit("#2", 50, map[string]string{leanFile: leanText})
		w.enter(refPullMerge, before, second, 50)
		w.list(2, second, 50)
		return w, second, before
	}
	for name, land := range map[string]func(w *coverageWorld){
		"AndALaterMergeWithOne": func(w *coverageWorld) { w.land(3, 60) },
		"AndALaterPushWithOne": func(w *coverageWorld) {
			before := w.tip
			w.commit("direct", 60, map[string]string{"notes/3.md": "text\n"})
			w.enter(refPush, before, w.tip, 60)
			w.write(w.source(w.tip, before, noProofs(), 61))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, second, before := begin(t)
			land(w)
			for _, at := range []int{120, 180} {
				wantRefusal(t, w.run(at), "source_row_missing")
				w.want("0..50 complete", one)
			}
			w.write(w.source(second, before, provenFile(leanFile, 1, 0), 190))
			w.mustRun(240)
			if got := w.intervals(); got != "0..225 complete" || !strings.HasPrefix(w.facts(), one+" | "+two) {
				t.Fatalf("intervals = %s with %s; want all of it once the row is there", got, w.facts())
			}
		})
	}
	for name, last := range map[string]bool{"GoneAfterPublication": false, "GoneAfterPublicationAsTheLast": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, second, before := begin(t)
			w.write(w.source(second, "another-first-parent", noProofs(), 51))
			if !last {
				w.land(3, 60)
			}
			w.mustRun(120)
			facts := w.facts()
			if got := w.intervals(); got != "0..105 complete" || !strings.HasPrefix(facts, one+" | #2 ref_update incomplete?") {
				t.Fatalf("intervals = %s with %s; want the second merge's result unknown, as its row covers another range", got, facts)
			}
			w.forget(second)
			for _, at := range []int{180, 240} {
				wantRefusal(t, w.run(at), "proofs_conflict")
				if got := w.intervals(); !strings.Contains(got, "proofs_conflict") || w.facts() != facts {
					t.Fatalf("intervals = %s with %s; want the time of the lost row unknown", got, w.facts())
				}
			}
			w.write(w.source(second, before, provenFile(leanFile, 1, 0), 250))
			w.mustRun(300)
			w.mustRun(360)
			if got := w.intervals(); got != "0..345 complete" || !strings.HasPrefix(w.facts(), one+" | "+two) {
				t.Fatalf("intervals = %s with %s; want all of it once the row is there", got, w.facts())
			}
		})
	}
	t.Run("AsTheFirstMerge", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		before := w.tip
		first := w.commit("#1", 10, map[string]string{"notes/1.md": "text\n"})
		w.enter(refPullMerge, before, first, 10)
		w.list(1, first, 10)
		w.land(3, 20)
		wantRefusal(t, w.run(60), "source_row_missing")
		w.want("0..10 complete", "")
		w.write(w.source(first, before, noProofs(), 61))
		w.mustRun(120)
		w.want("0..105 complete", one+" | "+three)
	})
}

func TestCoverageTakesTheNewestResultOfEveryName(t *testing.T) {
	t.Parallel()
	const a, b = "example-org/first-proofs", "example-org/second-proofs"
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	proven := provenFile(leanFile, 1, 0)
	for _, c := range []struct {
		name      string
		rows      func(row func(name string, result proofResult, at int) sourceRow) []sourceRow
		intervals string
		fact      string
		at        int
		fault     string
	}{
		{"NewerUnderOneName", func(row func(string, proofResult, int) sourceRow) []sourceRow {
			return []sourceRow{row(a, noProofs(), 21), row(b, proven, 23)}
		}, "0..45 complete", two, 23, ""},
		{"NewerUnderAFormerName", func(row func(string, proofResult, int) sourceRow) []sourceRow {
			return []sourceRow{row(coverageRepo, noProofs(), 21), row(a, proven, 23), row(b, noProofs(), 22)}
		}, "0..45 complete", two, 23, ""},
		{"OneResultAtOneTime", func(row func(string, proofResult, int) sourceRow) []sourceRow {
			return []sourceRow{row(a, proven, 21), row(b, proven, 21)}
		}, "0..45 complete", two, 21, ""},
		{"TwoResultsAtOneTime", func(row func(string, proofResult, int) sourceRow) []sourceRow {
			return []sourceRow{row(a, noProofs(), 21), row(b, proven, 21)}
		}, "0..10+1ms complete | 10+1ms..45 proofs_conflict", "#2 ref_update incomplete", 21, "proofs_conflict"},
		{"TwoOlderResultsAtOneTime", func(row func(string, proofResult, int) sourceRow) []sourceRow {
			return []sourceRow{row(a, noProofs(), 21), row(a, unreadFile(leanFile, "lean_timeout"), 21), row(b, proven, 23)}
		}, "0..45 complete", two, 23, ""},
		{"AnotherRepositoryUnderAFormerName", func(row func(string, proofResult, int) sourceRow) []sourceRow {
			other, id := row(b, noProofs(), 23), uint64(coverageID+1)
			other.RepositoryID = &id
			return []sourceRow{row(a, proven, 21), other}
		}, "0..45 complete", two, 21, ""},
		{"AnotherRangeUnderAFormerName", func(row func(string, proofResult, int) sourceRow) []sourceRow {
			other := row(b, noProofs(), 23)
			other.FirstParent = "another-first-parent"
			return []sourceRow{row(a, proven, 21), other}
		}, "0..45 complete", two, 21, ""},
	} {
		for _, names := range [][]string{{a, b}, {b, a}} {
			t.Run(c.name+"/"+strings.TrimPrefix(names[0], "example-org/"), func(t *testing.T) {
				t.Parallel()
				w := newCoverageWorld(t)
				w.store.registry[0].FormerNames = names
				first := w.land(1, 10)
				second := w.commit("#2", 20, map[string]string{leanFile: leanText})
				w.enter(refPullMerge, first, second, 20)
				w.list(2, second, 20)
				for _, row := range c.rows(func(name string, result proofResult, at int) sourceRow {
					return under(name, w.source(second, first, result, at))
				}) {
					w.write(row)
				}
				if err := w.run(60); c.fault == "" && err != nil || c.fault != "" && (err == nil || !strings.Contains(err.Error(), c.fault)) {
					t.Fatalf("run = %v, want the fault %q", err, c.fault)
				}
				w.want(c.intervals, one+" | "+c.fact)
				var at millis
				if last := w.store.stored[len(w.store.stored)-1].SourceRunAt; last != nil {
					at = *last
				}
				if c.at != 0 && at != stampOf(minute(c.at)) {
					t.Fatalf("the fact has the time %s, want minute %d", at.time(), c.at)
				}
			})
		}
	}
}

func TestCoverageRemembersEveryConflict(t *testing.T) {
	t.Parallel()
	const one, two, three = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update no_lean_or_rocq_file", "#3 ref_update "
	results := [2]proofResult{provenFile(leanFile, 1, 0), provenFile(leanFile, 1, 1)}
	for name, c := range map[string]struct {
		published bool
		see       func(t *testing.T, w *coverageWorld, rows [2]sourceRow)
	}{
		"BeforePublication": {false, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			w.write(rows[0])
			w.write(rows[1])
			wantRefusal(t, w.run(120), "proofs_conflict")
		}},
		"AfterPublication": {true, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			w.write(rows[0])
			w.write(rows[1])
			wantRefusal(t, w.run(120), "proofs_conflict")
		}},
		"InPlaceOfThePublishedRow": {true, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			other := rows[0]
			other.proofResult = results[1]
			w.forget(other.SHA)
			w.write(other)
			wantRefusal(t, w.run(120), "proofs_conflict")
			w.forget(other.SHA)
			w.write(rows[1])
		}},
		"OneOnEachReplica": {false, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			for n, row := range rows {
				w.store.sources[n] = append(w.store.sources[n], row)
			}
			wantRefusal(t, w.run(120), "proofs_replicas_differ")
			w.write(rows[1])
		}},
		"WithAnotherRange": {false, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			for n := range rows {
				if *rows[n].Files[0].After == 1 {
					rows[n].FirstParent = "another-first-parent"
				}
				w.write(rows[n])
			}
			wantRefusal(t, w.run(120), "proofs_conflict")
		}},
		"OfAnUnreadableRepository": {false, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			w.write(rows[0])
			w.write(rows[1])
			w.github.refuse["repository"] = http.StatusNotFound
			w.mustRun(120)
			w.mustRun(150)
			clear(w.github.refuse)
		}},
		"WithoutAWalk": {false, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			w.write(rows[0])
			w.write(rows[1])
			w.github.refuse["pulls"] = http.StatusForbidden
			w.mustRun(120)
			if got := w.intervals(); got != "0..105 pulls_unreadable" {
				t.Fatalf("intervals = %s; want no walk", got)
			}
			clear(w.github.refuse)
		}},
		"WithAReplicaThatIsBehind": {false, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			w.store.sources[0], w.store.behind = append(w.store.sources[0], rows[0], rows[1]), true
			wantRefusal(t, w.run(120), "NOT_IN_QUORUM")
			if len(w.store.publications) != 0 {
				t.Fatal("a publication is stored while one replica refuses the read")
			}
			w.store.sources[1], w.store.behind = append(w.store.sources[1], rows[0], rows[1]), false
		}},
		"InARunThatFails": {false, func(t *testing.T, w *coverageWorld, rows [2]sourceRow) {
			w.write(rows[0])
			w.write(rows[1])
			w.github.refuse["pulls"] = http.StatusBadGateway
			if err := w.run(120); err == nil || len(w.store.publications) != 0 {
				t.Fatalf("run = %v with %d publications; want a failure that publishes nothing", err, len(w.store.publications))
			}
			clear(w.github.refuse)
		}},
	} {
		for survivor := range results {
			t.Run(name+"/"+strconv.Itoa(survivor), func(t *testing.T) {
				t.Parallel()
				w := newCoverageWorld(t)
				w.land(1, 10)
				second := w.land(2, 20)
				third := w.commit("#3", 30, map[string]string{leanFile: leanText})
				w.enter(refPullMerge, second, third, 30)
				w.list(3, third, 30)
				if c.published {
					w.write(w.source(third, second, results[0], 31))
					w.mustRun(60)
					w.want("0..45 complete", one+" | "+two+" | "+three+"complete")
				}
				c.see(t, w, [2]sourceRow{w.source(third, second, results[1-survivor], 31), w.source(third, second, results[survivor], 31)})
				w.store.compact()
				for _, row := range w.store.sources[0] {
					if row.SHA == third && !reflect.DeepEqual(row.proofResult, results[survivor]) {
						t.Fatalf("control: the store keeps %+v; want result %d alone", row, survivor)
					}
				}
				for run, fault := range []string{"", "facts_differ", ""} {
					w.store.fault = fault
					wantRefusal(t, w.run(180+60*run), "proofs_conflict")
					if got := w.intervals(); !strings.Contains(got, " | 20+1ms..") || !strings.Contains(got, " proofs_conflict") {
						t.Fatalf("intervals = %s after one of the two rows is gone; want the conflict from the second merge on", got)
					}
					if got := w.facts(); got != one+" | "+two+" | "+three+"incomplete" {
						t.Fatalf("facts = %s; want the third merge's result unknown at the time of the conflict", got)
					}
				}
				for _, row := range w.store.conflicts {
					if row.SHA != third || *row.SourceRunAt != stampOf(minute(31)) {
						t.Fatalf("a conflict of %s at %s is stored", row.SHA, row.SourceRunAt.time())
					}
				}
				if want := 1 + strings.Count(name, "AnotherRange"); len(w.store.conflicts) != want {
					t.Fatalf("%d conflicts stored; want %d, from the first run alone", len(w.store.conflicts), want)
				}
				w.write(w.source(third, second, results[survivor], 350))
				w.mustRun(360)
				w.want("0..345 complete", one+" | "+two+" | "+three+"complete")
			})
		}
	}
	t.Run("OrPublishesNothing", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		before := w.tip
		sha := w.land(1, 10)
		w.write(w.source(sha, before, results[0], 11))
		w.store.refuseTies = errors.New("the quorum is not satisfied")
		if err := w.run(60); !errors.Is(err, w.store.refuseTies) || len(w.store.publications) != 0 {
			t.Fatalf("run = %v with %d publications; want none while the conflict is not stored", err, len(w.store.publications))
		}
	})
}

func TestCoverageComparesEveryKeyOfEveryRead(t *testing.T) {
	t.Parallel()
	const former = "example-org/former-proofs"
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update "
	proven := provenFile(leanFile, 1, 0)
	type rows []sourceRow
	for name, c := range map[string]struct {
		both, here, there, unconfirmed func(row func(name string, at int) sourceRow) rows
	}{
		"ALaterTime":           {here: func(row func(string, int) sourceRow) rows { return rows{row(coverageRepo, 70)} }},
		"AnotherName":          {here: func(row func(string, int) sourceRow) rows { return rows{row(former, 21)} }},
		"AnOlderNameToo":       {here: func(row func(string, int) sourceRow) rows { return rows{row(former, 20)} }},
		"AnOlderNameUnmerged":  {unconfirmed: func(row func(string, int) sourceRow) rows { return rows{row(former, 20)} }},
		"AnotherNameUnmerged":  {unconfirmed: func(row func(string, int) sourceRow) rows { return rows{row(former, 21)} }},
		"ALaterTimeUnmerged":   {unconfirmed: func(row func(string, int) sourceRow) rows { return rows{row(coverageRepo, 70)} }},
		"AnotherNameEach":      {here: func(row func(string, int) sourceRow) rows { return rows{row(coverageRepo, 70)} }, there: func(row func(string, int) sourceRow) rows { return rows{row(former, 70)} }},
		"AnotherOlderTimeEach": {both: func(row func(string, int) sourceRow) rows { return rows{row(coverageRepo, 70)} }, here: func(row func(string, int) sourceRow) rows { return rows{row(former, 19)} }, there: func(row func(string, int) sourceRow) rows { return rows{row(former, 20)} }},
	} {
		for replica := range 2 {
			t.Run(name+"/"+strconv.Itoa(replica), func(t *testing.T) {
				t.Parallel()
				w := newCoverageWorld(t)
				w.store.registry[0].FormerNames = []string{former}
				first := w.land(1, 10)
				second := w.landFiles(2, 20, map[string]string{leanFile: leanText}, proven)
				w.mustRun(60)
				w.want("0..45 complete", one+" | "+two+"complete")
				row := func(name string, at int) sourceRow { return under(name, w.source(second, first, proven, at)) }
				of := func(f func(func(string, int) sourceRow) rows) rows {
					if f == nil {
						return nil
					}
					return f(row)
				}
				for n, more := range [2]rows{slices.Concat(of(c.both), of(c.here)), slices.Concat(of(c.both), of(c.there))} {
					n = (n + replica) % 2
					w.store.sources[n] = append(w.store.sources[n], more...)
				}
				w.store.unconfirmed[replica] = of(c.unconfirmed)
				wantRefusal(t, w.run(120), "proofs_replicas_differ")
				w.want("0..45 proofs_replicas_differ | 45..105 complete", one+" | "+two+"complete")
				if len(w.store.conflicts) != 0 {
					t.Fatalf("conflicts = %+v; want none, as every row has one result", w.store.conflicts)
				}
				w.store.unconfirmed = [2][]sourceRow{}
				w.write(row(former, 130))
				w.write(row(coverageRepo, 130))
				w.mustRun(180)
				w.want("0..165 complete", one+" | "+two+"complete")
			})
		}
	}
	for replica := range 2 {
		t.Run("ATieBesideAnotherKey/"+strconv.Itoa(replica), func(t *testing.T) {
			t.Parallel()
			w := newCoverageWorld(t)
			w.store.registry[0].FormerNames = []string{former}
			first := w.land(1, 10)
			second := w.landFiles(2, 20, map[string]string{leanFile: leanText}, proven)
			w.mustRun(60)
			w.store.unconfirmed[replica] = []sourceRow{under(former, w.source(second, first, proven, 20))}
			tied := []sourceRow{w.source(second, first, proven, 70), w.source(second, first, provenFile(leanFile, 1, 1), 70)}
			w.store.sources[1-replica] = append(w.store.sources[1-replica], tied...)
			wantRefusal(t, w.run(120), "proofs_conflict")
			if len(w.store.conflicts) != 1 || *w.store.conflicts[0].SourceRunAt != stampOf(minute(70)) {
				t.Fatalf("conflicts = %+v; want the one of minute 70", w.store.conflicts)
			}
			w.store.unconfirmed = [2][]sourceRow{}
			w.store.sources[replica] = append(w.store.sources[replica], tied...)
			w.store.compact()
			wantRefusal(t, w.run(180), "proofs_conflict")
			if len(w.store.conflicts) != 1 {
				t.Fatalf("conflicts = %+v; want the first one alone", w.store.conflicts)
			}
		})
	}
}

func TestCoverageTakesOnlyConfirmedRows(t *testing.T) {
	t.Parallel()
	const former = "example-org/former-proofs"
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	proven := provenFile(leanFile, 1, 0)
	for name, c := range map[string]struct {
		published bool
		row       func(w *coverageWorld, second, first string) sourceRow
	}{
		"ALaterResult": {true, func(w *coverageWorld, sha, parent string) sourceRow {
			return w.source(sha, parent, provenFile(leanFile, 1, 1), 70)
		}},
		"TheSameResultLater": {true, func(w *coverageWorld, sha, parent string) sourceRow { return w.source(sha, parent, proven, 70) }},
		"TheSameRowElsewhere": {true, func(w *coverageWorld, sha, parent string) sourceRow {
			return under(former, w.source(sha, parent, proven, 21))
		}},
		"AnOlderRowElsewhere": {true, func(w *coverageWorld, sha, parent string) sourceRow {
			return under(former, w.source(sha, parent, noProofs(), 20))
		}},
		"TheFirstRow": {false, func(w *coverageWorld, sha, parent string) sourceRow { return w.source(sha, parent, proven, 21) }},
		"TheFirstOfOtherRange": {false, func(w *coverageWorld, sha, _ string) sourceRow {
			return w.source(sha, "another-first-parent", proven, 21)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCoverageWorld(t)
			w.store.registry[0].FormerNames = []string{former}
			first := w.land(1, 10)
			second := w.commit("#2", 20, map[string]string{leanFile: leanText})
			w.enter(refPullMerge, first, second, 20)
			w.list(2, second, 20)
			if c.published {
				w.write(w.source(second, first, proven, 21))
				w.mustRun(60)
				w.want("0..45 complete", one+" | "+two)
			}
			row := c.row(w, second, first)
			if !c.published {
				w.land(3, 30)
			}
			for n := range w.store.unconfirmed {
				w.store.unconfirmed[n] = []sourceRow{row}
			}
			want := "0..45 proofs_replicas_differ | 45..105 complete"
			if c.published {
				wantRefusal(t, w.run(120), "proofs_replicas_differ")
			} else {
				want = "0..20 complete"
				w.mustRun(120)
			}
			if got := w.intervals(); got != want || len(w.store.conflicts) != 0 {
				t.Fatalf("intervals = %s with %d conflicts stored; want %s, and no conflict for the time after the row is confirmed", got, len(w.store.conflicts), want)
			}
			w.store.unconfirmed = [2][]sourceRow{}
			w.write(row)
			w.mustRun(180)
			if got := w.intervals(); got != "0..165 complete" {
				t.Fatalf("intervals = %s after the row is confirmed; want them complete", got)
			}
		})
	}
	t.Run("MissingFromTheSecondRead", func(t *testing.T) {
		t.Parallel()
		id := uint64(coverageID)
		row := sourceRow{proofResult: proven, Repo: coverageRepo, SHA: "sha", RepositoryID: &id, FirstParent: "parent", RunAt: 21}
		both := []sourceRow{row, under(former, row)}
		for want, rows := range map[verdict][]sourceRow{{}: both, proofsReplicasDiffer: both[:1]} {
			if _, state, v := newestSource(proofRead{both, rows}, id, "parent"); state != rowOfTheRange || v != want {
				t.Errorf("state = %d, reason = %q; want %q for %d rows in the second read", state, v.reason, want.reason, len(rows))
			}
		}
	})
	t.Run("TwoLaterResults", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		before := w.tip
		sha := w.land(1, 10)
		w.mustRun(60)
		for n := range w.store.unconfirmed {
			w.store.unconfirmed[n] = []sourceRow{w.source(sha, before, proven, 70), w.source(sha, before, provenFile(leanFile, 1, 1), 70)}
		}
		wantRefusal(t, w.run(120), "proofs_conflict")
		if len(w.store.conflicts) != 1 || *w.store.conflicts[0].SourceRunAt != stampOf(minute(70)) {
			t.Fatalf("conflicts = %+v; want the one of minute 70", w.store.conflicts)
		}
	})
	t.Run("OnAReplicaThatIsBehind", func(t *testing.T) {
		t.Parallel()
		w := newCoverageWorld(t)
		first := w.land(1, 10)
		w.mustRun(60)
		second := w.commit("#2", 20, map[string]string{leanFile: leanText})
		w.enter(refPullMerge, first, second, 20)
		w.list(2, second, 20)
		w.store.sources[0], w.store.behind = append(w.store.sources[0], w.source(second, first, proven, 21)), true
		if err := w.run(120); err == nil || !strings.Contains(err.Error(), "NOT_IN_QUORUM") || len(w.store.publications) != 1 {
			t.Fatalf("run = %v with %d publications; want a failure and no new one", err, len(w.store.publications))
		}
	})
}

func TestCoverageWaitsForTheRowOfItsOwnRepository(t *testing.T) {
	t.Parallel()
	const former = "example-org/former-proofs"
	w := newCoverageWorld(t)
	w.store.registry[0].FormerNames = []string{former}
	w.land(1, 10)
	id := uint64(coverageID + 1)
	for number := 2; number <= 3; number++ {
		at := 10 * number
		sha := w.land(number, at)
		w.forget(sha)
		row := under(former, w.source(sha, w.tip, noProofs(), at+1))
		row.RepositoryID = &id
		w.write(row)
	}
	w.mustRun(60)
	w.want("0..20 complete", "#1 ref_update no_lean_or_rocq_file")
}

func TestCoverageChecksEveryCarriedFact(t *testing.T) {
	t.Parallel()
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	begin := func(t *testing.T) (w *coverageWorld, first, second string) {
		w = newCoverageWorld(t)
		first = w.land(1, 10)
		second = w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
		w.mustRun(60)
		return w, first, second
	}
	unsupported := proofResult{Evidence: "complete", Files: []coverageFile{}}
	switched := func(w *coverageWorld) {
		w.git("", "-C", w.bare, "update-ref", "refs/heads/dev", w.tip)
		w.github.branch = "dev"
		w.github.otherRefs = map[string][]refEntry{"refs/heads/dev": {{id: 900, kind: refCreated, before: noCommit, after: w.tip, at: minute(50)}}}
	}
	carriers := map[string]struct {
		carry     func(w *coverageWorld)
		intervals string
	}{
		"AfterABranchSwitch":       {switched, "ref_changed"},
		"OfAnUnreadableRepository": {func(w *coverageWorld) { w.github.refuse["repository"] = http.StatusNotFound }, "repository_unreadable"},
		"OfARemovedRepository": {func(w *coverageWorld) {
			w.store.registry = append(w.store.registry, registration{Version: 2, Project: coverageProject, Repository: "example-org/other", Start: stampOf(minute(0))})
		}, "registration_changed"},
	}
	for name, c := range carriers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("TheSameResult", func(t *testing.T) {
				t.Parallel()
				w, _, _ := begin(t)
				c.carry(w)
				w.mustRun(120)
				if got := w.facts(); !strings.Contains(w.intervals(), c.intervals) || !strings.Contains(got, one) || !strings.Contains(got, two) || len(w.store.stored) != 2 {
					t.Fatalf("intervals = %s, facts = %s, %d stored; want both facts carried", w.intervals(), got, len(w.store.stored))
				}
			})
			t.Run("AnUnsupportedResult", func(t *testing.T) {
				t.Parallel()
				w, first, second := begin(t)
				c.carry(w)
				w.write(w.source(second, first, unsupported, 70))
				wantRefusal(t, w.run(120), "proofs_unsupported")
			})
			t.Run("AnotherResultWithoutALaterRun", func(t *testing.T) {
				t.Parallel()
				w, first, second := begin(t)
				c.carry(w)
				w.write(w.source(second, first, provenFile(leanFile, 1, 1), 21))
				wantRefusal(t, w.run(120), "proofs_conflict")
				if got := w.facts(); strings.Contains(got, two) {
					t.Fatalf("facts = %s; want the second merge's result unknown", got)
				}
			})
			t.Run("ReplicasThatDiffer", func(t *testing.T) {
				t.Parallel()
				w, first, second := begin(t)
				c.carry(w)
				w.store.sources[0] = append(w.store.sources[0], w.source(second, first, provenFile(leanFile, 1, 1), 70))
				wantRefusal(t, w.run(120), "proofs_replicas_differ")
			})
			t.Run("ALaterResult", func(t *testing.T) {
				t.Parallel()
				for name, after := range map[string]uint32{"Identical": 0, "Changed": 1} {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						w, first, second := begin(t)
						c.carry(w)
						w.write(w.source(second, first, provenFile(leanFile, 1, after), 70))
						w.mustRun(120)
						for _, f := range w.store.stored {
							if f.SHA == second && slices.ContainsFunc(w.newest().Facts, func(named namedFact) bool { return named.FactID == f.FactID }) &&
								(*f.SourceRunAt != stampOf(minute(70)) || *f.Files[0].After != after) {
								t.Fatalf("the fact of %s names minute %s with %d after it; want the result of minute 70", f.Ref, minutesOf(*f.SourceRunAt), *f.Files[0].After)
							}
						}
					})
				}
			})
		})
	}
	t.Run("OfARemovedRepositoryWithAFormerName", func(t *testing.T) {
		t.Parallel()
		const former = "example-org/former-proofs"
		w, first, _ := begin(t)
		w.store.registry[0].FormerNames = []string{former}
		w.forget(first)
		w.write(under(former, w.source(first, w.github.activity[0].after, noProofs(), 11)))
		w.mustRun(120)
		w.store.registry = append(w.store.registry, registration{Version: 2, Project: coverageProject, Repository: "example-org/other", Start: stampOf(minute(0))})
		w.mustRun(180)
		w.want("0..105 registration_changed", one+" | "+two)
	})
	t.Run("OfARefTheBranchLeft", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		switched(w)
		w.mustRun(120)
		w.forget(first)
		w.write(w.source(first, w.github.activity[0].after, unsupported, 130))
		for _, at := range []int{180, 240} {
			wantRefusal(t, w.run(at), "proofs_unsupported")
		}
		w.write(w.source(first, w.github.activity[0].after, noProofs(), 250))
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 250))
		w.mustRun(300)
	})
	t.Run("OfAnEarlierRepository", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.github.id, w.id = coverageID+1, coverageID+1
		for n := range w.github.pulls {
			w.github.pulls[n].baseID = w.id
		}
		w.mustRun(120)
		if got := w.facts(); strings.Count(got, one) != 1 || strings.Count(got, two) != 1 {
			t.Fatalf("facts = %s; want the earlier repository's own, with its rows still there", got)
		}
		w.store.sources = [2][]sourceRow{}
		w.write(w.source(first, w.github.activity[0].after, noProofs(), 130))
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 130))
		wantRefusal(t, w.run(180), "proofs_conflict")
		for _, f := range w.newest().Facts {
			n := slices.IndexFunc(w.store.stored, func(s storedFact) bool { return s.FactID == f.FactID })
			if got := w.store.stored[n].RepositoryID; got != coverageID+1 {
				t.Fatalf("the publication carries a fact of repository %d, whose rows are gone", got)
			}
		}
		w.mustRun(240)
	})
}

func TestCoverageIsOffWithoutItsSetting(t *testing.T) {
	t.Parallel()
	for value, want := range map[string][]string{"": nil, " , ": nil, "Org/One, org/two\norg/one": {"org/one", "org/two"}} {
		if got, err := parseCoverageRepositories(value); err != nil || !slices.Equal(got, want) {
			t.Errorf("parseCoverageRepositories(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"one", "org/one/two", "/one"} {
		if _, err := parseCoverageRepositories(value); err == nil || !strings.Contains(err.Error(), "EVENT_JOBS_COVERAGE_REPOSITORIES") {
			t.Errorf("parseCoverageRepositories(%q) = %v; want a refusal that names the setting", value, err)
		}
	}
	if off := newMergeCoverage(nil, nil); off != nil {
		t.Errorf("an empty setting gives %+v; want no coverage pass", off)
	}
	w := newCoverageWorld(t)
	w.store.registry = append(w.store.registry, registration{Version: 1, Project: coverageProject, Repository: "example-org/unasked", Start: stampOf(minute(0))})
	w.mustRun(60)
	if len(w.store.publications) != 1 {
		t.Fatalf("%d publications; want one, for the repository of the setting", len(w.store.publications))
	}
	w.job.coverage.repositories = []string{"example-org/unknown"}
	if err := w.run(120); err == nil || !strings.Contains(err.Error(), "example-org/unknown") || len(w.github.requests) != 0 {
		t.Fatalf("run for an unregistered name = %v after %d GitHub requests; want a refusal before any", err, len(w.github.requests))
	}
}

func TestGitFactsRunsCoverageAfterItsFacts(t *testing.T) {
	t.Parallel()
	run := func(coverage *mergeCoverage) (*factsHistory, error) {
		h := buildFactsHistory(t)
		job := h.job(factsAt(3))
		job.coverage = coverage
		return h, job.run(t.Context())
	}
	off, err := run(nil)
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the rows are not v5")
	on, err := run(&mergeCoverage{store: &fakeCoverageStore{refuseOpen: refused}, repositories: []string{survivalRepo}})
	if !errors.Is(err, refused) || len(on.store.runs) != 1 || on.store.runs[0].OK != 1 {
		t.Fatalf("run = %v with %d run rows; want the refusal of the coverage pass after the repository's facts", err, len(on.store.runs))
	}
	if off.github.count() != on.github.count() {
		t.Fatalf("%d GitHub requests without coverage and %d with a refused store; want the same", off.github.count(), on.github.count())
	}
}

func TestCoverageReadsTheClaimsOfTheFactsOnEveryReplica(t *testing.T) {
	t.Parallel()
	answer := func(unclaimed int) replicaClient {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, err := fmt.Fprintf(w, "{\"unclaimed\":%d}\n", unclaimed); err != nil {
				t.Error(err)
			}
		}))
		t.Cleanup(server.Close)
		return replicaClient{address: server.URL, client: telemetry.NewClient(server.URL, telemetry.Login{User: "job"})}
	}
	base := &basePublication{publicationRow: publicationRow{Project: coverageProject, Repo: "example-org/example-proofs", Seq: 2}}
	for _, c := range []struct {
		second int
		want   bool
	}{{0, true}, {1, false}} {
		claimed, err := newCoverageStore([]replicaClient{answer(0), answer(c.second)}).sourcesClaimed(t.Context(), base)
		if err != nil || claimed != c.want {
			t.Errorf("with %d facts of no claim on the second replica, claimed = %t, %v; want %t", c.second, claimed, err, c.want)
		}
	}
}

func TestCoverageAsksEveryReplicaForTheOtherProjects(t *testing.T) {
	t.Parallel()
	const failed = "a replica that fails"
	for _, c := range []struct {
		name    string
		answers [2]string
		want    bool
		err     string
	}{
		{"NoReplicaHasARow", [2]string{`{"rows":0}`, `{"rows":0}`}, false, ""},
		{"TheFirstHasARow", [2]string{`{"rows":1}`, failed}, true, ""},
		{"TheSecondHasARow", [2]string{`{"rows":0}`, `{"rows":2}`}, true, ""},
		{"TheSecondFails", [2]string{`{"rows":0}`, failed}, false, "read whether another project names the repository"},
		{"TheSecondAnswersNothing", [2]string{`{"rows":0}`, ""}, false, "0 rows"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var replicas []replicaClient
			for _, answer := range c.answers {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if answer == failed {
						http.Error(w, answer, http.StatusInternalServerError)
					} else if _, err := fmt.Fprintln(w, answer); err != nil {
						t.Error(err)
					}
				}))
				t.Cleanup(server.Close)
				replicas = append(replicas, replicaClient{address: server.URL, client: telemetry.NewClient(server.URL, telemetry.Login{User: "job"})})
			}
			named, err := newCoverageStore(replicas).namedElsewhere(t.Context(), coverageProject, []uint64{coverageID})
			if named != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Fatalf("namedElsewhere = %t, %v; want %t and an error that says %q", named, err, c.want, c.err)
			}
		})
	}
}

func TestCoverageCommitsOfOneNumberShareAToken(t *testing.T) {
	t.Parallel()
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		statement, _, _ := strings.Cut(string(body), " SELECT * FROM input()")
		sent = append(sent, statement)
	}))
	t.Cleanup(server.Close)
	store := newCoverageStore([]replicaClient{{address: server.URL, client: telemetry.NewClient(server.URL, telemetry.Login{User: "job"})}})
	store.members = map[string]string{"replica-0": server.URL, "replica-1": "another address"}
	var want []string
	for _, attempt := range [][2]string{{"claim", "first"}, {"claim", "second"}, {"commit", "first"}, {"commit", "second"}, {"confirm", "first"}} {
		if err := store.send(t.Context(), publicationRow{Project: coverageProject, Repo: "example-org/example-proofs", Seq: 7, Phase: attempt[0], Version: attempt[1]}); err != nil {
			t.Fatal(err)
		}
		token := coverageProject + "/example-org/example-proofs/7"
		switch attempt[0] {
		case "claim":
			token += "/" + attempt[1]
		case "confirm":
			token += "/" + attempt[1] + "/confirm"
		}
		want = append(want, "INSERT INTO events.git_merge_publications SETTINGS deduplicate_insert = 'enable', insert_deduplication_token = '"+token+
			"', select_sequential_consistency = 1, async_insert = 0, insert_quorum = 2, insert_quorum_parallel = 0, insert_quorum_timeout = 120000, "+
			"input_format_skip_unknown_fields = 0, input_format_json_ignore_unknown_keys_in_named_tuple = 0, input_format_null_as_default = 0")
	}
	if !slices.Equal(sent, want) {
		t.Fatalf("sent\n%s\nwant\n%s", strings.Join(sent, "\n"), strings.Join(want, "\n"))
	}
}

func TestCoverageOpensOnlyWithEveryReplica(t *testing.T) {
	t.Parallel()
	both := []string{"replica-0", "replica-1"}
	for _, c := range []struct {
		name   string
		second string
		closed bool
		want   string
	}{
		{"AnAddressMissing", "", false, "no address reaches [replica-1]"},
		{"AnAddressThatDoesNotAnswer", "replica-1", true, "read which replica of events.git_merge_publications answers"},
		{"TwoAddressesOfOneReplica", "replica-0", false, "replica replica-0 of events.git_merge_publications answers at both"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			replicas := []*fakeReplica{newFakeReplica(t, "replica-0")}
			if c.second != "" {
				replicas = append(replicas, newFakeReplica(t, c.second))
			}
			var clients []replicaClient
			for _, replica := range replicas {
				replica.registered = both
				clients = append(clients, replica.client())
			}
			if c.closed {
				replicas[1].server.Close()
			}
			store := newCoverageStore(clients)
			if err := store.open(t.Context()); err == nil || !strings.Contains(err.Error(), c.want) || len(store.members) != 0 {
				t.Fatalf("open = %v with the replicas %v, want a refusal that says %q", err, store.members, c.want)
			}
			for _, replica := range replicas {
				if len(replica.sent) > 1 {
					t.Errorf("%s got %q after the replicas did not match", replica.name, replica.sent[1:])
				}
			}
		})
	}
	t.Run("NoReplica", func(t *testing.T) {
		t.Parallel()
		if err := newCoverageStore(nil).open(t.Context()); err == nil {
			t.Fatal("the pass opened with no replica")
		}
	})
}

type stubReplicas struct {
	mu     sync.Mutex
	rows   map[string]string
	names  []repositoryName
	sent   []string
	answer func(replica int, statement string) (string, bool)
}

var stubNames, withThird, replaced = []string{"replica-0", "replica-1"}, []string{"replica-0", "replica-1", "replica-2"}, []string{"replica-0", "replica-2"}

func registeredReplicas(name string, registered []string) string {
	return fmt.Sprintf(`{"replica_name":%q,"registered":["%s"]}`, name, strings.Join(registered, `","`))
}

func (s *stubReplicas) store(t *testing.T) *replicatedCoverageStore {
	t.Helper()
	store := newCoverageStore(nil)
	store.members, store.settleFor = map[string]string{}, 0
	if s.rows == nil {
		s.rows = map[string]string{}
	}
	for replica, name := range stubNames {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			statement := string(body)
			answer, answered := s.answer(replica, statement)
			switch {
			case answered:
			case statement == replicaNames("git_merge_publications"):
				answer = registeredReplicas(name, stubNames)
			case strings.HasPrefix(statement, "INSERT INTO "+nameRows+" "):
				_, text, _ := strings.Cut(statement, " FORMAT JSONEachRow\n")
				var name repositoryName
				if err := json.Unmarshal([]byte(text), &name); err != nil {
					t.Error(err)
				}
				s.names, s.sent = append(s.names, name), append(s.sent, "name "+strconv.FormatUint(name.RepositoryID, 10))
			case strings.HasPrefix(statement, "INSERT INTO "+factRows+" "):
				s.sent = append(s.sent, "fact")
			case strings.HasPrefix(statement, "SELECT DISTINCT repository_id, project FROM "+nameRows+" "):
				for _, name := range s.names {
					if strings.Contains(statement, fmt.Sprintf(" repository_id = %d ", name.RepositoryID)) {
						answer += string(rowsBody([]repositoryName{name}))
					}
				}
			case strings.HasPrefix(statement, "INSERT INTO "+publicationRows+" "):
				_, text, _ := strings.Cut(statement, " FORMAT JSONEachRow\n")
				var row publicationRow
				if err := json.Unmarshal([]byte(text), &row); err != nil {
					t.Error(err)
				}
				s.rows[row.Phase], s.sent = text, append(s.sent, row.Phase)
			default:
				for phase, text := range s.rows {
					if strings.Contains(statement, "phase = "+quote(phase)) {
						answer = text
					}
				}
			}
			if _, err := io.WriteString(w, answer); err != nil {
				t.Error(err)
			}
		}))
		t.Cleanup(server.Close)
		store.members[name] = server.URL
		store.replicas = append(store.replicas, replicaClient{address: server.URL, client: telemetry.NewClient(server.URL, telemetry.Login{User: "job"})})
	}
	return store
}

func (s *stubReplicas) wantSent(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(s.sent, want) {
		t.Errorf("sent %q, want %q", s.sent, want)
	}
}

func TestCoverageCommitsOnlyToTheReplicaSetItOpenedWith(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		after      string
		second     string
		registered []string
		want       string
		sent       []string
	}{
		{"Unchanged", "claim", "replica-1", stubNames, "", []string{"claim", "commit", "confirm"}},
		{"OneMoreBeforeTheCommit", "claim", "replica-1", withThird, "no address reaches [replica-2]", []string{"claim"}},
		{"OneLessBeforeTheCommit", "claim", "replica-1", stubNames[:1], "Keeper registers no [replica-1]", []string{"claim"}},
		{"AnotherInItsPlaceBeforeTheCommit", "claim", "replica-2", replaced, "and the run began with", []string{"claim"}},
		{"OneMoreAfterTheCommit", "commit", "replica-1", withThird, "no address reaches [replica-2]", []string{"claim", "commit"}},
		{"AnotherInItsPlaceAfterTheCommit", "commit", "replica-2", replaced, "and the run began with", []string{"claim", "commit"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubReplicas{}
			stub.answer = func(replica int, statement string) (string, bool) {
				return registeredReplicas([]string{"replica-0", c.second}[replica], c.registered), statement == replicaNames("git_merge_publications") && stub.rows[c.after] != ""
			}
			err := stub.store(t).publish(t.Context(), publicationRow{Project: coverageProject, Repo: coverageRepo, Seq: 1, Version: "first", Facts: []namedFact{}, Segments: []coverageInterval{}}, nil, nil, nil)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("publish = %v, want a refusal that says %q", err, c.want)
			}
			var unconfirmed *unconfirmedInsert
			if errors.As(err, &unconfirmed) != (c.after == "commit") {
				t.Errorf("publish = %v; want an unconfirmed insert only when the commit was sent", err)
			}
			stub.wantSent(t, c.sent...)
		})
	}
}

func TestCoverageConfirmsACommitOnlyWhenEveryReplicaHoldsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, lacks, want string
		sent              []string
	}{
		{"BothHoldEveryRow", "", "", []string{"claim", "commit", "confirm"}},
		{"OneLacksTheCommit", "commit", "the commit of number 1 is unresolved", []string{"claim", "commit"}},
		{"OneLacksTheConfirmation", "confirm", "the confirmation of number 1 is unresolved", []string{"claim", "commit", "confirm"}},
		{"OneHasAConfirmationOfAnotherBase", "", "the confirmation of number 1 is another attempt's", []string{"claim", "commit", "confirm"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubReplicas{}
			stub.answer = func(replica int, statement string) (string, bool) {
				if replica == 0 || !strings.HasPrefix(statement, "SELECT ") {
					return "", false
				}
				if c.name == "OneHasAConfirmationOfAnotherBase" && strings.Contains(statement, "phase = 'confirm'") {
					return strings.Replace(stub.rows["confirm"], `"base_version":""`, `"base_version":"another"`, 1), true
				}
				return "", c.lacks != "" && strings.Contains(statement, "phase = "+quote(c.lacks))
			}
			err := stub.store(t).publish(t.Context(), publicationRow{Project: coverageProject, Repo: coverageRepo, Seq: 1, Version: "first", Facts: []namedFact{}, Segments: []coverageInterval{}}, nil, nil, nil)
			var unconfirmed *unconfirmedInsert
			if c.want == "" && err != nil || c.want != "" && (!errors.As(err, &unconfirmed) || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("publish = %v, want an unconfirmed insert that says %q", err, c.want)
			}
			stub.wantSent(t, c.sent...)
		})
	}
}

func TestCoverageConfirmsTheCommitOfAStoppedAttempt(t *testing.T) {
	t.Parallel()
	const unconfirmed = "publication_unconfirmed"
	commit := publicationRow{Project: coverageProject, Repo: coverageRepo, Seq: 1, Phase: "commit", Version: "first", Facts: []namedFact{}, Segments: []coverageInterval{}}
	stored, err := json.Marshal(commit)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, before, after string
		lacks               bool
		second              string
		registered          []string
		sent                []string
		refusal             string
	}{
		{"Confirmed", unconfirmed, "", false, "replica-1", stubNames, []string{"confirm"}, ""},
		{"ConfirmedAndRefused", unconfirmed, "published_elsewhere", false, "replica-1", stubNames, []string{"confirm"}, ""},
		{"ConfirmedAndStillUnconfirmed", unconfirmed, unconfirmed, false, "replica-1", stubNames, []string{"confirm"}, ""},
		{"OnOneReplicaAlone", unconfirmed, "", true, "replica-1", stubNames, nil, "the unconfirmed commit of number 1"},
		{"WithOneMoreReplica", unconfirmed, "", false, "replica-1", withThird, nil, "no address reaches [replica-2]"},
		{"WithOneReplicaLess", unconfirmed, "", false, "replica-1", stubNames[:1], nil, "Keeper registers no [replica-1]"},
		{"WithAnotherReplicaInItsPlace", unconfirmed, "", false, "replica-2", replaced, nil, "and the run began with"},
		{"Served", "", "", false, "replica-1", stubNames, nil, ""},
		{"AnotherFault", "facts_differ", "facts_differ", false, "replica-1", stubNames, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubReplicas{rows: map[string]string{"commit": string(stored)}}
			stub.answer = func(replica int, statement string) (string, bool) {
				switch {
				case statement == replicaNames("git_merge_publications"):
					return registeredReplicas([]string{"replica-0", c.second}[replica], c.registered), true
				case strings.HasPrefix(statement, "SELECT max(seq)"):
					return `{"seq":1}`, true
				case strings.HasPrefix(statement, "SELECT seq, fault FROM events.git_merge_newest"):
					fault := c.before
					if stub.rows["confirm"] != "" {
						fault = c.after
					}
					return fmt.Sprintf(`{"seq":1,"fault":%q}`, fault), true
				case strings.HasPrefix(statement, "SELECT "+columnNames(publicationReceipt{})+" FROM "):
					return fmt.Sprintf("{\"repo\":%[1]q,\"seq\":1,\"phase\":\"claim\",\"version\":\"first\"}\n{\"repo\":%[1]q,\"seq\":1,\"phase\":\"commit\",\"version\":\"first\"}\n", coverageRepo), true
				case strings.HasPrefix(statement, "SELECT count() AS unclaimed"):
					return `{"unclaimed":0}`, true
				case strings.HasPrefix(statement, "SELECT ") && strings.Contains(statement, " FROM "+factRows):
					return "", true
				}
				return "", c.lacks && replica == 1 && strings.HasPrefix(statement, "SELECT ") && strings.Contains(statement, "phase = 'commit'")
			}
			base, err := stub.store(t).base(t.Context(), coverageStream{coverageProject, coverageRepo})
			stub.wantSent(t, c.sent...)
			if c.refusal != "" {
				wantRefusal(t, err, c.refusal)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if base.fault != c.after || base.usable() != (c.after == "") || !reflect.DeepEqual(base.publicationRow, commit) {
				t.Errorf("the base is %+v with the fault %q and usable = %t, want the commit with the fault %q", base.publicationRow, base.fault, base.usable(), c.after)
			}
		})
	}
}

func TestCoverageNamesARepositoryBeforeItsRows(t *testing.T) {
	t.Parallel()
	first, second := uint64(coverageID), uint64(7)
	row := publicationRow{Project: coverageProject, Repo: coverageRepo, Seq: 1, Version: "first", RepositoryID: &first, Ref: mainRef, Facts: []namedFact{},
		Segments: []coverageInterval{{RepositoryID: &second, Ref: mainRef, State: "partial", Reason: "ref_log_gap"}, {RepositoryID: &first, Ref: mainRef, State: "partial", Reason: "ref_log_gap"}}}
	published := []string{"claim", "commit", "confirm"}
	for _, c := range []struct {
		name  string
		names []repositoryName
		lacks bool
		want  string
		sent  []string
	}{
		{"Unnamed", nil, false, "", append([]string{"name 7", "name 4242"}, published...)},
		{"OneNamed", []repositoryName{{7, coverageProject}}, false, "", append([]string{"name 4242"}, published...)},
		{"BothNamed", []repositoryName{{7, coverageProject}, {coverageID, coverageProject}}, false, "", published},
		{"NamedByAnotherProject", []repositoryName{{7, "OTHER"}, {coverageID, coverageProject}}, false, "", append([]string{"name 7"}, published...)},
		{"NamedByTwoOtherProjects", []repositoryName{{7, "OTHER"}, {7, "THIRD"}, {coverageID, coverageProject}}, false, "", append([]string{"name 7"}, published...)},
		{"OneReplicaLacksTheName", nil, true, "the name of repository 7 in EXAMPLE is not on every replica", []string{"name 7"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubReplicas{names: c.names, answer: func(replica int, statement string) (string, bool) {
				return "", c.lacks && replica == 1 && strings.HasPrefix(statement, "SELECT DISTINCT repository_id, project FROM "+nameRows+" ")
			}}
			err := stub.store(t).publish(t.Context(), row, nil, nil, nil)
			var unconfirmed *unconfirmedInsert
			if c.want == "" && err != nil || c.want != "" && (!errors.As(err, &unconfirmed) || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("publish = %v, want an unconfirmed insert that says %q", err, c.want)
			}
			stub.wantSent(t, c.sent...)
		})
	}
	t.Run("AConflict", func(t *testing.T) {
		t.Parallel()
		stub := &stubReplicas{answer: func(int, string) (string, bool) { return "", false }}
		wantRefusal(t, stub.store(t).remember(t.Context(), []coverageFactRow{{Project: coverageProject, RepositoryID: coverageID, Files: []coverageFile{}}}), "of the 1 new facts")
		stub.wantSent(t, "name 4242", "fact")
	})
}

func TestCoverageStopsOnlyTheRepositoryOfALateCommit(t *testing.T) {
	t.Parallel()
	const unrelated = "example-org/unrelated-proofs"
	served := publicationRow{Project: coverageProject, Repo: unrelated, Seq: 1, Phase: "commit", Version: "first", Facts: []namedFact{}, Segments: []coverageInterval{}}
	stub := &stubReplicas{rows: map[string]string{"commit": string(rowsBody([]publicationRow{served}))}}
	stub.answer = func(replica int, statement string) (string, bool) {
		switch {
		case strings.HasPrefix(statement, "SELECT max(seq)"):
			if strings.Contains(statement, quote(coverageRepo)) && strings.Contains(statement, "select_sequential_consistency = 1") {
				return `{"seq":1}`, true
			}
			return map[bool]string{true: `{"seq":2}`, false: `{"seq":1}`}[strings.Contains(statement, quote(coverageRepo))], true
		case strings.HasPrefix(statement, "SELECT seq, fault FROM events.git_merge_newest"):
			return `{"seq":1,"fault":""}`, true
		case strings.HasPrefix(statement, "SELECT "+columnNames(publicationReceipt{})+" FROM "):
			return fmt.Sprintf("{\"repo\":%[1]q,\"seq\":1,\"phase\":\"claim\",\"version\":\"first\"}\n{\"repo\":%[1]q,\"seq\":1,\"phase\":\"commit\",\"version\":\"first\"}\n", unrelated), true
		case strings.HasPrefix(statement, "SELECT count() AS unclaimed"):
			return `{"unclaimed":0}`, true
		}
		return "", strings.HasPrefix(statement, "SELECT ") && strings.Contains(statement, " FROM "+factRows)
	}
	store := stub.store(t)
	_, err := store.base(t.Context(), coverageStream{coverageProject, coverageRepo})
	wantRefusal(t, err, "a commit of "+coverageProject+"/"+coverageRepo+" is unresolved")
	base, err := store.base(t.Context(), coverageStream{coverageProject, unrelated})
	if err != nil || !base.usable() || base.Seq != 1 {
		t.Errorf("the unrelated repository's base is %+v, %v; want its publication, which the late commit does not change", base, err)
	}
	stub.wantSent(t)
}

func TestCoverageAsksOfAnIntervalWhatTheReaderAsks(t *testing.T) {
	t.Parallel()
	const old, other = "example-org/former-proofs", "OTHER"
	mine := func(version uint32) registration {
		return registration{Version: version, Project: coverageProject, Repository: coverageRepo}
	}
	of := func(row registration, project, repository string, start int, former ...string) registration {
		row.Project, row.Repository, row.Start, row.FormerNames = project, repository, stampOf(minute(start)), former
		return row
	}
	at := func(version uint32) registration { return of(mine(version), coverageProject, coverageRepo, 0) }
	for _, c := range []struct {
		name     string
		registry []registration
		since    uint32
		want     bool
	}{
		{"InEachVersion", []registration{at(1), at(2), at(3)}, 1, true},
		{"RemovedAndAddedAgain", []registration{at(1), of(mine(2), coverageProject, old, 0), at(3)}, 1, false},
		{"SinceItWasAddedAgain", []registration{at(1), of(mine(2), coverageProject, old, 0), at(3)}, 3, true},
		{"OfAnotherProjectInBetween", []registration{at(1), of(mine(2), other, coverageRepo, 0), at(3)}, 1, false},
		{"SinceAVersionThatIsNotThere", []registration{at(2), at(3)}, 1, false},
		{"AnotherStart", []registration{of(mine(1), coverageProject, coverageRepo, 5), at(2)}, 1, false},
		{"AListedRename", []registration{of(mine(1), coverageProject, old, 0), of(mine(2), coverageProject, coverageRepo, 0, old)}, 1, true},
		{"ARenameThatIsNotListed", []registration{of(mine(1), coverageProject, old, 0), at(2)}, 1, false},
		{"AFormerNameThatIsNoLongerListed", []registration{of(mine(1), coverageProject, old, 0), of(mine(2), coverageProject, coverageRepo, 0, old), at(3)}, 1, false},
		{"AFormerNameThatAnotherRepositoryHas", []registration{of(mine(1), coverageProject, old, 0), of(mine(2), coverageProject, coverageRepo, 0, old), of(mine(2), coverageProject, old, 9)}, 1, true},
		{"AFormerNameThatWasASecondRepository", []registration{at(1), of(mine(1), coverageProject, old, 0), of(mine(2), coverageProject, coverageRepo, 0, old)}, 1, false},
	} {
		now := c.registry[slices.IndexFunc(c.registry, func(row registration) bool {
			return row.Version == activeVersion(c.registry) && row.Repository == coverageRepo
		})]
		if got := registeredSince(c.registry, now, c.since); got != c.want {
			t.Errorf("%s: the registry lists the repository without a break since version %d = %t, want %t", c.name, c.since, got, c.want)
		}
	}
}

func TestCoverageCommitsARenameOnlyAfterTheNewestOfTheFormerName(t *testing.T) {
	t.Parallel()
	former := &basePublication{publicationRow: publicationRow{Project: coverageProject, Repo: "example-org/former-proofs", Seq: 4, Version: "fourth"}}
	for _, c := range []struct {
		name    string
		former  *basePublication
		answers [2]uint64
		refused bool
	}{
		{"Unchanged", former, [2]uint64{4, 4}, false},
		{"OneMoreAfterTheClaim", former, [2]uint64{5, 5}, true},
		{"OneMoreOnOneReplica", former, [2]uint64{4, 5}, true},
		{"WithoutARename", nil, [2]uint64{5, 5}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubReplicas{}
			stub.answer = func(replica int, statement string) (string, bool) {
				newest := c.answers[replica]
				if stub.rows["claim"] == "" {
					newest = former.Seq
				}
				return fmt.Sprintf(`{"seq":%d}`, newest), strings.HasPrefix(statement, "SELECT max(seq)") && strings.Contains(statement, quote(former.Repo))
			}
			row := publicationRow{Project: coverageProject, Repo: coverageRepo, Seq: 1, Version: "first", BaseVersion: former.Version, Facts: []namedFact{}, Segments: []coverageInterval{}}
			err := stub.store(t).publish(t.Context(), row, c.former, nil, nil)
			if c.refused {
				wantRefusal(t, err, "so no commit was sent")
				stub.wantSent(t, "claim")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			stub.wantSent(t, "claim", "commit", "confirm")
		})
	}
}

func TestCoverageReadsTheBasesReceiptsOnEveryReplica(t *testing.T) {
	t.Parallel()
	base := &basePublication{publicationRow: publicationRow{Project: coverageProject, Repo: "example-org/example-proofs", Seq: 2, Version: "second", BaseVersion: "first"}}
	answer := func(first string) replicaClient {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for _, row := range []publicationReceipt{{Seq: 1, Phase: "claim", Version: first}, {Seq: 1, Phase: "commit", Version: first}, {Seq: 1, Phase: "confirm", Version: first},
				{Seq: 2, Phase: "claim", Version: "second"}, {Seq: 2, Phase: "commit", Version: "second", BaseVersion: "first"}, {Seq: 2, Phase: "confirm", Version: "second"}} {
				row.Repo = base.Repo
				if err := json.NewEncoder(w).Encode(row); err != nil {
					t.Error(err)
				}
			}
		}))
		t.Cleanup(server.Close)
		return replicaClient{address: server.URL, client: telemetry.NewClient(server.URL, telemetry.Login{User: "job"})}
	}
	receipts, err := newCoverageStore([]replicaClient{answer("first"), answer("first")}).receipts(t.Context(), base)
	if err != nil || !base.follows(receipts) {
		t.Fatalf("control: the receipts of a sound base are %v, %v", receipts, err)
	}
	if receipts, err := newCoverageStore([]replicaClient{answer("first"), answer("other")}).receipts(t.Context(), base); err == nil {
		t.Fatalf("receipts = %v while the second replica has another first publication; want a refusal", receipts)
	}
}

func TestCoverageTakesNoConfirmationForAClaim(t *testing.T) {
	t.Parallel()
	base := &basePublication{publicationRow: publicationRow{Repo: coverageRepo, Seq: 1, Version: "first"}}
	row := func(phase string) publicationReceipt {
		return publicationReceipt{Repo: coverageRepo, Seq: 1, Phase: phase, Version: "first"}
	}
	if !base.follows([]publicationReceipt{row("claim"), row("commit"), row("confirm")}) {
		t.Error("control: a claimed and confirmed commit is not taken as one")
	}
	if base.follows([]publicationReceipt{row("commit"), row("confirm")}) {
		t.Error("a commit without its claim is taken as claimed, because it is confirmed")
	}
}
