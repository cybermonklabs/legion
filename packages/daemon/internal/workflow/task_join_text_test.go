package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const joinTextKey = "LEGION-208"

type textTask struct {
	id        string
	needs     []string
	roles     []string
	conflicts []string
	unmerged  bool
}

func textPlan(tasks ...textTask) *record.StoredPlan {
	stored := &record.StoredPlan{Version: record.PlanVersion{Issue: joinTextKey, Generation: 1, Version: 1}, Steps: map[string][]record.PlanStep{}}
	for i, task := range tasks {
		branch := "legion/" + joinTextKey
		if i > 0 {
			branch += "." + task.id
		}
		stored.Tasks = append(stored.Tasks, record.PlanTask{Issue: joinTextKey, Generation: 1, Task: task.id, Needs: task.needs, Branch: branch,
			JoinConflicts: task.conflicts, JoinUnmerged: task.unmerged, State: record.TaskRunning})
		for place, role := range task.roles {
			typ := plan.TypeImplementation
			if role == "reviewer" {
				typ = plan.TypeReview
			}
			stored.Steps[task.id] = append(stored.Steps[task.id], record.PlanStep{Issue: joinTextKey, Generation: 1, Task: task.id, Position: place + 1,
				Role: role, Type: typ, AgentKey: task.id})
		}
	}
	return stored
}

func stepText(t *testing.T, stored *record.StoredPlan, id string, place int) string {
	t.Helper()
	return placeText(t, stored, id, stepPlace(place))
}

func placeText(t *testing.T, stored *record.StoredPlan, id string, place record.TaskPlace) string {
	t.Helper()
	issue := record.Issue{Key: joinTextKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing}
	row, ok := stored.TaskOf(id)
	if !ok {
		t.Fatalf("the plan holds no task %s", id)
	}
	merging, _ := stored.MergingTask()
	w := walkOfTask(joinTextKey, stored, row, merging)
	w.Place = place
	issue.Phase = record.PhaseAt(w.Line, w.Place, record.TaskRunning)
	told, err := planToldOf(issue, stored, id)
	if err != nil {
		t.Fatal(err)
	}
	dir := func(name string, _ ghrepo.Repository) string { return "/work/" + name }
	at, err := standingText(issue, dir, w, nil, told, nil)
	if err != nil {
		t.Fatal(err)
	}
	return at.lines
}

func holds(t *testing.T, who, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Fatalf("the %s's task = %q,\nwant it to hold %q", who, text, want)
	}
}

func TestTheFirstStepOfATaskWhoseJoinConflictedIsToldToRepairIt(t *testing.T) {
	t.Parallel()
	stored := textPlan(
		textTask{id: "a", roles: []string{"implementer"}},
		textTask{id: "c", roles: []string{"implementer"}},
		textTask{id: "d", needs: []string{"a", "c"}, roles: []string{"implementer", "reviewer"}, conflicts: []string{"c"}},
		textTask{id: "f", needs: []string{"a", "c"}, roles: []string{"reviewer"}, conflicts: []string{"a", "c"}},
		textTask{id: "g", needs: []string{"a", "c"}, roles: []string{"implementer"}},
		textTask{id: "z", needs: []string{"d", "f", "g"}, roles: []string{"implementer"}})

	first := stepText(t, stored, "d", 1)
	holds(t, "first step of d", first, " GitHub could not join the work of task c into the join branch legion/LEGION-208.d.join, the base of this task's pull request: their changes conflict.")
	holds(t, "first step of d", first, "Resume here only when you can safely apply the repair to legion/LEGION-208.d.join.")
	const repair = " Before your own work, repair that join on legion/LEGION-208.d.join, so the pull request shows this task's own work alone:" +
		" `jj -R /work/LEGION-208.d git fetch`, `jj -R /work/LEGION-208.d bookmark track legion/LEGION-208.d.join@origin`," +
		" then `jj -R /work/LEGION-208.d new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.d.join\", exact:\"origin\"), 1)' 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.c\", exact:\"origin\"), 1)' -m \"LEGION-208: join the work of task c\"`," +
		" repair each path that `jj -R /work/LEGION-208.d resolve --list` lists, then `jj -R /work/LEGION-208.d bookmark set legion/LEGION-208.d.join -r @`" +
		" and `jj -R /work/LEGION-208.d git push --bookmark legion/LEGION-208.d.join`." +
		" After the repaired join is pushed to legion/LEGION-208.d.join, fetch it. Then start your own work on legion/LEGION-208.d:" +
		" `jj -R /work/LEGION-208.d new 'heads(exactly(remote_bookmarks(exact:\"legion/LEGION-208.d\", exact:\"origin\"), 1) | exactly(remote_bookmarks(exact:\"legion/LEGION-208.d.join\", exact:\"origin\"), 1))'`," +
		" and repair each path that `jj -R /work/LEGION-208.d resolve --list` lists there; your first commit on legion/LEGION-208.d is from that join."
	holds(t, "first step of d", first, repair)
	lacks(t, "second step of d", stepText(t, stored, "d", 2), "GitHub could not join")

	f := stepText(t, stored, "f", 1)
	holds(t, "first step of f", f, " GitHub could not join the work of task a, task c into the join branch legion/LEGION-208.f.join: their changes conflict.")
	holds(t, "first step of f", f, " Before your own work, repair that join on legion/LEGION-208.f.join:")
	holds(t, "first step of f", f, "bookmark set legion/LEGION-208.f.join -r @")
	lacks(t, "first step of f", f, "the base of this task's pull request")
	lacks(t, "first step of g", stepText(t, stored, "g", 1), "GitHub could not")
}

func TestTheFirstStepOfATaskWhoseJoinBranchDidNotMergeIsToldToMergeIt(t *testing.T) {
	t.Parallel()
	stored := textPlan(
		textTask{id: "a", roles: []string{"implementer"}},
		textTask{id: "c", roles: []string{"implementer"}},
		textTask{id: "d", needs: []string{"a", "c"}, roles: []string{"implementer"}},
		textTask{id: "h", needs: []string{"a", "c"}, roles: []string{"implementer"}, unmerged: true},
		textTask{id: "k", needs: []string{"a", "c"}, roles: []string{"implementer"}, conflicts: []string{"c"}, unmerged: true},
		textTask{id: "z", needs: []string{"d", "h", "k"}, roles: []string{"implementer"}})

	holds(t, "first step of h", stepText(t, stored, "h", 1),
		" Before your own work, merge it here: `jj -R /work/LEGION-208.h git fetch`,"+
			" then `jj -R /work/LEGION-208.h new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.h\", exact:\"origin\"), 1)' 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.h.join\", exact:\"origin\"), 1)' -m \"LEGION-208: join the work of tasks a, c\"`,"+
			" repair each path that `jj -R /work/LEGION-208.h resolve --list` lists, then `jj -R /work/LEGION-208.h bookmark set legion/LEGION-208.h -r @`"+
			" and `jj -R /work/LEGION-208.h git push --bookmark legion/LEGION-208.h`."+
			" That merge is the first commit of your step, and the join branch takes none of it: start your own work after it with `jj -R /work/LEGION-208.h new`.")

	k := stepText(t, stored, "k", 1)
	holds(t, "first step of k", k, " GitHub could not join the work of task c into the join branch legion/LEGION-208.k.join, the base of this task's pull request:")
	holds(t, "first step of k", k, " After the repaired join is pushed to legion/LEGION-208.k.join, fetch it.")
	holds(t, "first step of k", k, "Resume here only when you can safely apply the repair to legion/LEGION-208.k. "+
		"`jj -R /work/LEGION-208.k new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.k\", exact:\"origin\"), 1)' 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.k.join\", exact:\"origin\"), 1)' -m \"LEGION-208: join the work of tasks a, c\"`,")
	holds(t, "first step of k", k, "bookmark set legion/LEGION-208.k -r @")
	lacks(t, "first step of d", stepText(t, stored, "d", 1), "GitHub could not")
}

func TestAnImplementationStepNamesItsPullRequestsBase(t *testing.T) {
	t.Parallel()
	const opens = "Open the pull request of this task against"
	stored := textPlan(
		textTask{id: "a", roles: []string{"implementer"}},
		textTask{id: "b", roles: []string{"implementer"}},
		textTask{id: "c", needs: []string{"b"}, roles: []string{"implementer", "reviewer"}},
		textTask{id: "d", needs: []string{"a", "c"}, roles: []string{"implementer"}},
		textTask{id: "z", needs: []string{"d"}, roles: []string{"implementer"}})

	if got := stepText(t, stored, "c", 1); !strings.HasSuffix(got, " Open the pull request of this task against legion/LEGION-208.b: gh pr create --base legion/LEGION-208.b.") {
		t.Fatalf("the implementer of c's task = %q, want it to end naming b's branch as the base", got)
	}
	lacks(t, "reviewer of c", stepText(t, stored, "c", 2), opens)
	if got := stepText(t, stored, "d", 1); !strings.HasSuffix(got, " Open the pull request of this task against legion/LEGION-208.d.join: gh pr create --base legion/LEGION-208.d.join.") {
		t.Fatalf("the implementer of d's task = %q, want it to end naming d's join branch as the base", got)
	}
	lacks(t, "implementer of a", stepText(t, stored, "a", 1), opens)
	lacks(t, "implementer of z", stepText(t, stored, "z", 1), opens)
}
