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
	byAsk := acceptedOrder{Route: "PATCH /issues/{key}", Table: "graph_tuples", Groups: []string{"from_id"}, By: "https://dispatch/accepted"}
	for _, tc := range []struct {
		name  string
		order *acceptedOrder
		head  []change
		want  []string
		count int
	}{
		{"the rows of two asks change places", &byAsk,
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state open 1", "one state asked 1", "two state open 2"), nil, 1},
		{"with no entry", nil,
			wrote(ended("one", "two"), "one link spec 1", "two link spec 2", "one state open 1", "one state asked 1", "two state open 2"), []string{moved}, 0},
		{"an entry of another table", &acceptedOrder{Route: byAsk.Route, Table: "graph_nodes", Groups: byAsk.Groups, By: byAsk.By},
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
				run.accepted, run.counted = []acceptedOrder{*tc.order}, make([]int, 1)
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
		if got := (acceptedOrder{Route: tc.route, Step: tc.step}).holdsAt(reopen); got != tc.want {
			t.Errorf("an entry at %q, step %q, holds at %s %s: %v, want %v", tc.route, tc.step, reopen.Method, reopen.Target, got, tc.want)
		}
	}
	if (acceptedOrder{Route: "PATCH /issues/{key}"}).holdsAt(sidebyside.Request{Mount: "PATCH /issues/{key}", Replay: []sidebyside.Change{{}}}) {
		t.Error("an entry holds at a replay, which no route served")
	}
}

func TestASubjectsAcceptedOrdersAreReadAndReportedWithTheirCounts(t *testing.T) {
	t.Parallel()
	mounts := []sidebyside.Mount{{Method: "PATCH", Pattern: "/issues/{key}", Driven: true}}
	subject := func(accepted string) string {
		return writeSubject(t, `{"name":"asks","routes":["PATCH /issues/{key}"],"tables":["asks"],"accepted":[`+accepted+`]}`)
	}
	const good = `{"route":"PATCH /issues/{key}","table":"graph_tuples","groups":["from_id"],"by":"https://dispatch/one"}`
	const stale = `{"route":"PATCH /issues/{key}","step":"gone","table":"graph_tuples","groups":["from_id","kind"],"by":"https://dispatch/two"}`
	of, err := readSubject(subject(good+","+stale), mounts)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"names a route no mount has": strings.Replace(good, "PATCH", "PUT", 1), "names no table": strings.Replace(good, "graph_tuples", "", 1),
		"names no group": strings.Replace(good, `"from_id"`, "", 1), "names nobody who accepted it": strings.Replace(good, "https://dispatch/one", "", 1),
	} {
		if _, err := readSubject(subject(text), mounts); err == nil {
			t.Errorf("an entry that %s was read, want it refused", name)
		}
	}
	if err := of.holds([]string{"asks"}); err == nil || !strings.Contains(err.Error(), "graph_tuples") {
		t.Errorf("a table the databases do not hold: %v, want an error that names it", err)
	}
	log := newRunLog(nil)
	log.Accepted = []int{3, 0}
	found := newReport(mounts, nil, log, of)
	if exit, why := found.verdict(); exit != 0 || !strings.Contains(why, "3 orders of rows that the subject accepts") {
		t.Errorf("exit %d (%s), want 0 and the accepted orders counted", exit, why)
	}
	summary := found.markdown()
	for _, want := range []string{"3 times", "https://dispatch/one", "matched nothing", "https://dispatch/two", "step gone"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the report does not say %q:\n%s", want, summary)
		}
	}
}
