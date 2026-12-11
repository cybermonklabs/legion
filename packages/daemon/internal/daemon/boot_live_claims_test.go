package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestABootBuildsMachinesForLiveClaimsOnly(t *testing.T) {
	cfg := testConfig(t)
	var run previousRun
	for i := 1; i <= 20; i++ {
		key := fmt.Sprintf("%s-%d", cfg.Project, i)
		run.claims = append(run.claims, previousClaim(t, cfg, key, key, claim.RoleTester, supervise.StateSuspended))
	}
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
	if got := s.count(); got != len(run.claims) {
		t.Fatalf("boot supervised %d claims, want %d live claims", got, len(run.claims))
	}
	for _, c := range run.claims {
		if _, ok := s.Machine(c.Token); !ok {
			t.Errorf("boot did not supervise live claim %s", c.Token)
		}
	}
	reads := claimsReads(t, boot.reads)
	if n := countReads(reads, "internal/store Store.LiveClaimsTx 1"); n != 1 {
		t.Errorf("boot made %d live-claim reads, want one", n)
	}
	if n := countReads(reads, "internal/store Store.EveryClaimOfProjectTx 1"); n != 0 {
		t.Errorf("boot read all claims %d times, want none", n)
	}
}
