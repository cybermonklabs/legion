package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// evalsLayoutLiveView is a subscribe frame's evals-layout view of project over window, with query
// the rest of what the layout route would be sent.
func evalsLayoutLiveView(project string, window DeliveryLiveWindow, query string) DeliveryLiveView {
	return DeliveryLiveView{Kind: evalsLayoutView, Project: &project, Window: &window, Query: &query}
}

// layoutPage is a page of one hub rig holding a project INFRA whose logged eval review-time has
// readings in the window and the compare range, and the two views the Evals tab opens over it: an
// evals view, sub "e", and the layout view that follows it, sub "l", which names review-time as
// its card. Both are subscribed on conn by a test; pause holds the hub at a note.
type layoutPage struct {
	rig                     *hubRig
	pause                   *notePause
	conn                    *fakeLiveConn
	project                 string
	evals, layout           DeliveryLiveView
	evalsQuery, layoutQuery string
}

// newLayoutPage is a layoutPage over project INFRA, whose readings it writes before any view is
// held.
func newLayoutPage(t *testing.T) *layoutPage {
	t.Helper()
	page := &layoutPage{project: "INFRA", conn: newFakeLiveConn()}
	page.rig = newHubRig(t, func(hub *deliveryHub) { page.pause = pauseNotes(hub) })
	createTestProject(t, page.rig.handler, page.project)
	now := page.rig.clock.Now()
	today := measures.Midnight(now)
	written := evalRequest(t, page.rig.handler, http.MethodPost, "/api/v1/projects/INFRA/evals/review-time/readings",
		map[string]any{"readings": []any{
			reading("minutes", 10, now.Add(-time.Hour)), reading("minutes", 25, now.Add(-49*time.Hour)),
			reading("minutes", 31, today.AddDate(0, 0, -40)),
		}}, "layout-page-readings")
	if written.Code != http.StatusCreated {
		t.Fatalf("log the readings: status %d, body %s", written.Code, written.Body.String())
	}
	window := evalsDays(today.AddDate(0, 0, -27), today.AddDate(0, 0, 1))
	page.evalsQuery = url.Values{
		"compare_from": {today.AddDate(0, 0, -55).Format(time.RFC3339)}, "compare_to": {today.AddDate(0, 0, -27).Format(time.RFC3339)},
		"kind": {"experiment"},
	}.Encode()
	page.layoutQuery = page.evalsQuery + "&card=review-time"
	page.evals = evalsLiveView(page.project, window, page.evalsQuery)
	page.layout = evalsLayoutLiveView(page.project, window, page.layoutQuery)
	return page
}

// evalsKey and layoutKey are the keys the hub holds the two views under.
func (p *layoutPage) evalsKey(t *testing.T) string {
	t.Helper()
	spec, refusal := parseDeliveryLiveView(p.evals)
	if refusal != nil {
		t.Fatalf("the evals view is refused: %+v", refusal)
	}
	return spec.key
}

func (p *layoutPage) layoutKey(t *testing.T) string {
	t.Helper()
	spec, refusal := parseDeliveryLiveView(p.layout)
	if refusal != nil {
		t.Fatalf("the layout view is refused: %+v", refusal)
	}
	return spec.key
}

// subscribeBothHeldAtTheLeadersBegin subscribes the evals view, holds its first recompute where it
// begins, which is before its read takes its change position, subscribes the layout view while it
// is held, and lets it go: the two views of one page subscribed together, which the one read
// answers. It answers the pause of that recompute's read, armed at the note that follows its read
// (recompute read) when afterwards is true, so a test can hold the leader between its read and its
// answer; the caller proceeds it.
func (p *layoutPage) subscribeBothHeldAtTheLeadersBegin(t *testing.T, afterwards bool) *pausePoint {
	t.Helper()
	begun := p.pause.at(recomputeBegin(""))
	p.rig.hub.Subscribe(p.conn, subscribeFrame("e", p.evals))
	if note := begun.wait(t, "the begin of the evals view's recompute"); note.view != p.evalsKey(t) {
		t.Fatalf("the first recompute is of %q, want the evals view's %q", note.view, p.evalsKey(t))
	}
	p.rig.hub.Subscribe(p.conn, subscribeFrame("l", p.layout))
	var read *pausePoint
	if afterwards {
		read = p.pause.at(noteIs("recompute read"))
	}
	begun.proceed()
	return read
}

// layoutAtTheRoute fails unless held, a body of the layout view, is what the layout route answers
// for the days it folded and the page's query, as a page that applies the view's frames holds it.
func (p *layoutPage) layoutAtTheRoute(t *testing.T, held json.RawMessage, what string) {
	t.Helper()
	route := getBody(t, p.rig.handler, bodyWindowTarget(t, "/api/v1/projects/"+p.project+"/evals-layout", held, p.layoutQuery))
	if got, want := liveComparable(t, mustEncodeLive(t, evalsLayoutView, held)), liveComparable(t, mustEncodeLive(t, evalsLayoutView, route)); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: the layout view does not hold the route's body:\nheld:  %v\nroute: %v", what, got, want)
	}
}

// evalsAtTheRoute is layoutAtTheRoute of the evals view's body: held, the body a page holds after
// the view's frames, is what the list route answers for the days it folded.
func (p *layoutPage) evalsAtTheRoute(t *testing.T, held json.RawMessage, what string) {
	t.Helper()
	route := getBody(t, p.rig.handler, evalsTarget(t, p.project, held, p.evalsQuery))
	if got, want := liveComparable(t, mustEncodeLive(t, evalsView, held)), liveComparable(t, mustEncodeLive(t, evalsView, route)); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: the evals view does not hold the route's body:\nheld:  %v\nroute: %v", what, got, want)
	}
}

// reads is how many reads of the list the hub has made since mark, one for each recompute that
// began: of the evals view's key, and of the layout's.
func (p *layoutPage) reads(t *testing.T, since int) (evalsReads, layoutReads int) {
	t.Helper()
	evalsKey, layoutKey := p.evalsKey(t), p.layoutKey(t)
	of := func(key string) int {
		return p.rig.count(since, func(note deliveryHubNote) bool { return note.what == "recompute read" && note.view == key })
	}
	return of(evalsKey), of(layoutKey)
}

// writeReading logs one more reading of review-time, which moves the evals view and the layout
// view alike.
func (p *layoutPage) writeReading(t *testing.T, value float64, key string) {
	t.Helper()
	written := evalRequest(t, p.rig.handler, http.MethodPost, "/api/v1/projects/INFRA/evals/review-time/readings",
		map[string]any{"readings": []any{reading("minutes", value, p.rig.clock.Now().Add(-2*time.Hour))}}, key)
	if written.Code != http.StatusCreated {
		t.Fatalf("log a reading: status %d, body %s", written.Code, written.Body.String())
	}
}

// cardOf is the card of the layout body's eval slug, failing where the body lists no such eval.
func cardOf(t *testing.T, body json.RawMessage, slug string) json.RawMessage {
	t.Helper()
	var layout struct {
		Items []struct {
			Definition struct {
				Slug string `json:"slug"`
			} `json:"definition"`
			Card json.RawMessage `json:"card"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &layout); err != nil {
		t.Fatalf("decode the layout: %v", err)
	}
	for _, item := range layout.Items {
		if item.Definition.Slug == slug {
			return item.Card
		}
	}
	t.Fatalf("the layout lists no eval %s", slug)
	return nil
}

// TestAnEvalsViewAndItsLayoutAreAnsweredByOneListRead: an evals view and the layout view that
// follows it, subscribed together on one page, are answered by one read of the list, the layout's
// frame first, and the layout's snapshot is the layout route's body, byte for byte, as the evals
// view's is the list route's. The layout is never read for itself while the evals view is held.
func TestAnEvalsViewAndItsLayoutAreAnsweredByOneListRead(t *testing.T) {
	t.Parallel()
	page := newLayoutPage(t)
	start := page.rig.mark()
	page.subscribeBothHeldAtTheLeadersBegin(t, false)

	layout := page.conn.snapshot(t, "l")
	evalsSnapshot := page.conn.snapshot(t, "e")
	page.rig.requireNothingSent(t, page.conn, "the one read that answered both views")

	if evalsReads, layoutReads := page.reads(t, start); evalsReads != 1 || layoutReads != 0 {
		t.Errorf("the hub read the list %d times for the evals view and %d for the layout, want once for the evals view and none for the layout", evalsReads, layoutReads)
	}
	if begun := page.rig.count(start, func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && strings.HasPrefix(note.view, evalsLayoutView+"|")
	}); begun != 0 {
		t.Errorf("the layout view began %d recomputes of its own, want none while its leader is held", begun)
	}
	requireTheRouteRead(t, page.rig.handler, bodyWindowTarget(t, "/api/v1/projects/INFRA/evals-layout", layout.Body, page.layoutQuery), layout.Body)
	requireTheListRead(t, page.rig.handler, page.project, evalsSnapshot.Body, page.evalsQuery)

	var evalIDs []string
	for id := range evalsSnapshot.Revs.Items["items"] {
		evalIDs = append(evalIDs, id)
	}
	var layoutIDs []string
	for id := range layout.Revs.Items["items"] {
		layoutIDs = append(layoutIDs, id)
	}
	slices.Sort(evalIDs)
	slices.Sort(layoutIDs)
	if len(layoutIDs) == 0 || !slices.Equal(evalIDs, layoutIDs) {
		t.Errorf("the layout holds the evals %v, the evals view %v, want the same ones by id", layoutIDs, evalIDs)
	}
	if card := cardOf(t, layout.Body, "review-time"); string(card) == "null" {
		t.Errorf("the layout carries no card of review-time, which its query names")
	}
}

// TestALayoutViewSubscribedAfterItsLeaderIsAnsweredByTheLeadersNextRead: the evals view is held
// and clean when the layout view joins, so its subscribe marks the evals view, whose one read
// answers the layout and sends the evals view's subscribers nothing, since nothing moved; and a
// reading after it is one read again, answering both views, the layout's delta first, each landing
// on its route's body.
func TestALayoutViewSubscribedAfterItsLeaderIsAnsweredByTheLeadersNextRead(t *testing.T) {
	t.Parallel()
	page := newLayoutPage(t)
	page.rig.hub.Subscribe(page.conn, subscribeFrame("e", page.evals))
	evalsHeld := page.conn.snapshot(t, "e").Body
	page.rig.settle(t)

	start := page.rig.mark()
	page.rig.hub.Subscribe(page.conn, subscribeFrame("l", page.layout))
	layout := page.conn.snapshot(t, "l")
	page.rig.requireNothingSent(t, page.conn, "the evals view's read that answered the layout, which moved nothing")
	if evalsReads, layoutReads := page.reads(t, start); evalsReads != 1 || layoutReads != 0 {
		t.Errorf("the layout's subscribe made %d reads for the evals view and %d for the layout, want one for the evals view", evalsReads, layoutReads)
	}
	page.layoutAtTheRoute(t, layout.Body, "the layout subscribed after its leader")

	start = page.rig.mark()
	page.writeReading(t, 61, "layout-page-second")
	layoutDelta := page.conn.delta(t, "l")
	evalsDelta := page.conn.delta(t, "e")
	page.rig.requireNothingSent(t, page.conn, "the reading's one read")
	if evalsReads, layoutReads := page.reads(t, start); evalsReads != 1 || layoutReads != 0 {
		t.Errorf("the reading made %d reads for the evals view and %d for the layout, want one for the evals view", evalsReads, layoutReads)
	}
	page.layoutAtTheRoute(t, applyLiveDelta(t, evalsLayoutView, layout.Body, layoutDelta), "the reading's delta")
	page.evalsAtTheRoute(t, applyLiveDelta(t, evalsView, evalsHeld, evalsDelta), "the reading's delta")
}

// TestALayoutViewThatJoinsAfterItsLeadersReadTookItsPositionIsAnsweredByTheNext: the layout view
// subscribes while the evals view's first read is held between its read and its answer, so its
// read took no part in that read. The evals view is answered by it; its own subscribe marked the
// evals view again, and the layout is answered by that read, no read of its own.
func TestALayoutViewThatJoinsAfterItsLeadersReadTookItsPositionIsAnsweredByTheNext(t *testing.T) {
	t.Parallel()
	page := newLayoutPage(t)
	start := page.rig.mark()
	read := page.pause.at(noteIs("recompute read"))
	page.rig.hub.Subscribe(page.conn, subscribeFrame("e", page.evals))
	read.wait(t, "the end of the evals view's first read")
	page.rig.hub.Subscribe(page.conn, subscribeFrame("l", page.layout))
	read.proceed()

	evalsSnapshot := page.conn.snapshot(t, "e")
	layout := page.conn.snapshot(t, "l")
	page.rig.requireNothingSent(t, page.conn, "the second read, which moved nothing of the evals view's")
	if evalsReads, layoutReads := page.reads(t, start); evalsReads != 2 || layoutReads != 0 {
		t.Errorf("the hub made %d reads for the evals view and %d for the layout, want two for the evals view (the late subscribe marked it again) and none for the layout", evalsReads, layoutReads)
	}
	requireTheListRead(t, page.rig.handler, page.project, evalsSnapshot.Body, page.evalsQuery)
	page.layoutAtTheRoute(t, layout.Body, "the layout that joined late")
}

// TestALayoutViewWhoseLeaderIsDroppedReadsAlone: the layout view's leader is dropped, and the
// layout is then recomputed on its own: where the leader leaves while its read is held between
// its read and its answer, which took the layout's marks over with its own; and where a reading
// moves both after they were answered, which reads the list for the layout alone. Each is one read
// of the layout's key and none of the evals view's.
func TestALayoutViewWhoseLeaderIsDroppedReadsAlone(t *testing.T) {
	t.Parallel()
	t.Run("while its read is held", func(t *testing.T) {
		page := newLayoutPage(t)
		start := page.rig.mark()
		read := page.subscribeBothHeldAtTheLeadersBegin(t, true)
		read.wait(t, "the end of the evals view's read")
		page.rig.hub.Unsubscribe(page.conn, "e")
		read.proceed()

		layout := page.conn.snapshot(t, "l")
		page.rig.requireNothingSent(t, page.conn, "the layout's read of its own")
		if evalsReads, layoutReads := page.reads(t, start); evalsReads != 1 || layoutReads != 1 {
			t.Errorf("the hub made %d reads for the evals view and %d for the layout, want the evals view's, whose answer the layout never saw, and one of the layout's own", evalsReads, layoutReads)
		}
		page.layoutAtTheRoute(t, layout.Body, "the layout that read alone")
	})
	t.Run("after both were answered", func(t *testing.T) {
		page := newLayoutPage(t)
		page.subscribeBothHeldAtTheLeadersBegin(t, false)
		layoutHeld := page.conn.snapshot(t, "l").Body
		page.conn.snapshot(t, "e")
		page.rig.settle(t)

		page.rig.hub.Unsubscribe(page.conn, "e")
		start := page.rig.mark()
		page.writeReading(t, 61, "layout-page-alone")
		delta := page.conn.delta(t, "l")
		page.rig.requireNothingSent(t, page.conn, "the layout's read of its own")
		if evalsReads, layoutReads := page.reads(t, start); evalsReads != 0 || layoutReads != 1 {
			t.Errorf("the hub made %d reads for the evals view and %d for the layout, want one, the layout's", evalsReads, layoutReads)
		}
		page.layoutAtTheRoute(t, applyLiveDelta(t, evalsLayoutView, layoutHeld, delta), "the layout's delta, read alone")
	})
}

// TestARefusalOfTheEvalsViewIsTheLayoutsToo: a project no row holds refuses the evals view as the
// list route does, and the layout view that follows it is told the same, its frame first; the
// project's creation then answers both from one read.
func TestARefusalOfTheEvalsViewIsTheLayoutsToo(t *testing.T) {
	t.Parallel()
	page := newLayoutPage(t)
	missing := "NEWP"
	page.project = missing
	page.evals.Project, page.layout.Project = &missing, &missing
	start := page.rig.mark()
	page.subscribeBothHeldAtTheLeadersBegin(t, false)

	code := errProjectNotFound().code.V1Name()
	layoutRefusal := page.conn.refusal(t, "l", code)
	evalsRefusal := page.conn.refusal(t, "e", code)
	if layoutRefusal.Message != evalsRefusal.Message || layoutRefusal.Message == "" {
		t.Errorf("the layout is told %q, the evals view %q, want one refusal for both", layoutRefusal.Message, evalsRefusal.Message)
	}
	page.rig.requireNothingSent(t, page.conn, "the refusal of a project no row holds")
	if evalsReads, layoutReads := page.reads(t, start); evalsReads != 1 || layoutReads != 0 {
		t.Errorf("the hub made %d reads for the evals view and %d for the layout, want the evals view's alone", evalsReads, layoutReads)
	}

	createTestProject(t, page.rig.handler, missing)
	layout := page.conn.snapshot(t, "l")
	page.conn.snapshot(t, "e")
	page.layoutAtTheRoute(t, layout.Body, "the layout of the project once it is created")
}
