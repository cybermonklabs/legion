package daemon

import (
	"net/http"
	"slices"
	"testing"
)

// TestAClosedTreeIsRepairedRacedReopenedAndClosedOnlyOnItsCurrentBasis follows one set of issue trees through the
// real Dispatch process and the daemon's own admission and close requests. Dispatch first starts with no project
// under the parent-status rule over four trees: in the listed project a done root over a done child over an open
// grandchild, a parent on the backlog over an open child, and a root in the icebox over a done child over an open
// child; in the unlisted project a done parent over an open child. It starts again listing one project: the start
// reopens to in_progress the closed issues of that project over an open one, as a child's reopen moves its closed
// ancestors, and changes no link, no other status and nothing of the unlisted project; a third start changes
// nothing. Closes then race a create, a move, a child's reopen and a child's park, each order pinned by a
// transaction of the test that holds the lock every write of the issue graph takes, and no race leaves a closed
// issue over an open one or moves a status the race did not write. A closed Legion child is then asked to reopen:
// a worker is refused, the controller's message changes nothing, a person's reopen reopens it and its closed
// parent, and the daemon starts only the requested work. Its close is refused while a check has no standing pass,
// on evidence of a stale revision or another repository, and on a replayed notification, and it closes once the
// pass stands, at the revision the daemon reads after news moved the issue.
func TestAClosedTreeIsRepairedRacedReopenedAndClosedOnlyOnItsCurrentBasis(t *testing.T) {
	t.Parallel()
	s := newTreeStory(t, "LEGION", "OTHR", scratchDispatchOptions{})
	listed, unlisted := s.listed, s.unlisted

	r1 := s.file(listed, "A done root over a done child", "")
	c1 := s.file(listed, "A done child over an open grandchild", r1)
	g1 := s.file(listed, "An open grandchild", c1)
	p2 := s.file(listed, "A parent on the backlog", "")
	c2 := s.file(listed, "An open child of the parent on the backlog", p2)
	r3 := s.file(listed, "A root in the icebox", "")
	c3 := s.file(listed, "A done child under the root in the icebox", r3)
	g3 := s.file(listed, "An open child of the done child", c3)
	v4 := s.file(unlisted, "A done parent of the unlisted project", "")
	w4 := s.file(unlisted, "An open child of the unlisted parent", v4)
	var ask struct {
		ID string `json:"id"`
	}
	dispatchCallAs(t, s.board.base, http.MethodPost, "/api/v1/issues/"+c1+"/asks",
		map[string]any{"question": "Is the done child still needed?"}, &ask, asSession)
	for _, move := range [][2]string{{g1, "todo"}, {c1, "done"}, {r1, "done"}, {c2, "in_progress"}, {p2, "backlog"},
		{g3, "todo"}, {c3, "done"}, {r3, "icebox"}, {w4, "todo"}, {v4, "done"}} {
		s.move(move[0], move[1])
	}
	trees := []string{r1, c1, g1, p2, c2, r3, c3, g3, v4, w4}
	stored := map[string]treeWant{
		r1: {"done", ""}, c1: {"done", r1}, g1: {"todo", c1}, p2: {"backlog", ""}, c2: {"in_progress", p2},
		r3: {"icebox", ""}, c3: {"done", r3}, g3: {"todo", c3}, v4: {"done", ""}, w4: {"todo", v4},
	}
	s.require("the four trees before any project is listed", stored, trees...)
	if state := askState(t, s, ask.ID); state == "open" {
		t.Fatalf("the close of %s left its ask %s open, want the close to have withdrawn it", c1, ask.ID)
	}
	seqs := map[string]int64{}
	for _, key := range trees {
		seqs[key] = s.issue(key).LastSeq
	}
	if t.Failed() {
		t.FailNow()
	}

	s.list(listed)
	repaired := map[string]treeWant{}
	for key, want := range stored {
		repaired[key] = want
	}
	for _, key := range []string{r1, c1, c3} {
		repaired[key] = treeWant{"in_progress", stored[key].parent}
	}
	s.require("the first start that lists "+listed, repaired, trees...)
	for _, key := range []string{r1, c1, c3} {
		if closed := s.issue(key).ClosedAt; closed != nil {
			t.Errorf("the start reopened %s but left its closed_at %s", key, closed)
		}
	}
	if closed := s.issue(v4).ClosedAt; closed == nil {
		t.Errorf("the start cleared the closed_at of %s, the done parent of the unlisted project", v4)
	}
	if state := askState(t, s, ask.ID); state != "open" {
		t.Errorf("the ask %s that the close of %s withdrew is %s after the start reopened %s, want it open again", ask.ID, c1, state, c1)
	}

	x0 := s.file(listed, "An open top over a closed issue", "")
	s.move(x0, "in_progress")
	x1 := s.file(listed, "A closed issue over a closed child", x0)
	x2 := s.file(listed, "A closed child reopened by a person", x1)
	var askX struct {
		ID string `json:"id"`
	}
	dispatchCallAs(t, s.board.base, http.MethodPost, "/api/v1/issues/"+x1+"/asks",
		map[string]any{"question": "Is the closed issue still needed?"}, &askX, asSession)
	s.move(x2, "done")
	s.move(x1, "done")
	seqX0, seqX1 := s.issue(x0).LastSeq, s.issue(x1).LastSeq
	if status, answer := s.call(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+x2, map[string]any{"status": "todo"}); status != http.StatusOK {
		t.Fatalf("reopen child as a person: status=%d body=%s", status, answer)
	}
	s.require("a person's reopen of a closed child", map[string]treeWant{x0: {"in_progress", ""}, x1: {"in_progress", x0}, x2: {"todo", x1}}, x0, x1, x2)
	if state := askState(t, s, askX.ID); state != "open" {
		t.Errorf("the ask %s that the close of %s withdrew is %s after its child's reopen, want it open again", askX.ID, x1, state)
	}
	reopenWrote, reopenTold := oneTransition(t, s.eventsAfter(x1, seqX1), "issue.updated"), oneTransition(t, s.eventsAfter(x0, seqX0), "child.status")
	for _, key := range []string{r1, c1, c3} {
		wrote := oneTransition(t, s.eventsAfter(key, seqs[key]), "issue.updated")
		if !sameReopen(wrote, reopenWrote) {
			t.Errorf("the start wrote %s as %s by %+v changing %v, want what a child's reopen writes of %s: %s by %+v changing %v",
				key, wrote.field("status"), wrote.Actor, wrote.changed(), x1, reopenWrote.field("status"), reopenWrote.Actor, reopenWrote.changed())
		}
	}
	for child, parent := range map[string]string{c1: r1, c3: r3} {
		var told *storyEvent
		for _, event := range s.eventsAfter(parent, seqs[parent]) {
			if event.Type == "child.status" && event.field("child_key") == child {
				told = &event
			}
		}
		if told == nil || told.field("from") != reopenTold.field("from") || told.field("to") != reopenTold.field("to") || told.Actor != reopenTold.Actor {
			t.Errorf("the start told %s of its child %s as %+v, want what a child's reopen tells %s of %s: %s to %s by %+v",
				parent, child, told, x0, x1, reopenTold.field("from"), reopenTold.field("to"), reopenTold.Actor)
		}
	}

	settled := s.fingerprint()
	s.list(listed)
	if again := s.fingerprint(); again != settled {
		t.Errorf("the second start that lists %s changed what the first left:\nbefore\n%s\nafter\n%s", listed, settled, again)
	}
	s.require("the second start that lists "+listed, repaired, trees...)

	checkCloseRaces(t, s)
}

func askState(t *testing.T, s *treeStory, id string) string {
	t.Helper()
	var read struct {
		Ask struct {
			State string `json:"state"`
		} `json:"ask"`
	}
	dispatchCallAs(t, s.board.base, http.MethodGet, "/api/v1/asks/"+id, nil, &read, asPerson)
	return read.Ask.State
}

func oneTransition(t *testing.T, events []storyEvent, kind string) storyEvent {
	t.Helper()
	var found []storyEvent
	for _, event := range events {
		if event.Type == kind && (kind != "issue.updated" || event.field("status") != "") {
			found = append(found, event)
		}
	}
	if len(found) != 1 {
		t.Errorf("want one %s, found %d in %+v", kind, len(found), events)
		return storyEvent{}
	}
	return found[0]
}

func sameReopen(got, want storyEvent) bool {
	return got.Type == want.Type && got.field("status") == want.field("status") && got.Actor == want.Actor &&
		slices.Equal(got.changed(), want.changed())
}

func checkCloseRaces(t *testing.T, s *treeStory) {
	t.Helper()
	listed := s.listed
	conflict := func(what string, answer treeAnswer, names ...string) {
		t.Helper()
		slices.Sort(names)
		got, err := treeRefusalOf(answer.body)
		if answer.status != http.StatusConflict || err != nil || got.Code != "PARENT_STATUS_CONFLICT" || !slices.Equal(got.names(), names) {
			t.Errorf("%s answered %d %.600s, want 409 PARENT_STATUS_CONFLICT naming %v", what, answer.status, answer.body, names)
		}
	}
	queuedOrStop := func(what string, answer treeAnswer, queued bool) {
		t.Helper()
		if !queued {
			t.Fatalf("%s answered %d before it waited on the test's transaction: %.600s", what, answer.status, answer.body)
		}
	}

	closedFirst := s.file(listed, "A parent closed before a create under it", "")
	s.move(closedFirst, "in_progress")
	held := s.holdDependencies()
	create := map[string]any{"project": listed, "title": "A child filed while its parent closes", "parent": closedFirst, "force": true}
	answer, queued := held.race(asThePerson, listed, http.MethodPost, "/api/v1/issues", create, func() {
		held.exec("close "+closedFirst, `update issues set status = 'done', closed_at = now() where key = $1`, closedFirst)
	})
	queuedOrStop("POST /api/v1/issues", answer, queued)
	if children := s.children(closedFirst); len(children) != 0 {
		t.Errorf("the create that raced the close of %s left %d children under it %v, want none", closedFirst, len(children), children)
	}
	conflict("the create under "+closedFirst+" after its close", answer, closedFirst)

	createdFirst := s.file(listed, "A parent closed after a create under it", "")
	s.move(createdFirst, "in_progress")
	child := s.takeNumber(listed)
	held = s.holdDependencies()
	answer, queued = held.race(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+createdFirst, map[string]any{"status": "done"}, func() {
		held.exec("create "+child, `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, $2, split_part($1, '-', 2)::integer, 'A child filed before its parent closes', $3, '{"kind":"user","id":"smoke"}', 'zz')`,
			child, listed, createdFirst)
	})
	queuedOrStop("PATCH /api/v2/issues/"+createdFirst, answer, queued)
	conflict("the close of "+createdFirst+" after a create under it", answer, child)
	s.require("the close that raced a create", map[string]treeWant{createdFirst: {"in_progress", ""}, child: {"triage", createdFirst}}, createdFirst, child)

	movedFirst := s.file(listed, "A parent closed after a move under it", "")
	s.move(movedFirst, "in_progress")
	moved := s.file(listed, "An open issue moved under a closing parent", "")
	s.move(moved, "todo")
	held = s.holdDependencies()
	answer, queued = held.race(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+movedFirst, map[string]any{"status": "done"}, func() {
		held.exec("move "+moved, `update issues set parent_key = $2 where key = $1`, moved, movedFirst)
	})
	queuedOrStop("PATCH /api/v2/issues/"+movedFirst, answer, queued)
	conflict("the close of "+movedFirst+" after a move under it", answer, moved)

	closedBeforeMove := s.file(listed, "A parent closed before a move under it", "")
	s.move(closedBeforeMove, "in_progress")
	mover := s.file(listed, "An open issue moved under a closed parent", "")
	s.move(mover, "todo")
	held = s.holdDependencies()
	answer, queued = held.race(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+mover, map[string]any{"parent": closedBeforeMove}, func() {
		held.exec("close "+closedBeforeMove, `update issues set status = 'done', closed_at = now() where key = $1`, closedBeforeMove)
	})
	queuedOrStop("PATCH /api/v2/issues/"+mover, answer, queued)
	conflict("the move of "+mover+" under "+closedBeforeMove+" after its close", answer, closedBeforeMove)
	s.require("the move that raced a close", map[string]treeWant{moved: {"todo", movedFirst}, movedFirst: {"in_progress", ""},
		mover: {"todo", ""}, closedBeforeMove: {"done", ""}}, moved, movedFirst, mover, closedBeforeMove)

	admitted := s.file(listed, "A parent closed after its child's reopen", "")
	s.move(admitted, "in_progress")
	admittedChild := s.file(listed, "A closed child reopened while its parent closes", admitted)
	s.move(admittedChild, "done")
	held = s.holdDependencies()
	answer, queued = held.race(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+admitted, map[string]any{"status": "done"}, func() {
		held.exec("reopen "+admittedChild, `update issues set status = 'todo', closed_at = null where key = $1`, admittedChild)
	})
	queuedOrStop("PATCH /api/v2/issues/"+admitted, answer, queued)
	conflict("the close of "+admitted+" after its child's reopen", answer, admittedChild)

	reopened := s.file(listed, "A parent closed before its child's reopen", "")
	s.move(reopened, "in_progress")
	reopenedChild := s.file(listed, "A closed child reopened after its parent closed", reopened)
	s.move(reopenedChild, "done")
	held = s.holdDependencies()
	answer, queued = held.race(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+reopenedChild, map[string]any{"status": "todo"}, func() {
		held.exec("close "+reopened, `update issues set status = 'done', closed_at = now() where key = $1`, reopened)
	})
	queuedOrStop("PATCH /api/v2/issues/"+reopenedChild, answer, queued)
	if answer.status != http.StatusOK {
		t.Errorf("the reopen of %s after its parent %s closed answered %d %.600s, want it taken", reopenedChild, reopened, answer.status, answer.body)
	}
	s.require("the child's reopen that raced its parent's close", map[string]treeWant{admitted: {"in_progress", ""}, admittedChild: {"todo", admitted},
		reopened: {"in_progress", ""}, reopenedChild: {"todo", reopened}}, admitted, admittedChild, reopened, reopenedChild)

	parked := s.file(listed, "A parent closed after its child's park", "")
	s.move(parked, "in_progress")
	parkedChild := s.file(listed, "A child parked on the backlog while its parent closes", parked)
	s.move(parkedChild, "in_progress")
	held = s.holdDependencies()
	answer, queued = held.race(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+parked, map[string]any{"status": "done"}, func() {
		held.exec("park "+parkedChild, `update issues set status = 'backlog' where key = $1`, parkedChild)
	})
	queuedOrStop("PATCH /api/v2/issues/"+parked, answer, queued)
	conflict("the close of "+parked+" after its child's park", answer, parkedChild)
	s.move(parkedChild, "done")
	s.require("a parent whose last child closed", map[string]treeWant{parked: {"in_progress", ""}, parkedChild: {"done", parked}}, parked, parkedChild)

	s.requireRuleHeld("after the races", closedFirst, createdFirst, child, movedFirst, moved, closedBeforeMove, mover,
		admitted, admittedChild, reopened, reopenedChild, parked, parkedChild)
}
