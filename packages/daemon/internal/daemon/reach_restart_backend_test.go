package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestConfigChangeCannotRelabelAnIncumbentClaudeTurn(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.worker()
	c.State, c.LastTurnStart = supervise.StateWorking, reachBoot.Add(time.Minute)
	c.ProcessBackend = supervise.ProcessBackend{Backend:runtime.BackendClaude, Generation:c.Generation, Incarnation:c.Locator.Incarnation}
	if err := d.st.PutClaim(context.Background(), c); err != nil { t.Fatal(err) }
	if got := d.claim(c.Token).ProcessBackend; got.Backend != runtime.BackendClaude { t.Fatalf("launch provenance not persisted: %+v", got) }
	s, rt := d.daemon() // outboxSpecs selects Oh My Pi for every new spawn.
	k := d.keeper(s, false)
	for _, at := range []time.Duration{21*time.Minute, 22*time.Minute} { d.sweep(k, at) }
	if n := strings.Count(d.logged.String(), "Claude Code has no in-turn activity heartbeat"); n != 1 { t.Fatalf("keeper guard lines %d: %s", n, d.logged.String()) }
	m, _ := s.supervisor.Machine(c.Token)
	err := m.Handle(context.Background(), supervise.RequestRelaunch{Claim:c.Token, Cause:relaunchedByDaemon, At:reachBoot.Add(23*time.Minute)})
	if !errors.Is(err, supervise.ErrRelaunchGuard) || !strings.Contains(err.Error(), "Claude Code") { t.Fatalf("machine relaunch = %v", err) }
	if calls := append(rt.CallsOf("PrepareRelaunchStop"), rt.CallsOf("ContinueRelaunchStop")...); len(calls) != 0 { t.Fatalf("incumbent turn was stopped: %+v", calls) }
}
