package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
		w.land(1, 10)
		w.mustRun(60)
		w.github.id = coverageID + 1
		w.github.pulls[0].baseID = coverageID + 1
		w.mustRun(120)
		if got := w.intervals(); got != "0..45 repository_id_changed | 0..105 complete" {
			t.Fatalf("intervals = %s", got)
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
		if err := os.Symlink(w.bare, filepath.Join(filepath.Dir(w.bare), "renamed-proofs.git")); err != nil {
			t.Fatal(err)
		}
		w.github.asked, w.github.name = renamed, renamed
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
			w.mustRun(180)
			w.want("0..165 publication_unusable", "")
			w.mustRun(240)
			w.want("0..225 complete", one+" | "+two)
			for _, f := range w.store.stored[2:] {
				if f.Version != w.newest().Version {
					t.Fatalf("the publication names a fact of %s; want new facts of its own version %s", f.Version, w.newest().Version)
				}
			}
			if len(w.newest().Facts) != 2 || len(w.store.stored) != 4 {
				t.Fatalf("%d facts named and %d stored; want 2 and the 2 before them", len(w.newest().Facts), len(w.store.stored))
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
			w.mustRun(180)
			w.want("0..165 publication_unusable", "")
			if got := w.newest().BaseVersion; got != "" {
				t.Fatalf("the publication follows %q; want a new start", got)
			}
			w.mustRun(240)
			w.want("0..225 complete", one+" | "+two)
		})
	}
	t.Run("UnusableBase", func(t *testing.T) {
		t.Parallel()
		w := begin(t)
		w.store.fault = "facts_differ"
		w.mustRun(120)
		w.want("0..105 publication_unusable", "")
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two)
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
			w.store.sources[n] = slices.DeleteFunc(w.store.sources[n], func(row proofSource) bool { return row.SHA == second })
		}
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 65))
		wantRefusal(t, w.run(180), "proofs_conflict")
		w.want("0..105 proofs_conflict | 105..165 complete", one+" | "+two)
		if got := *w.store.stored[2].SourceRunAt; len(w.store.stored) != 3 || got != stampOf(minute(70)) {
			t.Fatalf("%d facts stored, the last at %s; want the fact of minute 70 kept", len(w.store.stored), got.time())
		}
	})
	t.Run("AnOlderResultAfterANewStart", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 70))
		w.mustRun(120)
		for n := range w.store.sources {
			w.store.sources[n] = slices.DeleteFunc(w.store.sources[n], func(row proofSource) bool { return row.SHA == second })
		}
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 65))
		w.store.fault = "facts_differ"
		w.mustRun(180)
		w.want("0..165 publication_unusable", "")
		for _, at := range []int{240, 300} {
			wantRefusal(t, w.run(at), "proofs_conflict")
			if got := w.intervals(); !strings.HasPrefix(got, "0..10+1ms complete | 10+1ms..") || !strings.Contains(got, "proofs_conflict") {
				t.Fatalf("intervals = %s; want the conflict from the merge on", got)
			}
		}
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 310))
		w.mustRun(360)
		w.mustRun(420)
		w.want("0..405 complete", one+" | "+two)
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
				if len(w.store.stored) != 2 {
					t.Fatalf("%d facts stored; want no fact of a result without a later run", len(w.store.stored))
				}
			}
			w.write(w.source(second, first, provenFile(leanFile, 1, 1), 200))
			w.mustRun(240)
			w.want("0..225 complete", one+" | "+two)
		})
	}
	t.Run("TwoResultsAtOneRun", func(t *testing.T) {
		t.Parallel()
		w, first, second := begin(t)
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 21))
		fails(t, w, 120, "proofs_conflict")
		w.want("0..45 proofs_conflict | 45..105 complete", one+" | "+two)
		third := w.landFiles(3, 110, map[string]string{leanFile: leanText + "-- more\n"}, provenFile(leanFile, 0, 0))
		w.write(w.source(third, second, provenFile(leanFile, 0, 1), 111))
		fails(t, w, 180, "proofs_conflict")
		if got, facts := w.intervals(), w.facts(); !strings.Contains(got, "110") && !strings.HasSuffix(got, "proofs_conflict") || !strings.Contains(facts, "#3 ref_update incomplete?") {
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
		w.want("0..105 complete", "#1 ref_update incomplete? | #2 ref_update incomplete? | #3 ref_update no_lean_or_rocq_file")
		fails(t, w, 180, "source_row_missing")
		w.write(w.source(second, first, unknownResult, 190))
		w.write(w.source(first, w.github.activity[0].after, noProofs(), 191))
		w.mustRun(240)
		w.want("0..165 proof_changed | 165..225 complete", "#1 ref_update no_lean_or_rocq_file | #2 ref_update incomplete | #3 ref_update no_lean_or_rocq_file")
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
	store.quorum = 2
	var want []string
	for _, attempt := range [][2]string{{"claim", "first"}, {"claim", "second"}, {"commit", "first"}, {"commit", "second"}} {
		if err := store.send(t.Context(), publicationRow{Project: coverageProject, Repo: "example-org/example-proofs", Seq: 7, Phase: attempt[0], Version: attempt[1]}); err != nil {
			t.Fatal(err)
		}
		token := coverageProject + "/example-org/example-proofs/7"
		if attempt[0] == "claim" {
			token += "/" + attempt[1]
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
			if err := store.open(t.Context()); err == nil || !strings.Contains(err.Error(), c.want) || store.quorum != 0 {
				t.Fatalf("open = %v with quorum %d, want a refusal that says %q", err, store.quorum, c.want)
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

func TestCoverageReadsTheBasesReceiptsOnEveryReplica(t *testing.T) {
	t.Parallel()
	base := &basePublication{publicationRow: publicationRow{Project: coverageProject, Repo: "example-org/example-proofs", Seq: 2, Version: "second", BaseVersion: "first"}}
	answer := func(first string) replicaClient {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for _, row := range []publicationReceipt{{Seq: 1, Phase: "claim", Version: first}, {Seq: 1, Phase: "commit", Version: first}, {Seq: 2, Phase: "claim", Version: "second"}, {Seq: 2, Phase: "commit", Version: "second", BaseVersion: "first"}} {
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
