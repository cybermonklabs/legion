package api

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (c liveClaim) worksRetro(t *testing.T, run uint64) {
	t.Helper()
	machine := c.worksTask(t, supervise.RequestDeliver{Task: retroTaskOf(c.issue), ID: fmt.Sprintf("outbox:retro:%s:%d", c.token, run),
		Generation: issueGeneration(t, c.h, c.issue), RetroRun: supervise.RetroRun(run)})
	if got := machine.Claim().ServingRetro(); got != supervise.RetroRun(run) {
		t.Fatalf("the claim serves retro run %d, want run %d", got, run)
	}
}

func retroTaskOf(key string) string {
	return fmt.Sprintf("Continue %s. Issue: %s. Phase: retro.", key, key)
}
