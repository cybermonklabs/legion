package api

// TestRankAcrossProjects holds the one board order across every project: rank in byte order, then
// created_at, then key in byte order. This file holds its moves between neighbours of any project:
// where each lands, the events it appends, what a writer who may not see a project learns, and the
// rollout refusal. rank_across_projects_rig_test.go holds its rig, rank_across_projects_list_test.go
// the list orders that read the one order, rank_across_projects_lock_test.go the locks a move takes,
// and rank_across_projects_scale_test.go the plan of a page at scale and the key's collation.

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestRankAcrossProjects(t *testing.T) {
	t.Parallel()
	// Each case opens its own database and server. The lock witnesses need no state
	// from a neighboring case, so they do not wait for the scale fixture or for each other.
	run := func(name string, check func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t)
		})
	}
	run("a", testCrossRankConcurrentGap)
	run("b", testCrossRankEqualRun)
	run("c", testCrossRankOwnLock)
	run("d", testCrossRankProjectOrders)
	run("e", testCrossRankEvents)
	run("f", testCrossRankScalePlan)
	run("g", testCrossRankOneNeighbour)
	run("h", testCrossRankRestarts)
	run("i", testCrossRankWaitsForCreate)
	run("j", testCrossRankLists)
	run("k", testCrossRankCollidingKeys)
	run("l", testCrossRankHiddenRun)
	run("m", testCrossRankEarlierProcess)
	run("n", testCrossRankContention)
	run("o", testCrossRankOwnPrivateProject)
	run("p", testCrossRankKeyCollation)
	run("equal run versus a same-project move", testCrossRankEqualVersusOrdinary)
	run("equal run stays visible to incremental reads after a lock wait", testCrossRankUpdatedSince)
	run("equal move with a parent change versus a dependency write", func(t *testing.T) {
		testCrossRankEqualVersusDependencyWrite(t, "parent")
	})
	run("equal move with a priority change versus a dependency write", func(t *testing.T) {
		testCrossRankEqualVersusDependencyWrite(t, "priority")
	})
	run("equal move lock order", testCrossRankEqualMoveLockOrder)
	run("a move naming one neighbour holds the issue on its other side", testCrossRankLoneNeighbourVersusEqualRun)
}

// (a) Two moves at once, of two projects, into the gap between two issues of a third: both are
// held at the first neighbour's owner lock, then let go; each lands between its neighbours.
func testCrossRankConcurrentGap(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b := r.issue("TT", "A", 1), r.issue("TT", "M", 2)
	p, q := r.issue("PP", "z", 3), r.issue("RR", "y", 4)
	before := r.snapshot()
	holder := r.holdOwners(a, b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	moveP := r.send(ctx, "move P", http.MethodPatch, "/api/v1/issues/"+p, crossRankPlace(a, b))
	moveR := r.send(ctx, "move R", http.MethodPatch, "/api/v1/issues/"+q, crossRankPlace(a, b))
	r.awaitBehind(holder, "move P", moveP)
	r.awaitBehind(holder, "move R", moveR)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move P", moveP, http.StatusOK)
	requireCrossRank(t, "move R", moveR, http.StatusOK)
	r.between(p, a, b, false)
	r.between(q, a, b, false)
	r.keepsOthers(before, p, q)
	r.events(before, p, q)
}

// (b) A move between two issues of two projects with equal ranks, and one where a third issue
// of that rank lies after them, keep every other issue's place.
func testCrossRankEqualRun(t *testing.T) {
	for _, third := range []bool{false, true} {
		t.Run(strconv.FormatBool(third), func(t *testing.T) {
			r := newCrossRankRig(t, nil)
			// One creation time: the keys order the two.
			a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 1)
			if third {
				r.issue("CC", "M", 2)
			}
			r.issue("DD", "N", 3)
			moved := r.issue("PP", "z", 4)
			before := r.snapshot()
			r.move(moved, a, b)
			r.between(moved, a, b, true)
			r.keepsOthers(before, moved)
			r.events(before, moved)
		})
	}
}

// (d) Each project's order, read before and after twenty moves across projects, is the same
// apart from the moved issues; the moves take four of each project's six issues, so two stay
// unmoved in each project and their order can show a reversal; and each move keeps every other
// issue's place.
func testCrossRankProjectOrders(t *testing.T) {
	r := newCrossRankRig(t, nil)
	projects := []string{"AA", "BB", "CC", "DD"}
	ranks := []string{"B", "F", "K", "M", "R", "W"}
	var candidates []string
	for i, project := range projects {
		for j, rank := range ranks {
			key := r.issue(project, rank, i*len(ranks)+j)
			if j%3 != 1 {
				candidates = append(candidates, key)
			}
		}
	}
	before := r.snapshot()
	var moved []string
	for n := range 20 {
		issue := candidates[(n*7)%len(candidates)]
		order := crossRankKeys(r.snapshot().cards, issue)
		at := (n * 5) % (len(order) - 1)
		step := r.snapshot()
		r.move(issue, order[at], order[at+1])
		r.between(issue, order[at], order[at+1], true)
		r.keepsOthers(step, issue)
		r.events(step, issue)
		moved = append(moved, issue)
	}
	after := r.snapshot()
	for _, project := range projects {
		of := func(cards []crossRankCard) []string {
			var out []string
			for _, card := range cards {
				if card.Project == project && !slices.Contains(moved, card.Key) {
					out = append(out, card.Key)
				}
			}
			return out
		}
		if got, want := of(after.cards), of(before.cards); !slices.Equal(got, want) {
			t.Fatalf("project %s's order apart from the moved issues: got %v, want %v", project, got, want)
		}
	}
}

// (e) A move between equal neighbours appends one issue.updated, with its new rank, for each
// issue whose rank it changed, beside the moved issue's own, also with a title in the write. A run
// issue two links below a root carries that chain as its ancestors, and the others [] (events).
func testCrossRankEvents(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, c := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("CC", "M", 3)
	top, middle := r.issue("CC", "a", 5), r.issue("CC", "b", 6)
	for _, link := range [][2]string{{middle, top}, {c, middle}} {
		if response := dispatchRequest(t, r.h, http.MethodPatch, "/api/v1/issues/"+link[0], map[string]any{"parent": link[1]}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("put %s under %s: %d %s", link[0], link[1], response.Code, response.Body)
		}
	}
	seedExec(t, r.db, "the run issue's rank after its reparent", `update issues set rank = 'M' where key = $1`, c)
	if chain := r.chain(c); !slices.Equal(chain, []string{middle, top}) {
		t.Fatalf("the fixture's chain above %s: %v, want [%s %s]", c, chain, middle, top)
	}
	moved := r.issue("PP", "z", 4)
	before := r.snapshot()
	response := dispatchRequest(t, r.h, http.MethodPatch, "/api/v1/issues/"+moved,
		map[string]any{"title": "Moved with a new title", "rank": map[string]string{"after": a, "before": b}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move with a title: %d %s", response.Code, response.Body)
	}
	r.between(moved, a, b, true)
	r.events(before, moved)
	for _, key := range []string{b, c} {
		var title string
		if err := r.db.Pool.QueryRow(context.Background(), `select payload->>'title' from events where issue_key = $1 and id > $2`, key, before.cursor).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if title == "Moved with a new title" {
			t.Fatalf("the rewrite of %s carries the moved issue's title", key)
		}
	}
}

// (g) Moves that name one neighbour, whose next issue in the one order is of another project,
// land directly next to the named neighbour: after only, before only, at both ends of the order,
// and next to a neighbour of equal rank.
func testCrossRankOneNeighbour(t *testing.T) {
	for _, row := range []struct {
		name             string
		after, equal, at bool
	}{
		{name: "after", after: true}, {name: "before"},
		{name: "after-equal", after: true, equal: true}, {name: "before-equal", equal: true},
		{name: "after-the-last", after: true, at: true}, {name: "before-the-first", at: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCrossRankRig(t, nil)
			lower, upper := "F", "R"
			if row.equal {
				upper = lower
			}
			first := r.issue("AA", lower, 1)
			second := r.issue("BB", upper, 2)
			moved := r.issue("PP", "z", 3)
			if !row.at {
				r.issue("CC", "A", 0)
				seedExec(t, r.db, "an issue after the pair", `update issues set rank = 'x' where key = $1`, moved)
				r.issue("DD", "w", 5)
			}
			before := r.snapshot()
			switch {
			case row.after && row.at:
				r.move(moved, second, "")
				r.between(moved, second, "", true)
			case row.at:
				r.move(moved, "", first)
				r.between(moved, "", first, true)
			case row.after:
				r.move(moved, first, "")
				r.between(moved, first, second, true)
			default:
				r.move(moved, "", second)
				r.between(moved, first, second, true)
			}
			r.keepsOthers(before, moved)
			r.events(before, moved)
		})
	}
}

// (l) An equal run that holds, after the second visible neighbour, an issue of a project C the
// writer may not see: the move succeeds, C's issue keeps its place with a new rank, its event
// names the writer and the moved issue, and nothing the writer reads names C's issue.
func testCrossRankHiddenRun(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	createTestProject(t, rig.handler, "VISIBLE")
	a := rig.issue(t, brokerTestProject, "Visible after", nil)
	b := rig.issue(t, "VISIBLE", "Visible before", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden run issue", nil)
	moved := rig.issue(t, brokerTestProject, "The writer's issue", nil)
	rig.makePrivate(t)
	r := &crossRankRig{t: t, h: rig.handler, db: rig.database}
	for i, key := range []string{a, b, hidden} {
		seedExec(t, r.db, "visible and hidden equal run", `update issues set rank = 'M', created_at = $2 where key = $1`, key, time.Date(2026, 1, 1, 0, 0, i+1, 0, time.UTC))
	}
	seedExec(t, r.db, "the move's issue outside the run", `update issues set rank = 'z' where key = $1`, moved)
	if denied := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"title": "Forbidden"}); denied.Code < 400 {
		t.Fatalf("the writer writes C: %d %s", denied.Code, denied.Body)
	}
	unseen := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(hidden, ""))
	missing := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(missingIssue, ""))
	if unseen.Code != http.StatusBadRequest || unseen.Body.String() != missing.Body.String() {
		t.Fatalf("a neighbour of C answers %d %s, a missing one %d %s", unseen.Code, unseen.Body, missing.Code, missing.Body)
	}
	before := r.snapshot()
	answer := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	if answer.Code != http.StatusOK {
		t.Fatalf("move through a hidden run: %d %s", answer.Code, answer.Body)
	}
	if strings.Contains(answer.Body.String(), hidden) {
		t.Fatalf("the answer names %s: %s", hidden, answer.Body)
	}
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
	r.events(before, moved)
	// The writer is the actor of the moved issue's own event of this write.
	var writer model.Actor
	if err := r.db.Pool.QueryRow(context.Background(), `select actor from events where id > $1 and type = 'issue.updated' and issue_key = $2`,
		before.cursor, moved).Scan(&writer); err != nil {
		t.Fatalf("read the move's own event: %v", err)
	}
	if writer.Kind != "session" || writer.ID != brokerTestSession {
		t.Fatalf("the move's own event names actor %+v, want the scoped token's session", writer)
	}
	rows, err := r.db.Pool.Query(context.Background(), `select issue_key, actor, payload::text from events where id > $1 and type = 'issue.updated'`, before.cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sawHidden := false
	for rows.Next() {
		var key, raw string
		var actor model.Actor
		if err := rows.Scan(&key, &actor, &raw); err != nil {
			t.Fatal(err)
		}
		if key == hidden {
			sawHidden = true
			if actor.Kind != writer.Kind || actor.ID != writer.ID || !strings.Contains(raw, `"issue": "`+moved+`"`) && !strings.Contains(raw, `"issue":"`+moved+`"`) {
				t.Fatalf("the hidden issue's event names actor %+v and payload %s", actor, raw)
			}
		} else if strings.Contains(raw, hidden) {
			t.Fatalf("the event of %s names %s: %s", key, hidden, raw)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !sawHidden {
		t.Fatal("the hidden issue got no event")
	}
}

// (m) While a live process of a release that records no rank lock order serves, a move between
// equal neighbours answers 409 RANK_CONTENDED and changes nothing, a move between unequal ones
// succeeds, and once that process's heartbeat lapses the equal move succeeds.
func testCrossRankEarlierProcess(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	low, high, other := r.issue("TT", "A", 4), r.issue("TT", "G", 5), r.issue("QQ", "y", 6)
	var earlier string
	if err := r.db.Pool.QueryRow(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour') returning instance::text`, store.OwnerLockProtocol).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	untouched := r.written()
	refused := dispatchRequest(t, r.h, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b), "alice")
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "RANK_CONTENDED" {
		t.Fatalf("equal move beside an earlier release: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if now := r.written(); now != untouched {
		t.Fatal("the refused move changed issues or events")
	}
	r.move(other, low, high)
	seedExec(t, r.db, "the earlier process's heartbeat lapses", `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		earlier, (processes.LiveWindow + time.Second).Seconds())
	before := r.snapshot()
	r.move(moved, a, b)
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
}

func (r *crossRankRig) written() string {
	r.t.Helper()
	var state string
	if err := r.db.Pool.QueryRow(context.Background(), `select jsonb_build_object(
		'issues', (select jsonb_agg(jsonb_build_array(key, rank, last_seq) order by key) from issues),
		'events', (select count(*) from events))::text`).Scan(&state); err != nil {
		r.t.Fatal(err)
	}
	return state
}

// (o) In a private project, a writer whose credential lists that project, which writes the
// project's issues by its list and sees no other private project, moves an issue directly after
// another of it; it is refused naming the issue itself as before; and an issue of another private
// project answers as a key that does not exist. A writer whose credential lists no project, which
// the access rule therefore does not let see the project, is answered its move as a move of an
// issue that does not exist, and it changes nothing: the sight gate holds the issue its path names
// to what the writer sees.
func testCrossRankOwnPrivateProject(t *testing.T) {
	const sealed, listed, unlisted = "SEALED", "a-token-naming-the-private-project", "a-token-naming-no-project"
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	answer := liveNamedToken(rig.caller.jkt)
	answer.Projects = []string{privateTestProject}
	rig.broker.Says(listed, answer)
	answerNone := liveNamedToken(rig.caller.jkt)
	answerNone.Projects = nil
	rig.broker.Says(unlisted, answerNone)
	createTestProject(t, rig.handler, sealed)
	first := rig.issue(t, privateTestProject, "Own neighbour", nil)
	moved := rig.issue(t, privateTestProject, "Own move", nil)
	rig.issue(t, privateTestProject, "Own later issue", nil)
	hidden := rig.issue(t, sealed, "Another private project's issue", nil)
	rig.makePrivate(t)
	seedExec(t, rig.database, "make another project private", `update projects set owner = $2, visibility = 'private' where key = $1`, sealed, brokerTestPerson)
	r := &crossRankRig{t: t, h: rig.handler, db: rig.database}
	for _, version := range []string{"v1", "v2"} {
		seedExec(t, r.db, "the move from the end", `update issues set rank = 'y' where key = $1`, moved)
		untouched := r.written()
		refused := rig.send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(first, ""))
		nobody := rig.send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+missingIssue, crossRankPlace(first, ""))
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" || refused.Body.String() != nobody.Body.String() {
			t.Fatalf("%s: a writer that does not see the project moves its issue: %d %s, and an issue nobody holds %d %s; want one 404 ISSUE_NOT_FOUND",
				version, refused.Code, refused.Body, nobody.Code, nobody.Body)
		}
		if now := r.written(); now != untouched {
			t.Fatalf("%s: the refused move changed issues or events", version)
		}
		before := r.snapshot()
		if response := rig.send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(first, "")); response.Code != http.StatusOK {
			t.Fatalf("%s: move after an issue of its own private project: %d %s", version, response.Code, response.Body)
		}
		r.between(moved, first, "", true)
		r.keepsOthers(before, moved)
		self := rig.send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(moved, ""))
		if code, text := refusalOf(t, self); self.Code != http.StatusBadRequest || code != "RANK_INPUT" || text != "rank neighbor must name another issue" {
			t.Fatalf("%s: naming itself: %d %s", version, self.Code, self.Body)
		}
		unseen := rig.send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(hidden, ""))
		missing := rig.send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(missingIssue, ""))
		if code, text := refusalOf(t, missing); missing.Code != http.StatusBadRequest || code != "RANK_INPUT" || text != "rank neighbor does not exist" || unseen.Body.String() != missing.Body.String() {
			t.Fatalf("%s: another private project's issue %d %s, a missing key %d %s", version, unseen.Code, unseen.Body, missing.Code, missing.Body)
		}
	}
}
