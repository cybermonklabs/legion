//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

type timelineChildRosterRow struct {
	Key      string          `json:"key"`
	Parent   string          `json:"parent"`
	Title    string          `json:"title"`
	Status   string          `json:"status"`
	ClosedAt json.RawMessage `json:"closed_at"`
	Tasks    *int            `json:"tasks"`
	Spans    json.RawMessage `json:"spans"`
}

type timelineChildRosterAnswer struct {
	ChildIssues        []timelineChildRosterRow   `json:"child_issues"`
	OmittedChildIssues int                        `json:"omitted_child_issues"`
	Tasks              []json.RawMessage          `json:"tasks"`
	OmittedTasks       int                        `json:"omitted_tasks"`
	EstimateRatio      *timelineEstimateTestRatio `json:"estimate_ratio"`
	SignsIncomplete    bool                       `json:"signs_incomplete"`
}

func readTimelineChildRoster(t *testing.T, tour *testserver.RouteTour, issue, reader string) timelineChildRosterAnswer {
	t.Helper()
	reply := tour.Serve(timelineRequest(t, issue, reader))
	return timelineOf[timelineChildRosterAnswer](t,
		apitest.WantStatus(t, fmt.Sprintf("read timeline of %s as %s", issue, reader), reply, http.StatusOK))
}

func requireTimelineTriageChild(t *testing.T, row timelineChildRosterRow, key, parent, title string, tasks int) {
	t.Helper()
	if row.Key != key || row.Parent != parent || row.Title != title || row.Status != "triage" || string(row.ClosedAt) != "null" {
		t.Errorf("child %s: got key %q, parent %q, title %q, status %q, closed_at %s; want key %q, parent %q, title %q, triage, and null",
			key, row.Key, row.Parent, row.Title, row.Status, row.ClosedAt, key, parent, title)
	}
	if row.Tasks == nil {
		t.Errorf("child %s: tasks missing or null, want %d", key, tasks)
	} else if *row.Tasks != tasks {
		t.Errorf("child %s: tasks = %d, want %d visible plan tasks", key, *row.Tasks, tasks)
	}
}

func TestIssueTimelineChildRosterKeepsVisiblePathsAndPlanCounts(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	project := tour.ProjectOf(t, root)
	child := func(parent, title string) string {
		t.Helper()
		return apitest.CreateIssue(t, tour.Handler,
			map[string]string{"project": project, "parent": parent, "title": title}, "alice").Key
	}
	const (
		planlessTitle = "Child without a plan"
		plannedTitle  = "Grandchild with a plan"
		hiddenTitle   = "Author-only child"
		publicTitle   = "Public grandchild under the author-only child"
	)
	planless := child(root.Key, planlessTitle)
	planned := child(planless, plannedTitle)
	hidden := child(root.Key, hiddenTitle)
	public := child(hidden, publicTitle)
	plan := tour.IssueDocument(t, planned, "plan.md", `:::plan_task{#shared}
Build the public part
:::

:::plan_task{#author-only}
Build the private part
:::
`)
	apitest.SeedExec(t, tour.Database, "make one issue and one plan task author-only", `
		update graph_nodes set visibility = 'author'
		where (kind = 'issue' and id = $1) or (kind = 'block' and id = $2)`,
		hidden, planned+"/"+plan.Slug+"#author-only")

	apitest.WantStatus(t, "the grandchild is independently readable by Bob",
		tour.Serve(timelineRequest(t, public, "bob")), http.StatusOK)

	var rootPlan strings.Builder
	for task := 1; task <= 1000; task++ {
		fmt.Fprintf(&rootPlan, ":::plan_task{#root-%d}\nBuild root part %d\n:::\n\n", task, task)
	}
	tour.IssueDocument(t, root.Key, "plan.md", rootPlan.String())

	owner := readTimelineChildRoster(t, tour, root.Key, "alice")
	if len(owner.ChildIssues) != 4 || owner.OmittedChildIssues != 0 {
		t.Fatalf("Alice can see both branches: want four children and no omissions, got %+v (%d omitted)", owner.ChildIssues, owner.OmittedChildIssues)
	}
	requireTimelineTriageChild(t, owner.ChildIssues[0], planless, root.Key, planlessTitle, 0)
	requireTimelineTriageChild(t, owner.ChildIssues[1], planned, planless, plannedTitle, 2)
	requireTimelineTriageChild(t, owner.ChildIssues[2], hidden, root.Key, hiddenTitle, 0)
	requireTimelineTriageChild(t, owner.ChildIssues[3], public, hidden, publicTitle, 0)

	outsider := readTimelineChildRoster(t, tour, root.Key, "bob")
	if len(outsider.Tasks) != 1000 || outsider.OmittedTasks != 1 {
		t.Errorf("fixture must fill the main task list with root tasks and omit Bob's one visible grandchild task: got %d tasks, %d omitted",
			len(outsider.Tasks), outsider.OmittedTasks)
	}
	if len(outsider.ChildIssues) != 2 || outsider.OmittedChildIssues != 0 {
		t.Fatalf("Bob can see only the public branch: want two children and no omissions, got %+v (%d omitted)", outsider.ChildIssues, outsider.OmittedChildIssues)
	}
	requireTimelineTriageChild(t, outsider.ChildIssues[0], planless, root.Key, planlessTitle, 0)
	requireTimelineTriageChild(t, outsider.ChildIssues[1], planned, planless, plannedTitle, 1)
	if outsider.SignsIncomplete || string(outsider.ChildIssues[0].Spans) != "[]" {
		t.Errorf("child %s has no tracked status: spans = %s, signs_incomplete = %t; want [] and false",
			planless, outsider.ChildIssues[0].Spans, outsider.SignsIncomplete)
	}
}

func TestIssueTimelineChildRosterCapsInOrderAndCountsVisibleOmissions(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	project := tour.ProjectOf(t, root)
	hidden := apitest.CreateIssue(t, tour.Handler,
		map[string]string{"project": project, "parent": root.Key, "title": "Author-only open child"}, "alice").Key
	apitest.SeedExec(t, tour.Database, "hide the first open child from Bob",
		`update graph_nodes set visibility = 'author' where kind = 'issue' and id = $1`, hidden)
	older := apitest.DatabaseClock(t, tour.Database).Truncate(time.Second).Add(-2 * time.Hour)
	newer := older.Add(time.Hour)
	apitest.SeedExec(t, tour.Database, "seed 995 open and seven closed public children", `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank, closed_at)
		select $1 || '-' || n, $1, n, 'Child ' || n, status, $2,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), closed_at
		from (
			select n, case when n % 2 = 0 then 'todo' else 'triage' end as status, null::timestamptz as closed_at
			from generate_series(2994, 2000, -1) n
			union all values
				(1106, 'done', null), (1105, 'done', null), (1104, 'done', null),
				(1103, 'done', $4::timestamptz), (1102, 'done', $4::timestamptz),
				(1101, 'done', $3::timestamptz), (1100, 'done', null)
		) children`, project, root.Key, older, newer)

	owner := readTimelineChildRoster(t, tour, root.Key, "alice")
	if len(owner.ChildIssues) != 1000 || owner.OmittedChildIssues != 3 {
		t.Errorf("Alice sees 1003 eligible children: got %d rows and %d omissions, want 1000 and 3",
			len(owner.ChildIssues), owner.OmittedChildIssues)
	}
	if len(owner.ChildIssues) > 0 && owner.ChildIssues[0].Key != hidden {
		t.Errorf("Alice's first open child = %s, want %s (the author-only child)", owner.ChildIssues[0].Key, hidden)
	}

	outsider := readTimelineChildRoster(t, tour, root.Key, "bob")
	if outsider.OmittedChildIssues != 2 {
		t.Errorf("Bob sees 1002 eligible children: omitted_child_issues = %d, want 2", outsider.OmittedChildIssues)
	}
	if len(outsider.ChildIssues) != 1000 {
		t.Fatalf("Bob's roster has %d rows, want the cap of 1000 after filtering the author-only child", len(outsider.ChildIssues))
	}
	for i, row := range outsider.ChildIssues[:995] {
		if want := fmt.Sprintf("%s-%d", project, 2000+i); row.Key != want {
			t.Errorf("Bob's open child at position %d = %s, want %s", i+1, row.Key, want)
			break
		}
	}
	for i, want := range []struct {
		number int
		closed time.Time
	}{
		{1102, newer}, {1103, newer}, {1101, older}, {1100, time.Time{}}, {1104, time.Time{}},
	} {
		row := outsider.ChildIssues[995+i]
		key := fmt.Sprintf("%s-%d", project, want.number)
		if row.Key != key || row.Status != "done" {
			t.Errorf("Bob's closed child at position %d = %s (%s), want %s (done)", 996+i, row.Key, row.Status, key)
		}
		if want.closed.IsZero() {
			if string(row.ClosedAt) != "null" {
				t.Errorf("child %s: closed_at = %s, want null for %s", row.Key, row.ClosedAt, key)
			}
			continue
		}
		var got time.Time
		if err := json.Unmarshal(row.ClosedAt, &got); err != nil || !got.Equal(want.closed) {
			t.Errorf("child %s: closed_at = %s (decode error %v), want %v for %s", row.Key, row.ClosedAt, err, want.closed, key)
		}
	}
}

func TestIssueTimelineChildRosterSurvivesHistoryFailure(t *testing.T) {
	t.Parallel()
	const marker = "/* timeline child status marks */"
	fault := &apitest.FailingStatement{Marker: marker, Passes: 1}
	var historyErrors []error
	trace := &apitest.SweepQueryTrace{
		Match: func(_ context.Context, sql string) bool { return strings.Contains(sql, marker) },
		End: func(_ string, data pgx.TraceQueryEndData) {
			historyErrors = append(historyErrors, data.Err)
		},
	}
	tour := testserver.NewRouteTourTracing(t, multitracer.New(trace, fault))
	root := tour.Issue(t)
	project := tour.ProjectOf(t, root)
	const title = "Child whose history will be unavailable"
	child := apitest.CreateIssue(t, tour.Handler,
		map[string]string{"project": project, "parent": root.Key, "title": title}, "alice")

	past := createTimelineEstimateIssue(t, tour, project)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	seedTimelineEstimatePlan(t, tour, past, start.Add(-time.Hour), 60, 60, 60, 60, 60)
	for task := 1; task <= 5; task++ {
		seedTimelineEstimateRun(t, tour, past, task, "implementer", start, time.Hour)
	}
	closeTimelineEstimateIssue(t, tour, past, start.Add(2*time.Hour))

	before := readTimelineChildRoster(t, tour, root.Key, "alice")
	if len(historyErrors) != 1 || historyErrors[0] != nil || fault.Failed.Load() != 0 {
		t.Errorf("control should complete one child history statement matching %q: query errors %v, injected failures %d",
			marker, historyErrors, fault.Failed.Load())
	}
	if len(before.ChildIssues) != 1 || before.OmittedChildIssues != 0 || before.SignsIncomplete {
		t.Errorf("healthy read: want one child, no omissions and complete signs, got %+v (%d omitted, signs_incomplete %t)",
			before.ChildIssues, before.OmittedChildIssues, before.SignsIncomplete)
	} else {
		row := before.ChildIssues[0]
		requireTimelineTriageChild(t, row, child.Key, root.Key, title, 0)
		if string(row.Spans) != "[]" {
			t.Errorf("healthy read: child %s spans = %s, want []", row.Key, row.Spans)
		}
	}
	requireTimelineEstimate(t, before.EstimateRatio, project, 5, 1, 1, 1)

	after := readTimelineChildRoster(t, tour, root.Key, "alice")
	if len(historyErrors) != 2 || historyErrors[1] == nil || fault.Failed.Load() != 1 {
		t.Errorf("faulted read should fail its child history statement matching %q: query errors %v, injected failures %d",
			marker, historyErrors, fault.Failed.Load())
	}
	if after.SignsIncomplete {
		t.Error("faulted read: signs_incomplete = true, want false when only child history failed")
	}
	if len(after.ChildIssues) != 1 || after.OmittedChildIssues != 0 {
		t.Fatalf("faulted read: want the child roster with no omissions, got %+v (%d omitted)", after.ChildIssues, after.OmittedChildIssues)
	}
	row := after.ChildIssues[0]
	requireTimelineTriageChild(t, row, child.Key, root.Key, title, 0)
	if string(row.Spans) != "null" {
		t.Errorf("faulted read: child %s spans = %s, want explicit null after the history error", row.Key, row.Spans)
	}
	requireTimelineEstimate(t, after.EstimateRatio, project, 5, 1, 1, 1)
}
