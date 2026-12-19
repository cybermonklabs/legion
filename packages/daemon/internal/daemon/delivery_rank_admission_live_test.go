//go:build e2e

package daemon

import (
	"net/http"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The admission steps of this change's checks. Each place a check names is a position in the one
// board order across projects, a smaller number higher; a step sets the order of its issues
// through Dispatch's moves and reads it back (places) before it reads the daemon's line.

// oneOrderAdmission is c-one-order's admission paragraph: A holds new roots N1 (P1, place 20) and
// N2 (P3, place 10) and no free slot. `legion state` shows N2 first, says board rank alone and
// names no priority band in any reason; when one slot frees, N2 takes it, `legion state` lists it
// under admission.active, and Dispatch shows it in_progress.
func (p *deliveryRankProof) oneOrderAdmission() {
	board := p.board()
	r := board.project("A", 1)
	r.boot()
	holder := r.putHolder("Occupant of the only slot")
	n1 := r.file("N1: first priority, lower place", 1, nil)
	n2 := r.file("N2: third priority, higher place", 3, nil)
	r.before(n2.Key, n1.Key)
	board.places(n2, n1)
	r.todo(n1, n2)
	r.line(n2, n1)
	p.cliLine(r, n2, n1)
	r.free(holder, "backlog")
	r.takesSlot(n2, []scratchIssue{n1})
	p.cliActive(r, n2)
}

// returnedNewWork is c-returned's first paragraph: returned R3 (P3, place 90) and new root N1
// (P1, place 10) wait for one free slot, and R3 takes it. R3 returns through its architect's own
// request_backward_move from accepting, so it owes its worker a start and holds no slot.
func (p *deliveryRankProof) returnedNewWork() {
	board := p.board()
	r := board.project("A", 1)
	r3 := r.file("R3: implementation that comes back", 3, nil)
	r.seedTree(r3, phase.Accepting)
	r.boot()
	holder := r.putHolder("Slot owner until the return")
	n1 := r.file("N1: new root placed above it", 1, nil)
	r.before(n1.Key, r3.Key)
	board.places(n1, r3)
	r.todo(n1)
	r.sendBack(r3)
	r.wait("both the returned issue and the new root waiting", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, r3.Key) && slices.Contains(s.Admission.Waiting, n1.Key)
	})
	r.free(holder, "backlog")
	r.returnedWinner(r3, n1)
	p.cliActive(r, r3)
}

// returnedOldestFirst is c-returned's second paragraph: R90 (place 90) returns first and R10
// (place 10) returns after it, and R90 takes the one free slot.
func (p *deliveryRankProof) returnedOldestFirst() {
	board := p.board()
	r := board.project("A", 1)
	r90 := r.file("R90: returns first", 2, nil)
	r10 := r.file("R10: returns second", 2, nil)
	r.before(r10.Key, r90.Key)
	board.places(r10, r90)
	r.seedTree(r90, phase.Accepting)
	r.seedTree(r10, phase.Accepting)
	r.boot()
	holder := r.putHolder("Slot custodian until both return")
	r.sendBack(r90)
	r.sendBack(r10)
	r.free(holder, "backlog")
	r.returnedWinner(r90, r10)
	p.cliActive(r, r90)
}

// ownPlaceAdmission is c-own-place's admission paragraph: root T1 has place 10, its child C, which
// T1's architect sets todo from triage, has place 90 and can start its first phase, and root T2
// has place 50 and has not started. With one free slot, T2 takes it and C waits.
func (p *deliveryRankProof) ownPlaceAdmission() {
	board := p.board()
	r := board.project("A", 1)
	t1 := r.file("T1: parent tree", 2, nil)
	c := r.file("C: released child", 2, map[string]any{"parent": t1.Key})
	r.seedTree(t1, phase.Admitted)
	r.boot()
	holder := r.putHolder("Filling capacity")
	t2 := r.file("T2: middle root", 2, nil)
	r.before(t2.Key, c.Key)
	board.places(t1, t2, c)
	session, _ := r.launch(t1.Key, claim.RoleArchitect)
	// The write `dispatch issue-update --status todo` makes on the architect's session: Dispatch
	// takes the managing architect's todo while the child is still in triage.
	code, body := dispatchAnswerWith(r.t, r.baseURL, http.MethodPatch, "/api/v1/issues/"+c.Key,
		map[string]any{"status": "todo", "actor": map[string]string{"kind": "session", "id": session}}, bearing(scratchAgentToken))
	if code != http.StatusOK {
		r.t.Fatalf("the architect's todo of %s in Dispatch: %d %s", c.Key, code, body)
	}
	p.note("architect of %s set %s todo in Dispatch from triage: HTTP %d", t1.Key, c.Key, code)
	r.todo(t2)
	r.wait("both starts waiting", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, c.Key) && slices.Contains(s.Admission.Waiting, t2.Key)
	})
	// A newly visible waiter follows the last decision's ranked issues until the next
	// decision ranks it. Compare both contenders only once that decision has arrived.
	r.line(t2, c)
	r.free(holder, "backlog")
	state := r.takesSlot(t2, []scratchIssue{c})
	if !slices.Contains(state.Admission.Waiting, c.Key) {
		r.t.Fatalf("%s did not stay in the line", c.Key)
	}
	p.note("%s still waits: waiting %v", c.Key, state.Admission.Waiting)
}

// chain is c-dependencies' chain paragraph: new root D (place 10) is blocked by B (place 90), and
// B by C (place 95); new root X has place 50. With one free slot C takes it while D and B stay
// held; when C is done B takes the next free slot ahead of X; when B is done D takes the next.
func (p *deliveryRankProof) chain() {
	board := p.board()
	r := board.project("A", 1)
	r.boot()
	holder := r.putHolder("Occupant")
	c := r.file("C: last prerequisite", 2, nil)
	b := r.file("B: middle dependency", 2, map[string]any{"blocked_by": []string{c.Key}})
	d := r.file("D: high-ranked dependent", 2, map[string]any{"blocked_by": []string{b.Key}})
	x := r.file("X: independent contender", 2, nil)
	r.before(b.Key, c.Key)
	r.before(d.Key, b.Key)
	r.before(x.Key, b.Key)
	board.places(d, x, b, c)
	r.todo(d, b, c, x)
	r.wait("chain and independent root waiting", func(s api.State) bool {
		return slices.Equal(blockedBy(s, d.Key), []string{b.Key}) && slices.Equal(blockedBy(s, b.Key), []string{c.Key}) && slices.Contains(s.Admission.Waiting, c.Key) && slices.Contains(s.Admission.Waiting, x.Key)
	})
	r.free(holder, "backlog")
	s := r.takesSlot(c, []scratchIssue{x})
	if !slices.Equal(blockedBy(s, b.Key), []string{c.Key}) || !slices.Equal(blockedBy(s, d.Key), []string{b.Key}) {
		p.t.Fatalf("prerequisites did not hold B and D: %v", s.Admission.Blocked)
	}
	r.free(c, "done")
	r.takesSlot(b, []scratchIssue{x})
	r.free(b, "done")
	r.takesSlot(d, []scratchIssue{x})
}

// prerequisiteInOtherProject is c-dependencies' paragraph "Prerequisite in another project": D2 of
// project P (place 15) is blocked by B2 of project Q (place 90), and X2 of Q has place 50. With
// one free slot in Q, B2 takes it ahead of X2.
func (p *deliveryRankProof) prerequisiteInOtherProject() {
	board := p.board()
	pp, q := board.project("P", 1), board.project("Q", 1)
	pp.boot()
	q.boot()
	holder := q.putHolder("Q's only slot holder")
	b2 := q.file("B2: Q's prerequisite of D2", 2, nil)
	x2 := q.file("X2: Q's independent start", 2, nil)
	d2 := pp.file("D2: P's dependent above X2", 2, map[string]any{"blocked_by": []string{b2.Key}})
	board.order(d2, x2, b2)
	pp.todo(d2)
	q.todo(b2, x2)
	pp.wait("D2 held by B2 of Q", func(s api.State) bool { return slices.Equal(blockedBy(s, d2.Key), []string{b2.Key}) })
	q.wait("B2 and X2 waiting in Q", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, b2.Key) && slices.Contains(s.Admission.Waiting, x2.Key)
	})
	q.free(holder, "backlog")
	state := q.takesSlot(b2, []scratchIssue{x2})
	if !slices.Contains(state.Admission.Waiting, x2.Key) {
		p.t.Fatalf("%s did not stay in Q's line: waiting %v", x2.Key, state.Admission.Waiting)
	}
}

// p0 is a start prerequisite of a P0 issue: B inherits P0 issue Q's place, which puts it first in
// the line, yet waits for a slot of the cap, since the P0 exception is each issue's own resolved
// priority; Q2, P0 of its own, starts outside the cap.
func (p *deliveryRankProof) p0() {
	board := p.board()
	r := board.project("A", 1)
	r.boot()
	holder := r.putHolder("Ordinary slot owner")
	b := r.file("B: prerequisite of a P0 issue", 2, nil)
	q := r.file("Q: P0 issue blocked by B", 0, map[string]any{"blocked_by": []string{b.Key}})
	q2 := r.file("Q2: unblocked P0 issue", 0, nil)
	r.before(q.Key, b.Key)
	r.before(q2.Key, b.Key)
	board.places(q, q2, b)
	r.todo(q, b, q2)
	r.newWinner(q2, holder.Key)
	s := r.line(q, b)
	if line := s.Issues[b.Key].WaitingLine; line == nil || line.Priority != nil || s.Issues[b.Key].Slot != nil ||
		!slices.Equal(holders(s), slices.Sorted(slices.Values([]string{holder.Key, q2.Key}))) {
		p.t.Fatalf("%s took a slot outside the cap or stands in a priority band: slot %+v, waiting line %+v, active %v", b.Key, s.Issues[b.Key].Slot, line, s.Admission.Active)
	}
	p.note("%s waits with no slot: %q", b.Key, s.Issues[b.Key].WaitingLine.Reason)
	r.free(holder, "backlog")
	r.newWinner(b, q2.Key)
}
