package going_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/going"
)

var transformIssues = []map[string]any{
	{"key": "DEMO-1", "status": "done", "estimate": 3, "closed_at": "2026-11-02T10:00:00Z", "labels": []string{"bug"}},
	{"key": "DEMO-2", "status": "done", "estimate": 5, "closed_at": "2026-11-04T09:00:00Z", "labels": []string{"bug", "ui"}},
	{"key": "DEMO-3", "status": "done", "estimate": 2, "closed_at": "2026-11-10T12:00:00Z", "labels": []string{"ui"}},
	{"key": "DEMO-4", "status": "in_progress", "estimate": 8, "closed_at": nil, "labels": []string{}},
	{"key": "DEMO-5", "status": "todo", "estimate": nil, "closed_at": nil, "labels": []string{"bug"}},
	{"key": "DEMO-6", "status": "done", "estimate": 1, "closed_at": "2026-11-15T23:00:00Z", "labels": []string{}},
	{"key": "DEMO-7", "status": "done", "estimate": 0.5, "closed_at": "2026-11-12T08:00:00Z", "labels": []string{"ui"}},
}

func issuePage(t *testing.T, step, offset, limit int) going.Result {
	t.Helper()
	return listPage(t, transformIssues, step, offset, limit)
}

func listPage(t *testing.T, issues []map[string]any, step, offset, limit int) going.Result {
	t.Helper()
	end := min(offset+limit, len(issues))
	body, err := json.Marshal(map[string]any{"issues": issues[offset:end], "total": len(issues), "limit": limit, "offset": offset})
	if err != nil {
		t.Fatal(err)
	}
	arguments, _ := json.Marshal(map[string]any{"project": "DEMO", "limit": limit, "offset": offset})
	return going.Result{Step: step, Call: 1, Tool: "dispatch_issues", Arguments: arguments, Status: 200, Body: body}
}

func draw(t *testing.T, spec string, results ...going.Result) (string, error) {
	t.Helper()
	block, err := going.ParseRunBlock(json.RawMessage(spec))
	if err != nil {
		return "", err
	}
	data, err := block.Draw(results)
	if err != nil {
		return "", err
	}
	rows, err := json.Marshal(data.Rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(rows), nil
}

func TestEachTransformMakesItsNumber(t *testing.T) {
	whole := func(t *testing.T) going.Result { return issuePage(t, 2, 0, 50) }
	for _, row := range []struct {
		name, spec, want string
	}{
		{
			name: "filter",
			spec: `{"kind":"table","title":"Done","steps":[{"step":2,"call":1}],"chain":[{"op":"filter","field":"status","is":"done"}],"columns":["key"]}`,
			want: `[{"key":"DEMO-1"},{"key":"DEMO-2"},{"key":"DEMO-3"},{"key":"DEMO-6"},{"key":"DEMO-7"}]`,
		},
		{
			name: "group",
			spec: `{"kind":"table","title":"Weeks","steps":[{"step":2,"call":1}],"chain":[{"op":"filter","field":"closed_at","present":true},{"op":"group","field":"closed_at","per":"week"}],"columns":["week"]}`,
			want: `[{"week":"2026-11-02"},{"week":"2026-11-09"}]`,
		},
		{
			name: "count",
			spec: `{"kind":"table","title":"By status","steps":[{"step":2,"call":1}],"chain":[{"op":"group","field":"status"},{"op":"count"}],"columns":["status","count"]}`,
			want: `[{"count":5,"status":"done"},{"count":1,"status":"in_progress"},{"count":1,"status":"todo"}]`,
		},
		{
			name: "sum",
			spec: `{"kind":"table","title":"Estimates","steps":[{"step":2,"call":1}],"chain":[{"op":"group","field":"status"},{"op":"sum","field":"estimate"}],"columns":["status","sum"]}`,
			want: `[{"status":"done","sum":11.5},{"status":"in_progress","sum":8},{"status":"todo","sum":0}]`,
		},
		{
			name: "mean",
			spec: `{"kind":"metric","title":"Mean estimate","steps":[{"step":2,"call":1}],"chain":[{"op":"mean","field":"estimate"}],"field":"mean"}`,
			want: `[{"mean":3.25}]`,
		},
		{
			name: "min",
			spec: `{"kind":"metric","title":"Least estimate","steps":[{"step":2,"call":1}],"chain":[{"op":"min","field":"estimate"}],"field":"min"}`,
			want: `[{"min":0.5}]`,
		},
		{
			name: "max",
			spec: `{"kind":"metric","title":"Greatest estimate","steps":[{"step":2,"call":1}],"chain":[{"op":"max","field":"estimate"}],"field":"max"}`,
			want: `[{"max":8}]`,
		},
		{
			name: "sort",
			spec: `{"kind":"table","title":"Largest first","steps":[{"step":2,"call":1}],"chain":[{"op":"sort","field":"estimate","order":"desc"}],"columns":["key"]}`,
			want: `[{"key":"DEMO-4"},{"key":"DEMO-2"},{"key":"DEMO-1"},{"key":"DEMO-3"},{"key":"DEMO-6"},{"key":"DEMO-7"},{"key":"DEMO-5"}]`,
		},
		{
			name: "a chain of filter, group, count and sort draws the issues closed each week",
			spec: `{"kind":"chart","title":"Issues closed each week","steps":[{"step":2,"call":1}],"chain":[` +
				`{"op":"filter","field":"closed_at","present":true},{"op":"group","field":"closed_at","per":"week"},{"op":"count"},{"op":"sort","field":"week","order":"desc"}],` +
				`"x":"week","y":"count"}`,
			want: `[{"count":3,"week":"2026-11-09"},{"count":2,"week":"2026-11-02"}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := draw(t, row.spec, whole(t))
			if err != nil {
				t.Fatalf("the block was refused: %v", err)
			}
			if got != row.want {
				t.Errorf("the block draws %s, want %s", got, row.want)
			}
		})
	}

	t.Run("a block spec that carries a number is refused", func(t *testing.T) {
		const counted = `{"kind":"metric","title":"Issues closed","steps":[{"step":2,"call":1}],"chain":[{"op":"filter","field":"status","is":"done"},{"op":"count"}],"field":"count"}`
		if got, err := draw(t, counted, whole(t)); err != nil || got != `[{"count":5}]` {
			t.Fatalf("the spec with no number drew %s, %v; want the server's count of 5", got, err)
		}
		for name, spec := range map[string]string{
			"a number in the chain": strings.Replace(counted, `{"op":"count"}`, `{"op":"count","as":5}`, 1),
			"a number of its own":   strings.Replace(counted, `"field":"count"}`, `"field":"count","rows":[{"count":42}]}`, 1),
			"a number in its title": strings.Replace(counted, `"title":"Issues closed"`, `"title":"42 issues closed"`, 1),
		} {
			_, err := going.ParseRunBlock(json.RawMessage(spec))
			if err == nil || !strings.Contains(err.Error(), "holds no number") {
				t.Errorf("a spec with %s was answered %v, want it refused for holding a number", name, err)
			}
		}
	})

	t.Run("a chain over a cut result is refused and says so", func(t *testing.T) {
		cut := whole(t)
		cut.Body = cut.Body[:len(cut.Body)/2]
		cut.NotWhole = "was cut by the server at 1048576 bytes, and what it held past them is not saved"
		_, err := draw(t, `{"kind":"metric","title":"Issues","steps":[{"step":2,"call":1}],"chain":[{"op":"count"}],"field":"count"}`, cut)
		if err == nil || !strings.Contains(err.Error(), "the data was not whole") || !strings.Contains(err.Error(), "cut by the server") {
			t.Fatalf("a chain over a cut result was answered %v, want it refused, saying the data was not whole because the server cut it", err)
		}
	})

	t.Run("a chain over a list read not read to its last page is refused", func(t *testing.T) {
		const count = `{"kind":"metric","title":"Issues","steps":[%s],"chain":[{"op":"count"}],"field":"count"}`
		first, second, last := issuePage(t, 2, 0, 3), issuePage(t, 4, 3, 3), issuePage(t, 6, 6, 3)
		for name, steps := range map[string]string{
			"its first page":         `{"step":2,"call":1}`,
			"its first two pages":    `{"step":2,"call":1},{"step":4,"call":1}`,
			"its first and its last": `{"step":2,"call":1},{"step":6,"call":1}`,
		} {
			_, err := draw(t, strings.Replace(count, "%s", steps, 1), first, second, last)
			if err == nil || !strings.Contains(err.Error(), "the data was not whole") {
				t.Errorf("a chain over %s of seven issues was answered %v, want it refused, saying the data was not whole", name, err)
			}
		}
		got, err := draw(t, strings.Replace(count, "%s", `{"step":2,"call":1},{"step":4,"call":1},{"step":6,"call":1}`, 1), first, second, last)
		if err != nil || got != `[{"count":7}]` {
			t.Errorf("a chain over every page drew %s, %v; want the count of all 7", got, err)
		}
	})

	t.Run("pages of one list read with all or json as well are one read", func(t *testing.T) {
		first, second, last := issuePage(t, 2, 0, 3), issuePage(t, 4, 3, 3), issuePage(t, 6, 6, 3)
		first.Arguments = json.RawMessage(`{"project":"DEMO","limit":3,"offset":0,"json":true}`)
		second.Arguments = json.RawMessage(`{"project":"DEMO","all":true,"offset":3,"limit":3}`)
		last.Arguments = json.RawMessage(`{"project":"DEMO","limit":3,"offset":6}`)
		const spec = `{"kind":"metric","title":"Issues","steps":[{"step":2,"call":1},{"step":4,"call":1},{"step":6,"call":1}],"chain":[{"op":"count"}],"field":"count"}`
		got, err := draw(t, spec, first, second, last)
		if err != nil || got != `[{"count":7}]` {
			t.Errorf("a chain over three pages of one list, read with json, with all and with neither, drew %s, %v; want the count of all 7", got, err)
		}
	})

	t.Run("two reads not read to their last page are refused for the same read every time", func(t *testing.T) {
		demo, ops := issuePage(t, 2, 0, 3), issuePage(t, 4, 0, 3)
		ops.Arguments = json.RawMessage(`{"project":"OPS","limit":3,"offset":0}`)
		const spec = `{"kind":"metric","title":"Issues","steps":[{"step":4,"call":1},{"step":2,"call":1}],"chain":[{"op":"count"}],"field":"count"}`
		for range 20 {
			if _, err := draw(t, spec, demo, ops); err == nil || !strings.Contains(err.Error(), "step 2 read up to row 3 of the 7 rows") {
				t.Fatalf("a chain over the first pages of two reads was answered %v, want it refused for step 2's, the read of DEMO, whose arguments sort first", err)
			}
		}
	})
}

func runChain(t *testing.T, chain, rows string) (string, error) {
	t.Helper()
	var steps going.Chain
	if err := json.Unmarshal([]byte(chain), &steps); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(rows))
	decoder.UseNumber()
	var table []map[string]any
	if err := decoder.Decode(&table); err != nil {
		t.Fatal(err)
	}
	answer, err := steps.Run(table)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded), nil
}

func TestAGroupHoldsEachRowOnce(t *testing.T) {
	for _, row := range []struct{ name, chain, rows, want string }{
		{
			name:  "a value a list holds twice",
			chain: `[{"op":"group","field":"labels"},{"op":"count"}]`,
			rows:  `[{"key":"A","labels":["bug","bug"]},{"key":"B","labels":["bug","ui"]},{"key":"C","labels":[]}]`,
			want:  `[{"count":2,"labels":"bug"},{"count":1,"labels":"ui"},{"count":1,"labels":"none"}]`,
		},
		{
			name:  "two times of one week, and an empty list, by week",
			chain: `[{"op":"group","field":"closed","per":"week"},{"op":"count"}]`,
			rows:  `[{"key":"A","closed":["2026-11-02T10:00:00Z","2026-11-03T10:00:00Z"]},{"key":"B","closed":[]},{"key":"C","closed":"2026-11-10T10:00:00Z"}]`,
			want:  `[{"count":1,"week":"2026-11-02"},{"count":1,"week":"none"},{"count":1,"week":"2026-11-09"}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := runChain(t, row.chain, row.rows)
			if err != nil || got != row.want {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.want)
			}
		})
	}

	t.Run("a refusal cuts the value it names where a character starts", func(t *testing.T) {
		_, err := runChain(t, `[{"op":"group","field":"owner"},{"op":"count"}]`, `[{"owner":{"name":"`+strings.Repeat("é", 60)+`"}}]`)
		if err == nil || !strings.Contains(err.Error(), "which no group is made of") || !utf8.ValidString(err.Error()) {
			t.Fatalf("a group by an object was answered %q, want it refused in valid UTF-8", err)
		}
	})
}

func TestARowWithoutAProjectHasTheProjectOfItsKey(t *testing.T) {
	for _, row := range []struct{ name, chain, rows, want string }{
		{
			name:  "issues by project",
			chain: `[{"op":"group","field":"project"},{"op":"count"}]`,
			rows:  `[{"key":"DEMO-1"},{"key":"OPS-2"},{"key":"DEMO-3"}]`,
			want:  `[{"count":2,"project":"DEMO"},{"count":1,"project":"OPS"}]`,
		},
		{
			name:  "asks by the project of their issue",
			chain: `[{"op":"filter","field":"project","is":"OPS"},{"op":"count"}]`,
			rows:  `[{"id":"a","issue_key":"OPS-4"},{"id":"b","issue_key":"DEMO-7"},{"id":"c","issue_key":null}]`,
			want:  `[{"count":1}]`,
		},
		{
			name:  "a project the row holds",
			chain: `[{"op":"group","field":"project"},{"op":"count"}]`,
			rows:  `[{"key":"DEMO-1","project":"MOVED"}]`,
			want:  `[{"count":1,"project":"MOVED"}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := runChain(t, row.chain, row.rows)
			if err != nil || got != row.want {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.want)
			}
		})
	}
}

func TestAFilterOnPresentReadsAnEmptyListAsNoValue(t *testing.T) {
	const rows = `[{"key":"DEMO-30","blocked_by":[]},{"key":"DEMO-31","blocked_by":["DEMO-30"]},{"key":"DEMO-32","blocked_by":null},{"key":"DEMO-33"}]`
	for _, row := range []struct{ name, chain, want string }{
		{
			name:  "present keeps the list of one item alone",
			chain: `[{"op":"filter","field":"blocked_by","present":true}]`,
			want:  `[{"blocked_by":["DEMO-30"],"key":"DEMO-31"}]`,
		},
		{
			name:  "present false keeps the empty list, null and missing",
			chain: `[{"op":"filter","field":"blocked_by","present":false}]`,
			want:  `[{"blocked_by":[],"key":"DEMO-30"},{"blocked_by":null,"key":"DEMO-32"},{"key":"DEMO-33"}]`,
		},
		{
			name:  "a count after present counts the list of one item alone",
			chain: `[{"op":"filter","field":"blocked_by","present":true},{"op":"count"}]`,
			want:  `[{"count":1}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := runChain(t, row.chain, rows)
			if err != nil || got != row.want {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.want)
			}
		})
	}
}

func TestARunsMetricKeepsTheLabelsItsSpecWrites(t *testing.T) {
	const spec = `{"kind":"metric","title":"Estimates","steps":[{"step":2,"call":1}],` +
		`"chain":[{"op":"sum","field":"estimate","as":"total"},{"op":"max","field":"estimate","as":"largest"}],"field":"total","compare":"largest"%s}`
	for _, row := range []struct{ name, labels, label, compareLabel string }{
		{"written by the spec", `,"label":"Points","compare_label":"Largest issue"`, "Points", "Largest issue"},
		{"written by none", "", "total", "largest"},
	} {
		t.Run(row.name, func(t *testing.T) {
			block, err := going.ParseRunBlock(json.RawMessage(fmt.Sprintf(spec, row.labels)))
			if err != nil {
				t.Fatalf("the spec was refused: %v", err)
			}
			data, err := block.Draw([]going.Result{issuePage(t, 2, 0, 50)})
			if err != nil {
				t.Fatalf("the block was refused: %v", err)
			}
			var drawn struct {
				Label        string `json:"label"`
				CompareLabel string `json:"compare_label"`
			}
			if err := json.Unmarshal(data.Spec, &drawn); err != nil {
				t.Fatal(err)
			}
			if drawn.Label != row.label || drawn.CompareLabel != row.compareLabel {
				t.Errorf("the metric draws the labels %q and %q, want %q and %q", drawn.Label, drawn.CompareLabel, row.label, row.compareLabel)
			}
		})
	}
}

func TestANumberIsRefusedInEveryNameABlockDraws(t *testing.T) {
	for _, row := range []struct{ name, spec, number, says string }{
		{
			name:   "a count's as",
			spec:   `{"kind":"table","title":"Issues","steps":[{"step":2,"call":1}],"chain":[{"op":"count","as":"41 issues"}]}`,
			number: "41 ",
			says:   `its chain[0].as writes "41"`,
		},
		{
			name:   "a metric's field, drawn as its label",
			spec:   `{"kind":"metric","title":"Estimate","steps":[{"step":2,"call":1}],"chain":[{"op":"filter","field":"key","is":"DEMO-1"}],"field":"estimate 2026"}`,
			number: " 2026",
			says:   `its label writes "2026"`,
		},
		{
			name:   "the field a metric is compared with, drawn as its label",
			spec:   `{"kind":"metric","title":"Estimate","steps":[{"step":2,"call":1}],"chain":[{"op":"filter","field":"key","is":"DEMO-1"}],"field":"estimate","compare":"estimate 2026"}`,
			number: " 2026",
			says:   `its compare_label writes "2026"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := going.ParseRunBlock(json.RawMessage(strings.Replace(row.spec, row.number, "", 1))); err != nil {
				t.Fatalf("the spec without the number was refused: %v", err)
			}
			_, err := going.ParseRunBlock(json.RawMessage(row.spec))
			if err == nil || !strings.Contains(err.Error(), "holds no number") || !strings.Contains(err.Error(), row.says) {
				t.Errorf("the spec was answered %v, want it refused for holding a number, saying %q", err, row.says)
			}
		})
	}
}

func TestASpecOfAnotherShapeIsToldDrawBlocksArguments(t *testing.T) {
	for name, row := range map[string]struct{ spec, field string }{
		"its results under data": {field: `unknown field "data"`,
			spec: `{"data":[{"step":7,"call":1,"group":["priority"],"count":true},{"step":11,"call":1,"group":["priority"],"count":true}],"title":"Open issues by priority","x":"priority"}`},
		"its kind under chart": {field: `unknown field "chart"`,
			spec: `{"chart":"bar","title":"Open issues by priority","series":[{"name":"DEMO","source":"step 8, call 1","group_by":["priority"],"count":true}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := going.ParseRunBlock(json.RawMessage(row.spec))
			if err == nil || !strings.Contains(err.Error(), row.field) || !strings.Contains(err.Error(), "draw_block takes kind (chart, table or metric), title, steps") {
				t.Errorf("the spec was answered %v, want it refused for %s, naming draw_block's arguments", err, row.field)
			}
		})
	}
	_, err := going.ParseRunBlock(json.RawMessage(`{"kind":"chart","title":"Issues","data":[{"step":2,"call":1,"count":42}],"steps":[{"step":2,"call":1}],"chain":[{"op":"count"}],"x":"count","y":"count"}`))
	if err == nil || !strings.Contains(err.Error(), "holds no number") {
		t.Errorf("a spec with a count of its own under data was answered %v, want it refused for holding a number", err)
	}
}

func TestAGroupAfterACountSaysToGroupFirst(t *testing.T) {
	const rows = `[{"key":"A","labels":["bug","ui"]},{"key":"B","labels":["bug"]}]`
	_, err := runChain(t, `[{"op":"count","as":"issues"},{"op":"group","field":"labels"}]`, rows)
	if err == nil || !strings.Contains(err.Error(), "put the group before the count") {
		t.Fatalf("a group after a count was answered %v, want it refused, saying to put the group before the count", err)
	}
	got, err := runChain(t, `[{"op":"group","field":"labels"},{"op":"count","as":"issues"}]`, rows)
	if want := `[{"issues":2,"labels":"bug"},{"issues":1,"labels":"ui"}]`; err != nil || got != want {
		t.Errorf("the chain grouped first answered %s, %v; want %s", got, err, want)
	}
}

func TestASecondGroupSplitsEachGroup(t *testing.T) {
	const rows = `[{"project":"DEMO","status":"todo","labels":["bug","bug","ui"]},{"project":"OPS","status":"todo","labels":[]},` +
		`{"project":"DEMO","status":"done","labels":["bug"]},{"project":"DEMO","status":"todo","labels":["ui"]}]`
	for _, row := range []struct{ name, chain, want string }{
		{
			name:  "two fields",
			chain: `[{"op":"group","field":"project"},{"op":"group","field":"status"},{"op":"count","as":"issues"}]`,
			want:  `[{"issues":2,"project":"DEMO","status":"todo"},{"issues":1,"project":"DEMO","status":"done"},{"issues":1,"project":"OPS","status":"todo"}]`,
		},
		{
			name:  "a list field after a field",
			chain: `[{"op":"group","field":"project"},{"op":"group","field":"labels"},{"op":"count","as":"issues"}]`,
			want:  `[{"issues":2,"labels":"bug","project":"DEMO"},{"issues":2,"labels":"ui","project":"DEMO"},{"issues":1,"labels":"none","project":"OPS"}]`,
		},
		{
			name:  "a filter of the first group's column between them",
			chain: `[{"op":"group","field":"project"},{"op":"filter","field":"project","is":"OPS"},{"op":"group","field":"status"},{"op":"count","as":"issues"}]`,
			want:  `[{"issues":1,"project":"OPS","status":"todo"}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := runChain(t, row.chain, rows)
			if err != nil || got != row.want {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.want)
			}
		})
	}

	for _, row := range []struct{ name, chain, says string }{
		{"a group after a count", `[{"op":"group","field":"project"},{"op":"count","as":"issues"},{"op":"group","field":"status"}]`,
			"the count before it has written each group's number already: put every group before the count"},
		{"a group of an earlier group's column", `[{"op":"group","field":"project"},{"op":"group","field":"project"},{"op":"count"}]`,
			"the group before it writes the column project already: name this group's column with as"},
		{"a field as a group's per", `[{"op":"group","field":"status","per":"project"},{"op":"count"}]`,
			`a group's per is day, week, month or year, not "project": to group by a second field, write a second group after this one`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := runChain(t, row.chain, rows); err == nil || !strings.Contains(err.Error(), row.says) {
				t.Errorf("the chain was answered %v, want it refused saying %q", err, row.says)
			}
		})
	}
}

func TestALaterAggregateReadsTheRowsOfTheGroups(t *testing.T) {
	const rows = `[{"key":"A","status":"done","estimate":1},{"key":"B","status":"done","estimate":1},{"key":"C","status":"todo","estimate":2},` +
		`{"key":"D","status":"todo","estimate":6},{"key":"E","status":"todo","estimate":6},{"key":"F","status":"in_progress","estimate":6},{"key":"G","status":"todo"}]`
	const counted = `{"op":"group","field":"estimate"},{"op":"count","as":"n"},`
	const kept = `{"op":"filter","field":"estimate","is_not":"none"},`
	for _, row := range []struct{ op, groups, members string }{
		{going.TransformSum, `[{"x":9}]`, `[{"estimate":1,"n":2,"x":2},{"estimate":2,"n":1,"x":2},{"estimate":6,"n":3,"x":18},{"estimate":"none","n":1,"x":0}]`},
		{going.TransformMean, `[{"x":3}]`, `[{"estimate":1,"n":2,"x":1},{"estimate":2,"n":1,"x":2},{"estimate":6,"n":3,"x":6},{"estimate":"none","n":1,"x":null}]`},
		{going.TransformMin, `[{"x":1}]`, `[{"estimate":1,"n":2,"x":1},{"estimate":2,"n":1,"x":2},{"estimate":6,"n":3,"x":6},{"estimate":"none","n":1,"x":null}]`},
		{going.TransformMax, `[{"x":6}]`, `[{"estimate":1,"n":2,"x":1},{"estimate":2,"n":1,"x":2},{"estimate":6,"n":3,"x":6},{"estimate":"none","n":1,"x":null}]`},
		{going.TransformCount, `[{"x":3}]`, `[{"estimate":1,"n":2,"x":2},{"estimate":2,"n":1,"x":1},{"estimate":6,"n":3,"x":3},{"estimate":"none","n":1,"x":1}]`},
	} {
		aggregate := `{"op":"` + row.op + `","field":"estimate","as":"x"}`
		if row.op == going.TransformCount {
			aggregate = `{"op":"count","as":"x"}`
		}
		t.Run("a "+row.op+" after a filter of the counted groups reads their rows", func(t *testing.T) {
			got, err := runChain(t, "["+counted+kept+aggregate+"]", rows)
			if err != nil || got != row.groups {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.groups)
			}
		})
		t.Run("a "+row.op+" straight after the group's count reads each group's members", func(t *testing.T) {
			got, err := runChain(t, "["+counted+aggregate+"]", rows)
			if err != nil || got != row.members {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.members)
			}
		})
	}

	for _, row := range []struct{ name, chain, want string }{
		{
			name:  "a sum of the column a count wrote, straight after the count, reads the rows of the groups",
			chain: `[{"op":"group","field":"status"},{"op":"count","as":"n"},{"op":"sum","field":"n","as":"total"}]`,
			want:  `[{"total":7}]`,
		},
		{
			name:  "a count after a sort of the counted groups reads their rows",
			chain: `[{"op":"group","field":"status"},{"op":"count","as":"n"},{"op":"sort","field":"n","order":"desc"},{"op":"count","as":"statuses"}]`,
			want:  `[{"statuses":3}]`,
		},
		{
			name:  "a max straight after a sum of the rows of the groups reads those rows too",
			chain: `[{"op":"group","field":"status"},{"op":"count","as":"n"},{"op":"sum","field":"n","as":"total"},{"op":"max","field":"n","as":"most"}]`,
			want:  `[{"most":4,"total":7}]`,
		},
		{
			name:  "a count and a max straight after a group write one row a group, with three columns",
			chain: `[{"op":"group","field":"status"},{"op":"count","as":"n"},{"op":"max","field":"estimate","as":"highest"}]`,
			want:  `[{"highest":1,"n":2,"status":"done"},{"highest":6,"n":4,"status":"todo"},{"highest":6,"n":1,"status":"in_progress"}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := runChain(t, row.chain, rows)
			if err != nil || got != row.want {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.want)
			}
		})
	}

	const blocked = `[{"key":"DEMO-29","blocked_by":[]},{"key":"DEMO-30","blocked_by":[]},{"key":"DEMO-31","blocked_by":["DEMO-30"]},{"key":"DEMO-32","blocked_by":null}]`
	for _, row := range []struct{ name, chain, want string }{
		{
			name:  "a sum of a count named n, after a filter of the counted groups, adds the counts the groups hold",
			chain: `[{"op":"group","field":"blocked_by"},{"op":"count","as":"n"},{"op":"filter","field":"blocked_by","is_not":"none"},{"op":"sum","field":"n","as":"blocked"}]`,
			want:  `[{"blocked":1}]`,
		},
		{
			name:  "a sum of a count written over its own column adds the counts the groups hold",
			chain: `[{"op":"group","field":"blocked_by"},{"op":"count","as":"issues"},{"op":"filter","field":"blocked_by","is_not":"none"},{"op":"sum","field":"issues","as":"issues"}]`,
			want:  `[{"issues":1}]`,
		},
		{
			name:  "control: the groups the filter keeps, counted",
			chain: `[{"op":"group","field":"blocked_by"},{"op":"filter","field":"blocked_by","is_not":"none"},{"op":"count","as":"blocked"}]`,
			want:  `[{"blocked":1,"blocked_by":"DEMO-30"}]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := runChain(t, row.chain, blocked)
			if err != nil || got != row.want {
				t.Errorf("the chain answered %s, %v; want %s", got, err, row.want)
			}
		})
	}

	t.Run("a table of a sum of the rows of the groups draws the sum's column alone", func(t *testing.T) {
		block, err := going.ParseRunBlock(json.RawMessage(`{"kind":"table","title":"Open issues","steps":[{"step":2,"call":1}],` +
			`"chain":[{"op":"group","field":"status"},{"op":"count","as":"n"},{"op":"filter","field":"status","is_not":"done"},{"op":"sum","field":"n","as":"open"}]}`))
		if err != nil || !slices.Equal(block.Columns, []string{"open"}) {
			t.Fatalf("the table that names no columns draws %v (%v), want the one column of the sum", block.Columns, err)
		}
		data, err := block.Draw([]going.Result{issuePage(t, 2, 0, 50)})
		if err != nil {
			t.Fatalf("the table was refused: %v", err)
		}
		if got, _ := json.Marshal(data.Rows); string(got) != `[{"open":2}]` {
			t.Errorf("the table draws %s, want the two open issues of DEMO in one row", got)
		}
	})
}

func TestAnySplitOfAListIntoPagesReadsAsWholeAndWithAPageLeftOutIsRefused(t *testing.T) {
	t.Parallel()
	const count = `{"kind":"metric","title":"Issues","steps":[%s],"chain":[{"op":"count"}],"field":"count"}`
	statuses := []string{"backlog", "todo", "in_progress", "done"}
	random := rand.New(rand.NewPCG(1588, 3924))
	coin := func() bool { return random.IntN(2) == 0 }
	for split := range 200 {
		issues := make([]map[string]any, 1+random.IntN(60))
		for index := range issues {
			issues[index] = map[string]any{"key": fmt.Sprintf("DEMO-%d", index+1), "status": statuses[random.IntN(len(statuses))]}
		}
		share := random.Float64()
		starts := []int{0}
		for at := 1; at < len(issues); at++ {
			if random.Float64() < share {
				starts = append(starts, at)
			}
		}
		pages := make([]going.Result, len(starts))
		read := make([]string, len(starts))
		for index, start := range starts {
			end, limit := len(issues), len(issues)-start+random.IntN(5)
			if index+1 < len(starts) {
				end = starts[index+1]
				limit = end - start
			}
			pages[index] = listPage(t, issues, index+1, start, limit)
			arguments := map[string]any{"project": "DEMO"}
			if coin() {
				arguments["offset"] = start
			}
			if coin() {
				arguments["limit"] = limit
			}
			if coin() {
				arguments["all"] = coin()
			}
			if coin() {
				arguments["json"] = coin()
			}
			encoded, err := json.Marshal(arguments)
			if err != nil {
				t.Fatal(err)
			}
			pages[index].Arguments = encoded
			read[index] = fmt.Sprintf("step %d rows %d to %d with %s", index+1, start+1, end, encoded)
		}
		order := random.Perm(len(pages))
		steps := func(leftOut int) string {
			var named []string
			for _, index := range order {
				if index != leftOut {
					named = append(named, fmt.Sprintf(`{"step":%d,"call":1}`, pages[index].Step))
				}
			}
			return strings.Join(named, ",")
		}
		described := fmt.Sprintf("split %d, of %d rows: %s", split, len(issues), strings.Join(read, "; "))
		got, err := draw(t, fmt.Sprintf(count, steps(-1)), pages...)
		if want := fmt.Sprintf(`[{"count":%d}]`, len(issues)); err != nil || got != want {
			t.Fatalf("%s: every page drew %s, %v; want %s, the count of the whole list", described, got, err, want)
		}
		if len(pages) == 1 {
			continue
		}
		for leftOut := range pages {
			if _, err := draw(t, fmt.Sprintf(count, steps(leftOut)), pages...); err == nil || !strings.Contains(err.Error(), "the data was not whole") {
				t.Fatalf("%s: the pages but step %d were answered %v, want them refused as not whole", described, pages[leftOut].Step, err)
			}
		}
	}
}

func TestPagesOfTheDispatchToolThatWereAllReadAreWholeWithOrWithoutATotal(t *testing.T) {
	t.Parallel()
	const count = `{"kind":"metric","title":"Open asks","steps":[{"step":1,"call":1},{"step":2,"call":1}],"chain":[{"op":"count"}],"field":"count"}`
	page := func(step, offset int, rows string, more bool, total bool) going.Result {
		body := fmt.Sprintf(`{"items":[%s],"limit":2,"offset":%d,"has_more":%t`, rows, offset, more)
		if total {
			body += `,"total":3`
		}
		arguments := fmt.Sprintf(`{"method":"GET","path":"/api/v2/asks","query":{"limit":"2","offset":"%d","state":"open"}}`, offset)
		return going.Result{Step: step, Call: 1, Tool: "dispatch", Arguments: json.RawMessage(arguments), Status: 200, Body: json.RawMessage(body + "}")}
	}
	for _, total := range []bool{true, false} {
		first, second := page(1, 0, `{"id":"a1"},{"id":"a2"}`, true, total), page(2, 2, `{"id":"a3"}`, false, total)
		if got, err := draw(t, count, first, second); err != nil || got != `[{"count":3}]` {
			t.Errorf("total %t: two pages that were both read drew %s, %v; want the count of all 3 rows", total, got, err)
		}
		lone := `{"kind":"metric","title":"Open asks","steps":[{"step":1,"call":1}],"chain":[{"op":"count"}],"field":"count"}`
		if _, err := draw(t, lone, first); err == nil || !strings.Contains(err.Error(), "the data was not whole") {
			t.Errorf("total %t: the first page alone was answered %v, want it refused as not whole", total, err)
		}
		goesOn := page(2, 2, `{"id":"a3"}`, true, false)
		if _, err := draw(t, count, first, goesOn); !total && (err == nil || !strings.Contains(err.Error(), "the data was not whole")) {
			t.Errorf("two pages whose last says more rows follow were answered %v, want them refused as not whole", err)
		}
	}
}

func TestNoGroupIsMergedWithOneThatIsShownByTheSameWords(t *testing.T) {
	const counted = `{"op":"count","as":"n"}]`
	session := func(id, title string) string {
		return fmt.Sprintf(`{"claim":{"actor":{"kind":"session","id":%q,"origin":{"session_title":%q}}}}`, id, title)
	}
	const unclaimed = `{"claim":null}`
	for _, row := range []struct{ name, chain, rows, want string }{
		{"a session titled as the short id of another", `[{"op":"group","field":"claim"},` + counted,
			session("session-a", "Worker") + "," + session("session-b", "Worker") + "," + session("session-c", "Worker (session-a)"),
			`[{"claim":"Worker (session-a)","n":1},{"claim":"Worker (session-b)","n":1},{"claim":"Worker (session-a) (session-)","n":1}]`},
		{"a session titled none, and an unclaimed issue", `[{"op":"group","field":"claim"},` + counted, session("session-a", "none") + "," + unclaimed,
			`[{"claim":"none (session-)","n":1},{"claim":"none","n":1}]`},
		{"holders of the names none and unknown holder alone", `[{"op":"group","field":"claim"},` + counted,
			session("session-a", "none") + "," + session("session-b", "unknown holder") + `,{"claim":{"actor":{"kind":"user","id":"none"}}}`,
			`[{"claim":"none (session-)","n":1},{"claim":"unknown holder (session-)","n":1},{"claim":"none (person)","n":1}]`},
		{"a session titled unknown holder, and a claim that names nobody", `[{"op":"group","field":"claim"},` + counted, session("session-a", "unknown holder") + `,{"claim":{"actor":{}}}`,
			`[{"claim":"unknown holder (session-)","n":1},{"claim":"unknown holder","n":1}]`},
		{"a session titled as a person's address", `[{"op":"group","field":"claim"},` + counted, session("session-a", "ana@example.com") + `,{"claim":{"actor":{"kind":"user","id":"ana@example.com"}}}`,
			`[{"claim":"ana@example.com (session-)","n":1},{"claim":"ana@example.com","n":1}]`},
		{"a person and a session of one id", `[{"op":"group","field":"claim"},` + counted, `{"claim":{"actor":{"kind":"user","id":"ana"}}},{"claim":{"actor":{"kind":"session","id":"ana"}}}`,
			`[{"claim":"ana","n":1},{"claim":"ana (ana)","n":1}]`},
		{"a title with no id that is none, and an unclaimed issue", `[{"op":"group","field":"claim"},` + counted, session("", "none") + "," + unclaimed,
			`[{"claim":"none (no id)","n":1},{"claim":"none","n":1}]`},
		{"a person named none", `[{"op":"group","field":"assignee"},` + counted, `{"assignee":"none"},{"assignee":null}`, `[{"assignee":"none","n":1},{"assignee":"no value","n":1}]`},
		{"a project named none", `[{"op":"group","field":"project"},` + counted, `{"project":"none"},{"project":null},{"key":"DEMO-1"}`,
			`[{"n":1,"project":"none"},{"n":1,"project":"no value"},{"n":1,"project":"DEMO"}]`},
		{"a label named none", `[{"op":"group","field":"labels"},` + counted, `{"labels":["none"]},{"labels":[]},{"labels":["none","bug"]}`,
			`[{"labels":"none","n":2},{"labels":"no value","n":1},{"labels":"bug","n":1}]`},
		{"labels named none, no value and no value 2", `[{"op":"group","field":"labels"},` + counted, `{"labels":[]},{"labels":["none","no value","no value 2"]}`,
			`[{"labels":"no value 3","n":1},{"labels":"none","n":1},{"labels":"no value","n":1},{"labels":"no value 2","n":1}]`},
		{"a status named none", `[{"op":"group","field":"status"},` + counted, `{"status":null},{"status":"none"}`, `[{"n":1,"status":"no value"},{"n":1,"status":"none"}]`},
		{"a priority that is the text of another", `[{"op":"group","field":"priority"},` + counted, `{"priority":2},{"priority":"2"},{"priority":"none"},{"priority":null},{"priority":1}`,
			`[{"n":1,"priority":"2 (number)"},{"n":1,"priority":"2"},{"n":1,"priority":"none"},{"n":1,"priority":"no value"},{"n":1,"priority":1}]`},
		{"a truth and its text", `[{"op":"group","field":"blocked"},` + counted, `{"blocked":true},{"blocked":"true"},{"blocked":false}`,
			`[{"blocked":"true (yes or no)","n":1},{"blocked":"true","n":1},{"blocked":"false","n":1}]`},
		{"a filter of the group none after the group", `[{"op":"group","field":"labels"},{"op":"filter","field":"labels","is_not":"none"},` + counted, `{"labels":["none"]},{"labels":[]}`,
			`[{"labels":"none","n":1}]`},
		{"a renamed session in two projects", `[{"op":"group","field":"project"},{"op":"group","field":"claim"},` + counted,
			`{"project":"DEMO","claim":{"at":"2026-12-01T09:00:00Z","actor":{"kind":"session","id":"s-1","origin":{"session_title":"Planner"}}}},` +
				`{"project":"OPS","claim":{"at":"2026-12-02T09:00:00Z","actor":{"kind":"session","id":"s-1","origin":{"session_title":"Builder"}}}}`,
			`[{"claim":"Builder","n":1,"project":"DEMO"},{"claim":"Builder","n":1,"project":"OPS"}]`},
	} {
		if got, err := runChain(t, row.chain, "["+row.rows+"]"); err != nil || got != row.want {
			t.Errorf("%s: %s over %s gave %s, %v, want %s", row.name, row.chain, row.rows, got, err, row.want)
		}
	}
}

func TestEveryHolderOfAClaimIsOneRowWithALabelOfItsOwn(t *testing.T) {
	titles := []string{"", "none", "none 2", "none (no id)", "no value", "no value 2", "unknown holder", "unknown holder (no name and no id)", "Worker", "Worker (s-1)", "Worker (s-1) (s-2)", "Worker (person)", "s-1", "x", "x (s-2"}
	ids := []string{"", "s-1", "s-2", "s-2) (s-1", "none", "x", "Worker", "01a2be39-e8b2", "01a2be39-e8b7"}
	random := rand.New(rand.NewPCG(1588, 30))
	for range 3000 {
		var rows []map[string]any
		held := map[string]int{}
		for range 2 + random.IntN(9) {
			if random.IntN(6) == 0 {
				rows, held["nobody"] = append(rows, map[string]any{"claim": nil}), held["nobody"]+1
				continue
			}
			kind, id, title := []string{"session", "user"}[random.IntN(2)], ids[random.IntN(len(ids))], titles[random.IntN(len(titles))]
			rows = append(rows, map[string]any{"claim": map[string]any{"actor": map[string]any{"kind": kind, "id": id, "origin": map[string]any{"session_title": title}}}})
			switch {
			case id != "":
				held[kind+" "+id]++
			case kind == "session" && title != "":
				held["titled "+title]++
			default:
				held["unknown"]++
			}
		}
		encoded, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		got, err := runChain(t, `[{"op":"group","field":"claim"},{"op":"count","as":"n"}]`, string(encoded))
		if err != nil {
			t.Fatal(err)
		}
		var groups []struct {
			Claim string `json:"claim"`
			N     int    `json:"n"`
		}
		if err := json.Unmarshal([]byte(got), &groups); err != nil {
			t.Fatal(err)
		}
		labels, counts := map[string]bool{}, []int{}
		for _, group := range groups {
			labels[group.Claim] = true
			counts = append(counts, group.N)
		}
		want := slices.Sorted(maps.Values(held))
		slices.Sort(counts)
		if !slices.Equal(counts, want) || len(labels) != len(held) || labels[""] {
			t.Fatalf("%s gives %s: want %d holders of %v claims, each with a label of its own", encoded, got, len(held), want)
		}
	}
}
