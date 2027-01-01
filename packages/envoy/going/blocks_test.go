package going_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
)

func TestKindsNamedReadsTheTypedWords(t *testing.T) {
	for _, test := range []struct {
		words string
		want  []string
	}{
		{"chart the activity of DEMO", []string{going.BlockChart}},
		{"Graph the deploys per day", []string{going.BlockChart}},
		{"plot DEMO's issues by status as a bar chart", []string{going.BlockChart}},
		{"show it as a table", []string{going.BlockTable}},
		{"what is the progress of DEMO-12", []string{going.BlockProgress}},
		{"give me the list of open issues in DEMO", []string{going.BlockIssueList}},
		{"issue list for DEMO", []string{going.BlockIssueList}},
		{"agent status please", []string{going.BlockAgentStatus}},
		{"who’s working on DEMO", []string{going.BlockAgentStatus}},
		{"how many issues are open", []string{going.BlockMetric}},
		{"the deploy timeline this week", []string{going.BlockTimeline}},
		{"summarise this project", nil},
		{"what does the command bar do", nil},
		{"is DEMO-12 in line with the plan", nil},
	} {
		if got := going.KindsNamed(test.words); !reflect.DeepEqual(got, test.want) {
			t.Errorf("KindsNamed(%q) = %v, want %v", test.words, got, test.want)
		}
	}
}

func issueList(t *testing.T, step int, project string, issues []map[string]any) going.Result {
	t.Helper()
	body, err := json.Marshal(issues)
	if err != nil {
		t.Fatal(err)
	}
	arguments, _ := json.Marshal(map[string]any{"project": project, "all": true})
	return going.Result{Step: step, Call: 1, Tool: "dispatch_issues", Arguments: arguments, Status: 200, Body: body}
}

func issuesOf(project string, count int, status string, priority any) []map[string]any {
	issues := make([]map[string]any, count)
	for index := range issues {
		issues[index] = map[string]any{"project": project, "status": status, "priority": priority}
	}
	return issues
}

func openIssues(t *testing.T, more ...map[string]any) []going.Result {
	demo := slices.Concat(issuesOf("DEMO", 4, "todo", 0), issuesOf("DEMO", 6, "in_progress", 1), issuesOf("DEMO", 3, "todo", 2),
		issuesOf("DEMO", 2, "done", 0), issuesOf("DEMO", 1, "triage", nil), more)
	ops := slices.Concat(issuesOf("OPS", 2, "in_progress", 0), issuesOf("OPS", 4, "todo", 1), issuesOf("OPS", 3, "done", 1), issuesOf("OPS", 2, "todo", 3))
	return []going.Result{issueList(t, 4, "DEMO", demo), issueList(t, 5, "OPS", ops)}
}

func TestAFiltersValueMayBeANumber(t *testing.T) {
	const chart = `{"kind":"chart","title":"Open P0 and P1 issues by project","steps":[{"step":4,"call":1,"rows":""},{"step":5,"call":1,"rows":""}],` +
		`"chain":[{"op":"filter","field":"status","is_not":"done"},{"op":"filter","field":"priority","in":[0,1]},{"op":"group","field":"project"},{"op":"count"}],"x":"project","y":"count"}`
	got, err := draw(t, chart, openIssues(t)...)
	if err != nil || got != `[{"count":10,"project":"DEMO"},{"count":6,"project":"OPS"}]` {
		t.Fatalf("the chart of open P0 and P1 issues drew %s, %v; want DEMO's 10 and OPS's 6", got, err)
	}
	for _, row := range []struct{ filter, want string }{
		{`{"op":"filter","field":"priority","is":0}`, `[{"count":6}]`},
		{`{"op":"filter","field":"priority","is_not":1}`, `[{"count":12}]`},
	} {
		spec := `{"kind":"metric","title":"Issues","steps":[{"step":4,"call":1},{"step":5,"call":1}],"chain":[{"op":"filter","field":"status","is_not":"done"},` + row.filter + `,{"op":"count"}],"field":"count"}`
		if got, err := draw(t, spec, openIssues(t)...); err != nil || got != row.want {
			t.Errorf("the metric over the filter %s drew %s, %v; want %s", row.filter, got, err, row.want)
		}
	}
	labelled := issueList(t, 2, "DEMO", []map[string]any{{"key": "DEMO-1", "sizes": []any{1, 3}}, {"key": "DEMO-2", "sizes": []any{2}}})
	if got, err := draw(t, `{"kind":"table","title":"Issues of that size","steps":[{"step":2,"call":1}],"chain":[{"op":"filter","field":"sizes","has":3}],"columns":["key"]}`, labelled); err != nil || got != `[{"key":"DEMO-1"}]` {
		t.Errorf("the table of the issues whose sizes hold 3 drew %s, %v; want DEMO-1", got, err)
	}

	for name, spec := range map[string]string{
		"a number in its title":        strings.Replace(chart, `"title":"Open P0 and P1 issues by project"`, `"title":"Top 5 projects"`, 1),
		"a number as a group's as":     strings.Replace(chart, `{"op":"group","field":"project"}`, `{"op":"group","field":"project","as":7}`, 1),
		"a number as a count's as":     strings.Replace(chart, `{"op":"count"}`, `{"op":"count","as":16}`, 1),
		"a number as a filter's field": strings.Replace(chart, `"field":"priority","in"`, `"field":3,"in"`, 1),
		"a number as its x":            strings.Replace(chart, `"x":"project"`, `"x":10`, 1),
	} {
		if _, err := going.ParseRunBlock(json.RawMessage(spec)); err == nil || !strings.Contains(err.Error(), "holds no number") {
			t.Errorf("a spec with %s was answered %v, want it refused for holding a number", name, err)
		}
	}
	if _, err := going.ParseRunBlock(json.RawMessage(strings.Replace(chart, `"in":[0,1]`, `"in":[{"p":0}]`, 1))); err == nil || !strings.Contains(err.Error(), "a filter's value is text, a number, or true or false") {
		t.Errorf("a filter whose value is an object was answered %v, want it refused, saying what a filter's value is", err)
	}
}

func TestATableShowsTheProjectThatAnIssuesKeyTells(t *testing.T) {
	issues := issueList(t, 2, "DEMO", []map[string]any{{"key": "DEMO-1", "title": "Board"}, {"key": "BIG-2", "title": "Shards"}})
	const spec = `{"kind":"table","title":"Issues by project","steps":[{"step":2,"call":1}],"chain":[{"op":"sort","field":"project"}],"columns":["key","project"]}`
	if got, err := draw(t, spec, issues); err != nil || got != `[{"key":"BIG-2","project":"BIG"},{"key":"DEMO-1","project":"DEMO"}]` {
		t.Errorf("the table of the issues with their projects drew %s, %v", got, err)
	}
}

func TestATableShowsWhoHoldsTheClaimOfAnIssue(t *testing.T) {
	issues := issueList(t, 2, "DEMO", []map[string]any{
		{"key": "DEMO-1", "claim": map[string]any{"actor": map[string]any{"kind": "session", "id": "s-1", "origin": map[string]any{"session_title": "First agent"}}}},
		{"key": "DEMO-2", "claim": map[string]any{"actor": map[string]any{"kind": "session", "id": "s-2"}}},
		{"key": "DEMO-3", "claim": nil}, {"key": "DEMO-4"}})
	const steps = `{"kind":"table","title":"Claims","steps":[{"step":2,"call":1}],`
	if got, err := draw(t, steps+`"columns":["key","claim"]}`, issues); err != nil ||
		got != `[{"claim":"First agent","key":"DEMO-1"},{"claim":"s-2","key":"DEMO-2"},{"claim":null,"key":"DEMO-3"},{"claim":null,"key":"DEMO-4"}]` {
		t.Errorf("the table of the issues with their claims drew %s, %v", got, err)
	}
	if got, err := draw(t, steps+`"chain":[{"op":"filter","field":"claim","present":true},{"op":"group","field":"claim.actor.origin.session_title","as":"claim"},{"op":"count","as":"issues"}]}`, issues); err != nil ||
		!strings.Contains(got, `{"claim":"First agent","issues":1}`) {
		t.Errorf("the table of the claims by holder drew %s, %v", got, err)
	}
	if got, err := draw(t, steps+`"chain":[{"op":"group","field":"claim"},{"op":"count","as":"issues"},{"op":"sort","field":"claim"}]}`, issues); err != nil ||
		got != `[{"claim":"First agent","issues":1},{"claim":"none","issues":2},{"claim":"s-2","issues":1}]` {
		t.Errorf("the count of the claims of each holder drew %s, %v", got, err)
	}
	if got, err := draw(t, steps+`"chain":[{"op":"filter","field":"claim","present":true},{"op":"sort","field":"claim","order":"desc"}],"columns":["key","claim"]}`, issues); err != nil ||
		got != `[{"claim":"s-2","key":"DEMO-2"},{"claim":"First agent","key":"DEMO-1"}]` {
		t.Errorf("the claimed issues in the order of their holders drew %s, %v", got, err)
	}
}

func TestAClaimIsCountedToTheOneWhoHoldsItAndNotToTheirName(t *testing.T) {
	holder := func(id, title, at string) map[string]any {
		return map[string]any{"at": at, "actor": map[string]any{"kind": "session", "id": id, "origin": map[string]any{"session_title": title}}}
	}
	const early, late = "2026-12-01T09:00:00Z", "2026-12-01T09:00:00.5Z"
	const first, second, third = "01a2be39-e8b2-75ca-ad23-721d75814379", "01a2be39-e8b7-7001-9c51-0b8d5e6a1f20", "01a2c0ff-1111-7001-9c51-0b8d5e6a1f20"
	const steps = `{"kind":"table","title":"Claims","steps":[{"step":2,"call":1}],`
	const count = `"chain":[{"op":"group","field":"claim"},{"op":"count","as":"issues"},{"op":"sort","field":"claim"}]}`
	const listed = `"chain":[{"op":"filter","field":"claim","present":true},{"op":"sort","field":"claim"}],"columns":["key","claim"]}`
	twoWorkers := []map[string]any{
		{"key": "DEMO-1", "claim": holder(third, "Worker", early)}, {"key": "DEMO-2", "claim": holder(first, "Worker", early)}, {"key": "DEMO-3", "claim": holder(third, "Worker", early)},
		{"key": "DEMO-4", "claim": holder("s-3", "Other", early)}, {"key": "DEMO-5", "claim": holder("s-3", "Other", early)}, {"key": "DEMO-6", "claim": nil}}
	renamed := []map[string]any{{"key": "DEMO-1", "claim": holder(first, "Planner", early)}, {"key": "DEMO-2", "claim": holder(first, "Builder", late)}, {"key": "DEMO-3", "claim": holder(first, "Planner", early)}}
	person := func(id string) map[string]any {
		return map[string]any{"at": early, "actor": map[string]any{"kind": "user", "id": id}}
	}
	for _, c := range []struct {
		name, rest string
		issues     []map[string]any
		want       string
	}{
		{"the count of each holder", count, twoWorkers,
			`[{"claim":"Other","issues":2},{"claim":"Worker (01a2be39)","issues":1},{"claim":"Worker (01a2c0ff)","issues":2},{"claim":"none","issues":1}]`},
		{"the issues in the order of their holders", listed, twoWorkers,
			`[{"claim":"Other","key":"DEMO-4"},{"claim":"Other","key":"DEMO-5"},{"claim":"Worker (01a2be39)","key":"DEMO-2"},{"claim":"Worker (01a2c0ff)","key":"DEMO-1"},{"claim":"Worker (01a2c0ff)","key":"DEMO-3"}]`},
		{"the issues of the holders of one name", `"chain":[{"op":"filter","field":"claim","is":"Worker"}],"columns":["key","claim"]}`, twoWorkers,
			`[{"claim":"Worker (01a2c0ff)","key":"DEMO-1"},{"claim":"Worker (01a2be39)","key":"DEMO-2"},{"claim":"Worker (01a2c0ff)","key":"DEMO-3"}]`},
		{"the count of two holders whose ids start alike", count, []map[string]any{{"key": "DEMO-1", "claim": holder(first, "Worker", early)}, {"key": "DEMO-2", "claim": holder(second, "Worker", early)}},
			`[{"claim":"Worker (01a2be39-e8b2)","issues":1},{"claim":"Worker (01a2be39-e8b7)","issues":1}]`},
		{"the count of a holder whose title changed", count, renamed, `[{"claim":"Builder","issues":3}]`},
		{"the count of a holder whose newest claim, and whose first, hold no title", count,
			[]map[string]any{{"key": "DEMO-1", "claim": holder(first, "", early)}, {"key": "DEMO-2", "claim": holder(first, "Planner", early)}, {"key": "DEMO-3", "claim": holder(first, " ", late)}},
			`[{"claim":"Planner","issues":3}]`},
		{"the issues of a holder whose title changed", listed, renamed, `[{"claim":"Builder","key":"DEMO-1"},{"claim":"Builder","key":"DEMO-2"},{"claim":"Builder","key":"DEMO-3"}]`},
		{"the count of people", count, []map[string]any{{"key": "DEMO-1", "claim": person("ana@example.com")}, {"key": "DEMO-2", "claim": person("ana@example.org")}, {"key": "DEMO-3", "claim": holder("s-1", "ana@example.com", early)}},
			`[{"claim":"ana@example.com","issues":1},{"claim":"ana@example.com (s-1)","issues":1},{"claim":"ana@example.org","issues":1}]`},
		{"the count of claims that hold no id", count, []map[string]any{{"key": "DEMO-1", "claim": person("")}, {"key": "DEMO-2", "claim": map[string]any{"at": early}}, {"key": "DEMO-5", "claim": person(" ")}, {"key": "DEMO-3", "claim": holder("", "Worker", early)}, {"key": "DEMO-4", "claim": holder("s-1", "Worker", early)}},
			`[{"claim":"Worker","issues":1},{"claim":"Worker (s-1)","issues":1},{"claim":"unknown holder","issues":3}]`},
		{"the issues whose claims hold no id", listed, []map[string]any{{"key": "DEMO-1", "claim": person("")}, {"key": "DEMO-2", "claim": holder("s-1", "Worker", early)}},
			`[{"claim":"Worker","key":"DEMO-2"},{"claim":"unknown holder","key":"DEMO-1"}]`},
	} {
		if got, err := draw(t, steps+c.rest, issueList(t, 2, "DEMO", c.issues)); err != nil || got != c.want {
			t.Errorf("%s drew %s, %v, want %s", c.name, got, err, c.want)
		}
	}
}

func TestAChartOrATableTakesTheColumnsItsChainMakes(t *testing.T) {
	const chain = `"chain":[{"op":"filter","field":"status","is_not":"done"},{"op":"group","field":"priority"},{"op":"count","as":"issues"},{"op":"sort","field":"priority"}]`
	const steps = `"steps":[{"step":4,"call":1,"rows":""},{"step":5,"call":1,"rows":""}]`
	block, err := going.ParseRunBlock(json.RawMessage(`{"kind":"chart","title":"Open issues by priority",` + steps + `,` + chain + `}`))
	if err != nil {
		t.Fatalf("the chart that names no x and no y was refused: %v", err)
	}
	if block.X != "priority" || block.Y != "issues" {
		t.Errorf("the chart draws x %q and y %q, want the chain's group priority and its count issues", block.X, block.Y)
	}
	data, err := block.Draw(openIssues(t))
	if err != nil {
		t.Fatalf("the chart was refused: %v", err)
	}
	rows, _ := json.Marshal(data.Rows)
	if want := `[{"issues":6,"priority":0},{"issues":10,"priority":1},{"issues":3,"priority":2},{"issues":2,"priority":3},{"issues":1,"priority":"none"}]`; string(rows) != want {
		t.Errorf("the chart draws %s, want %s", rows, want)
	}
	var spec map[string]any
	if json.Unmarshal(data.Spec, &spec) != nil || spec["x"] != "priority" || spec["y"] != "issues" {
		t.Errorf("the chart's spec is %s, want the x and y it was drawn with", data.Spec)
	}

	table, err := going.ParseRunBlock(json.RawMessage(`{"kind":"table","title":"Open issues by priority",` + steps + `,` +
		`"chain":[{"op":"group","field":"priority"},{"op":"count","as":"issues"},{"op":"max","field":"priority","as":"highest"}]}`))
	if err != nil || !slices.Equal(table.Columns, []string{"priority", "issues", "highest"}) {
		t.Errorf("the table that names no columns draws %v (%v), want the chain's group and its columns in their order", table.Columns, err)
	}

	for _, row := range []struct{ name, spec, says string }{
		{"no group", `{"kind":"chart","title":"Open issues",` + steps + `,"chain":[{"op":"filter","field":"status","is_not":"done"},{"op":"count","as":"issues"}]}`,
			"names no x, and its chain's answer holds the columns issues: name x"},
		{"two counts", `{"kind":"chart","title":"Issues by status",` + steps + `,"chain":[{"op":"group","field":"status"},{"op":"count","as":"issues"},{"op":"sum","field":"priority","as":"points"}]}`,
			"names no y, and its chain's answer holds the columns status, issues, points: name y"},
		{"a table of the rows themselves", `{"kind":"table","title":"Open issues",` + steps + `,"chain":[{"op":"filter","field":"status","is_not":"done"}]}`,
			"names no columns, and its chain's answer holds the rows it reads, each with its own fields"},
	} {
		if _, err := going.ParseRunBlock(json.RawMessage(row.spec)); err == nil || !strings.Contains(err.Error(), row.says) {
			t.Errorf("the spec with %s was answered %v, want it refused saying %q", row.name, err, row.says)
		}
	}

	shown := `{"kind":"chart","title":"Open issues by priority",` + steps + `,"chain":[{"op":"group","field":"priority_shown"},{"op":"count","as":"issues"}]}`
	if _, err := draw(t, shown, openIssues(t)...); err == nil || !strings.Contains(err.Error(), "no row holds priority_shown") || !strings.Contains(err.Error(), "such as priority") {
		t.Errorf("the chart grouped by priority_shown was answered %v, want it refused, naming priority", err)
	}
}

func TestAnInheritedPriorityIsCountedAndDrawnAsTheOneItsIssueWorksAt(t *testing.T) {
	issues := issueList(t, 2, "DEMO", []map[string]any{
		{"key": "DEMO-4", "status": "todo", "priority": nil, "resolved_priority": nil, "priority_from": nil},
		{"key": "DEMO-3", "status": "todo", "priority": 2, "resolved_priority": 2, "priority_from": nil},
		{"key": "DEMO-1", "status": "todo", "priority": 0, "resolved_priority": 0, "priority_from": nil},
		{"key": "DEMO-2", "status": "todo", "priority": nil, "resolved_priority": 0, "priority_from": "DEMO-1"},
	})
	const steps = `"steps":[{"step":2,"call":1}]`
	for _, row := range []struct{ name, spec, want string }{
		{
			name: "a chart grouped by priority",
			spec: `{"kind":"chart","title":"Issues by priority",` + steps +
				`,"chain":[{"op":"group","field":"priority"},{"op":"count","as":"issues"},{"op":"sort","field":"priority"}],"x":"priority","y":"issues"}`,
			want: `[{"issues":2,"priority":0},{"issues":1,"priority":2},{"issues":1,"priority":"none"}]`,
		},
		{
			name: "a metric of the P0 issues",
			spec: `{"kind":"metric","title":"P0 issues",` + steps + `,"chain":[{"op":"filter","field":"priority","is":0},{"op":"count"}],"field":"count"}`,
			want: `[{"count":2}]`,
		},
		{
			name: "a table of the issues by priority",
			spec: `{"kind":"table","title":"Issues by priority",` + steps + `,"chain":[{"op":"sort","field":"priority"}],"columns":["key","priority"]}`,
			want: `[{"key":"DEMO-1","priority":0,"priority_from":null,"resolved_priority":0},{"key":"DEMO-2","priority":null,"priority_from":"DEMO-1","resolved_priority":0},` +
				`{"key":"DEMO-3","priority":2,"priority_from":null,"resolved_priority":2},{"key":"DEMO-4","priority":null,"priority_from":null,"resolved_priority":null}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := draw(t, row.spec, issues); err != nil || got != row.want {
				t.Errorf("the block drew %s, %v; want %s", got, err, row.want)
			}
		})
	}
}

func TestAOnePointChartIsToldWhatToDrawInstead(t *testing.T) {
	results := openIssues(t)
	results[0] = issueList(t, 4, "DEMO", issuesOf("DEMO", 3, "todo", 2))
	_, err := draw(t, `{"kind":"chart","title":"Open P0 issues by project","steps":[{"step":4,"call":1},{"step":5,"call":1}],`+
		`"chain":[{"op":"filter","field":"status","is_not":"done"},{"op":"filter","field":"priority","is":0},{"op":"group","field":"project"},{"op":"count"}]}`, results...)
	if err == nil || !strings.Contains(err.Error(), "the chart holds 1 point, and a chart plots at least 2 points; draw a metric or a table for one") {
		t.Errorf("the chart of one point was answered %v, want it refused, saying what to draw instead", err)
	}
}

var eachStatus = []struct {
	status    string
	demo, ops int
}{{"backlog", 6, 4}, {"done", 11, 10}, {"in_progress", 10, 5}, {"needs_review", 2, 1}, {"testing", 2, 1}, {"todo", 8, 8}, {"triage", 3, 2}}

func TestTheChartTasksChainsDrawTheirRows(t *testing.T) {
	const openP0AndP1 = `"chain":[{"op":"filter","field":"status","is_not":"done"},{"op":"filter","field":"priority","in":[0,1]},{"op":"group","field":"project"}%s,{"op":"count","as":"issues"}]`
	demo10 := map[string]any{"project": "DEMO", "status": "triage", "priority": nil, "resolved_priority": 1, "priority_from": "DEMO-1"}
	got, err := draw(t, `{"kind":"chart","title":"Open P0 and P1 issues per project","steps":[{"step":4,"call":1},{"step":5,"call":1}],`+fmt.Sprintf(openP0AndP1, "")+`}`, openIssues(t, demo10)...)
	if want := `[{"issues":11,"project":"DEMO"},{"issues":6,"project":"OPS"}]`; err != nil || got != want {
		t.Errorf("chart-17's chain drew %s, %v; want %s", got, err, want)
	}

	var demo, ops []map[string]any
	var demoRows, opsRows []string
	for _, row := range eachStatus {
		demo = append(demo, issuesOf("DEMO", row.demo, row.status, nil)...)
		ops = append(ops, issuesOf("OPS", row.ops, row.status, nil)...)
		demoRows = append(demoRows, fmt.Sprintf(`{"issues":%d,"project":"DEMO","status":%q}`, row.demo, row.status))
		opsRows = append(opsRows, fmt.Sprintf(`{"issues":%d,"project":"OPS","status":%q}`, row.ops, row.status))
	}
	lists := []going.Result{issueList(t, 2, "DEMO", demo), issueList(t, 3, "OPS", ops)}
	const steps = `"steps":[{"step":2,"call":1},{"step":3,"call":1}]`
	got, err = draw(t, `{"kind":"table","title":"Issues in each status",`+steps+`,"chain":[{"op":"group","field":"status"},{"op":"count","as":"issues"}]}`, lists...)
	if want := `[{"issues":10,"status":"backlog"},{"issues":21,"status":"done"},{"issues":15,"status":"in_progress"},{"issues":3,"status":"needs_review"},` +
		`{"issues":3,"status":"testing"},{"issues":16,"status":"todo"},{"issues":5,"status":"triage"}]`; err != nil || got != want {
		t.Errorf("chart-19's chain drew %s, %v; want %s", got, err, want)
	}

	const twoFields = `{"kind":"table","title":"Issues in each status per project",` + steps + `,"chain":[{"op":"group","field":"project"},{"op":"group","field":"status"},{"op":"count","as":"issues"}]}`
	table, err := going.ParseRunBlock(json.RawMessage(twoFields))
	if err != nil || !slices.Equal(table.Columns, []string{"project", "status", "issues"}) {
		t.Errorf("the table of each status per project draws the columns %v (%v), want project, status and issues", table.Columns, err)
	}
	got, err = draw(t, twoFields, lists...)
	if want := "[" + strings.Join(slices.Concat(demoRows, opsRows), ",") + "]"; err != nil || got != want {
		t.Errorf("the table of each status per project drew %s, %v; want %s", got, err, want)
	}

	_, err = going.ParseRunBlock(json.RawMessage(`{"kind":"chart","title":"Open P0 and P1 issues per project","steps":[{"step":4,"call":1},{"step":5,"call":1}],` +
		fmt.Sprintf(openP0AndP1, `,{"op":"group","field":"priority"}`) + `,"x":"project","y":"issues"}`))
	if err == nil || !strings.Contains(err.Error(), "a chart plots one series, and its chain groups by project and priority: draw a table for two fields, or chart one of them") {
		t.Errorf("the chart of two groups was answered %v, want it refused, saying to draw a table", err)
	}
}

func TestRowsNamedOnAListResultIsToldToLeaveRowsOut(t *testing.T) {
	const spec = `{"kind":"chart","title":"Open issues by project","steps":[{"step":4,"call":1%s},{"step":5,"call":1%s}],` +
		`"chain":[{"op":"filter","field":"status","is_not":"done"},{"op":"group","field":"project"},{"op":"count","as":"issues"}],"x":"project","y":"issues"}`
	for _, rows := range []string{"issues", "$"} {
		named := `,"rows":"` + rows + `"`
		_, err := draw(t, fmt.Sprintf(spec, named, named), openIssues(t)...)
		if err == nil || !strings.Contains(err.Error(), `step 4's result is the list itself, so it has no field "`+rows+`". Leave rows out to read the list`) {
			t.Errorf("rows %q on a result that is a list was answered %v, want it refused, saying to leave rows out", rows, err)
		}
	}
	got, err := draw(t, fmt.Sprintf(spec, "", ""), openIssues(t)...)
	if want := `[{"issues":14,"project":"DEMO"},{"issues":8,"project":"OPS"}]`; err != nil || got != want {
		t.Errorf("the spec with rows left out drew %s, %v; want %s", got, err, want)
	}
}

func TestAColumnItsChainDoesNotWriteIsToldTheColumnsItDoes(t *testing.T) {
	const weekly = `{"kind":"chart","title":"Issues closed each week","steps":[{"step":2,"call":1}],` +
		`"chain":[{"op":"filter","field":"closed_at","present":true},{"op":"group","field":"closed_at","per":"week"},{"op":"count","as":"closed"}],"x":"%s","y":"closed"}`
	_, err := going.ParseRunBlock(json.RawMessage(fmt.Sprintf(weekly, "closed_at")))
	if err == nil || !strings.Contains(err.Error(), `the chart draws "closed_at", and its chain's answer holds no such column: it holds the columns week, closed. `+
		`The group of closed_at writes its values in the column week: draw week`) {
		t.Errorf("the chart of x closed_at over a group of it per week was answered %v, want it refused, naming the column week", err)
	}
	if got, err := draw(t, fmt.Sprintf(weekly, "week"), issuePage(t, 2, 0, 50)); err != nil || got != `[{"closed":2,"week":"2026-11-02"},{"closed":3,"week":"2026-11-09"}]` {
		t.Errorf("the chart of x week drew %s, %v; want the two weeks DEMO closed issues in", got, err)
	}

	holder := func(title string) map[string]any {
		return map[string]any{"actor": map[string]any{"origin": map[string]any{"session_title": title}}}
	}
	claims := issueList(t, 3, "DEMO", []map[string]any{{"key": "DEMO-7", "claim": holder("Planner of DEMO-7")}, {"key": "DEMO-15", "claim": holder("Implementer of DEMO-15")}, {"key": "DEMO-1", "claim": nil}})
	const byHolder = `{"kind":"table","title":"Issues by claim holder","steps":[{"step":3,"call":1}],` +
		`"chain":[{"op":"group","field":"claim.actor.origin.session_title"},{"op":"count","as":"issues"}],"columns":["%s","issues"]}`
	_, err = going.ParseRunBlock(json.RawMessage(fmt.Sprintf(byHolder, "session_title")))
	if err == nil || !strings.Contains(err.Error(), `the table draws "session_title", and its chain's answer holds no such column: it holds the columns claim.actor.origin.session_title, issues. `+
		`The group of claim.actor.origin.session_title writes its values in the column claim.actor.origin.session_title: draw claim.actor.origin.session_title`) {
		t.Errorf("the table of session_title over a group of claim.actor.origin.session_title was answered %v, want it refused, naming the group's column", err)
	}
	got, err := draw(t, fmt.Sprintf(byHolder, "claim.actor.origin.session_title"), claims)
	if want := `[{"claim.actor.origin.session_title":"Planner of DEMO-7","issues":1},{"claim.actor.origin.session_title":"Implementer of DEMO-15","issues":1},` +
		`{"claim.actor.origin.session_title":"none","issues":1}]`; err != nil || got != want {
		t.Errorf("the table of the group's column drew %s, %v; want %s", got, err, want)
	}

	if _, err := going.ParseRunBlock(json.RawMessage(`{"kind":"metric","title":"Issues","steps":[{"step":2,"call":1}],"chain":[{"op":"count","as":"issues"}],"field":"count"}`)); err == nil ||
		!strings.Contains(err.Error(), `the metric draws "count", and its chain's answer holds no such column: it holds the columns issues`) {
		t.Errorf("the metric of count over a count named issues was answered %v, want it refused, naming the column issues", err)
	}
	if got, err := draw(t, `{"kind":"table","title":"In progress","steps":[{"step":2,"call":1}],"chain":[{"op":"filter","field":"status","is":"in_progress"}],"columns":["key","estimate"]}`, issuePage(t, 2, 0, 50)); err != nil ||
		got != `[{"estimate":8,"key":"DEMO-4"}]` {
		t.Errorf("the table of a filter's rows drew %s, %v; want DEMO-4 with its estimate", got, err)
	}
}

func TestAChartOfCountReadsDrawsTheTotalOfEachRead(t *testing.T) {
	counted := func(step int, status string, total any) going.Result {
		body, err := json.Marshal(map[string]any{"items": []map[string]any{{"key": "BIG-1", "status": status}}, "total": total, "limit": 1, "offset": 0})
		if err != nil {
			t.Fatal(err)
		}
		arguments, _ := json.Marshal(map[string]any{"method": "GET", "path": "/api/v2/issues", "query": map[string]string{"project": "BIG", "status": status, "limit": "1"}})
		return going.Result{Step: step, Call: 1, Tool: "dispatch", Arguments: arguments, Status: 200, Body: body}
	}
	results := []going.Result{counted(3, "todo", 370), counted(4, "done", 277), counted(5, "triage", 93)}
	spec := `{"kind":"chart","title":"Issues of BIG by status","x":"status","y":"issues","chain":[{"op":"sort","field":"issues","order":"desc"}],"steps":[` +
		`{"step":3,"total":"issues","with":{"status":"todo"}},{"step":4,"total":"issues","with":{"status":"done"}},{"step":5,"total":"issues","with":{"status":"triage"}}]}`
	block, err := going.ParseRunBlock(json.RawMessage(spec))
	if err != nil {
		t.Fatal(err)
	}
	drawn, err := block.Draw(results)
	if err != nil {
		t.Fatalf("a chart of three count reads is refused: %v", err)
	}
	got := map[string]string{}
	for _, row := range drawn.Rows {
		got[fmt.Sprint(row["status"])] = fmt.Sprint(row["issues"])
	}
	if want := map[string]string{"todo": "370", "done": "277", "triage": "93"}; len(drawn.Rows) != 3 || !reflect.DeepEqual(got, want) {
		t.Errorf("the chart draws %v, want %v", drawn.Rows, want)
	}
	for _, refused := range []struct{ name, step string }{
		{"a read with no total", `{"step":6,"total":"issues","with":{"status":"testing"}}`},
		{"rows and a total of one step", `{"step":3,"rows":"items","total":"issues"}`},
		{"with but no total", `{"step":3,"with":{"status":"todo"}}`},
	} {
		results := append(slices.Clone(results), going.Result{Step: 6, Call: 1, Tool: "dispatch", Arguments: results[0].Arguments, Status: 200, Body: []byte(`{"items":[],"has_more":true}`)})
		block, err := going.ParseRunBlock(json.RawMessage(`{"kind":"chart","title":"Issues","x":"status","y":"issues","chain":[],"steps":[` + refused.step + `]}`))
		if err == nil {
			_, err = block.Draw(results)
		}
		if err == nil {
			t.Errorf("%s is drawn, want it refused", refused.name)
		}
	}
}
