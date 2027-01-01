package backlog

import (
	"testing"
	"time"
)

func TestChainUnresolvedCopyRereadChargesOnce(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 6, 5, 3, 1)
	chainSweep(t, p, 4, 1, fullText{1, 0}, fullText{3, 1}, fullText{4, 1})
	w := p.mail.sessions[1]
	p.mail.links(p.clock(), w, fullText{4, 1})
	p.mail.links(p.clock(), w, fullText{4, 1})
	if len(w.aside) != 1 || p.mail.held != 3 {
		t.Fatalf("one unresolved copy read three times retains %d copies with %d charges", len(w.aside), p.mail.held)
	}
	chainFinish(t, p)
}

func TestChainLookupOnlyArrivalsExpire(t *testing.T) {
	t.Parallel()
	p := newFullPlay(t, 0, 2)
	for id := range 200 {
		p.now = time.Duration(id) * time.Second
		p.mail.Ask(p.clock(), id, Request{SID: playSID(id), Listed: []uint64{99}, Misfit: true, Old: 100, Last: 99, Mailbox: "first"}, func(Answer[fullText]) {})
		if len(p.mail.came) > 1 {
			t.Fatalf("lookup-only arrivals retain %d seconds of old arrival times", len(p.mail.came))
		}
	}
}
