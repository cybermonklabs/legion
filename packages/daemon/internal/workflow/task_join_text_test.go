package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const joinTextKey = "LEGION-208"

// textTask is a task of the plans the text of a first step is read from: its id, the tasks it needs,
// the role of each of its steps (an implementer's step is of the type implementation, a reviewer's
// of the type review), the needs whose join GitHub refused as a conflict and whether its join
// branch did not merge into its branch.
type textTask struct {
	id        string
	needs     []string
	roles     []string
	conflicts []string
	unmerged  bool
}

// textPlan is the plan of joinTextKey that holds tasks: the first holds the issue's own branch and
// each other legion/<joinTextKey>.<id>.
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

// stepText is the daemon's lines of the task of the worker of step place of task id of stored
// (placeText).
func stepText(t *testing.T, stored *record.StoredPlan, id string, place int) string {
	t.Helper()
	return placeText(t, stored, id, stepPlace(place))
}

// placeText is the daemon's lines of the task of the worker of place of task id of stored, as the
// engine composes them (standingText, over what the plan tells the task, planToldOf), with the
// task's working copy under /work: the walk of the task as the engine reads it from the plan
// (walkOfTask, with the task that merges, record.StoredPlan.MergingTask), at place, in the phase
// place derives (record.PhaseAt).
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
	told, err := planToldOf(issue, stored, id, record.QualifiedInputs{})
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

// holds fails the test unless text holds want.
func holds(t *testing.T, who, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Fatalf("the %s's task = %q,\nwant it to hold %q", who, text, want)
	}
}

// The first step of a task whose join GitHub refused as a conflict is told to repair it on the
// task's join branch: of tasks a and c, d needs both and has an implementer, so its join branch is
// the base of its pull request, and its first step is told that GitHub could not join the work of
// task c into that join branch, the commands that repair the join there and push the join branch,
// and then the command that starts its own work on its branch from the repaired join; d's second
// step is not told it. f, which has no step that implements, is based on the default branch and
// joins its two conflicting needs on its join branch too, told that branch is not the base of its
// pull request. g, whose join ended with no conflict, is told nothing of a join.
//
// The fault it catches is a conflict the agent of the first step is not told, or told to repair on
// the task's branch where the task has a join branch, so its pull request shows its needs' work as
// its own (its control: the join branch left out of the repair sentence, so the repair is on the
// branch of the task, which d's and f's assertions of the join branch fail).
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
	const repair = " GitHub could not join the work of task c into the join branch legion/LEGION-208.d.join, the base of this task's pull request:" +
		" their changes conflict. Before your own work, repair that join on legion/LEGION-208.d.join, so the pull request shows this task's own work alone:" +
		" `jj -R /work/LEGION-208.d git fetch`, `jj -R /work/LEGION-208.d bookmark track legion/LEGION-208.d.join@origin`," +
		" then `jj -R /work/LEGION-208.d new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.d.join\", exact:\"origin\"), 1)' 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.c\", exact:\"origin\"), 1)' -m \"LEGION-208: join the work of task c\"`," +
		" repair each path that `jj -R /work/LEGION-208.d resolve --list` lists, then `jj -R /work/LEGION-208.d bookmark set legion/LEGION-208.d.join -r @`" +
		" and `jj -R /work/LEGION-208.d git push --bookmark legion/LEGION-208.d.join`." +
		" Then start your own work on the branch legion/LEGION-208.d from the repaired join:" +
		" `jj -R /work/LEGION-208.d new 'heads(exactly(remote_bookmarks(exact:\"legion/LEGION-208.d\", exact:\"origin\"), 1) | exactly(remote_bookmarks(exact:\"legion/LEGION-208.d.join\", exact:\"origin\"), 1))'`," +
		" and repair each path that `jj -R /work/LEGION-208.d resolve --list` lists there; your first commit on legion/LEGION-208.d is from that join."
	holds(t, "first step of d", first, repair)
	lacks(t, "second step of d", stepText(t, stored, "d", 2), "GitHub could not join")

	f := stepText(t, stored, "f", 1)
	holds(t, "first step of f", f, " GitHub could not join the work of task a, task c into the join branch legion/LEGION-208.f.join: their changes conflict."+
		" Before your own work, repair that join on legion/LEGION-208.f.join:")
	holds(t, "first step of f", f, "bookmark set legion/LEGION-208.f.join -r @")
	lacks(t, "first step of f", f, "the base of this task's pull request")
	lacks(t, "first step of g", stepText(t, stored, "g", 1), "GitHub could not")
}

// The first step of a task whose join branch GitHub could not merge into the task's branch, since
// the task's own work there conflicts with what its needs did since, is told to merge it there, on
// the task's branch, and the join branch takes none of that repair: of tasks a and c, h and k each
// need both. h's join branch did not merge into its branch, and h is told the commands of that
// merge and the branch to push. k's join conflicted on c too, and its join branch did not merge: it
// is told first to repair the join of c on its join branch, then to merge the repaired join branch
// into its branch. A task whose join branch merged is told no such merge.
//
// The fault it catches is that conflict told as a conflict of the needs on the join branch, which
// holds their work already (its control: the unmerged join left out of the task's text, under which
// h's first step names no merge).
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
		" GitHub could not merge the join branch legion/LEGION-208.h.join into this branch: its changes conflict with this task's own work."+
			" Before your own work, merge it here: `jj -R /work/LEGION-208.h git fetch`,"+
			" then `jj -R /work/LEGION-208.h new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.h\", exact:\"origin\"), 1)' 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.h.join\", exact:\"origin\"), 1)' -m \"LEGION-208: join the work of tasks a, c\"`,"+
			" repair each path that `jj -R /work/LEGION-208.h resolve --list` lists, then `jj -R /work/LEGION-208.h bookmark set legion/LEGION-208.h -r @`"+
			" and `jj -R /work/LEGION-208.h git push --bookmark legion/LEGION-208.h`."+
			" That merge is the first commit of your step, and the join branch takes none of it: start your own work after it with `jj -R /work/LEGION-208.h new`.")

	k := stepText(t, stored, "k", 1)
	holds(t, "first step of k", k, " GitHub could not join the work of task c into the join branch legion/LEGION-208.k.join, the base of this task's pull request:")
	holds(t, "first step of k", k, " Then merge the repaired join into this branch, which GitHub could not do: its changes conflict with this task's own work:"+
		" `jj -R /work/LEGION-208.k new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.k\", exact:\"origin\"), 1)' 'exactly(remote_bookmarks(exact:\"legion/LEGION-208.k.join\", exact:\"origin\"), 1)' -m \"LEGION-208: join the work of tasks a, c\"`,")
	holds(t, "first step of k", k, "bookmark set legion/LEGION-208.k -r @")
	lacks(t, "first step of d", stepText(t, stored, "d", 1), "GitHub could not")
}

// An implementation step of a task whose pull request has a base other than the issue's default
// branch (record.StoredPlan.BaseOf) is told that base, and the command that opens the pull request
// against it: of a and b, c needs b, d needs a and c, and z, which needs d, is the task that
// merges. c's implementer is told b's branch, and d's implementer d's join branch, while c's
// reviewer is told no base. a, which needs nothing, and z, the task that merges, are told none.
//
// The fault it catches is an implementer that opens its pull request against the default branch,
// so the review of its task reads the work of its needs (its control: the base sentence dropped,
// under which c's implementer is told no base).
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

func TestTheFirstStepNamesQualifiedWorkAndSuppliedRevisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, repo, want string
	}{
		{"same repository", "Acme/Widgets", ""},
		{"another repository", "acme/tools", " Before your step's work, fetch revision passed-head of acme/tools into your working copy for task build of ACME-2; Legion does not merge history from other repositories."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := textPlan(textTask{id: "consume", roles: []string{"implementer"}}, textTask{id: "ship", needs: []string{"consume"}})
			row := &stored.Tasks[0]
			row.Qualified = []record.TaskRef{{Issue: "ACME-2", Block: "b-build", Task: "build"}}
			row.Place = record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			issue := record.Issue{Key: joinTextKey, Repo: "acme/widgets", DefaultBranch: "main", Phase: phase.Implementing}
			source := qualifiedBriefRows{repo: tc.repo}
			e := &Engine{store: source}
			at, err := e.standingPart(t.Context(), nil, scopeOfTask(issue, stored, *row, "ship"), []record.PhaseRow{}, readPull(nil))
			if err != nil {
				t.Fatal(err)
			}
			holds(t, "first step", at.lines, " This task starts from the work of task build of ACME-2."+tc.want)
			if tc.want == "" && strings.Contains(at.lines, "fetch revision") {
				t.Fatalf("same-repository brief tells the agent to fetch another repository: %q", at.lines)
			}
		})
	}
}

type qualifiedBriefRows struct {
	record.Store
	repo string
}

func (r qualifiedBriefRows) Issue(_ context.Context, _ pgx.Tx, key string) (*record.Issue, error) {
	return &record.Issue{Key: key, Repo: r.repo, Generation: 3}, nil
}

func (r qualifiedBriefRows) Plan(context.Context, pgx.Tx, string, uint64) (*record.StoredPlan, error) {
	return &record.StoredPlan{Tasks: []record.PlanTask{
		{Task: "build", BlockID: "b-build", State: record.TaskPassed, PassedHead: "passed-head"},
		{Task: "ship", Needs: []string{"build"}},
	}}, nil
}

func (r qualifiedBriefRows) PullRequestRowOfTask(context.Context, pgx.Tx, record.TaskID) (*record.PullRequest, error) {
	return nil, nil
}

func TestAttestationReadMustCompareTheCurrentQualifiedRevision(t *testing.T) {
	t.Parallel()
	ref := record.TaskRef{Issue: "ACME-2", Block: "b-build", Task: "build"}
	for _, tc := range []struct {
		name     string
		compared map[string]string
		want     bool
	}{
		{name: "local only", compared: map[string]string{}},
		{name: "old qualified revision", compared: map[string]string{"ACME-2/build": "old-head"}},
		{name: "current qualified revision", compared: map[string]string{"ACME-2/build": "passed-head"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := textPlan(textTask{id: "consume", roles: []string{"implementer"}})
			task := &stored.Tasks[0]
			task.Qualified, task.JoinedHead = []record.TaskRef{ref}, "head"
			task.JoinedInputs = record.ReadAnswered(map[string]string{"head:consume": "head"}, task.Task, tc.compared)
			issue := record.Issue{Key: joinTextKey, Repo: "acme/widgets"}
			e := &Engine{store: qualifiedBriefRows{repo: "acme/widgets"}}
			qualified, err := record.ReadQualifiedInputs(t.Context(), e.store, nil, issue, task.Qualified)
			if err != nil {
				t.Fatal(err)
			}
			inputs := stored.AttestationReadInputs(task.Task, nil, qualified)
			got, err := e.passedHeadCurrent(t.Context(), nil, issue, stored, *task, inputs)
			if err != nil || got != tc.want {
				t.Fatalf("ancestry read stands = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
}

func (r qualifiedBriefRows) MergePullRequestRow(context.Context, pgx.Tx, string) (*record.PullRequest, error) {
	return nil, nil
}
