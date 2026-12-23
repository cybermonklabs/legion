//go:build e2e

package daemon

import (
	"net/http"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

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

func (p *deliveryRankProof) ownPlaceAdmission() {
	board := p.board()
	r := board.project("A", 1)
	t1 := r.file("T1: parent tree", 2, nil)
	c := r.file("C: released child", 2, map[string]any{"parent": t1.Key})
	r.setStatus(c.Key, "backlog")
	r.seedTree(t1, phase.Admitted)
	r.boot()
	holder := r.putHolder("Filling capacity")
	t2 := r.file("T2: middle root", 2, nil)
	r.before(t2.Key, c.Key)
	board.places(t1, t2, c)
	session, secret := r.launch(t1.Key, claim.RoleArchitect)
	grant := sessionGrants(r.t, r.d, session, secret, t1.Key)
	code, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: grant(), Issues: []string{c.Key}}, false)
	if code != http.StatusOK {
		r.t.Fatalf("release %s: %d %s", c.Key, code, body)
	}
	p.note("architect of %s released %s: HTTP %d", t1.Key, c.Key, code)
	r.todo(t2)
	r.line(t2, c)
	r.free(holder, "backlog")
	state := r.takesSlot(t2, []scratchIssue{c})
	if !slices.Contains(state.Admission.Waiting, c.Key) {
		r.t.Fatalf("%s did not stay in the line", c.Key)
	}
	p.note("%s still waits: waiting %v", c.Key, state.Admission.Waiting)
}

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
