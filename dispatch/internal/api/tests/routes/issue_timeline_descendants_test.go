//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func TestIssueTimelineDescendantsHaveIssueStatusAndViewerBoundNeeds(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	parent := tour.Issue(t)
	project, private := tour.ProjectOf(t, parent), tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	child := func(project, label string) string {
		t.Helper()
		issue := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": project, "parent": parent.Key, "title": label}, "alice")
		tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(":::plan_task{#child-work size=\"90\"}\n%s\n:::\n", label))
		return issue.Key
	}
	done := child(project, "Finished child work")
	open := child(project, "Open child work")
	hidden := child(private, "Private child work")
	testserver.UploadIssueDocument(t, tour.Handler, open, "plan.md", `:::plan_task{#child-work size="90"}
Open child work
:::

:::plan_task{#private-piece}
Author-only work
:::
`)
	closedAt := apitest.DatabaseClock(t, tour.Database).Add(-time.Minute)
	apitest.SeedExec(t, tour.Database, "date the successful child close", `update issues set status = 'done', closed_at = $2 where key = $1`, done, closedAt)
	var refs []string
	for _, key := range []string{open, done, hidden} {
		refs = append(refs, "dispatch://"+key+"/artifact/plan-md#b-child-work")
	}
	refs = append(refs, "dispatch://"+open+"/artifact/plan-md#b-private-piece")
	tour.IssueDocument(t, parent.Key, "plan.md", fmt.Sprintf(":::plan_task{#root-work size=\"120\" needs=\"%s\"}\nDo the parent work\n:::\n", strings.Join(refs, " ")))
	apitest.SeedExec(t, tour.Database, "set one child task's sight to its author",
		`update graph_nodes set visibility = 'author' where kind = 'block' and id = $1`, open+"/plan-md#private-piece")

	outside := timelineAnswer(t, tour, parent.Key, "bob")
	if len(outside.Tasks) != 3 || outside.Tasks[1].IssueKey != open || outside.Tasks[2].IssueKey != done || outside.OmittedTasks != 0 {
		t.Fatalf("want own work, open child and done child, with no hidden row or count: %+v", outside)
	}
	if !slices.Equal(outside.Tasks[0].Needs, []string{open + "/child-work", done + "/child-work"}) {
		t.Errorf("outside dependencies = %v", outside.Tasks[0].Needs)
	}
	for i, child := range outside.Tasks[1:] {
		if child.TaskStateKnown == nil || *child.TaskStateKnown || child.Estimate == nil || *child.Estimate != 90 ||
			!child.InPlan || string(child.DoneAt) != "null" || len(child.Runs) != 0 || len(child.Outputs) != 0 {
			t.Errorf("child must carry plan facts only: %+v", child)
		}
		if i == 0 && (child.IssueStatus != "triage" || child.IssueClosedAt != nil) ||
			i == 1 && (child.IssueStatus != "done" || child.IssueClosedAt == nil || !child.IssueClosedAt.Equal(closedAt)) {
			t.Errorf("child %d has the wrong issue status or close date: %+v", i, child)
		}
	}
	owner := timelineAnswer(t, tour, parent.Key, "alice")
	if len(owner.Tasks) != 5 || !slices.Contains(owner.Tasks[0].Needs, hidden+"/child-work") ||
		!slices.Contains(owner.Tasks[0].Needs, open+"/private-piece") {
		t.Fatalf("positive control: the owner can see the private child and need, got %+v", owner)
	}
}

func TestIssueTimelineIncludesGeneratedDescendantTask(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	const title = "Repair the child assembly"
	child := apitest.TourIssue{Key: apitest.CreateIssue(t, tour.Handler,
		map[string]string{"project": project, "parent": parent.Key, "title": title}, "alice").Key}
	tour.IssueDocument(t, child.Key, "plan.md", "# Unmarked plan\n")
	tour.WritePlan(t, child, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
	closedAt := apitest.DatabaseClock(t, tour.Database).Add(-time.Minute)
	timelineRun(t, tour, child, "default", "child-worker", closedAt.Add(-time.Hour), nil)
	apitest.SeedExec(t, tour.Database, "date the generated task's issue close",
		`update issues set status = 'done', closed_at = $2 where key = $1`, child.Key, closedAt)
	taskless := apitest.CreateIssue(t, tour.Handler,
		map[string]string{"project": project, "parent": parent.Key, "title": "Child without tasks"}, "alice")
	tour.IssueDocument(t, taskless.Key, "plan.md", "# Another unmarked plan\n")

	own := timelineAnswer(t, tour, child.Key, "alice")
	if len(own.Tasks) != 1 || own.Tasks[0].Key != "default" || own.Tasks[0].Label != title || !own.Tasks[0].InPlan || len(own.Tasks[0].Runs) != 1 {
		t.Fatalf("control: the child's own timeline should show its generated task and run: %+v", own.Tasks)
	}
	answer := timelineAnswer(t, tour, parent.Key, "alice")
	if len(answer.Tasks) != 1 || answer.OmittedTasks != 0 {
		t.Fatalf("want one generated descendant task: %+v", answer)
	}
	task := answer.Tasks[0]
	if task.IssueKey != child.Key || task.Key != "default" || task.Label != title || task.Needs == nil || len(task.Needs) != 0 ||
		task.Estimate != nil || !task.InPlan || task.TaskStateKnown == nil || *task.TaskStateKnown ||
		task.Runs == nil || len(task.Runs) != 0 || task.Outputs == nil || len(task.Outputs) != 0 || string(task.DoneAt) != "null" ||
		task.IssueStatus != "done" || task.IssueClosedAt == nil || !task.IssueClosedAt.Equal(closedAt) {
		t.Fatalf("want the generated task's plan facts and the child's close: %+v", task)
	}
}

func TestIssueTimelineKeepsAuthoredDescendantTasksOutOfGeneratedFallback(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	const unmarked = "# Plan\n\nUnmarked instructions.\n"
	const marked = ":::plan_task{#default}\nAuthored work\n:::\n"
	child := func(title string) apitest.TourIssue {
		t.Helper()
		issue := apitest.TourIssue{Key: apitest.CreateIssue(t, tour.Handler,
			map[string]string{"project": project, "parent": parent.Key, "title": title}, "alice").Key}
		tour.IssueDocument(t, issue.Key, "plan.md", unmarked)
		tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
		testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", marked)
		return issue
	}
	removed := child("Child with a replaced block")
	testserver.UploadIssueDocument(t, tour.Handler, removed.Key, "plan.md", unmarked)
	hidden := child("Child with an unreadable block")
	apitest.SeedExec(t, tour.Database, "reserve the current task block for its author",
		`update graph_nodes set visibility = 'author' where kind = 'block' and id = $1`, hidden.Key+"/plan-md#default")

	owner := timelineAnswer(t, tour, parent.Key, "alice")
	if len(owner.Tasks) != 1 || owner.Tasks[0].IssueKey != hidden.Key || owner.Tasks[0].Key != "default" || owner.Tasks[0].Label != "Authored work" {
		t.Fatalf("want only the current authored task, with no generated row for the removed block: %+v", owner)
	}
	outside := timelineAnswer(t, tour, parent.Key, "bob")
	if len(outside.Tasks) != 0 || outside.OmittedTasks != 0 {
		t.Fatalf("neither authored task may return as a generated task: %+v", outside)
	}
}

func TestIssueTimelineKeepsHealthyDescendantAfterCorruptPlanHistory(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	child := func(title string) (string, string) {
		t.Helper()
		issue := apitest.TourIssue{Key: apitest.CreateIssue(t, tour.Handler,
			map[string]string{"project": project, "parent": parent.Key, "title": title}, "alice").Key}
		doc := tour.IssueDocument(t, issue.Key, "plan.md", "# Earlier plan\n")
		tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
		testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", "# Current plan\n")
		return issue.Key, doc.ID
	}
	corrupt, artifact := child("Child with a corrupt earlier plan")
	healthy, _ := child("Child with a healthy earlier plan")
	tasks := func() []string {
		t.Helper()
		var keys []string
		for _, task := range timelineAnswer(t, tour, parent.Key, "alice").Tasks {
			keys = append(keys, task.IssueKey+"/"+task.Key)
		}
		return keys
	}
	if want, got := []string{corrupt + "/default", healthy + "/default"}, tasks(); !slices.Equal(got, want) {
		t.Fatalf("before corruption, got tasks %v, want %v", got, want)
	}
	corruptTimelineFirstPlanVersion(t, tour, artifact)
	if want, got := []string{healthy + "/default"}, tasks(); !slices.Equal(got, want) {
		t.Fatalf("after corruption, got tasks %v, want %v", got, want)
	}
}

func TestIssueTimelineStopsAtHiddenIntermediateIssue(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	hidden := apitest.CreateIssue(t, tour.Handler,
		map[string]string{"project": project, "parent": parent.Key, "title": "Author-only child"}, "alice")
	grandchild := apitest.CreateIssue(t, tour.Handler,
		map[string]string{"project": project, "parent": hidden.Key, "title": "Public grandchild"}, "alice")
	tour.IssueDocument(t, grandchild.Key, "plan.md", ":::plan_task{#grandchild-work}\nBuild the bracket\n:::\n")
	ref := "dispatch://" + grandchild.Key + "/artifact/plan-md#b-grandchild-work"
	tour.IssueDocument(t, parent.Key, "plan.md", fmt.Sprintf(":::plan_task{#own needs=\"%s\"}\nBuild the assembly\n:::\n", ref))
	apitest.SeedExec(t, tour.Database, "hide the intermediate issue from the outsider",
		`update graph_nodes set visibility = 'author' where kind = 'issue' and id = $1`, hidden.Key)

	public := timelineAnswer(t, tour, grandchild.Key, "bob")
	if len(public.Tasks) != 1 || public.Tasks[0].Key != "grandchild-work" {
		t.Fatalf("control: the grandchild is independently readable by the outsider: %+v", public)
	}
	owner := timelineAnswer(t, tour, parent.Key, "alice")
	if len(owner.Tasks) != 2 || owner.Tasks[1].IssueKey != grandchild.Key ||
		!slices.Equal(owner.Tasks[0].Needs, []string{grandchild.Key + "/grandchild-work"}) {
		t.Fatalf("control: the owner can see the grandchild's task and dependency: %+v", owner)
	}
	outside := timelineAnswer(t, tour, parent.Key, "bob")
	if len(outside.Tasks) != 1 || outside.Tasks[0].Key != "own" || len(outside.Tasks[0].Needs) != 0 || outside.OmittedTasks != 0 {
		t.Fatalf("a hidden intermediate issue must hide the grandchild's row, dependency and count: %+v", outside)
	}
}

func TestIssueTimelineDescendantQueryBudgetAndCap(t *testing.T) {
	t.Parallel()
	trace := &apitest.PoolStatements{}
	tour := testserver.NewRouteTourTracing(t, trace)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	tour.IssueDocument(t, parent.Key, "plan.md", ":::plan_task{#own size=\"30\"}\nParent work\n:::\n")
	var plan strings.Builder
	for task := 1; task <= 10; task++ {
		fmt.Fprintf(&plan, ":::plan_task{#part-%d size=\"30\"}\nBuild part %d\n:::\n\n", task, task)
	}
	seed := func(first, last int) {
		t.Helper()
		apitest.SeedExec(t, tour.Database, "seed ten plan tasks per visible descendant", `with children as (
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
			select $1 || '-' || n, $1, n, 'Widget subassembly ' || n, 'todo', $2,
			       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			from generate_series($3::int, $4::int) n returning key
		), plans as (
			insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
			select key, $1, 'plan-md', 'plan.md', 'doc', 'plan', '{"kind":"user","id":"alice"}'
			from children returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, $5 from plans`, project, parent.Key, first, last, plan.String())
	}
	measure := func(want, omitted int) (int, time.Duration) {
		t.Helper()
		var clocks []time.Duration
		var statements int
		for trial := range 6 {
			request := timelineRequest(t, parent.Key, "alice")
			before := trace.Count()
			start := time.Now()
			response := tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
			elapsed := time.Since(start)
			answer := timelineOf[timelineTestAnswer](t, apitest.WantStatus(t, "read timeline descendant budget", response, 200))
			if len(answer.Tasks) != want || answer.OmittedTasks != omitted || answer.Tasks[0].Key != "own" {
				t.Fatalf("tasks = %d, omitted = %d, want %d and %d with parent first", len(answer.Tasks), answer.OmittedTasks, want, omitted)
			}
			if trial == 0 {
				continue
			}
			clocks = append(clocks, elapsed)
			statements = len(slices.DeleteFunc(trace.Since(before), func(statement apitest.DrivenStatement) bool { return !statement.Marked }))
		}
		slices.Sort(clocks)
		t.Logf("%d visible tasks in response, %d omitted: %d SQL statements, median %v", want, omitted, statements, clocks[len(clocks)/2])
		return statements, clocks[len(clocks)/2]
	}
	_, baseline := measure(1, 0)
	seed(2, 2)
	one, _ := measure(11, 0)
	seed(3, 61)
	sixty, total := measure(601, 0)
	if one == 0 || one != sixty {
		t.Errorf("statements for 1 and 60 descendants = %d and %d, want the same nonzero count", one, sixty)
	}
	t.Logf("60 descendants added %v over no descendants", total-baseline)
	seed(62, 102)
	apitest.SeedExec(t, tour.Database, "move the first child to the closed bucket", `update issues set status = 'done', closed_at = now() where key = $1 || '-2'`, project)
	measure(1000, 11)
	full := timelineAnswer(t, tour, parent.Key, "alice")
	if slices.ContainsFunc(full.Tasks, func(task timelineTestTask) bool { return task.IssueKey == project+"-2" }) {
		t.Error("the closed child's tasks displaced tasks of open descendants")
	}
	private := tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	hidden := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": private, "parent": parent.Key, "title": "Private subassembly"}, "alice")
	tour.IssueDocument(t, hidden.Key, "plan.md", plan.String())
	grandchild := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": tour.Project(t), "parent": hidden.Key, "title": "Public subassembly under the private one"}, "alice")
	tour.IssueDocument(t, grandchild.Key, "plan.md", plan.String())
	owner, outsider := timelineAnswer(t, tour, parent.Key, "alice"), timelineAnswer(t, tour, parent.Key, "bob")
	if owner.OmittedTasks != 31 || outsider.OmittedTasks != 11 ||
		slices.ContainsFunc(outsider.Tasks, func(task timelineTestTask) bool {
			return task.IssueKey == hidden.Key || task.IssueKey == grandchild.Key
		}) {
		t.Errorf("the private subtree's twenty tasks should affect only its owner's timeline, got owner %d and outsider %d omitted", owner.OmittedTasks, outsider.OmittedTasks)
	}
}
