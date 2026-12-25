package workflowcore_test

import (
	"testing"
	"time"
)

func TestAnOpenObligationTellsNoOneWhileADayPasses(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	id, _ := opened(r, report)
	created := r.holding(id).entry.Created
	const told = `select count(*) from outbox where kind in ('notice', 'controller_notice', 'core_outage', 'dispatch_message')`
	before := r.count(told)
	for _, after := range []time.Duration{time.Hour, 24 * time.Hour} {
		r.clock.Set(epoch.Add(after))
		if n, err := r.daemon().Sweep(t.Context()); n != 0 || err != nil {
			t.Errorf("the sweep %s after the open delivered %d points, %v; time alone reaches no obligation", after, n, err)
		}
	}
	if now := r.count(told); now != before {
		t.Errorf("a day after the open the outbox holds %d notices, alerts, outage writes and issue messages, %d before; time alone tells no one", now, before)
	}
	if h := r.holding(id); !h.open || h.entry.Created != created {
		t.Errorf("a day after the open the obligation %+v is open %t, created at %d; want it open as created at %d", id, h.open, h.entry.Created, created)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point'`); n != 0 {
		t.Errorf("the outbox holds %d core points; an obligation asks for no time", n)
	}
}
