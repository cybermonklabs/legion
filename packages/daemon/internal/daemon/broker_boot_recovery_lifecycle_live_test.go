//go:build e2e

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// This bounds only cleanup joins, never a measured call or its network deadlines.
const bootDiagnosticDrainBound = 30 * time.Second

func (r *bootRun) startDiagnostics() {
	file, err := os.OpenFile(filepath.Join(r.dir, "transport-errors.jsonl"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatalf("setup: transport evidence: %v", err)
	}
	r.diagnostics = newBootDiagnostics(file, os.Getenv("BROKER_BOOT_RECOVERY_ARM"), r.scenario)
	// Registered first, this runs after root, proxy, process, sidecar and listener cleanup.
	// The proxy's Close joins its handlers, processes join their Wait via p.done, and the
	// listener cleanup joins the forwarder's accept and connection goroutines.
	r.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), bootDiagnosticDrainBound)
		defer cancel()
		dialsStopped := r.diagnostics.waitDials(ctx)
		forwarderStopped := false
		if r.infra != nil && r.infra.forwarder != nil {
			select {
			case <-r.infra.forwarder.drained:
				forwarderStopped = true
			default:
			}
		}
		r.diagnostics.finish(r.diagnosticRootsStopped && forwarderStopped && dialsStopped)
		closeError := file.Close()
		r.diagnostics.mu.Lock()
		if closeError != nil {
			r.diagnostics.integrity.WriteErrors++
		}
		account := r.diagnostics.integrity
		account.ActiveDials = r.diagnostics.activeDials
		r.diagnostics.mu.Unlock()
		r.condition("transport-evidence", account.complete(), account)
	})
}

// Existing timeline/control defers cancel their registrar contexts. This cleanup also covers
// early test exits: it joins all initial Keep calls, then each keeper's stop waits for its last
// write and prevents later timers from starting another. Role Run and offered load are joined
// before Dispatch or any sidecar stops. No quiet interval stands in for producer ownership.
func (r *bootRun) stopDiagnosticRoots() {
	r.stopLoad()
	if r.endRoles != nil {
		r.endRoles()
	}
	r.keepRuns.Wait()
	r.diagnosticKeepRuns.Wait()
	r.mu.Lock()
	keepers := append([]*bootKeeper(nil), r.keepers...)
	r.mu.Unlock()
	for _, keeper := range keepers {
		keeper.end()
	}
	r.roleRuns.Wait()
	r.diagnosticRootsStopped = true
}
