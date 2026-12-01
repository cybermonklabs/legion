package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
)

// layoutRouteOf is the layout route of project for query.
func layoutRouteOf(project, query string) string {
	return "/api/v1/projects/" + project + "/evals-layout?" + query
}

// jsonOf is value as the routes write it: one JSON line (WriteJSON).
func jsonOf(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return append(encoded, '\n')
}

// primaryOfList is the series of one list item, as the list answers it, that a card is: the first
// one marked primary, else the first. It is read from the list's own bytes, so what it answers is
// the list's series and no value built again.
func primaryOfList(t *testing.T, id string, series []json.RawMessage) json.RawMessage {
	t.Helper()
	if len(series) == 0 {
		t.Fatalf("%s lists no series", id)
	}
	for _, raw := range series {
		var marked struct {
			IsPrimary bool `json:"is_primary"`
		}
		if err := json.Unmarshal(raw, &marked); err != nil {
			t.Fatalf("%s: read a series' is_primary: %v", id, err)
		}
		if marked.IsPrimary {
			return raw
		}
	}
	return series[0]
}

// TestTheLayoutRouteIsTheListRoutesAnswerCutDown: over Legion's evals and a logged eval, at 84
// days with a compare range and at the days since Legion's first, the layout route answers the
// layout (evalLayoutOf) of the list route's body for the same query, byte for byte, at both
// versions; every figure of a layout series is the list's own; and each eval the query names in
// `card` carries as its card exactly the bytes of the series the list answers as its primary
// (dispatch://INFRA-2918, the architect's condition 1: one derivation), where every other eval
// carries a null card.
func TestTheLayoutRouteIsTheListRoutesAnswerCutDown(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	const trees = 4
	fixture := legiontest.Seed(t, database.Pool, legionseed.Spec{Project: "INFRA", Trees: trees, Unobserved: trees})
	nameLegionDaemon(t, handler, fixture.Project, "http://legion-infra.internal:13370")
	runLegionFactsConsumer(t, database, fixture.Project, len(fixture.PhaseWork))
	now := time.Now().UTC()
	today := measures.Midnight(now)
	logged := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/INFRA/evals/review-time/readings",
		map[string]any{"readings": []any{
			reading("minutes", 10, now.Add(-time.Hour)), reading("minutes", 25, now.Add(-49*time.Hour)),
			reading("minutes", 31, now.Add(-20*24*time.Hour)), reading("minutes", 47, now.Add(-100*24*time.Hour)),
		}}, "layout-readings")
	if logged.Code != http.StatusCreated {
		t.Fatalf("log the readings: status %d, body %s", logged.Code, logged.Body.String())
	}
	refreshEvalDays(t, evals.New(database, deps.Docs, deps.Events, deps.Attributor), database, now)

	first := evalGet[evalListResponse](t, handler, "/api/v1/projects/INFRA/evals?kind=legion&limit=200")
	since := seriesValues(t, findEval(t, first.Items, "INFRA", evals.SlugLegionWorkTime), "hours").DataSince
	if since == nil {
		t.Fatalf("%s holds no day row of INFRA", evals.SlugLegionWorkTime)
	}
	legionFrom, err := time.Parse(time.DateOnly, *since)
	if err != nil {
		t.Fatalf("read the first day %q: %v", *since, err)
	}

	cards := []string{evals.SlugLegionWorkTime, evals.SlugLegionPhaseTime, "review-time"}
	// Legion's history spans a few days: the second window starts the day after its first, so the
	// compare range, that first day alone, holds the days its series state a value of.
	type days struct{ from, compareFrom, compareTo time.Time }
	for name, window := range map[string]days{
		"84 days":                 {today.AddDate(0, 0, -83), today.AddDate(0, 0, -83-84), today.AddDate(0, 0, -83)},
		"from Legion's first day": {legionFrom.AddDate(0, 0, 1), legionFrom, legionFrom.AddDate(0, 0, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			listQuery := url.Values{
				"from": {window.from.Format(time.RFC3339)}, "to": {today.AddDate(0, 0, 1).Format(time.RFC3339)},
				"compare_from": {window.compareFrom.Format(time.RFC3339)}, "compare_to": {window.compareTo.Format(time.RFC3339)},
				"limit": {"200"},
			}
			layoutQuery := maps.Clone(listQuery)
			layoutQuery["card"] = cards

			list := getBody(t, handler, "/api/v1/projects/INFRA/evals?"+listQuery.Encode())
			layout := getBody(t, handler, layoutRouteOf("INFRA", layoutQuery.Encode()))

			var answer evalListResponse
			if err := json.Unmarshal(list, &answer); err != nil {
				t.Fatalf("decode the list: %v", err)
			}
			if !bytes.Equal(layout, jsonOf(t, evalLayoutOf(answer, cards))) {
				t.Errorf("the layout route's body is not the layout of the list route's body:\nroute:  %s\nlayout: %s", layout, jsonOf(t, evalLayoutOf(answer, cards)))
			}
			v2 := getBody(t, handler, strings.Replace(layoutRouteOf("INFRA", layoutQuery.Encode()), "/api/v1/", "/api/v2/", 1))
			if !bytes.Equal(v2, layout) {
				t.Errorf("GET /api/v2 answers a body other than /api/v1's:\nv2: %s\nv1: %s", v2, layout)
			}

			var listed struct {
				Items []struct {
					ID     string            `json:"id"`
					Series []json.RawMessage `json:"series"`
				} `json:"items"`
			}
			var laid struct {
				Items []struct {
					ID         string `json:"id"`
					Definition struct {
						Slug string `json:"slug"`
					} `json:"definition"`
					Series []map[string]json.RawMessage `json:"series"`
					Card   json.RawMessage              `json:"card"`
				} `json:"items"`
			}
			if err := json.Unmarshal(list, &listed); err != nil {
				t.Fatalf("decode the list's items: %v", err)
			}
			if err := json.Unmarshal(layout, &laid); err != nil {
				t.Fatalf("decode the layout's items: %v", err)
			}
			if len(laid.Items) != len(listed.Items) || len(laid.Items) == 0 {
				t.Fatalf("the layout holds %d evals, the list %d", len(laid.Items), len(listed.Items))
			}
			carded, comparing, drawing := 0, 0, 0
			for index, item := range laid.Items {
				source := listed.Items[index]
				if item.ID != source.ID || len(item.Series) != len(source.Series) {
					t.Fatalf("eval %d is %s with %d series, the list's %s with %d", index, item.ID, len(item.Series), source.ID, len(source.Series))
				}
				if slices.Contains(cards, item.Definition.Slug) {
					carded++
					if want := primaryOfList(t, source.ID, source.Series); !bytes.Equal(item.Card, want) {
						t.Errorf("%s: the card is not the list's primary series, byte for byte:\ncard: %s\nlist: %s", item.ID, item.Card, want)
					}
				} else if string(item.Card) != "null" {
					t.Errorf("%s: names no card in the query and carries %s", item.ID, item.Card)
				}
				for at, series := range item.Series {
					var own map[string]json.RawMessage
					if err := json.Unmarshal(source.Series[at], &own); err != nil {
						t.Fatalf("decode the list's series: %v", err)
					}
					for _, key := range []string{"series", "unit", "agg", "listed", "data_since", "via_repository", "window", "compare", "change", "narrowed"} {
						if !bytes.Equal(series[key], own[key]) {
							t.Errorf("%s series %d: %s is %s, the list's %s", item.ID, at, key, series[key], own[key])
						}
					}
					if string(series["compare_stated"]) != "null" && string(series["compare_stated"]) != "[]" {
						comparing++
					}
					if string(series["day_statistics"]) != "[]" {
						drawing++
					}
				}
			}
			if carded != len(cards) {
				t.Errorf("%d evals carry a card, want the %d the query names", carded, len(cards))
			}
			if drawing == 0 {
				t.Errorf("no series of the layout states a statistic of any day of its window, where Legion's history gives some")
			}
			if name != "84 days" && comparing == 0 {
				t.Errorf("no series of the layout states a statistic of its compare range, which holds Legion's first day")
			}
		})
	}
}

// TestTheLayoutStatesWhichStatisticsTheDaysHold: day_statistics is the sorted ids of the
// statistics any day of the window states, a null value among them, and `[]` for none;
// compare_stated is null where compare_days is, and else the sorted ids of the statistics some
// day of the compare range holds a value of, counting only the days at an offset from the compare
// range's first day of at least 0 and under the shorter of the two ranges (the page's
// compareEmptyOf), a repeated day holding its last point, a null value stating nothing, and a
// range that states nothing `[]`.
func TestTheLayoutStatesWhichStatisticsTheDaysHold(t *testing.T) {
	t.Parallel()
	day := func(date string, statistics map[string]*float64) evals.DayPoint {
		return evals.DayPoint{Day: date, Statistics: statistics}
	}
	one, two := 1.0, 2.0
	window := newEvalRange(evals.Range{From: time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)})
	compare := newEvalRange(evals.Range{From: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)})

	for _, row := range []struct {
		name        string
		days        []evals.DayPoint
		want        []string
		compareDays []evals.DayPoint
		window      evalRange
		compare     *evalRange
		wantStated  []string
	}{
		{name: "no day", days: []evals.DayPoint{}, want: []string{}, compareDays: []evals.DayPoint{}, window: window, compare: &compare, wantStated: []string{}},
		{name: "no compare range", days: nil, want: []string{}, compareDays: nil, window: window, compare: nil, wantStated: nil},
		{
			name: "a null value still names its statistic", want: []string{"count", "mean", "median"},
			days: []evals.DayPoint{
				day("2026-11-08", map[string]*float64{"mean": &one, "median": nil}),
				day("2026-11-09", map[string]*float64{"count": &two, "mean": nil}),
			},
			compareDays: []evals.DayPoint{day("2026-11-01", map[string]*float64{"mean": &one, "count": nil})},
			window:      window, compare: &compare, wantStated: []string{"mean"},
		},
		{
			// The compare range is three days long, so the days at offsets 0 to 2 count: the
			// fourth day, 2026-11-04, and the day before the range, 2026-10-31, do not.
			name: "only the days of the shorter range count", want: []string{},
			days: []evals.DayPoint{},
			compareDays: []evals.DayPoint{
				day("2026-10-31", map[string]*float64{"before": &one}),
				day("2026-11-03", map[string]*float64{"inside": &one}),
				day("2026-11-04", map[string]*float64{"after": &one}),
			},
			window: window, compare: &compare, wantStated: []string{"inside"},
		},
		{
			// The window is two days long, shorter than the compare range of three: offset 2 is
			// past it.
			name: "the window can be the shorter range", want: []string{},
			days: []evals.DayPoint{},
			compareDays: []evals.DayPoint{
				day("2026-11-02", map[string]*float64{"second": &one}),
				day("2026-11-03", map[string]*float64{"third": &one}),
			},
			window:     newEvalRange(evals.Range{From: window.From, To: window.From.AddDate(0, 0, 2)}),
			compare:    &compare,
			wantStated: []string{"second"},
		},
		{
			name: "the last point of a day wins", want: []string{},
			days: []evals.DayPoint{},
			compareDays: []evals.DayPoint{
				day("2026-11-02", map[string]*float64{"early": &one}),
				day("2026-11-02", map[string]*float64{"late": &two}),
				day("2026-11-03", map[string]*float64{"kept": &one}),
				day("2026-11-03", map[string]*float64{"kept": nil}),
			},
			window: window, compare: &compare, wantStated: []string{"late"},
		},
		{
			name: "a day that is no date states nothing", want: []string{},
			days:        []evals.DayPoint{},
			compareDays: []evals.DayPoint{day("not a day", map[string]*float64{"mean": &one})},
			window:      window, compare: &compare, wantStated: []string{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := dayStatisticsOf(row.days); !slices.Equal(got, row.want) || got == nil {
				t.Errorf("day_statistics = %#v, want %#v", got, row.want)
			}
			got := compareStatedOf(row.compareDays, row.window, row.compare)
			if !slices.Equal(got, row.wantStated) || (got == nil) != (row.wantStated == nil) {
				t.Errorf("compare_stated = %#v, want %#v", got, row.wantStated)
			}
		})
	}
}

// TestTheLayoutRouteRefusesWhatItDoesNotTake: `card` is at most 10 slugs of at most 512 bytes each,
// and none is empty; a key the evals list takes that narrows (the search and each facet, `session`
// among them) is no key of the layout, nor is any key at all that neither route declares; and a
// key the list reads one value of, the route does too. Each is 400 INVALID_QUERY, at both
// versions, and the bounds themselves are answered.
func TestTheLayoutRouteRefusesWhatItDoesNotTake(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	cards := func(n int, length int) string {
		query := url.Values{}
		for i := range n {
			query.Add("card", strings.Repeat("c", length-2)+string(rune('a'+i/26))+string(rune('a'+i%26)))
		}
		return query.Encode()
	}
	for _, row := range []struct {
		name, query string
		refused     bool
	}{
		{"ten cards", cards(10, 12), false},
		{"eleven cards", cards(11, 12), true},
		{"a card of 512 bytes", cards(1, 512), false},
		{"a card of 513 bytes", cards(1, 513), true},
		{"an empty card", "card=", true},
		{"one empty card among others", "card=a&card=", true},
		{"the search", "q=widget", true},
		{"a facet", "issue=EVL-1", true},
		{"the session facet", "session=s-1", true},
		{"a key no route takes", "unknown=1", true},
		{"a kind that is none", "kind=nope", true},
		{"a kind of the list", "kind=legion", false},
		{"a limit named twice", "limit=5&limit=6", true},
		{"a compare range with no end", "compare_from=2026-01-01T00:00:00Z", true},
		{"a repo", "repo=acme/widgets", false},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(row.name+" "+version, func(t *testing.T) {
				target := "/api/" + version + "/projects/EVL/evals-layout?" + row.query
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				switch {
				case !row.refused && response.Code != http.StatusOK:
					t.Errorf("GET %.120s: status %d, want 200: %s", target, response.Code, response.Body.String())
				case row.refused && response.Code != http.StatusBadRequest:
					t.Errorf("GET %.120s: status %d, want 400: %s", target, response.Code, response.Body.String())
				case row.refused:
					want := apicode.InvalidQuery.V1Name()
					if version == "v2" {
						want = apicode.InvalidQuery.Name()
					}
					if refusal := decodeBody[evalRefusal](t, response); refusal.Code != want {
						t.Errorf("GET %.120s: refused %q, want %s", target, refusal.Code, want)
					}
				}
			})
		}
	}
	t.Run("a project no row holds", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodGet, layoutRouteOf("NOPE", ""), nil, "alice")
		if response.Code != http.StatusNotFound {
			t.Errorf("status %d, want 404: %s", response.Code, response.Body.String())
		}
	})
}

// TestAnEvalsLayoutViewIsReadAsItsRouteReadsIt: a subscribe frame's evals-layout view is refused
// the code the route refuses its query with, names its leader the evals view of the same query
// but for `card` (the key evalsViewKey builds, so the hub finds it), is its own view for each list
// of cards, and is no view of another window or another page's leader; and an evals view
// that names a card is refused, as the evals route refuses it.
func TestAnEvalsLayoutViewIsReadAsItsRouteReadsIt(t *testing.T) {
	t.Parallel()
	window := DeliveryLiveWindow{Preset: new(84)}
	compare := url.Values{"compare_from": {"2026-01-01T00:00:00Z"}, "compare_to": {"2026-02-01T00:00:00Z"}, "kind": {"legion"}, "limit": {"200"}}
	evalsSpec, refusal := parseDeliveryLiveView(evalsLiveView("INFRA", window, compare.Encode()))
	if refusal != nil {
		t.Fatalf("the evals view is refused: %+v", refusal)
	}
	withCards := func(cards ...string) string {
		query := maps.Clone(compare)
		query["card"] = cards
		return query.Encode()
	}
	layout, refusal := parseDeliveryLiveView(evalsLayoutLiveView("INFRA", window, withCards("legion-work-time", "legion-phase-time")))
	if refusal != nil {
		t.Fatalf("the layout view is refused: %+v", refusal)
	}
	if layout.kind != evalsLayoutView || layout.project != "INFRA" || layout.narrowed || layout.freshness || layout.leader != evalsSpec.key {
		t.Errorf("the layout view reads as %+v, want kind %s of INFRA, never narrowed, with no freshness, following %q", layout, evalsLayoutView, evalsSpec.key)
	}
	if layout.key == evalsSpec.key || !strings.HasPrefix(layout.key, evalsLayoutView+"|INFRA|preset:84|") {
		t.Errorf("the layout view is held under %q, want a key of its own under %s", layout.key, evalsLayoutView)
	}
	other, _ := parseDeliveryLiveView(evalsLayoutLiveView("INFRA", window, withCards("legion-work-time")))
	if other.key == layout.key || other.leader != layout.leader {
		t.Errorf("a view of other cards is held under %q following %q, want its own key and the same leader as %q, %q", other.key, other.leader, layout.key, layout.leader)
	}
	none, _ := parseDeliveryLiveView(evalsLayoutLiveView("INFRA", window, compare.Encode()))
	if none.leader != evalsSpec.key {
		t.Errorf("a view that names no card follows %q, want %q", none.leader, evalsSpec.key)
	}
	for name, view := range map[string]DeliveryLiveView{
		"of another window":  evalsLayoutLiveView("INFRA", DeliveryLiveWindow{Preset: new(28)}, compare.Encode()),
		"of another page":    evalsLayoutLiveView("INFRA", window, compare.Encode()+"&offset=50"),
		"of another project": evalsLayoutLiveView("OTHER", window, compare.Encode()),
	} {
		if spec, refusal := parseDeliveryLiveView(view); refusal != nil || spec.leader == evalsSpec.key {
			t.Errorf("the layout view %s follows %q (refused: %+v), want another leader than the evals view's %q", name, spec.leader, refusal, evalsSpec.key)
		}
	}

	for name, view := range map[string]DeliveryLiveView{
		"eleven cards":         evalsLayoutLiveView("INFRA", window, cards11()),
		"a card too long":      evalsLayoutLiveView("INFRA", window, "card="+strings.Repeat("c", 513)),
		"an empty card":        evalsLayoutLiveView("INFRA", window, "card="),
		"a facet":              evalsLayoutLiveView("INFRA", window, "issue=INFRA-1"),
		"the search":           evalsLayoutLiveView("INFRA", window, "q=widget"),
		"the session facet":    evalsLayoutLiveView("INFRA", window, "session=s-1"),
		"an unknown key":       evalsLayoutLiveView("INFRA", window, "unknown=1"),
		"a limit twice":        evalsLayoutLiveView("INFRA", window, "limit=1&limit=2"),
		"an evals view's card": evalsLiveView("INFRA", window, "card=legion-work-time"),
	} {
		if _, refusal := parseDeliveryLiveView(view); refusal == nil || refusal.Code != apicode.InvalidQuery.V1Name() {
			t.Errorf("%s: refused as %+v, want INVALID_QUERY", name, refusal)
		}
	}
	slug, project := "legion-work-time", "INFRA"
	for name, view := range map[string]DeliveryLiveView{
		"a slug":     {Kind: evalsLayoutView, Project: &project, Slug: &slug, Window: &window, Query: new("")},
		"no project": {Kind: evalsLayoutView, Window: &window, Query: new("")},
		"no window":  {Kind: evalsLayoutView, Project: &project, Query: new("")},
	} {
		if _, refusal := parseDeliveryLiveView(view); refusal == nil || refusal.Code != "INVALID_FRAME" {
			t.Errorf("%s: refused as %+v, want INVALID_FRAME", name, refusal)
		}
	}
	if _, refusal := parseDeliveryLiveView(evalsLayoutLiveView("infra", window, "")); refusal == nil || refusal.Code != errProjectNotFound().code.V1Name() {
		t.Errorf("a layout view of no project key is refused as %+v, want %s", refusal, errProjectNotFound().code.V1Name())
	}
}

// cards11 is a query naming eleven cards.
func cards11() string {
	query := url.Values{}
	for _, slug := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"} {
		query.Add("card", slug)
	}
	return query.Encode()
}

// TestOnlyTheLayoutKindFollowsAnotherViews: the one kind that declares how its body is derived
// from a leader's is the layout, which reads as the evals view's follower, and no other kind's
// spec names a leader.
func TestOnlyTheLayoutKindFollowsAnotherViews(t *testing.T) {
	t.Parallel()
	for kind, classes := range deliveryLiveKinds {
		if (classes.derive != nil) != (kind == evalsLayoutView) {
			t.Errorf("%s: derive set = %t, want the layout kind alone to follow another view", kind, classes.derive != nil)
		}
	}
	layout := deliveryLiveKinds[evalsLayoutView]
	if layout.reads != viewReadsEvals || !layout.namesProject() || layout.body.Name() != "evalLayoutResponse" {
		t.Errorf("the layout kind reads %d, names its project %t and answers %s, want an evals view's reads of one project", layout.reads, layout.namesProject(), layout.body)
	}
}
