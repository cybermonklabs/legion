//go:build e2e

package daemon

import (
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func (p *deliveryRankProof) oneOrderAdmission() {
	board := prepareDaemonTemplateAlongside(p.t, p.board)
	r := board.project("A", 1)
	r.boot()
	holder := r.file("Occupant of the only slot", 2, nil)
	r.todo(holder)
	// Filing leaves the rivals in triage while the holder takes the slot.
	n1 := r.file("N1: first priority, lower place", 1, nil)
	n2 := r.file("N2: third priority, higher place", 3, nil)
	r.before(n2.Key, n1.Key)
	board.places(n2, n1)
	r.newWinner(holder)
	r.todo(n1, n2)
	r.line(n2, n1)
	p.cliLine(r, n2, n1)
	r.free(holder, "backlog")
	r.takesSlot(n2, []scratchIssue{n1})
	p.cliActive(r, n2)
}

func (p *deliveryRankProof) prerequisiteInOtherProject() {
	board := prepareDaemonTemplateAlongside(p.t, p.board)
	pp, q := board.project("P", 1), board.project("Q", 1)
	var boots sync.WaitGroup
	var started [2]bool
	for i, row := range []struct {
		name string
		r    *rankProject
	}{{"boot-P", pp}, {"boot-Q", q}} {
		boots.Go(func() {
			started[i] = p.t.Run(row.name, func(t *testing.T) { row.r.bootFor(t) })
		})
	}
	boots.Wait()
	if !started[0] || !started[1] {
		p.t.FailNow()
	}
	holder := q.file("Q's only slot holder", 2, nil)
	q.todo(holder)
	b2 := q.file("B2: Q's prerequisite of D2", 2, nil)
	x2 := q.file("X2: Q's independent start", 2, nil)
	d2 := pp.file("D2: P's dependent above X2", 2, map[string]any{"blocked_by": []string{b2.Key}})
	board.order(d2, x2, b2)
	q.newWinner(holder)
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

func legionPlanted93() {
	x := 93
	x = x // planted 93
	_ = x
}
