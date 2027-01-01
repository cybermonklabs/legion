//go:build e2e

package daemon

import (
	"net/http"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
)

type rankRoots struct {
	holder, n1, n2 scratchIssue
}

func (r *rankProject) newRoots() rankRoots {
	r.t.Helper()
	holder := r.putHolder("Occupant of the only slot of " + r.cfg.Project)
	n1 := r.file("N1: first priority, place 20", 1, nil)
	n2 := r.file("N2: third priority, place 10", 3, nil)
	r.before(n2.Key, n1.Key)
	r.board.places(n2, n1)
	r.todo(n1, n2)
	return rankRoots{holder, n1, n2}
}

func (p *deliveryRankProof) stillHeld(state api.State, holder scratchIssue) {
	p.t.Helper()
	if got := holders(state); !slices.Equal(got, []string{holder.Key}) {
		p.t.Fatalf("the slot of %s moved before the step freed it: active %v", holder.Key, got)
	}
}

func (p *deliveryRankProof) noSettingReader() {
	board := p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.root, binary: testbuild.EnvoyBinary(p.t, "./cmd/dispatch"), natsURL: p.broker, log: p.dispatchLog,
		env: []string{"DISPATCH_SIGNING_KEY=delivery-rank-proof-signing-key"},
	}))
	a := board.project("A", 1)
	proxy := board.dispatchProxy()
	a.cfg.DispatchURL = proxy.url
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(a)
	a.legionSetting(a.d.base)
	if _, err := board.pool.Exec(p.t.Context(), `update project_rank_orders set rank_order = 'priority_first' where project_key = $1`, a.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	board.note("set %s's row of project_rank_orders to priority_first by SQL, as a project of the release before ranks", a.cfg.Project)
	roots := a.newRoots()
	p.stillHeld(a.line(roots.n2, roots.n1), roots.holder)
	p.cliLineOf(earlier.legion, a, roots.n2, roots.n1)
	a.free(roots.holder, "backlog")
	a.takesSlot(roots.n2, []scratchIssue{roots.n1})
	var decision *rankDecisionWire
	for _, e := range proxy.exchanges() {
		if e.status != http.StatusOK {
			continue
		}
		if d := rankDecodeDecision(p.t, e); d.Project == a.cfg.Project && slices.Equal(d.order(), issueKeys([]scratchIssue{roots.n2, roots.n1})) {
			decision = &d
		}
	}
	if decision == nil {
		p.t.Fatalf("Dispatch answered no decision ordering %s and %s through the daemon's proxy", roots.n2.Key, roots.n1.Key)
	}
	if decision.setting() != string(record.BoardRankAlone) || len(decision.Bands) != 1 || decision.Bands[0].Band != string(record.BandAll) {
		p.t.Fatalf("Dispatch's decision for %s names rank_order %s and bands %+v, want board_rank_alone and the one band all", a.cfg.Project, decision.setting(), decision.Bands)
	}
	p.note("Dispatch's decision for %s read at %s names rank_order %s and one band %q starting %v", a.cfg.Project, decision.ReadAt.Format(time.RFC3339Nano), decision.setting(), decision.Bands[0].Band, decision.Bands[0].Starting)
}
