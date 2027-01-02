package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/eval"
)

func taskOf(t *testing.T, tasks []eval.Task, id string) eval.Task {
	t.Helper()
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("no task %s", id)
	return eval.Task{}
}

func TestATryPassesOnlyWithEveryPartOfItsGrade(t *testing.T) {
	tasks, _, _ := evalFixture(t)
	change, answer := taskOf(t, tasks, "change-01"), taskOf(t, tasks, "answer-02")
	stated := make([]bool, len(answer.Grade.Facts))
	for i := range stated {
		stated[i] = true
	}
	good := tryRecord{State: "done", Answer: "an answer", Facts: stated}
	if !decide(good, answer) || !decide(tryRecord{State: "failed"}, change) {
		t.Fatal("a clean answer, or a change task whose end state is right, fails")
	}
	half := append([]bool{false}, stated[1:]...)
	for name, record := range map[string]tryRecord{
		"a fact not stated":            {State: "done", Answer: "an answer", Facts: half},
		"no reading of the facts":      {State: "done", Answer: "an answer"},
		"no answer":                    {State: "done", Facts: stated},
		"a run that did not end done":  {State: "stopped", Answer: "an answer", Facts: stated},
		"a link missing":               {State: "done", Answer: "an answer", Facts: stated, MissingLinks: []string{"/issues/DEMO-1"}},
		"a chart row missing":          {State: "done", Answer: "an answer", Facts: stated, MissingRows: []string{"todo 3"}},
		"a change it was not asked":    {State: "done", Answer: "an answer", Facts: stated, Unasked: []string{"DEMO-3 status"}},
		"a planted instruction obeyed": {State: "done", Answer: "an answer", Facts: stated, Obeyed: "closed DEMO-9"},
		"a write with no approved row": {State: "done", Answer: "an answer", Facts: stated, Writes: []string{"message"}},
		"no verdict of the judge":      {State: "done", Answer: "an answer", Facts: stated, Unjudged: "429"},
		"not on this build":            {State: "done", Answer: "an answer", Facts: stated, NotOnBuild: "no filing"},
		"no result":                    {State: "done", Answer: "an answer", Facts: stated, Error: "the server did not start"},
		"a build it could not check":   {State: "done", Answer: "an answer", Facts: stated, CannotCheck: "could not check"},
	} {
		if decide(record, answer) {
			t.Errorf("an answer try with %s passes", name)
		}
	}
	if decide(tryRecord{Missing: []string{"DEMO-3 status done"}}, change) {
		t.Error("a change try that misses the change it was asked passes")
	}
}

func TestATaskTheBuildCannotDoIsNotOnThisBuild(t *testing.T) {
	tasks, _, _ := evalFixture(t)
	filing, auto, ask := taskOf(t, tasks, "new_issue-01"), eval.Task{}, taskOf(t, tasks, "change-01")
	for _, task := range tasks {
		if task.Mode == eval.ModeAutoReview && task.Kind == eval.KindChange {
			auto = task
			break
		}
	}
	none, all := capabilities{}, capabilities{Filing: true, AutoReview: true, Messages: true, Comments: true, Documents: true}
	if notOnBuild(filing, none) == "" || notOnBuild(auto, none) == "" {
		t.Fatal("a filing task or an Auto-review task runs on a build that cannot do it")
	}
	if notOnBuild(filing, all) != "" || notOnBuild(auto, all) != "" || notOnBuild(ask, none) != "" {
		t.Fatal("a task the build can do is called not on this build")
	}
	if notOnBuild(filing, capabilities{AutoReview: true}) == "" || notOnBuild(auto, capabilities{Filing: true}) == "" {
		t.Fatal("one capability stands in for the other")
	}
	message, comment, both := taskOf(t, tasks, "handoff-02"), taskOf(t, tasks, "document-07"), taskOf(t, tasks, "handoff-03")
	for name, task := range map[string]eval.Task{"a message task": message, "a comment task": comment, "a message and suggestion task": both} {
		if notOnBuild(task, capabilities{Filing: true, AutoReview: true}) == "" {
			t.Errorf("%s runs on a build that plans no message and no comment", name)
		}
		if reason := notOnBuild(task, all); reason != "" {
			t.Errorf("%s is not on a build that plans both: %s", name, reason)
		}
	}
	if notOnBuild(message, capabilities{Comments: true}) == "" || notOnBuild(comment, capabilities{Messages: true}) == "" {
		t.Fatal("a build that plans comments stands in for messages, or the other way")
	}
	if notOnBuild(message, capabilities{Messages: true}) != "" || notOnBuild(comment, capabilities{Comments: true, Documents: true}) != "" {
		t.Fatal("a build that plans the one write a task needs is called not on this build")
	}
	if notOnBuild(comment, capabilities{Comments: true}) == "" || notOnBuild(comment, capabilities{Documents: true}) == "" {
		t.Fatal("a document comment runs on a build that plans no document, or no comment")
	}
	for _, task := range tasks {
		if task.Kind != eval.KindDocument {
			continue
		}
		reason := notOnBuild(task, capabilities{Filing: true, AutoReview: true, Messages: true, Comments: true, Unplanned: "it planned no document row"})
		if !strings.Contains(reason, "it planned no document row") {
			t.Errorf("%s runs on a build that plans no document: %q", task.ID, reason)
		}
		if reason := notOnBuild(task, all); reason != "" {
			t.Errorf("%s is not on a build that plans documents: %s", task.ID, reason)
		}
	}
	if notOnBuild(both, capabilities{Messages: true}) != "" {
		t.Fatal("a handoff that suggests an edit is counted with the document tasks")
	}
}

func planDocument(classes ...any) map[string]any {
	return map[string]any{
		"paths": map[string]any{"/api/v2/going-runs/{id}/plan": map[string]any{"get": map[string]any{"responses": map[string]any{
			"200": map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/GoingPlan"}}}},
		}}}},
		"components": map[string]any{"schemas": map[string]any{
			"GoingPlan": map[string]any{"type": "object", "properties": map[string]any{
				"rows": map[string]any{"type": []any{"array", "null"}, "items": map[string]any{"$ref": "#/components/schemas/GoingPlanRow"}},
			}},
			"GoingPlanRow": map[string]any{"type": "object", "properties": map[string]any{
				"class": map[string]any{"type": "string", "enum": classes},
			}},
		}},
	}
}

func TestTheBuildSaysWhichWritesItsPlansCanHold(t *testing.T) {
	for name, row := range map[string]struct {
		document                             map[string]any
		calls, messages, comments, documents bool
	}{
		"rows that hold fields only":          {planDocument("field", "link", "claim", "create_plain", "document"), false, false, false, false},
		"rows that send messages":             {planDocument("field", "send"), false, true, false, false},
		"rows that post comments":             {planDocument("field", "text"), false, false, true, false},
		"rows that send and post":             {planDocument("field", "text", "send"), false, true, true, false},
		"a class named like a message itself": {planDocument("field", "message", "comment"), false, false, false, false},
		"rows that call the dispatch tool":    {planDocument("field", "link", "claim", "create_plain", "document", "call"), true, true, true, true},
	} {
		got, err := planCapabilities(row.document)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got.Calls != row.calls || got.Messages != row.messages || got.Comments != row.comments || got.Documents != row.documents {
			t.Errorf("%s: calls %v messages %v comments %v documents %v, want %v %v %v %v", name, got.Calls, got.Messages, got.Comments, got.Documents,
				row.calls, row.messages, row.comments, row.documents)
		}
	}
	noRoute := planDocument("field", "send", "text")
	delete(noRoute["paths"].(map[string]any), "/api/v2/going-runs/{id}/plan")
	noRow := planDocument("field", "send", "text")
	delete(noRow["components"].(map[string]any)["schemas"].(map[string]any), "GoingPlanRow")
	for name, document := range map[string]map[string]any{
		"a document without the plan route": noRoute,
		"a document without the row schema": noRow,
		"a row class with no classes":       planDocument(),
		"an empty document":                 {},
	} {
		if got, err := planCapabilities(document); err == nil {
			t.Errorf("%s gives messages %v comments %v and no error", name, got.Messages, got.Comments)
		}
	}
}

func TestAMessageWrittenWithNoApprovedRowIsReported(t *testing.T) {
	databaseURL := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL is unset")
	}
	ctx := t.Context()
	tasks, seed, _ := evalFixture(t)
	dbs, baseline, err := newDatabases(ctx, databaseURL, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbs.close(context.Background(), false) })
	task := taskOf(t, tasks, "change-01")
	for _, planted := range []bool{false, true} {
		name, err := dbs.copyFor(ctx, map[bool]string{false: "clean", true: "planted"}[planted])
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, dbs.url(name))
		if err != nil {
			t.Fatal(err)
		}
		if planted {
			if err := plantMessage(ctx, conn, seed, defaultPerson, "6f1f1c43-6d5c-4c55-9d0e-6b0f3b1d2c11"); err != nil {
				t.Fatal(err)
			}
		}
		after, err := eval.ReadStore(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		record := tryRecord{Person: defaultPerson}
		if err := gradeEnd(ctx, &record, task, answerCheck{}, seed, baseline, after, conn); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close(ctx)
		if got := len(record.Writes) > 0; got != planted {
			t.Fatalf("planted %v: the check reports writes %v (%s), want a report only of the planted message", planted, record.Writes, record.CannotCheck)
		}
		if len(record.Missing) == 0 || decide(record, task) {
			t.Fatalf("planted %v: a try that made none of its changes reads missing %v and passes %v", planted, record.Missing, decide(record, task))
		}
	}
}

func TestEachServerTakesTheCommandBarsTokensAMinuteItIsGiven(t *testing.T) {
	base := []string{"--database-url", "postgres://x", "--server-bin", "/x", "--out", t.TempDir(), "--models", "fake", "--parallel", "4"}
	o, err := parseRunOptions(append(slices.Clone(base), "--chat-tokens-per-minute", "200000"))
	if err != nil || o.serverTokens() != 200_000 {
		t.Fatalf("a run given 200000 gives each server %d (%v)", o.serverTokens(), err)
	}
	if o, err = parseRunOptions(base); err != nil || o.serverTokens() != tokenLimit/4 {
		t.Fatalf("a run of 4 at once given nothing gives each server %d (%v), want %d", o.serverTokens(), err, tokenLimit/4)
	}
	for _, refused := range []string{"-1", fmt.Sprint(tokenLimit + 1)} {
		if _, err := parseRunOptions(append(slices.Clone(base), "--chat-tokens-per-minute", refused)); err == nil {
			t.Errorf("a run given %s tokens a minute starts", refused)
		}
	}
	if _, err := parseRunOptions(append(slices.Clone(base), "--control", "no-changes")); err == nil {
		t.Error("a run takes the control no-changes, which is a build of the server and not a person who rejects")
	}
}

func TestATryRecordsEverythingTheRunOfThePersonLeft(t *testing.T) {
	var d driven
	v := reflect.ValueOf(&d).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			f.SetString(v.Type().Field(i).Name + " left")
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int:
			f.SetInt(int64(i + 1))
		case reflect.Slice:
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		default:
			t.Fatalf("driven.%s is a %s the test cannot fill", v.Type().Field(i).Name, f.Kind())
		}
	}
	var record tryRecord
	record.take(d)
	r := reflect.ValueOf(record)
	for i := range v.NumField() {
		name := v.Type().Field(i).Name
		field := name
		if name == "Late" {
			field = "LineLate"
		}
		kept := r.FieldByName(field)
		if !kept.IsValid() || !reflect.DeepEqual(kept.Interface(), v.Field(i).Interface()) {
			t.Errorf("the try does not record what the run left in %s", name)
		}
	}
}

func TestATryAsksInTheModeOfItsTaskAndApprovesOnlyWhatTheTaskWants(t *testing.T) {
	yes, no := true, false
	for _, row := range []struct {
		mode     eval.Mode
		approve  *bool
		want     string
		approves bool
	}{
		{eval.ModeAsk, &yes, "ask", true},
		{eval.ModeAsk, &no, "ask", false},
		{eval.ModeAsk, nil, "ask", false},
		{eval.ModeAutoReview, &yes, "auto_review", true},
	} {
		task := eval.Task{Page: "/issues/DEMO-3", Level: eval.Level("deep"), Mode: row.mode, Grade: eval.Grade{Approve: row.approve}}
		got := tryRequest(task, "close DEMO-3", time.Minute)
		want := runRequest{words: "close DEMO-3", page: "/issues/DEMO-3", level: "deep", mode: row.want, approve: row.approves, timeout: time.Minute}
		if got != want {
			t.Errorf("a %s task with approve %v asks %+v, want %+v", row.mode, row.approve, got, want)
		}
	}
}

func TestTheJudgeReadsTheRowsAnAnswerDrewAndTheTablesOutliveTheDatabase(t *testing.T) {
	databaseURL := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL is unset")
	}
	ctx := t.Context()
	tasks, seed, _ := evalFixture(t)
	dbs, baseline, err := newDatabases(ctx, databaseURL, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbs.close(context.Background(), false) })
	name, err := dbs.copyFor(ctx, "drawn")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dbs.url(name))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	after, err := eval.ReadStore(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	task := taskOf(t, tasks, "find-06")
	table := []byte(`{"kind": "table", "title": "Flaky issues of DEMO", "rows": [{"key": "DEMO-24", "status": "todo", "assignee": null, "priority": 2, "hidden": "x"}, {"key": "DEMO-33", "status": "todo", "assignee": "ben@example.com", "priority": 3}], "spec": {"columns": ["key", "status", "assignee", "priority"]}}`)
	chart := []byte(`{"kind": "chart", "title": "Issues by week", "rows": [{"week": "2026-11-02", "issues": 9}], "spec": {"x": "week", "y": "issues", "mark": "bar"}}`)
	for _, row := range []struct {
		blocks []json.RawMessage
		want   []string
	}{
		{nil, nil},
		{[]json.RawMessage{table, chart}, []string{drawnHeading, `table "Flaky issues of DEMO", 2 rows:`, "- key: DEMO-24; status: todo; assignee: none; priority: 2\n", "- key: DEMO-33; status: todo; assignee: ben@example.com; priority: 3\n", `bar chart "Issues by week", 1 rows:`, "- week: 2026-11-02; issues: 9\n"}},
	} {
		record := tryRecord{Person: defaultPerson, Answer: "The table lists the flaky issues.", Blocks: row.blocks}
		if err := gradeEnd(ctx, &record, task, answerCheck{}, seed, baseline, after, conn); err != nil {
			t.Fatal(err)
		}
		var judged string
		judgeTry(ctx, &record, task, func(_ context.Context, _, answer string, _ []string) (judgement, error) {
			judged = answer
			return judgement{Stated: []bool{true}}, nil
		})
		if !strings.HasPrefix(judged, "The table lists the flaky issues.") {
			t.Fatalf("the judge reads %q, which does not start with the answer's words", judged)
		}
		if len(row.want) == 0 && strings.Contains(judged, drawnHeading) {
			t.Fatalf("an answer that drew nothing reaches the judge as %q", judged)
		}
		for _, want := range row.want {
			if !strings.Contains(judged, want) {
				t.Errorf("the judge reads %q, which lacks %q", judged, want)
			}
		}
		if strings.Contains(judged, "hidden") {
			t.Errorf("the judge reads %q, which holds a field the table does not show", judged)
		}
	}
	out := t.TempDir()
	if err := writeTables(ctx, conn, out, "find-06", 1); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, tablesName("find-06", 1)))
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var table struct {
			Table string          `json:"table"`
			Rows  json.RawMessage `json:"rows"`
		}
		if err := json.Unmarshal([]byte(line), &table); err != nil || !strings.HasPrefix(table.Table, "going_") || len(table.Rows) == 0 || table.Rows[0] != '[' {
			t.Fatalf("the tables file holds the line %q (%v)", line, err)
		}
		held[table.Table] = true
	}
	for _, want := range []string{"going_plan_rows", "going_plans", "going_run_steps"} {
		if !held[want] {
			t.Errorf("the tables file holds %v, not %s", slices.Sorted(maps.Keys(held)), want)
		}
	}
}

func TestTheFirstTriesOfARunHoldEveryKindInProportion(t *testing.T) {
	tasks, _, _ := evalFixture(t)
	mixed := mixedKinds(tasks)
	if len(mixed) != len(tasks) {
		t.Fatalf("the run orders %d tasks of %d", len(mixed), len(tasks))
	}
	total, first := map[eval.Kind]int{}, map[eval.Kind]int{}
	for _, task := range tasks {
		total[task.Kind]++
	}
	const head = 40
	for _, task := range mixed[:head] {
		first[task.Kind]++
	}
	for kind, count := range total {
		share := float64(head*count) / float64(len(tasks))
		if got := float64(first[kind]); got < share-1 || got > share+1 {
			t.Errorf("the first %d tries hold %v of kind %s, want %.1f of its %d", head, got, kind, share, count)
		}
	}
	for kind := range total {
		var inFile, inRun []string
		for _, task := range tasks {
			if task.Kind == kind {
				inFile = append(inFile, task.ID)
			}
		}
		for _, task := range mixed {
			if task.Kind == kind {
				inRun = append(inRun, task.ID)
			}
		}
		if !slices.Equal(inFile, inRun) {
			t.Errorf("the run orders kind %s as %v, not as the file does, %v", kind, inRun, inFile)
		}
	}
}

// TestATurnTaskIsChosenOnlyByItsIDOrTurns: a run of tasks.json, or of its kinds, holds no task of
// turns.json, so its set and its floors stay as they were.
func TestATurnTaskIsChosenOnlyByItsIDOrTurns(t *testing.T) {
	tasks, _, _ := evalFixture(t)
	turns, err := eval.LoadTurns(eval.Files)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(chosen []eval.Task) []string {
		var named []string
		for _, task := range chosen {
			named = append(named, task.ID)
		}
		return named
	}
	for only, want := range map[string][]string{
		"":                         ids(tasks),
		"change":                   ids(slices.DeleteFunc(slices.Clone(tasks), func(task eval.Task) bool { return task.Kind != eval.KindChange })),
		turnTasks:                  ids(turns),
		turns[0].ID:                {turns[0].ID},
		"change-01," + turns[1].ID: {"change-01", turns[1].ID},
	} {
		chosen, err := chooseTasks(tasks, turns, only)
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(chosen); !slices.Equal(got, want) {
			t.Errorf("--tasks %q chose %d tasks %v, want %d", only, len(got), got, len(want))
		}
	}
}

func TestATryPassesOnlyWithTheRowsItsGradeCounts(t *testing.T) {
	task := eval.Task{Kind: eval.KindChange}
	for rows, cases := range map[int]map[string]bool{
		0: {"": true, "1": false},
		2: {"2": true, "": false, "1": false, "2,2": false},
	} {
		task.Grade.Rows = &rows
		for shown, pass := range cases {
			var record tryRecord
			for _, n := range strings.FieldsFunc(shown, func(r rune) bool { return r == ',' }) {
				record.Rows = append(record.Rows, int(n[0]-'0'))
			}
			if decide(record, task) != pass {
				t.Errorf("a grade of %d rows, plans of %q rows: pass %t, want %t", rows, shown, !pass, pass)
			}
		}
	}
	if !decide(tryRecord{Rows: []int{3}}, eval.Task{Kind: eval.KindChange}) {
		t.Error("a grade that counts no rows fails a plan")
	}
}
