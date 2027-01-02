package api

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (c liveClaim) betweenTurns(t *testing.T) {
	t.Helper()
	if err := machineOf(t, c).Handle(context.Background(), supervise.StreamTurnEnd{Claim: c.token}); err != nil {
		t.Fatalf("end the turn of %s: %v", c.token, err)
	}
	if held := c.claimNow(t); held.Pending != nil || held.State != supervise.StateIdle {
		t.Fatalf("%s once its turn ended holds %+v in %s, want nothing, idle", c.token, held.Pending, held.State)
	}
}
