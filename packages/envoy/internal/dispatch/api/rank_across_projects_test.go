package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRankAcrossProjects(t *testing.T) {
	t.Parallel()
	run := func(name string, check func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t)
		})
	}
	run("a", testCrossRankConcurrentGap)
	run("b", testCrossRankEqualRun)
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
	run("a move naming one neighbour holds the issue on its other side", testCrossRankLoneNeighbourVersusEqualRun)
	run("a create of another project waits for a renumbering move", func(t *testing.T) {
		testCrossRankRenumberVersusRankWrite(t, "create")
	})
	run("a move of another project to its last place waits for a renumbering move", func(t *testing.T) {
		testCrossRankRenumberVersusRankWrite(t, "append")
	})
	run("a create that would share the rank of an issue made after it began", testCrossRankCreateBeforeALaterIssueOfItsRank)
	run("a create that meets an issue of its rank made after each of its tries began", testCrossRankCreateAfterEveryTry)
	run("a create's issue takes the start of the create's transaction as its created_at", testCrossRankCreatedAtIsTheCreatesStart)
	run("children of one parent with no room after it, made at once", testCrossRankChildrenAtOnce)
	run("a renumbering move waits for the renumber key without a queued request", testCrossRankRenumberWaits)
	run("a move where no rank fits renumbers two ranks of two projects", testCrossRankNoRoom)
	run("a renumbering move kept waiting past its window refuses having changed nothing", testCrossRankRenumberWindow)
	run("a move that gives no other issue a new rank waits past 5 seconds", testCrossRankPlainMovePastWindow)
}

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

func testCrossRankEqualRun(t *testing.T) {
	for _, third := range []bool{false, true} {
		t.Run(strconv.FormatBool(third), func(t *testing.T) {
			r := newCrossRankRig(t, nil)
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

func testCrossRankEarlierProcess(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("rank lock order registered %t", registered), func(t *testing.T) {
			testCrossRankEarlierProcessRegistered(t, registered)
		})
	}
	t.Run("a live process of this rank lock order", testCrossRankProcessOfThisOrder)
}

func testCrossRankProcessOfThisOrder(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	var peer string
	if err := r.db.Pool.QueryRow(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'this-build', '', '{}', $1, now() + interval '1 hour') returning instance::text`, store.OwnerLockProtocol).Scan(&peer); err != nil {
		t.Fatal(err)
	}
	seedExec(t, r.db, "the peer's rank lock order", `insert into server_process_rank_lock_order (instance, rank_lock_order) values ($1::uuid, $2)`,
		peer, processes.RankLockOrder)
	before := r.snapshot()
	r.move(moved, a, b)
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
}

func testCrossRankEarlierProcessRegistered(t *testing.T, registered bool) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	low, high, other := r.issue("TT", "A", 4), r.issue("TT", "G", 5), r.issue("QQ", "y", 6)
	var earlier string
	if err := r.db.Pool.QueryRow(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour') returning instance::text`, store.OwnerLockProtocol).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	if registered {
		seedExec(t, r.db, "the earlier process's rank lock order", `insert into server_process_rank_lock_order (instance, rank_lock_order) values ($1::uuid, $2)`,
			earlier, processes.RankLockOrder-1)
	}
	untouched := r.written()
	keyed := func() *httptest.ResponseRecorder {
		return keyedRequest(t, r.h, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b), "alice", "earlier-release-"+moved)
	}
	refused := keyed()
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "RANK_CONTENDED" || replayed(refused) {
		t.Fatalf("equal move beside an earlier release: %d replayed=%v %s, want 409 RANK_CONTENDED", refused.Code, replayed(refused), refused.Body)
	}
	if now := r.written(); now != untouched {
		t.Fatal("the refused move changed issues or events")
	}
	r.move(other, low, high)
	seedExec(t, r.db, "the earlier process's heartbeat lapses", `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		earlier, (processes.LiveWindow + time.Second).Seconds())
	before := r.snapshot()
	if retried := keyed(); retried.Code != http.StatusOK || replayed(retried) {
		t.Fatalf("the move again under its key once the earlier release stopped: %d replayed=%v %s, want it run again", retried.Code, replayed(retried), retried.Body)
	}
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
		if code, _ := refusalOf(t, self); self.Code != http.StatusBadRequest || code != "RANK_INPUT" {
			t.Fatalf("%s: naming itself: %d %s", version, self.Code, self.Body)
		}
		unseen := rig.send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(hidden, ""))
		missing := rig.send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(missingIssue, ""))
		if code, _ := refusalOf(t, missing); missing.Code != http.StatusBadRequest || code != "RANK_INPUT" || unseen.Body.String() != missing.Body.String() {
			t.Fatalf("%s: another private project's issue %d %s, a missing key %d %s", version, unseen.Code, unseen.Body, missing.Code, missing.Body)
		}
	}
}

func testCrossRankRenumberVersusRankWrite(t *testing.T, write string) {
	reads := 0
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		if s.Request == "renumber" && strings.Contains(s.SQL, "where key <> $1 and rank > $2::text") {
			reads++
			return reads == 2
		}
		return false
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	r.issue("AA", "N", 3)
	moved := r.issue("PP", "z", 4)
	parent, last := r.issue("ZZ", "L", 5), r.issue("ZZ", "z", 6)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	move := r.send(ctx, "renumber", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	testwait.Receive(t, "the renumbering move's last read of the board", trace.arrived)
	method, target, body, status := http.MethodPatch, "/api/v1/issues/"+last, map[string]any{"rank": map[string]string{}}, http.StatusOK
	if write == "create" {
		method, target, body, status = http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "ZZ", "title": "Child of " + parent, "parent": parent, "force": true}, http.StatusCreated
	}
	answer := r.send(ctx, write, method, target, body)
	testwait.Until(t, "the "+write+" to wait behind the renumbering move", func() (bool, bool) {
		select {
		case early := <-answer:
			t.Fatalf("the %s answered %d %s while the renumbering move held its keys", write, early.Code, early.Body)
		default:
		}
		writer, renumber := trace.txBackend(write), trace.txBackend("renumber")
		if writer == 0 || renumber == 0 {
			return false, false
		}
		var behind bool
		if err := r.db.Pool.QueryRow(context.Background(), `select $1::integer = any(pg_blocking_pids($2::integer))`, renumber, writer).Scan(&behind); err != nil {
			t.Fatal(err)
		}
		return behind, behind
	})
	before := r.snapshot()
	trace.Release()
	requireCrossRank(t, "renumber", move, http.StatusOK)
	written := decodeBody[model.Issue](t, requireCrossRank(t, write, answer, status))
	r.between(moved, a, b, false)
	now := crossRankKeys(r.snapshot().cards)
	if stationary, want := crossRankKeys(r.snapshot().cards, moved, written.Key), crossRankKeys(before.cards, moved, written.Key); !slices.Equal(stationary, want) {
		t.Fatalf("the issues neither write moved stand %v, want %v as before them", stationary, want)
	}
	if slices.Index(now, parent) > slices.Index(now, written.Key) {
		t.Fatalf("%s stands before %s, the last issue of its project before it: %v", written.Key, parent, now)
	}
}

func testCrossRankCreateBeforeALaterIssueOfItsRank(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "child" && strings.Contains(s.SQL, "hashtext('dispatch-issue-dependencies'), hashtext($1)")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	const one = "0000000000000000001"
	anchor := r.issue("TEST", one, 1)
	r.issue("TEST", one+"00", 2)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	child := map[string]any{"project": "TEST", "title": "Child of TEST-3", "parent": "TEST-3", "force": true}
	first := r.send(ctx, "child", http.MethodPost, "/api/v1/issues", child)
	testwait.Receive(t, "the child's create, before it reads its parent", trace.arrived)
	made := dispatchRequest(t, r.h, http.MethodPost, "/api/v1/issues", map[string]any{"project": "TEST", "title": "Made after the child's create began", "force": true}, "alice")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the parent: %d %s", made.Code, made.Body)
	}
	if parent := decodeBody[model.Issue](t, made); parent.Key != "TEST-3" {
		t.Fatalf("the parent is %s, want TEST-3", parent.Key)
	}
	if moved := dispatchRequest(t, r.h, http.MethodPatch, "/api/v1/issues/TEST-3", map[string]any{"rank": map[string]string{"after": anchor}}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("move TEST-3 after %s: %d %s", anchor, moved.Code, moved.Body)
	}
	trace.Release()
	created := requireCrossRank(t, "child", first, http.StatusCreated)
	if tries := crossRankTries(trace); tries != 2 {
		t.Fatalf("the child's create ran its rank's check %d times, want 2: the first try met TEST-3 and the server ran it again", tries)
	}
	key := decodeBody[model.Issue](t, created).Key
	if order := crossRankKeys(r.snapshot().cards); slices.Index(order, key) < slices.Index(order, "TEST-3") {
		t.Fatalf("the child %s stands before its parent TEST-3: %v", key, order)
	}
}

func testCrossRankCreateAfterEveryTry(t *testing.T) {
	for _, project := range []string{"TEST", "ZZ"} {
		t.Run(project, func(t *testing.T) { testCrossRankCreateAfterEveryTryIn(t, project) })
	}
}

func testCrossRankCreateAfterEveryTryIn(t *testing.T, project string) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	const one = "0000000000000000001"
	parent := r.issue("TEST", one, 1)
	r.issue("TEST", one+"0", 2)
	later := r.issue(project, "9", 3)
	var failed error
	trace.each = func(s crossRankStatement) {
		if s.Request != "child" || !strings.Contains(s.SQL, "created_at >= now()") || failed != nil {
			return
		}
		_, failed = r.db.Pool.Exec(context.Background(), `update issues set rank = $2, created_at = clock_timestamp() where key = $1`, later, one)
	}
	before := r.snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	child := map[string]any{"project": "TEST", "title": "Child of " + parent, "parent": parent, "force": true}
	if project != "TEST" {
		created := requireCrossRank(t, "child", r.send(ctx, "child", http.MethodPost, "/api/v1/issues", child), http.StatusCreated)
		if tries := crossRankTries(trace); tries != 1 || failed != nil {
			t.Fatalf("the child's create ran its rank's check %d times (%v), want once: %s of another project does not hold it back", tries, failed, later)
		}
		key := decodeBody[model.Issue](t, created).Key
		if order := crossRankKeys(r.snapshot().cards); slices.Index(order, key) < slices.Index(order, parent) || slices.Index(order, key) > slices.Index(order, later) {
			t.Fatalf("the child %s stands outside its parent %s and %s, made after it: %v", key, parent, later, order)
		}
		return
	}
	refused := requireCrossRank(t, "child", r.send(ctx, "child", http.MethodPost, "/api/v1/issues", child), http.StatusConflict)
	if failed != nil {
		t.Fatalf("make %s anew at the rank of %s: %v", later, parent, failed)
	}
	if code, _ := refusalOf(t, refused); code != "RANK_CONTENDED" {
		t.Fatalf("the child's create: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if tries := crossRankTries(trace); tries != createRankAttempts {
		t.Fatalf("the child's create ran its rank's check %d times, want %d", tries, createRankAttempts)
	}
	if got, want := crossRankKeys(r.snapshot().cards, later), crossRankKeys(before.cards, later); !slices.Equal(got, want) {
		t.Fatalf("the refused create changed the board: got %v, want %v", got, want)
	}
}

func testCrossRankCreatedAtIsTheCreatesStart(t *testing.T) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	const one = "0000000000000000001"
	parent := r.issue("TEST", one, 1)
	r.issue("TEST", one+"0", 2)
	var began time.Time
	var failed error
	trace.each = func(s crossRankStatement) {
		if s.Request != "child" || !strings.Contains(s.SQL, "created_at >= now()") || !began.IsZero() || failed != nil {
			return
		}
		failed = r.db.Pool.QueryRow(context.Background(), `select xact_start from pg_stat_activity where pid = $1`, int64(s.PID)).Scan(&began)
	}
	ctx, cancel := crossRankContext(t)
	defer cancel()
	child := map[string]any{"project": "TEST", "title": "Child of " + parent, "parent": parent, "force": true}
	created := requireCrossRank(t, "child", r.send(ctx, "child", http.MethodPost, "/api/v1/issues", child), http.StatusCreated)
	if failed != nil || began.IsZero() {
		t.Fatalf("read the start of the child's create transaction at its made-later check: %v (the check ran: %t)", failed, !began.IsZero())
	}
	key := decodeBody[model.Issue](t, created).Key
	var createdAt time.Time
	if err := r.db.Pool.QueryRow(context.Background(), `select created_at from issues where key = $1`, key).Scan(&createdAt); err != nil {
		t.Fatal(err)
	}
	if !createdAt.Equal(began) {
		t.Fatalf("%s has created_at %s, want %s, the start of the transaction that created it: the made-later check of boardrank.NewIssueRank reads created_at >= now(), so the insert must leave created_at to its default, now()",
			key, createdAt.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano))
	}
}

func testCrossRankChildrenAtOnce(t *testing.T) {
	r := newCrossRankRig(t, nil)
	const one = "0000000000000000001"
	parent := r.issue("TEST", one, 1)
	next := r.issue("TEST", one+"0", 2)
	r.issue("ZZ", one, 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answers := make([]<-chan *httptest.ResponseRecorder, 24)
	for i := range answers {
		answers[i] = r.send(ctx, fmt.Sprintf("child %d", i), http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "TEST", "title": fmt.Sprintf("Child %d of %s", i, parent), "parent": parent, "force": true})
	}
	children := make([]string, len(answers))
	for i, answer := range answers {
		children[i] = decodeBody[model.Issue](t, requireCrossRank(t, fmt.Sprintf("child %d", i), answer, http.StatusCreated)).Key
	}
	order := crossRankKeys(r.snapshot().cards)
	for _, child := range children {
		if at := slices.Index(order, child); at < slices.Index(order, parent) || at > slices.Index(order, next) {
			t.Fatalf("child %s stands outside %s and %s: %v", child, parent, next, order)
		}
	}
	if got := order[slices.Index(order, parent) : slices.Index(order, next)+1]; len(got) != len(children)+3 {
		t.Fatalf("between %s and %s stand %v, want the %d children and the ZZ issue of the parent's rank", parent, next, got, len(children))
	}
}

func testCrossRankRenumberWaits(t *testing.T) {
	for _, release := range []bool{true, false} {
		t.Run(fmt.Sprintf("released %t", release), func(t *testing.T) { testCrossRankRenumberWaitsFor(t, release) })
	}
}

func testCrossRankRenumberWaitsFor(t *testing.T, release bool) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	r.issue("QQ", "a", 4)
	holder, err := r.db.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := boardrank.LockRankWrite(context.Background(), holder); err != nil {
		t.Fatal(err)
	}
	before := r.snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	move := r.send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	testwait.Until(t, "the move to try the renumber key", func() (struct{}, bool) {
		for _, s := range trace.of("move") {
			if strings.Contains(s.SQL, "issue-rank-renumber") && strings.Contains(s.SQL, "pg_try_advisory_xact_lock") {
				return struct{}{}, true
			}
		}
		return struct{}{}, false
	})
	created := requireCrossRank(t, "a create of another project while the move waits", r.send(ctx, "create",
		http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "Made while a move waits", "force": true}), http.StatusCreated)
	made := decodeBody[model.Issue](t, created).Key
	if !release {
		refused := requireCrossRank(t, "move", move, http.StatusConflict)
		if code, _ := refusalOf(t, refused); code != "RANK_CONTENDED" {
			t.Fatalf("a move kept from the renumber key: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
		}
		if got, want := crossRankKeys(r.snapshot().cards, made), crossRankKeys(before.cards); !slices.Equal(got, want) {
			t.Fatalf("the refused move changed the board: got %v, want %v", got, want)
		}
		return
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move", move, http.StatusOK)
	r.between(moved, a, b, true)
}

func testCrossRankNoRoom(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "x1", 1), r.issue("BB", "x10", 2), r.issue("PP", "z", 3)
	above := r.issue("CC", "x100", 4)
	r.issue("DD", "y", 5)
	before := r.snapshot()
	r.move(moved, a, b)
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
	r.events(before, moved)
	for _, card := range r.snapshot().cards {
		if (card.Key == b && card.Rank == "x10") || (card.Key == above && card.Rank == "x100") {
			t.Fatalf("%s kept its rank %s; the move needed the room of both ranks above %s", card.Key, card.Rank, a)
		}
	}
	if moves, issues := r.renumbered(); moves != 1 || issues != 2 {
		t.Fatalf("%s holds %d moves of %d issues, want 1 move that gave 2 issues new ranks", boardRenumberIssues, moves, issues)
	}
}

func testCrossRankRenumberWindow(t *testing.T) {
	for _, row := range []struct {
		name     string
		hold     func(r *crossRankRig, moved string) pgx.Tx
		renumber bool
		release  bool
	}{
		{name: "the owner lock of its issue", hold: crossRankHoldIssueOwner},
		{name: "the owner lock of its project, after it took the renumber key", hold: crossRankHoldProjectOwner, renumber: true},
		{name: "the row of its issue", hold: crossRankHoldIssueRow},
		{name: "the board rank key of its project, waited for alone", hold: crossRankHoldRankKey},
		{name: "the priority members' lock that its commit's deferred triggers take", hold: crossRankHoldPriorityMembers, renumber: true},
		{name: "the owner lock of its project, given up inside the window", hold: crossRankHoldProjectOwner, renumber: true, release: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testCrossRankRenumberWindowFor(t, row.hold, row.renumber, row.release)
		})
	}
}

func testCrossRankRenumberWindowFor(t *testing.T, hold func(*crossRankRig, string) pgx.Tx, renumber, release bool) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	before := r.snapshot()
	holder := hold(r, moved)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	sent := time.Now()
	move := r.send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	pid := r.awaitBehind(holder, "move", move)
	if renumber {
		var held bool
		if err := r.db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where granted and mode = 'ExclusiveLock' and pid = $2 and `+crossRankKeyLock+`)`,
			crossRankRenumberKey(t, r), pid).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Fatal("the move waits behind the held lock without the renumber key; it must hold that key alone while it waits")
		}
	}
	if release {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "move", move, http.StatusOK)
		r.between(moved, a, b, true)
		if moves, issues := r.renumbered(); moves != 1 || issues != 1 {
			t.Fatalf("%s holds %d moves of %d issues, want 1 move, once however long it waited, that gave %s a new rank", boardRenumberIssues, moves, issues, b)
		}
		return
	}
	refused := requireCrossRank(t, "move", move, http.StatusConflict)
	if elapsed := time.Since(sent); elapsed > renumberRetryWindow+crossRankWindowSlack {
		t.Fatalf("the move answered %s after it was sent, past its window of %s", elapsed, renumberRetryWindow)
	}
	if code, _ := refusalOf(t, refused); code != "RANK_CONTENDED" {
		t.Fatalf("a move kept waiting past its window: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if after := r.snapshot(); !slices.Equal(after.cards, before.cards) || after.cursor != before.cursor {
		t.Fatalf("the refused move changed the board or wrote an event: got %v (event %d), want %v (event %d)", after.cards, after.cursor, before.cards, before.cursor)
	}
	if moves, _ := r.renumbered(); moves != 0 {
		t.Fatalf("%s holds %d moves after the only move was refused, want none", boardRenumberIssues, moves)
	}
	testwait.Until(t, "the refused move to give up its locks while the holder keeps its own", func() (struct{}, bool) {
		tx, err := r.db.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		err = boardrank.TryRenumber(context.Background(), tx)
		var contended *boardrank.Contended
		if err != nil && !errors.As(err, &contended) {
			t.Fatal(err)
		}
		return struct{}{}, err == nil
	})
}

const crossRankWindowSlack = 2 * time.Second

func crossRankRenumberKey(t *testing.T, r *crossRankRig) int64 {
	t.Helper()
	var key int64
	if err := r.db.Pool.QueryRow(context.Background(), `select hashtext('issue-rank-renumber')::bigint`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

func crossRankHoldIssueOwner(r *crossRankRig, moved string) pgx.Tx { return r.holdOwners(moved) }

func crossRankHoldProjectOwner(r *crossRankRig, moved string) pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	if err := store.LockOwners(context.Background(), tx, store.ProjectOwner(strings.SplitN(moved, "-", 2)[0])); err != nil {
		r.t.Fatal(err)
	}
	return tx
}

func crossRankHoldRankKey(r *crossRankRig, moved string) pgx.Tx {
	return r.holdRankKey(strings.SplitN(moved, "-", 2)[0])
}

func crossRankHoldPriorityMembers(r *crossRankRig, _ string) pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	if _, err := tx.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('dispatch-priority-members'), 0)`); err != nil {
		r.t.Fatal(err)
	}
	return tx
}

func testCrossRankPlainMovePastWindow(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "A", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	holder := r.holdOwners(moved)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	sent := time.Now()
	move := r.send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	r.awaitBehind(holder, "move", move)
	past := time.NewTimer(time.Until(sent.Add(renumberRetryWindow + time.Second)))
	defer past.Stop()
	select {
	case early := <-move:
		t.Fatalf("a move that gives no other issue a new rank answered %d %s while the holder kept its issue's owner lock", early.Code, early.Body)
	case <-past.C:
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move", move, http.StatusOK)
	r.between(moved, a, b, true)
	if moves, _ := r.renumbered(); moves != 0 {
		t.Fatalf("%s holds %d moves after a move that gave no other issue a new rank, want none", boardRenumberIssues, moves)
	}
}

func crossRankHoldIssueRow(r *crossRankRig, moved string) pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	if _, err := tx.Exec(context.Background(), `select from issues where key = $1 for update`, moved); err != nil {
		r.t.Fatal(err)
	}
	return tx
}

func crossRankTries(trace *crossRankTrace) int {
	tries := 0
	for _, s := range trace.of("child") {
		if strings.Contains(s.SQL, "created_at >= now()") {
			tries++
		}
	}
	return tries
}
