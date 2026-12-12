package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestABootBuildsMachinesForLiveClaimsOnly(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	var run previousRun
	for i := 1; i <= 20; i++ {
		key := fmt.Sprintf("%s-%d", cfg.Project, i)
		run.claims = append(run.claims, previousClaim(t, cfg, key, key, claim.RoleTester, supervise.StateSuspended))
	}
	live := run.claims
	retiredKey := fmt.Sprintf("%s-21", cfg.Project)
	retired := previousClaim(t, cfg, retiredKey, retiredKey, claim.RoleTester, supervise.StateRetired)
	run.issues = append(run.issues, runningRoot(retiredKey, phase.Testing))
	run.claims = append(run.claims, retired)
	putPreviousRun(t, cfg, run)
	seedProjectHistory(t, cfg, false)
	trace := &claimsTrace{}
	type bootResult struct {
		supervisor *supervisor
		reads      []tracedStatement
	}
	ready := make(chan bootResult, 1)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.storeTracer = trace
	o.bootSupervisor = func(s *supervisor) {
		ready <- bootResult{s, trace.since(0)}
	}
	startDaemon(t, cfg, o)
	boot := <-ready
	s := boot.supervisor
	if got := s.count(); got != len(live) {
		t.Fatalf("boot supervised %d claims, want %d live claims", got, len(live))
	}
	for _, c := range live {
		if _, ok := s.Machine(c.Token); !ok {
			t.Errorf("boot did not supervise live claim %s", c.Token)
		}
	}
	if _, ok := s.Machine(retired.Token); ok {
		t.Errorf("boot supervised retired claim %s of an open tree", retired.Token)
	}
	reads := claimsReads(t, boot.reads)
	if n := countReads(reads, "internal/store Store.LiveClaimsTx 1"); n != 1 {
		t.Errorf("boot made %d live-claim reads, want one", n)
	}
	if n := countReads(reads, "internal/store Store.EveryClaimOfProjectTx 1"); n != 0 {
		t.Errorf("boot read all claims %d times, want none", n)
	}
}
