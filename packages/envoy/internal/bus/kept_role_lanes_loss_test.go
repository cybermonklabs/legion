package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKeepTimeLanesReadUnderTheGuardWhileTheConnectionIsDownAnswersAtOnce(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	const role = "keep-time-lanes-down"
	hold.Cut()
	t.Cleanup(hold.Restore)
	testwait.Until(t, "the client to read its connection down once the hold was cut (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})

	own, cancel := context.WithTimeout(WithLockHeld(context.Background()), ownWait(t))
	defer cancel()
	_, err := client.KeptRoleForLaneSubjects(own, role)
	fired := own.Err() != nil
	var lost *connectionLost
	if !errors.As(err, &lost) || !lost.unsent || lost.cause != nil || fired || client.Connected() {
		t.Fatalf("the read of role %s's keep-time lanes under the guard while the connection was down answered %v (its own deadline fired: %t, connected: %t), want ErrRequestLostWithConnection at once, unsent, while that deadline ran and the connection was down",
			role, err, fired, client.Connected())
	}

	hold.Restore()
	ctx := testwait.Context(t)
	if !Reconnected(ctx, err) {
		t.Fatal("Reconnected did not report the connection back once the hold was restored")
	}
	if _, err := client.KeptRoleForLaneSubjects(WithLockHeld(ctx), role); err != nil {
		t.Fatalf("the read of role %s's keep-time lanes under the guard once the connection was back answered %v, want the lanes", role, err)
	}
}
