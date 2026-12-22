package daemon

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A boot builds a machine for each live claim of the project and none for an over one that owes no
// relaunch of the boot's, and reads the live claims in one statement (store.LiveClaims). The
// previous daemon left 20 testers queued with their sessions kept, on issues the store records no
// row of, which are never over, and a tester queued on a root that is done, which the store marks
// over (claims.over) and which owes no relaunch, beside the history of 10,000 over claims of other
// issues and trees. The machines are counted once the boot
// serves, which is after its restore: the supervisor the boot hands over (bootSupervisor) has
// restored nothing yet, and the reads it carries are those the boot made up to that hand-over.
func TestABootBuildsMachinesForLiveClaimsOnly(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	var run previousRun
	for i := 1; i <= 20; i++ {
		key := fmt.Sprintf("%s-%d", cfg.Project, i)
		run.claims = append(run.claims, previousClaim(t, cfg, key, key, claim.RoleTester, supervise.StateQueued))
	}
	live := run.claims
	overKey := fmt.Sprintf("%s-21", cfg.Project)
	done := runningRoot(overKey, phase.Done)
	done.Status = record.DoneStatus
	over := previousClaim(t, cfg, overKey, overKey, claim.RoleTester, supervise.StateQueued)
	run.issues = append(run.issues, done)
	run.claims = append(run.claims, over)
	putPreviousRun(t, cfg, run)
	if stored, found, err := openTestStore(t, cfg).ClaimOfProject(context.Background(), over.Project, over.Token); err != nil || !found || !supervise.ClaimOver(&stored) {
		t.Fatalf("UNKNOWN: the claim of the done root %s reads state %s, over %t (found %t, %v), want it queued and over, so the boot cannot show it skips an over claim",
			overKey, stored.State, stored.Over, found, err)
	}
	seedProjectHistory(t, cfg, false)
	trace := &claimsTrace{}
	type bootResult struct {
		supervisor *supervisor
		reads      []tracedStatement
	}
	ready := make(chan bootResult, 1)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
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
	if _, ok := s.Machine(over.Token); ok {
		t.Errorf("boot supervised over claim %s of a done root", over.Token)
	}
	reads := claimsReads(t, boot.reads)
	if n := countReads(reads, "internal/store Store.LiveClaimsTx 1"); n != 1 {
		t.Errorf("boot made %d live-claim reads, want one", n)
	}
}
