//go:build e2e

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const bootDiagnosticDrainBound = 30 * time.Second

func (r *bootRun) startDiagnostics() {
	file, err := os.OpenFile(filepath.Join(r.dir, "transport-errors.jsonl"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatalf("setup: transport evidence: %v", err)
	}
	r.diagnostics = newBootDiagnostics(file, os.Getenv("BROKER_BOOT_RECOVERY_ARM"), r.scenario)
	r.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), bootDiagnosticDrainBound)
		defer cancel()
		r.diagnostics.cancelOrphanDials()
		connectionsStopped := r.diagnostics.waitConnections(ctx)
		guardStopped := false
		if r.infra != nil && r.infra.guard != nil {
			select {
			case <-r.infra.guard.drained:
				guardStopped = true
			default:
			}
		}
		r.diagnostics.finish(r.diagnosticRootsStopped && guardStopped && connectionsStopped)
		account := r.diagnostics.finalAccount(file.Close())
		r.condition("transport-evidence", account.complete(), account)
	})
}

func (r *bootRun) stopDiagnosticRoots() {
	testwait.Returns(r.t, "every Keep call to return", r.keepRuns.Wait)
	r.mu.Lock()
	keepers := append([]*bootKeeper(nil), r.keepers...)
	r.mu.Unlock()
	for _, keeper := range keepers {
		keeper.end()
	}
	testwait.Returns(r.t, "every role's Run to return", r.roleRuns.Wait)
	r.diagnostics.cancelOrphanDials()
	r.diagnosticRootsStopped = true
}

func legionPlanted35() {
	x := 35
	x = x // planted 35
	_ = x
}
