package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAListOfARolesSubjectsWhoseAnswerIsLostIsAskedForAgainAfterASecond(t *testing.T) {
	t.Parallel()
	const role = "list-answer-lost"
	for _, row := range []struct {
		name, filter string
		list         func(context.Context, *Client) error
	}{
		{"keep-time lanes", KeptRoleForSubjects(role), func(ctx context.Context, client *Client) error {
			_, err := client.KeptRoleForLaneSubjects(ctx, role)
			return err
		}},
		{"takeover records", TakeoverSubjectPrefix + role + ".>", func(ctx context.Context, client *Client) error {
			_, err := client.TakeoverRecords(ctx, role)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			relay := testnats.StartUnansweredSubjectInfoRelayOn(t, testnats.URL(t), Stream, row.filter)
			client, err := ConnectOwningStream([]string{relay.URL()}, WithReplicas(1), WithClock(fake))
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			t.Cleanup(client.Close)
			ctx := testwait.Context(t)
			relay.Arm(1)
			ended := make(chan error, 1)
			go func() { ended <- row.list(ctx, client) }()
			testnats.AwaitSent(t, relay, 1, "the list, which the relay drops", ended)
			fake.AwaitArmedAt(t, "the wait before the list is asked for again", fake.Now().Add(leaderReadTry.again))
			fake.Advance(leaderReadTry.again)
			if err := testwait.Receive(t, "the list, asked for again", ended); err != nil {
				t.Fatalf("the list whose first answer was lost: %v", err)
			}
		})
	}
}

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
