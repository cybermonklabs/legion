package api

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// TestNoPositionCountsTheEventOfAHiddenParent: the newest event is one that a parent logged of its child. A cursor, the
// one after it and a refusal that names the last position tell its id to a reader of the parent alone, and the parent's
// events bring nobody else's cursor closer to the limit of an after read.
func TestNoPositionCountsTheEventOfAHiddenParent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedIssueWriteRow(t, database, "PRIV-1", "", "in_progress", "A", nil)
	seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	requireTaken(t, "change the child's status", mounted.serve(t, withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/issues/PUB-1",
		map[string]any{"status": "todo"}, "", ""), "bob")), http.StatusOK)
	var own, parents, newest int64
	if err := database.Pool.QueryRow(t.Context(), `
		select max(id) filter (where issue_key = 'PUB-1'), max(id) filter (where issue_key = 'PRIV-1' and type = 'child.status'), max(id) from events
	`).Scan(&own, &parents, &newest); err != nil || own >= parents || parents != newest {
		t.Fatalf("the child's event is %d, its parent's %d and the newest %d, %v; want the parent's last", own, parents, newest, err)
	}

	const answers = "/api/v1/agents/session-of-nobody/answers"
	type answer struct {
		Cursor string `json:"cursor"`
	}
	read := func(reader, path string) (int, string) {
		t.Helper()
		response := mounted.serve(t, withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), reader))
		return response.Code, response.Body.String()
	}
	cursorOf := func(reader, path string) string {
		t.Helper()
		response := mounted.serve(t, withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), reader))
		requireTaken(t, reader+" reads "+path, response, http.StatusOK)
		return decodeBody[answer](t, response).Cursor
	}
	requireAt := func(reader, path string, want int64) {
		t.Helper()
		cursor := cursorOf(reader, path)
		if position, err := sessionanswers.ParseCursor(cursor); err != nil || position.ID != want {
			t.Errorf("%s reads %s and gets the cursor %q (%v), want one at event %d", reader, path, cursor, err, want)
		}
	}
	for reader, last := range map[string]int64{"bob": own, brokerTestPerson: parents} {
		requireAt(reader, answers, last)
		requireAt(reader, answers+"?after=0.0", last)
		code, body := read(reader, fmt.Sprintf("/api/v2/references?to=dispatch://PUB-1&after=%d", newest+1))
		if want := fmt.Sprintf("last source_seq, %d:", last); code != apicode.PositionInvalid.Status() || !strings.Contains(body, want) {
			t.Errorf("%s asks for the references after event %d and gets %d %s, want a refusal that says %q", reader, newest+1, code, body, want)
		}
	}

	before := map[string]string{"bob": cursorOf("bob", answers), brokerTestPerson: cursorOf(brokerTestPerson, answers)}
	seedExec(t, database, "have the parent log more events than an after read walks", `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select issue_key, seq + n, type, actor, payload, notify, now() from events, generate_series(1, 300) n where id = $1`, parents)
	requireAt("bob", answers+"?after="+before["bob"], own)
	if code, body := read(brokerTestPerson, answers+"?after="+before[brokerTestPerson]); code != apicode.AnswersCursorStale.V1Status() {
		t.Errorf("control: a reader of the parent gets %d %s after %s, want a stale cursor", code, body, before[brokerTestPerson])
	}
}
