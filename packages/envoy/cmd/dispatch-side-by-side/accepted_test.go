package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// A place is the route a request goes to, a drive's Setup among them, or that route within one step.
func TestAnAcceptedDifferenceHoldsAtItsPlaceAlone(t *testing.T) {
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
	shapes := map[string]sidebyside.ComparisonTable{"text_trees": {Name: "text_trees", Key: []string{"sum", "mode"}}}
	// The bytes are the JSON {"text":"Approve?"} and {"text":"Reject?"}.
	const approve, reject = `\x7b2274657874223a22417070726f76653f227d`, `\x7b2274657874223a2252656a6563743f227d`
	tree := func(sum, tree, made string) sidebyside.ComparisonChange {
		return sidebyside.ComparisonChange{Table: "text_trees", Op: "INSERT", Xact: "7", New: map[string]any{"sum": sum, "mode": json.Number("1"), "tree": tree, "created_at": made}}
	}
	const then, later = "2026-12-27T10:00:02.5+00:00", "2026-12-27T11:00:00+00:00"
	entry := acceptance{Route: "PATCH /issues/{key}", Table: "text_trees", By: "https://dispatch/accepted",
		Row: map[string]any{"sum": `\x0a`, "mode": json.Number("1"), "tree": map[string]any{"text": "Approve?"}}}
	short := entry
	short.Row = map[string]any{"sum": `\x0a`, "mode": json.Number("1")}
	for _, tc := range []struct {
		name       string
		entry      acceptance
		base, head []sidebyside.ComparisonChange
		found      int
		count      int
	}{
		{"the row", entry, nil, []sidebyside.ComparisonChange{tree(`\x0a`, approve, then)}, 0, 1},
		{"another row", entry, nil, []sidebyside.ComparisonChange{tree(`\x0b`, approve, then)}, 1, 0},
		{"the row with another value", entry, nil, []sidebyside.ComparisonChange{tree(`\x0a`, reject, then)}, 1, 0},
		{"the row and another", entry, nil, []sidebyside.ComparisonChange{tree(`\x0a`, approve, then), tree(`\x0b`, approve, then)}, 1, 1},
		{"the row twice", entry, nil, []sidebyside.ComparisonChange{tree(`\x0a`, approve, then), tree(`\x0a`, approve, then)}, 1, 1},
		{"the row made at another time", entry, nil, []sidebyside.ComparisonChange{tree(`\x0a`, approve, later)}, 1, 0},
		{"a value the entry does not give", short, nil, []sidebyside.ComparisonChange{tree(`\x0a`, approve, then)}, 1, 0},
		{"the row on the base alone", entry, []sidebyside.ComparisonChange{tree(`\x0a`, approve, "2026-12-27T10:00:00.5+00:00")}, nil, 1, 0},
	} {
		run := onePlainRequest()
		run.accepted, run.counted, run.here = []acceptance{tc.entry}, make([]int, 1), []int{0}
		if got := run.Rows(0, shapes, tc.base, tc.head); len(got) != tc.found || run.counted[0] != tc.count {
			t.Errorf("%s: %d differences and %d rows let pass, want %d and %d: %+v", tc.name, len(got), run.counted[0], tc.found, tc.count, got)
		}
	}
	run := onePlainRequest()
	run.accepted, run.counted, run.here = []acceptance{entry}, make([]int, 1), []int{0}
	if got := run.Rows(1, shapes, nil, []sidebyside.ComparisonChange{tree(`\x0a`, approve, then)}); len(got) != 1 || run.counted[0] != 0 {
		t.Fatal("a row without its request's measured head window was accepted")
	}
}

func TestASubjectsAcceptedDifferencesAreReadAndReportedWithTheirCounts(t *testing.T) {
	t.Parallel()
	mounts := []sidebyside.Mount{{Method: "PATCH", Pattern: "/issues/{key}", Driven: true}}
	subject := func(accepted string) string {
		return writeSubject(t, `{"name":"asks","routes":["PATCH /issues/{key}"],"tables":["asks"],"accepted":[`+accepted+`]}`)
	}
	const good = `{"route":"PATCH /issues/{key}","table":"text_trees","row":{"mode":1},"by":"https://dispatch/one"}`
	const stale = `{"route":"PATCH /issues/{key}","step":"gone","table":"graph_tuples","row":{"kind":"state"},"by":"https://dispatch/two"}`
	of, err := readSubject(subject(good+","+stale), mounts)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"names a route no mount has": strings.Replace(good, "PATCH", "PUT", 1), "names no table": strings.Replace(good, "text_trees", "", 1),
		"gives no row": strings.Replace(good, `"mode":1`, "", 1), "names nobody who accepted it": strings.Replace(good, "https://dispatch/one", "", 1),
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
	for _, want := range []string{"3 times", "https://dispatch/one", "matched nothing", "https://dispatch/two", "step gone", `one more row of text_trees, {"mode":1}`} {
		if !strings.Contains(summary, want) {
			t.Errorf("the report does not say %q:\n%s", want, summary)
		}
	}
}
