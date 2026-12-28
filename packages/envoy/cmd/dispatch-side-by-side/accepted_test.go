package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var tupleShapes = map[string]tableShape{
	"graph_tuples": {Name: "graph_tuples", Key: []string{"seq"}, Serial: map[string]string{"seq": "graph_tuples.seq", "source_event": "events.id"}},
	"events":       {Name: "events", Key: []string{"id"}, Serial: map[string]string{"id": "events.id"}},
}

// tuples answers the rows of one transaction, numbered in the order given, each "<ask> <kind> <value> <event>".
func tuples(rows ...string) []change {
	var written []change
	for k, text := range rows {
		field := strings.Fields(text)
		written = append(written, change{Table: "graph_tuples", Op: "INSERT", Xact: "7", New: map[string]any{
			"seq": json.Number([]string{"11", "12", "13", "14", "15", "16"}[k]), "from_id": field[0], "kind": field[1], "to_id": field[2], "source_event": json.Number(field[3])}})
	}
	return written
}

// ended answers the event that each ask's end is, in the order given.
func ended(asks ...string) []change {
	var written []change
	for k, ask := range asks {
		written = append(written, change{Table: "events", Op: "INSERT", Xact: "7", New: map[string]any{"id": json.Number([]string{"1", "2"}[k]), "issue_key": "A-1",
			"seq": json.Number([]string{"1", "2"}[k]), "type": "ask.opened", "payload": map[string]any{"id": ask}}})
	}
	return written
}

func TestAnAcceptedOrderLetsRowsOfDifferentGroupsChangePlacesAndNothingElse(t *testing.T) {
	t.Parallel()
	wrote := func(events []change, rows ...string) []change {
		return append(slices.Clone(events), tuples(rows...)...)
	}
	was := wrote(ended("one", "two"), "one link spec 1", "one state open 1", "one state asked 1", "two link spec 2", "two state open 2")
	const moved = "table graph_tuples column seq"
	byAsk := acceptance{Route: "PATCH /issues/{key}", Table: "graph_tuples", Groups: []string{"from_id"}, By: "https://dispatch/accepted"}
	for _, tc := range []struct {
		name  string
		order *acceptance
		head  []change
		want  []string
		count int
	}{
		{"the rows of two asks change places", &byAsk,
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state open 1", "one state asked 1", "two state open 2"), nil, 1},
		{"with no entry", nil,
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state open 1", "one state asked 1", "two state open 2"), []string{moved}, 0},
		{"an entry of another table", &acceptance{Route: byAsk.Route, Table: "graph_nodes", Groups: byAsk.Groups, By: byAsk.By},
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state open 1", "one state asked 1", "two state open 2"), []string{moved}, 0},
		{"a value changes", &byAsk,
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state open 1", "one state asked 1", "two state shut 2"), []string{"table graph_tuples column to_id"}, 1},
		{"a row names the other event", &byAsk,
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state open 1", "one state asked 1", "two state open 1"), []string{"table graph_tuples column source_event"}, 1},
		{"two events change places", &byAsk,
			wrote(ended("two", "one"), "one link spec 2", "two link spec 1", "one state open 2", "one state asked 2", "two state open 1"),
			[]string{"event ask.opened #1 of issue A-1 column payload", "event ask.opened #2 of issue A-1 column payload"}, 1},
		{"two rows of one kind of one ask change places", &byAsk,
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state asked 1", "one state open 1", "two state open 2"), []string{moved}, 1},
		{"and with a row of the other ask between them", &byAsk,
			wrote(ended("one", "two"), "one link spec 1", "one state asked 1", "two link spec 2", "one state open 1", "two state open 2"), []string{moved}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := onePlainRequest()
			if tc.order != nil {
				run.accepted, run.counted = []acceptance{*tc.order}, make([]int, 1)
				run.here = []int{0}
			}
			got := run.rows(0, tupleShapes, was, tc.head)
			var where []string
			for _, found := range got {
				if !slices.Contains(where, found.Where) && (!strings.HasPrefix(found.Where, "table graph_tuples column source_event") || slices.Contains(tc.want, found.Where)) {
					where = append(where, found.Where)
				}
			}
			for _, want := range tc.want {
				if !slices.Contains(where, want) {
					t.Errorf("differences %+v, want one at %q", got, want)
				}
			}
			if len(tc.want) == 0 && len(got) != 0 {
				t.Errorf("differences %+v, want none", got)
			}
			if tc.order != nil && (run.counted[0] > 0) != (tc.count > 0) {
				t.Errorf("the entry let %d orders pass, want some: %v", run.counted[0], tc.count > 0)
			}
		})
	}
}

// A place is the route a request goes to, a drive's Setup among them, or that route within one step.
func TestAnAcceptedOrderHoldsAtItsPlaceAlone(t *testing.T) {
	t.Parallel()
	reopen := sidebyside.Request{Mount: "GET /asks", Step: "after a reopening", Setup: 3, Method: http.MethodPatch, Target: "/issues/A-1?x=1"}
	for _, tc := range []struct {
		route, step string
		want        bool
	}{
		{"PATCH /issues/{key}", "", true},
		{"PATCH /issues/{key}", "after a reopening", true},
		{"PATCH /issues/{key}", "another", false},
		{"PUT /issues/{key}", "", false},
		{"PATCH /issues", "", false},
		{"PATCH /issues/{key}/asks", "", false},
		{"GET /asks", "", false},
	} {
		if got := (acceptance{Route: tc.route, Step: tc.step}).holdsAt(reopen); got != tc.want {
			t.Errorf("an entry at %q, step %q, holds at %s %s: %v, want %v", tc.route, tc.step, reopen.Method, reopen.Target, got, tc.want)
		}
	}
	if (acceptance{Route: "PATCH /issues/{key}"}).holdsAt(sidebyside.Request{Mount: "PATCH /issues/{key}", Replay: []sidebyside.Change{{}}}) {
		t.Error("an entry holds at a replay, which no route served")
	}
}

// An extra row that a subject accepts is one row, held to every value the entry gives and to being made
// within the request, so another row, or a second one, is still a difference.
func TestAnAcceptedRowLetsTheHeadWriteThatOneRowMore(t *testing.T) {
	t.Parallel()
	shapes := map[string]tableShape{"text_trees": {Name: "text_trees", Key: []string{"sum", "mode"}}}
	// The bytes are the JSON {"text":"Approve?"} and {"text":"Reject?"}.
	const approve, reject = `\x7b2274657874223a22417070726f76653f227d`, `\x7b2274657874223a2252656a6563743f227d`
	tree := func(sum, tree, made string) change {
		return change{Table: "text_trees", Op: "INSERT", Xact: "7", New: map[string]any{"sum": sum, "mode": json.Number("1"), "tree": tree, "created_at": made}}
	}
	const then, later = "2026-12-27T10:00:02.5+00:00", "2026-12-27T11:00:00+00:00"
	entry := acceptance{Route: "PATCH /issues/{key}", Table: "text_trees", By: "https://dispatch/accepted",
		Row: map[string]any{"sum": `\x0a`, "mode": json.Number("1"), "tree": map[string]any{"text": "Approve?"}}}
	short := entry
	short.Row = map[string]any{"sum": `\x0a`, "mode": json.Number("1")}
	for _, tc := range []struct {
		name       string
		entry      acceptance
		base, head []change
		found      int
		count      int
	}{
		{"the row", entry, nil, []change{tree(`\x0a`, approve, then)}, 0, 1},
		{"another row", entry, nil, []change{tree(`\x0b`, approve, then)}, 1, 0},
		{"the row with another value", entry, nil, []change{tree(`\x0a`, reject, then)}, 1, 0},
		{"the row and another", entry, nil, []change{tree(`\x0a`, approve, then), tree(`\x0b`, approve, then)}, 1, 1},
		{"the row twice", entry, nil, []change{tree(`\x0a`, approve, then), tree(`\x0a`, approve, then)}, 1, 1},
		{"the row made at another time", entry, nil, []change{tree(`\x0a`, approve, later)}, 1, 0},
		{"a value the entry does not give", short, nil, []change{tree(`\x0a`, approve, then)}, 1, 0},
		{"the row on the base alone", entry, []change{tree(`\x0a`, approve, "2026-12-27T10:00:00.5+00:00")}, nil, 1, 0},
	} {
		run := onePlainRequest()
		run.accepted, run.counted, run.here = []acceptance{tc.entry}, make([]int, 1), []int{0}
		if got := run.rows(0, shapes, tc.base, tc.head); len(got) != tc.found || run.counted[0] != tc.count {
			t.Errorf("%s: %d differences and %d rows let pass, want %d and %d: %+v", tc.name, len(got), run.counted[0], tc.found, tc.count, got)
		}
	}
}

func TestASubjectsAcceptedDifferencesAreReadAndReportedWithTheirCounts(t *testing.T) {
	t.Parallel()
	mounts := []sidebyside.Mount{{Method: "PATCH", Pattern: "/issues/{key}", Driven: true}}
	subject := func(accepted string) string {
		return writeSubject(t, `{"name":"asks","routes":["PATCH /issues/{key}"],"tables":["asks"],"accepted":[`+accepted+`]}`)
	}
	const good = `{"route":"PATCH /issues/{key}","table":"graph_tuples","groups":["from_id"],"by":"https://dispatch/one"}`
	const stale = `{"route":"PATCH /issues/{key}","step":"gone","table":"graph_tuples","groups":["from_id","kind"],"by":"https://dispatch/two"}`
	const row = `{"route":"PATCH /issues/{key}","table":"text_trees","row":{"mode":1},"by":"https://dispatch/three"}`
	of, err := readSubject(subject(good+","+stale+","+row), mounts)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"names a route no mount has": strings.Replace(good, "PATCH", "PUT", 1), "names no table": strings.Replace(good, "graph_tuples", "", 1),
		"names no group":         strings.Replace(good, `"from_id"`, "", 1),
		"names groups and a row": strings.Replace(good, `"by"`, `"row":{"mode":1},"by"`, 1), "names nobody who accepted it": strings.Replace(good, "https://dispatch/one", "", 1),
	} {
		if _, err := readSubject(subject(text), mounts); err == nil {
			t.Errorf("an entry that %s was read, want it refused", name)
		}
	}
	if err := of.holds([]string{"asks", "text_trees"}); err == nil || !strings.Contains(err.Error(), "graph_tuples") {
		t.Errorf("a table the databases do not hold: %v, want an error that names it", err)
	}
	log := newRunLog(nil)
	log.Accepted = []int{3, 0}
	found := newReport(mounts, nil, log, of)
	if exit, why := found.verdict(); exit != 0 || !strings.Contains(why, "3 differences that the subject accepts") {
		t.Errorf("exit %d (%s), want 0 and the accepted differences counted", exit, why)
	}
	summary := found.markdown()
	for _, want := range []string{"3 times", "https://dispatch/one", "matched nothing", "https://dispatch/two", "step gone", `one more row of text_trees, {"mode":1}`, "https://dispatch/three"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the report does not say %q:\n%s", want, summary)
		}
	}
}
