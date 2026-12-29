package api

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// concealsAHiddenParent is the reads that show the event of a visible child's move or status without the hidden parent
// that logged it (projectChildEventParent).
var concealsAHiddenParent = []string{"GET /api/v1/events/log", "GET /api/v2/events"}

// newInEachAnswer is a time or an id that a read makes anew.
var newInEachAnswer = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T[0-9:.]+Z|\b[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)

// TestNoReadShowsTheEventOfAHiddenParentByThePolicyAlone: the events' policy lets a reader of a child see the child's
// events, which its parent logs, and leaves it to each read to conceal a hidden parent. Here a second policy hides those
// events too. A read whose answer changes with it has trusted the first policy: it conceals the parent and stands in
// concealsAHiddenParent, or it tells a reader of a parent they may not see.
func TestNoReadShowsTheEventOfAHiddenParentByThePolicyAlone(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	var child string
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		child = createdIssue(t, "file SEEN's child of HIDDEN's issue", f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": "Cross-project child", "force": true})).Key
		requireTaken(t, "move the child under HIDDEN's issue",
			f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": f.hidden.issue}), http.StatusOK)
	})
	requireTaken(t, "have a session change the child's status", bearerRequest(t, f.rig.handler, http.MethodPatch, "/api/v1/issues/"+child,
		map[string]any{"status": "in_progress", "actor": map[string]string{"kind": "session", "id": "session-that-moves-a-child"}}), http.StatusOK)
	var logged []string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select array_agg(type order by id) from events where issue_key = $1 and payload->>'child_key' = $2`,
		f.hidden.issue, child).Scan(&logged); err != nil || !slices.Equal(logged, []string{"child.added", "child.status"}) {
		t.Fatalf("HIDDEN's issue logged %v of its child, %v; want a move and a status", logged, err)
	}
	f.empty = seedEmptyProject(t, f.rig)
	awaitBackgroundWrites(t, f.rig.served)

	place := f.seen
	place.issue = child
	answers := func() map[string]string {
		read := map[string]string{}
		for _, route := range f.rig.served.routes() {
			if route.Method != http.MethodGet || strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
				continue
			}
			for _, call := range f.calls(route, place) {
				for _, login := range []string{sightRestricted, sightOutsider} {
					response := f.serve(route, call, login)
					read[fmt.Sprintf("GET %s\n%s as %s", route.Pattern, call.target, login)] = fmt.Sprintf("%d %s", response.Code, response.Body.String())
				}
			}
		}
		return read
	}
	first, again := answers(), answers()
	seedExec(t, f.rig.database, "hide the events that a hidden parent logs of its children", `
		create policy hides_a_hidden_parents_events on public.events as restrictive to dispatch_app using
			(type not in ('child.added', 'child.status', 'child.removed') or exists (select 1 from public.issues parent where parent.key = issue_key))`)
	without := answers()

	compared, changed, unsteady := 0, map[string]bool{}, map[string]bool{}
	for _, call := range slices.Sorted(maps.Keys(first)) {
		pattern, sent, _ := strings.Cut(call, "\n")
		with, later, hiding := first[call], again[call], without[call]
		if with != later {
			with, later, hiding = newInEachAnswer.ReplaceAllString(with, "new"), newInEachAnswer.ReplaceAllString(later, "new"), newInEachAnswer.ReplaceAllString(hiding, "new")
		}
		if with != later {
			unsteady[pattern] = true
			continue
		}
		compared++
		if with == hiding {
			continue
		}
		changed[pattern] = true
		if !slices.Contains(concealsAHiddenParent, pattern) {
			t.Errorf("%s (%s) reads an event that a hidden parent logged: %.700s\nand without that event: %.700s", pattern, sent, with, hiding)
		}
	}
	for _, pattern := range concealsAHiddenParent {
		if !changed[pattern] {
			t.Errorf("%s shows no event of a hidden parent, so it has no place in concealsAHiddenParent", pattern)
		}
	}
	if compared < len(first)/2 {
		t.Errorf("only %d of %d answers are the same when they are read twice, so the test compares too few", compared, len(first))
	}
	t.Logf("compared %d of %d answers; these reads answer otherwise each time: %v", compared, len(first), slices.Sorted(maps.Keys(unsteady)))
}
