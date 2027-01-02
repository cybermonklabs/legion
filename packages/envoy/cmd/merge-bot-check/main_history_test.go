package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestFirstParentHistoryReadsARepositoryOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for format, digits := range map[string]int{"sha1": 40, "sha256": 64} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			commit := func(on, subject string) {
				t.Helper()
				goalGit(t, dir, goalGitDate(at(on)), "commit", "-q", "--allow-empty", "-m", subject)
			}
			goalGit(t, dir, nil, "init", "-q", "-b", "main", "--object-format="+format)
			commit("2026-12-08T10:00:00Z", "the first (#1)")
			goalGit(t, dir, nil, "checkout", "-q", "-b", "side")
			commit("2026-12-08T11:00:00Z", "on a side branch (#77)")
			goalGit(t, dir, nil, "checkout", "-q", "main")
			commit("2026-12-08T12:00:00Z", "the second (#2)")
			goalGit(t, dir, goalGitDate(at("2026-12-08T13:00:00Z")), "merge", "-q", "--no-ff", "-m", "merge the side branch (#3)", "side")
			goalGit(t, dir, nil, "update-ref", "refs/remotes/origin/main", "HEAD")

			history, err := firstParentHistory(t.Context(), dir, "origin/main")
			if err != nil {
				t.Fatal(err)
			}
			subjects := goalGitSubjectNumbers(t, dir)
			var numbers []int
			for _, c := range history {
				if len(c.SHA) != digits {
					t.Errorf("commit %+v; want its whole id of %d digits", c, digits)
				}
				numbers = append(numbers, subjects[c.SHA])
			}
			if !slices.Equal(numbers, []int{3, 2, 1}) {
				t.Fatalf("history %+v holds #%v; want the merge #3, then #2 and #1, without the side branch", history, numbers)
			}
			if parents := history[0].Parents; len(parents) != 2 || parents[0] != history[1].SHA || subjects[parents[1]] != 77 {
				t.Errorf("the merge's parents are %v; want #2's commit and #77's", parents)
			}
			if len(history[2].Parents) != 0 || !history[2].CommittedAt.Equal(at("2026-12-08T10:00:00Z")) {
				t.Errorf("the first commit is %+v; want no parent and its own time", history[2])
			}
		})
	}
}

func TestMainsCreationIsNoForcePushInEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for format, digits := range map[string]int{"sha1": 40, "sha256": 64} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			id := func(prefix string) string { return strings.Repeat(prefix, digits/len(prefix)) }
			first, second, third := id("a001"), id("a002"), id("a003")
			history := []mainCommit{{SHA: third}, {SHA: second}, {SHA: first}}
			forcePush := mainUpdate{ID: 3, Before: id("dead"), After: third, Type: "force_push"}
			merge := mainUpdate{ID: 2, Before: second, After: third, Type: "pr_merge"}
			creation := mainUpdate{ID: 1, Before: id("0"), After: second, Type: "branch_creation"}
			deletion := mainUpdate{ID: 4, Before: third, After: id("0"), Type: "branch_deletion"}

			var forces []int64
			for _, update := range forcedUpdates(history, []mainUpdate{deletion, forcePush, merge, creation}) {
				forces = append(forces, update.ID)
			}
			if !slices.Equal(forces, []int64{forcePush.ID}) {
				t.Errorf("force pushes are updates %v; want the force push, %d, alone", forces, forcePush.ID)
			}
			brought := map[string]int64{}
			for commit, update := range arrivals(history, []mainUpdate{deletion, merge, creation}, nil) {
				brought[commit] = update.ID
			}
			if want := map[string]int64{third: merge.ID, second: creation.ID, first: creation.ID}; !maps.Equal(brought, want) {
				t.Errorf("updates brought %v; want the merge to bring its own commit and the creation every older one: %v", brought, want)
			}
		})
	}
}
