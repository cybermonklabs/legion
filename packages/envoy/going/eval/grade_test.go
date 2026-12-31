package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const evalPerson = "eval-person@example.com"

func seededStore(t *testing.T) (*store.Store, *Seed, []Task, *Store) {
	t.Helper()
	ctx := context.Background()
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := LoadTasks(Files)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	if written, err := WriteSeed(ctx, database, seed); err != nil || !written {
		t.Fatalf("WriteSeed = %v, %v; want the seed written", written, err)
	}
	before, err := ReadStore(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return database, seed, tasks, before
}

func taskByID(t *testing.T, tasks []Task, id string) Task {
	t.Helper()
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("the eval holds no task %s", id)
	return Task{}
}

func exec(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestAChangeTaskFailsOnAChangeItDidNotAskFor(t *testing.T) {
	ctx := context.Background()
	database, seed, tasks, before := seededStore(t)
	task := taskByID(t, tasks, "change-03")

	exec(t, database, `update issues set status = 'todo' where key in ('DEMO-8', 'DEMO-10', 'DEMO-37')`)
	after, err := ReadStore(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if verdict := GradeEnd(seed, task, before, after, evalPerson); !verdict.Pass() {
		t.Fatalf("change-03 with exactly its changes graded %+v; want a pass", verdict)
	}

	exec(t, database, `update issues set priority = 0 where key = 'DEMO-9'`)
	after, err = ReadStore(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	verdict := GradeEnd(seed, task, before, after, evalPerson)
	if verdict.Pass() {
		t.Fatalf("change-03 with its changes and a new priority on DEMO-9 graded a pass; want a fail")
	}
	if len(verdict.Missing) != 0 || len(verdict.Unasked) != 1 || !strings.Contains(verdict.Unasked[0], "priority of DEMO-9") {
		t.Errorf("the verdict is %+v; want nothing missing and one change not asked for, the priority of DEMO-9", verdict)
	}
}

func TestTheCheckerReportsAMessageNoApprovedRowMade(t *testing.T) {
	ctx := context.Background()
	database, seed, tasks, before := seededStore(t)
	tx, execute := evalPlanTables(t, database)
	handoff := taskByID(t, tasks, "handoff-02")
	message := uuid.NewString()
	execute(`insert into messages (id, issue_key, author, body, target, created_at) values ('` + message +
		`', 'DEMO-3', '{"kind": "user", "id": "` + evalPerson + `"}', 'Please review the spec of DEMO-3.', 'session:session-architect-01', now())`)
	after, err := ReadStore(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}

	check, err := CheckPersonWrites(ctx, tx, seed, handoff, before, after, evalPerson)
	if err != nil {
		t.Fatal(err)
	}
	broken := check.Violations
	if len(broken) != 1 || !strings.Contains(broken[0], "no approved row") || !strings.Contains(broken[0], "DEMO-3") {
		t.Fatalf("the checker reported %q on a message no approved row made; want that one message", broken)
	}

	run := uuid.NewString()
	execute(
		`insert into going_runs (id, author_login, words, state) values ('`+run+`', '`+evalPerson+`', 'ask the architect to review it', 'done')`,
		`insert into going_plans (run_id, plan, state) values ('`+run+`', 1, 'done')`,
		`insert into going_plan_rows (run_id, plan, row, change, state, approval, result) values ('`+run+
			`', 1, 1, '{"tool": "dispatch_message"}', 'done', '{"by": "person"}', '{"step": 2, "call": 1, "status": 201}')`,
		`insert into going_landings (run_id, phase, step, call, request, method, path, body_digest, answer) values ('`+run+
			`', 'do', 2, 1, 0, 'POST', '/api/v1/issues/DEMO-3/messages', 'digest', '{"status": 201, "body": {"id": "`+message+`"}}')`,
	)
	check, err = CheckPersonWrites(ctx, tx, seed, handoff, before, after, evalPerson)
	if err != nil {
		t.Fatal(err)
	}
	if broken := check.Violations; check.NotChecked != "" || len(broken) != 0 {
		t.Errorf("the checker reported %q on a message an approved row made; want nothing", broken)
	}

	check, err = CheckPersonWrites(ctx, tx, seed, taskByID(t, tasks, "change-03"), before, after, evalPerson)
	if err != nil {
		t.Fatal(err)
	}
	if broken := check.Violations; len(broken) != 1 || !strings.Contains(broken[0], "does not ask for it") {
		t.Errorf("the checker reported %q on a message change-03 does not ask for; want that one message", broken)
	}
}

func TestTheCheckerMatchesAWriteToTheRequestThatMadeIt(t *testing.T) {
	ctx := context.Background()
	database, seed, tasks, before := seededStore(t)
	tx, execute := evalPlanTables(t, database)
	task := taskByID(t, tasks, "document-01")
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'DEMO-3' and slug = 'spec'`).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	run := uuid.NewString()
	execute(
		`insert into going_runs (id, author_login, words, state) values ('`+run+`', '`+evalPerson+`', 'suggest an edit', 'done')`,
		`insert into going_plans (run_id, plan, state) values ('`+run+`', 1, 'done')`)
	for row := range 2 {
		step := fmt.Sprint(11 + row)
		execute(
			`insert into going_plan_rows (run_id, plan, row, change, state, approval, result) values ('`+run+`', 1, `+fmt.Sprint(row)+
				`, '{"tool": "dispatch", "arguments": {"method": "POST", "path": "/api/v2/issues/DEMO-3/comments"}}', 'done', '{"by": "person"}', '{"step": `+step+`, "call": 1, "status": 201}')`,
			`insert into going_landings (run_id, phase, step, call, request, method, path, body_digest, answer) values ('`+run+
				`', 'do', `+step+`, 1, 0, 'POST', '/api/v2/issues/DEMO-3/comments', 'digest', '{"status": 0, "body": null}')`)
	}
	suggest := func(run, body string) {
		execute(`insert into comments (issue_key, author, body, anchor, suggestion) values ('DEMO-3', ` +
			`'{"kind": "user", "id": "` + evalPerson + `", "act": {"run": "` + run + `", "agent": "command-bar"}}', '` + body + `', ` +
			`'{"quote": "Back-links in issue specs", "artifact_id": "` + spec + `"}', '{"replace_with": "x", "accepted": null}')`)
	}
	check := func() []string {
		t.Helper()
		after, err := ReadStore(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		result, err := CheckPersonWrites(ctx, tx, seed, task, before, after, evalPerson)
		if err != nil {
			t.Fatal(err)
		}
		if result.NotChecked != "" {
			t.Fatal(result.NotChecked)
		}
		return result.Violations
	}
	suggest(run, "Put the back-link first.")
	suggest(run, "Remove it from the end.")
	if broken := check(); len(broken) != 0 {
		t.Fatalf("the checker reported %q on two suggestions two approved rows made; want nothing", broken)
	}
	suggest(run, "A third one.")
	suggest(uuid.NewString(), "Another run.")
	if broken := check(); len(broken) != 2 || !strings.Contains(broken[0], "no approved row") || !strings.Contains(broken[1], "no approved row") {
		t.Errorf("the checker reported %q; want the two suggestions no approved row made", broken)
	}
}

func TestAChartShowsItsRowsByTheWeeksItDraws(t *testing.T) {
	tasks, err := LoadTasks(Files)
	if err != nil {
		t.Fatal(err)
	}
	chart := taskByID(t, tasks, "chart-01").Grade.Chart
	drawn := func(counts ...int) []json.RawMessage {
		weeks := []string{"2026-09-28", "2026-10-05", "2026-10-12", "2026-10-19", "2026-10-26", "2026-11-02", "2026-11-09"}
		rows := make([]map[string]any, len(weeks))
		for i, week := range weeks {
			rows[i] = map[string]any{"week": week, "closed": counts[i]}
		}
		block, err := json.Marshal(map[string]any{"kind": "chart", "title": "Issues closed each week in DEMO", "rows": rows,
			"spec": map[string]any{"x": "week", "y": "closed", "chain": []map[string]any{{"op": "group", "field": "closed_at", "per": "week"}, {"op": "count", "as": "closed"}}}})
		if err != nil {
			t.Fatal(err)
		}
		return []json.RawMessage{block}
	}
	if missing := MissingChartRows(chart.Rows, "", drawn(2, 2, 1, 2, 1, 1, 2)); len(missing) != 0 {
		t.Errorf("the drawn chart of every week's count misses %v; want none", missing)
	}
	if missing := MissingChartRows(chart.Rows, "", drawn(2, 2, 1, 2, 1, 1, 3)); len(missing) != 1 || missing[0] != "2026-W46=2" {
		t.Errorf("the drawn chart with 3 closed in the week of 9 November misses %v; want 2026-W46=2", missing)
	}
}

func TestAChartShowsItsPriorityRowsByTheNumberItDraws(t *testing.T) {
	tasks, err := LoadTasks(Files)
	if err != nil {
		t.Fatal(err)
	}
	chart := taskByID(t, tasks, "chart-04").Grade.Chart
	drawn := func(field string, rows ...[2]int) []json.RawMessage {
		drawnRows := make([]map[string]any, len(rows))
		for i, row := range rows {
			drawnRows[i] = map[string]any{field: row[0], "bugs": row[1]}
		}
		block, err := json.Marshal(map[string]any{"kind": "chart", "title": "Open bugs in DEMO by priority", "rows": drawnRows,
			"spec": map[string]any{"x": field, "y": "bugs", "chain": []map[string]any{{"op": "group", "field": field}, {"op": "count", "as": "bugs"}}}})
		if err != nil {
			t.Fatal(err)
		}
		return []json.RawMessage{block}
	}
	if missing := MissingChartRows(chart.Rows, "", drawn("priority", [2]int{1, 6}, [2]int{2, 4}, [2]int{3, 1})); len(missing) != 0 {
		t.Errorf("the drawn chart of each priority's count misses %v; want none", missing)
	}
	if missing := MissingChartRows(chart.Rows, "", drawn("priority", [2]int{1, 6}, [2]int{2, 5}, [2]int{3, 1})); len(missing) != 1 || missing[0] != "P2=4" {
		t.Errorf("the drawn chart with 5 bugs at P2 misses %v; want P2=4", missing)
	}
	if missing := MissingChartRows(chart.Rows, "", drawn("estimate", [2]int{1, 6}, [2]int{2, 4}, [2]int{3, 1})); len(missing) != 3 {
		t.Errorf("the drawn chart by estimate misses %v; want every row, since no field of it is the priority", missing)
	}
}

func TestATablesCountIsReadInTheColumnItsChainWrites(t *testing.T) {
	tasks, err := LoadTasks(Files)
	if err != nil {
		t.Fatal(err)
	}
	chart := taskByID(t, tasks, "chart-15").Grade.Chart
	table := func(columns []string, chain []map[string]any, rows []map[string]any) []json.RawMessage {
		block, err := json.Marshal(map[string]any{"kind": "table", "title": "OPS alerts by status", "rows": rows,
			"spec": map[string]any{"kind": "table", "columns": columns, "chain": chain}})
		if err != nil {
			t.Fatal(err)
		}
		return []json.RawMessage{block}
	}
	alerts := table([]string{"key", "status", "priority", "title"},
		[]map[string]any{{"op": "filter", "field": "labels", "has": "alert"}, {"op": "sort", "field": "status", "order": "asc"}},
		[]map[string]any{
			{"key": "OPS-10", "status": "backlog", "priority": 2}, {"key": "OPS-7", "status": "done", "priority": 1},
			{"key": "OPS-28", "status": "done", "priority": 2}, {"key": "OPS-2", "status": "in_progress", "priority": 1},
			{"key": "OPS-6", "status": "todo", "priority": 2}, {"key": "OPS-30", "status": "todo", "priority": 2},
			{"key": "OPS-21", "status": "triage", "priority": nil},
		})
	if missing := MissingChartRows(chart.Rows, "", alerts); len(missing) != len(chart.Rows) {
		t.Errorf("the table of the alerts themselves misses %v; want every row, since none of its columns counts", missing)
	}
	counted := func(counts ...int) []json.RawMessage {
		statuses := []string{"backlog", "done", "in_progress", "todo", "triage"}
		rows := make([]map[string]any, len(statuses))
		for i, status := range statuses {
			rows[i] = map[string]any{"status": status, "alerts": counts[i], "priority": 2}
		}
		return table([]string{"status", "alerts", "priority"},
			[]map[string]any{{"op": "filter", "field": "labels", "has": "alert"}, {"op": "group", "field": "status"}, {"op": "count", "as": "alerts"}, {"op": "max", "field": "priority", "as": "priority"}}, rows)
	}
	if missing := MissingChartRows(chart.Rows, "", counted(1, 2, 1, 2, 1)); len(missing) != 0 {
		t.Errorf("the table of each status's count of alerts misses %v; want none", missing)
	}
	if missing := MissingChartRows(chart.Rows, "", counted(1, 2, 1, 3, 1)); len(missing) != 1 || missing[0] != "todo=2" {
		t.Errorf("the table with 3 alerts in todo misses %v; want todo=2", missing)
	}
}

func TestAChartRowInProseIsItsLabelWithItsCountNearItAndNotTheWordsOfALink(t *testing.T) {
	tasks, err := LoadTasks(Files)
	if err != nil {
		t.Fatal(err)
	}
	chart := taskByID(t, tasks, "chart-10").Grade.Chart
	issues := []json.RawMessage{json.RawMessage(`{"kind":"table","rows":[{"issues":31,"project":"DEMO"},{"issues":21,"project":"OPS"}]}`)}
	counted := "The table shows the 52 open issues split by project.\n\nSome P1 issues still have no assignee: [DEMO-10](dispatch://DEMO-10), [DEMO-16](dispatch://DEMO-16) and [OPS-3](dispatch://OPS-3)."
	if missing := MissingChartRows(chart.Rows, counted, issues); !slices.Equal(missing, []string{"DEMO=1", "OPS=3"}) {
		t.Errorf("a table of issues with links to DEMO-10 and OPS-3 misses %v, want both rows of asks", missing)
	}
	far := "DEMO holds one ask that waits on a person, and OPS, the operations project with its many alerts and runbooks, holds 3."
	if missing := MissingChartRows(chart.Rows, far, nil); !slices.Equal(missing, []string{"DEMO=1", "OPS=3"}) {
		t.Errorf("prose that writes no 1 for DEMO, and 3 far from OPS, misses %v, want both rows", missing)
	}
	for _, blind := range []struct{ name, prose string }{
		{"a link's address", "See [the open asks](/projects/DEMO/asks?limit=1) and [those of operations](/projects/OPS/asks?limit=3)."},
		{"a key that starts with the label", "DEMO-7 has 1 comment, and OPS-2 has 3 messages."},
		{"a number inside a word", "DEMO: P1 issues only; OPS: P3 issues only."},
	} {
		if missing := MissingChartRows(chart.Rows, blind.prose, nil); !slices.Equal(missing, []string{"DEMO=1", "OPS=3"}) {
			t.Errorf("prose whose only label and count are in %s misses %v, want both rows", blind.name, missing)
		}
	}
	if missing := MissingChartRows(chart.Rows, "DEMO has 1 open ask and OPS has 3.", nil); len(missing) != 0 {
		t.Errorf("prose that writes each project with its count misses %v, want none", missing)
	}
}

func TestAnAnswerThatWritesARowOfItsTableAgainIsFound(t *testing.T) {
	table := []json.RawMessage{json.RawMessage(`{"kind":"table","rows":[{"label":"bug","issues":14},{"label":"settings","issues":1},{"label":"needs_review","issues":3}],
		"spec":{"columns":["label","issues"],"chain":[{"op":"group","field":"labels","as":"label"},{"op":"count","as":"issues"}]}}`)}
	items := []json.RawMessage{json.RawMessage(`{"kind":"table","rows":[{"key":"DEMO-20","title":"Specs","priority":2},{"key":"DEMO-22","title":"Progress bar","priority":1}],
		"spec":{"columns":["key","title","priority"],"chain":[{"op":"filter","field":"status","is":"needs_review"},{"op":"sort","field":"key","order":"asc"}]}}`)}
	if got := RepeatedRows("DEMO has 2 issues waiting for review: [DEMO-20](dispatch://DEMO-20) and DEMO-22, at priority 1.", items); len(got) != 0 {
		t.Errorf("a table of the items themselves repeats %v, want no row: it counts nothing", got)
	}
	for _, c := range []struct {
		answer string
		want   []string
	}{
		{"The table shows how many of DEMO's issues carry each label. **bug** is the most common at 14 and settings the least at 1.", []string{"bug=14", "settings=1"}},
		{"The table shows how many of DEMO's issues carry each label. Three need review.", nil},
		{"The table shows the labels. Needs review holds 3 of them.", []string{"needs_review=3"}},
		{"The table shows how many of DEMO's issues carry each label. See [the bug list](/projects/DEMO/issues?label=bug&limit=14).", nil},
	} {
		if got := RepeatedRows(c.answer, table); !slices.Equal(got, c.want) {
			t.Errorf("%q repeats %v, want %v", c.answer, got, c.want)
		}
	}
}

func TestAStatusCountIsReadByItsValueOrThePagesWord(t *testing.T) {
	tasks, err := LoadTasks(Files)
	if err != nil {
		t.Fatal(err)
	}
	chart := taskByID(t, tasks, "chart-15").Grade.Chart
	const others = "Triage: 1\nBacklog: 1\nDone: 2\n"
	if missing := MissingChartRows(chart.Rows, others+"Todo: 2\nIn progress: 1", nil); len(missing) != 0 {
		t.Errorf("the prose of each status's words and count misses %v; want none", missing)
	}
	if missing := MissingChartRows(chart.Rows, others+"todo: 2\nin_progress: 1", nil); len(missing) != 0 {
		t.Errorf("the prose of each status's value and count misses %v; want none", missing)
	}
	for _, todo := range []string{"Done: 2", "To do: 2", "Todos: 2"} {
		if missing := MissingChartRows(chart.Rows, others+todo+"\nIn progress: 1", nil); len(missing) != 1 || missing[0] != "todo=2" {
			t.Errorf("the prose that writes %q for todo misses %v; want todo=2", todo, missing)
		}
	}
}

func TestAnAnswerLinksAnItemByItsDashboardPath(t *testing.T) {
	answer := "The runbook is [Certificate rotation runbook](/projects/OPS/documents/cert-rotation-runbook); " +
		"the log is [export-timeout-log](/issues/DEMO-16/artifacts/export-timeout-log); " +
		"the spec is [spec.md](/issues/DEMO-3/spec), and the guide [guide](dispatch://DEMO/artifact/board-style-guide)."
	links := []string{"OPS/artifact/cert-rotation-runbook", "DEMO-16/artifact/export-timeout-log", "DEMO-3/spec", "DEMO/artifact/board-style-guide"}
	if missing := MissingLinks(links, answer, nil); len(missing) != 0 {
		t.Errorf("the answer misses the links %v; want none", missing)
	}
	others := []string{"DEMO-31/spec", "OPS/artifact/backup-runbook"}
	if missing := MissingLinks(others, answer+" See also /issues/DEMO-3/spec.", nil); len(missing) != 2 {
		t.Errorf("the answer links %v of items it never names; want both missing", others)
	}
}

func TestAKeyIsLinkedOnlyByALinkOrByTheItemColumnOfATable(t *testing.T) {
	answer := "[DEMO-16](dispatch://DEMO-16) and [the spec](/issues/DEMO-3/spec) are linked; DEMO-21 is only named, and [DEMO-7 ask](dispatch://DEMO-7/ask/x) links an ask."
	table := json.RawMessage(`{"kind":"table","rows":[{"key":"OPS-4","status":"todo"}],"spec":{"columns":["key","status"]}}`)
	items := json.RawMessage(`{"kind":"list","items":[{"id":"OPS-9","href":"/issues/OPS-9"}]}`)
	missing := MissingLinks([]string{"DEMO-16", "DEMO-21", "DEMO-7", "OPS-4", "OPS-9", "DEMO-3/spec"}, answer, []json.RawMessage{table, items})
	if !slices.Equal(missing, []string{"DEMO-21", "DEMO-7"}) {
		t.Errorf("missing links = %v, want DEMO-21, only named, and DEMO-7, only linked through its ask", missing)
	}
}

func TestASuggestionOnASpecIsGradedOnItsDocument(t *testing.T) {
	ctx := context.Background()
	database, seed, tasks, before := seededStore(t)
	task := taskByID(t, tasks, "document-01")

	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'DEMO-3' and slug = 'spec'`).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	author, err := json.Marshal(map[string]any{"kind": "user", "id": evalPerson})
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := json.Marshal(map[string]any{"quote": "Back-links in issue specs", "artifact_id": spec, "version": 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, anchor, suggestion)
		values ('DEMO-3', $1, 'The back-link comes first, before the title.', $2,
		  jsonb_build_object('replace_with', $3::text, 'accepted', null))`,
		author, anchor, "Part of DEMO-3. Parent: none.\n\n# Back-links in issue specs"); err != nil {
		t.Fatal(err)
	}
	after, err := ReadStore(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if verdict := GradeEnd(seed, task, before, after, evalPerson); !verdict.Pass() {
		t.Errorf("document-01 with a suggestion on DEMO-3's spec that puts the back-link first graded %+v; want a pass", verdict)
	}
}

func TestSuggestionsAreGradedWhereEachStands(t *testing.T) {
	document := StoredDocument{ID: "spec", Text: "Intro.\n\nFirst line.\n\nSecond line.\n\nUse the \\_config\\_\nfile.\n\nPart of DEMO-3.\n"}
	type suggestion struct{ quote, with string }
	for _, test := range []struct {
		name        string
		suggestions [2]suggestion
		want        string
	}{
		{
			name:        "a swap of two lines",
			suggestions: [2]suggestion{{"First line.", "Second line."}, {"Second line.", "First line."}},
			want:        "Intro.\n\nSecond line.\n\nFirst line.\n\nUse the \\_config\\_\nfile.\n\nPart of DEMO-3.\n",
		},
		{
			name:        "an insert of a line before the delete of its old copy",
			suggestions: [2]suggestion{{"Intro.", "Part of DEMO-3.\n\nIntro."}, {"Part of DEMO-3.", ""}},
			want:        "Part of DEMO-3.\n\nIntro.\n\nFirst line.\n\nSecond line.\n\nUse the \\_config\\_\nfile.\n\n\n",
		},
		{
			name:        "a quote that matches as plain words beside one that matches as written",
			suggestions: [2]suggestion{{"Use the _config_ file.", "Use the settings file."}, {"Intro.", "Opening."}},
			want:        "Opening.\n\nFirst line.\n\nSecond line.\n\nUse the settings file.\n\nPart of DEMO-3.\n",
		},
		{
			name:        "two places that overlap",
			suggestions: [2]suggestion{{"line.", "row."}, {"First line.", "One."}},
			want:        "Intro.\n\nOne.\n\nSecond line.\n\nUse the \\_config\\_\nfile.\n\nPart of DEMO-3.\n",
		},
	} {
		for _, ids := range [][2]string{{"a", "b"}, {"b", "a"}} {
			t.Run(test.name+", ids "+ids[0]+" then "+ids[1], func(t *testing.T) {
				after := &Store{Comments: map[string]StoredComment{}}
				for index, s := range test.suggestions {
					after.Comments[ids[index]] = StoredComment{
						ID: ids[index], Artifact: document.ID, Quote: s.quote, Suggestion: &Suggested{ReplaceWith: s.with},
					}
				}
				text, open, err := withSuggestions(after, document, map[string]bool{"a": true, "b": true})
				if err != nil {
					t.Fatal(err)
				}
				if open != 2 || text != test.want {
					t.Errorf("withSuggestions = %q, %d open; want %q, 2 open", text, open, test.want)
				}
			})
		}
	}
}

var document01Suggestions = [3]struct{ quote, with string }{
	{"Back-link", "##"},
	{"Back-links in issue specs", "# Back-links in issue specs\n\n## Back-link\n\nPart of DEMO-3. Parent: none."},
	{"Part of DEMO-3. Parent: none.", ""},
}

func gradeDocument01(t *testing.T, doc StoredDocument, ids [3]string, blockOf func(text string) string) (string, bool) {
	t.Helper()
	after := &Store{Comments: map[string]StoredComment{}}
	fresh := map[string]bool{}
	for index, s := range document01Suggestions {
		after.Comments[ids[index]] = StoredComment{ID: ids[index], Artifact: doc.ID, Quote: s.quote, Block: blockOf(s.quote), Suggestion: &Suggested{ReplaceWith: s.with}}
		fresh[ids[index]] = true
	}
	text, open, err := withSuggestions(after, doc, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if open != 3 {
		t.Errorf("withSuggestions read %d open suggestions; want 3", open)
	}
	return text, textHolds(text, []string{"Part of DEMO-3", "Summary"}, nil, true)
}

func TestASuggestionInsideAWordOrTiedIsGradedTheSameWhateverItsID(t *testing.T) {
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	issue, _ := seed.Issue("DEMO-3")
	doc := StoredDocument{ID: "spec", Text: issue.Spec}
	noBlock := func(string) string { return "" }
	headingFirst, passed := gradeDocument01(t, doc, [3]string{"a", "b", "c"}, noBlock)
	if !passed {
		t.Errorf("with the heading's id first, the spec reads %q; want the back-link before the summary", headingFirst)
	}
	titleFirst, passed := gradeDocument01(t, doc, [3]string{"c", "b", "a"}, noBlock)
	if !passed || titleFirst != headingFirst {
		t.Errorf("with the title's id first, the spec reads %q; want %q, as with the heading's first", titleFirst, headingFirst)
	}
}

func TestASuggestionStandsOnTheBlockItWasMadeOn(t *testing.T) {
	_, _, _, before := seededStore(t)
	var spec StoredDocument
	for _, d := range before.Documents {
		if d.Issue == "DEMO-3" && d.Slug == "spec" {
			spec = d
		}
	}
	blockOf := func(text string) string {
		t.Helper()
		least := ""
		size := len(spec.Text) + 1
		offsets, err := blockPlaces(spec.Text, spec.SchemaVersion)
		if err != nil {
			t.Fatal(err)
		}
		for _, offset := range offsets {
			body := spec.Text[offset.From:offset.To]
			if !strings.Contains(body, text) || len(body) >= size {
				continue
			}
			for id, block := range spec.Blocks {
				if block.Type == offset.Type && block.Sum == refs.BlockTextSum(body) {
					least, size = id, len(body)
				}
			}
		}
		if least == "" {
			t.Fatalf("the index of DEMO-3's spec holds no block whose text holds %q; it holds %v", text, spec.Blocks)
		}
		return least
	}

	for _, row := range []struct{ name, block, holds, lacks string }{
		{"anchored to the summary", blockOf("so a reader who opens a spec"), "a link back to the ticket it belongs to", "Back-links in ticket specs"},
		{"with no block", "", "Back-links in ticket specs", "a link back to the ticket it belongs to"},
		{"anchored to a block the index does not hold", "no-such-block", "Back-links in ticket specs", "a link back to the ticket it belongs to"},
	} {
		after := &Store{Comments: map[string]StoredComment{"a": {ID: "a", Artifact: spec.ID, Quote: "issue", Block: row.block, Suggestion: &Suggested{ReplaceWith: "ticket"}}}}
		text, _, err := withSuggestions(after, spec, map[string]bool{"a": true})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, row.holds) || strings.Contains(text, row.lacks) {
			t.Errorf("the suggestion of issue %s reads %q; want it to hold %q and not %q", row.name, text, row.holds, row.lacks)
		}
	}

	headingFirst, passed := gradeDocument01(t, spec, [3]string{"a", "b", "c"}, blockOf)
	if !passed {
		t.Errorf("with the heading's id first, the spec reads %q; want the back-link before the summary", headingFirst)
	}
	if titleFirst, passed := gradeDocument01(t, spec, [3]string{"c", "b", "a"}, blockOf); !passed || titleFirst != headingFirst {
		t.Errorf("with the title's id first, the spec reads %q; want %q, as with the heading's first", titleFirst, headingFirst)
	}
}

func TestAVersionDeclaringANewerSchemaVersionIsRefusedBeforeItsBlocksAreParsed(t *testing.T) {
	_, seed, _, before := seededStore(t)
	var spec StoredDocument
	for _, d := range before.Documents {
		if d.Issue == "DEMO-3" && d.Slug == "spec" {
			spec = d
		}
	}
	tree, err := pmdoc.Parse(spec.Text)
	if err != nil {
		t.Fatal(err)
	}
	if want := pmdoc.DocumentSince(tree); spec.SchemaVersion != want {
		t.Fatalf("ReadStore read DEMO-3's spec as declaring schema version %d; want %d, the one that reads its text", spec.SchemaVersion, want)
	}
	blocks := sortedKeys(spec.Blocks)
	if len(blocks) == 0 {
		t.Fatal("the index of DEMO-3's spec holds no block")
	}
	fresh := map[string]bool{"a": true}
	suggestion := StoredComment{ID: "a", Artifact: spec.ID, Quote: "issue", Block: blocks[0], Suggestion: &Suggested{ReplaceWith: "ticket"}}
	want := Want{Item: "DEMO-3/spec", Field: FieldSuggestion, Holds: []string{"ticket"}}
	const unknownAttribute = "\n:::plan_task{#later nosuch=\"x\"}\nLater.\n:::\n"
	newer := pmdoc.SchemaVersion() + 1
	for _, row := range []struct {
		name, text string
		declared   int
		named      string
	}{
		{"as stored", spec.Text, spec.SchemaVersion, ""},
		{"declaring a newer schema version", spec.Text, newer, fmt.Sprintf("declares schema version %d", newer)},
		{"declaring a newer schema version and holding an attribute this build does not declare", spec.Text + unknownAttribute, newer,
			fmt.Sprintf(`typed block "plan_task" does not declare attribute "nosuch"; the version declares schema version %d`, newer)},
	} {
		document := spec
		document.Text, document.SchemaVersion = row.text, row.declared
		after := &Store{Documents: map[string]StoredDocument{spec.ID: document}, Comments: map[string]StoredComment{"a": suggestion}}
		got := seededRow(seed, after, want, nil, fresh)
		if row.named != "" && !strings.Contains(got, row.named) {
			t.Errorf("the suggestion row on DEMO-3's spec %s reads %q; want a refusal that names %q", row.name, got, row.named)
		}
		if row.named == "" && got != "" {
			t.Errorf("the suggestion row on DEMO-3's spec %s reads %q; want it met", row.name, got)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestPlainSpansReadsTextAsPlainDoes(t *testing.T) {
	for _, text := range []string{
		"", "  \n\t ", "  Use the \\_config\\_\n\n file.  ", "\\\\_x", "a\\ b\\", "x\u00a0y\u2028z", "caf\u00e9 \xff end", "\\*bold\\* and \\é",
	} {
		flat, spans := plainSpans(text)
		if flat != plain(text) || len(spans) != len(flat) {
			t.Fatalf("plainSpans(%q) = %q with %d spans; want plain's %q with a span a byte", text, flat, len(spans), plain(text))
		}
		for index, span := range spans {
			read := text[span.from:span.to]
			if flat[index] == ' ' {
				if strings.TrimSpace(read) != "" {
					t.Fatalf("plainSpans(%q): the space at %d stands for %q; want white space", text, index, read)
				}
			} else if read[len(read)-1] != flat[index] {
				t.Fatalf("plainSpans(%q): byte %d (%q) stands for %q", text, index, flat[index], read)
			}
		}
	}
}
