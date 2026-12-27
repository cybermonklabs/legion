package bus

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAResendNATSDeniesStillSaysTheFirstSendMayBeStored(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	subject := contracts.AgentSubject(contracts.NoProject, "ses_resend_denied")
	grant := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>", subject)
	hold := testnats.StartReplyHold(t, grant.URL)
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithReconnectWait(10*time.Millisecond), WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	publish := func() error {
		_, err := client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "resend-denied"}, "resend-denied")
		return err
	}
	held := hold.Hold(subject)
	answered := make(chan error, 1)
	go func() { answered <- publish() }()
	testwait.Receive(t, "the hold to withhold the first send's acknowledgement", held.Withheld())
	grant.Grant(t, "$JS.API.>", "_INBOX.>")
	hold.Drop()
	err = testwait.Receive(t, "the answer of the publish whose resend the server denies", answered)
	if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the publish answered %v, want ErrPublishDenied and ErrUnacknowledged: the stream holds the first send's copy", err)
	}
	if err := publish(); !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("control: a publish denied at its first send answered %v, want ErrPublishDenied and not ErrUnacknowledged", err)
	}
}

func TestADenialNoticedAfterItsSendFailedKeepsOnlyAnEarlierSendsMark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		earlier bool
	}{
		{"after an earlier send that was stored and not acknowledged", true},
		{"control: at the first send", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldClient(t, WithReconnectWait(10*time.Millisecond))
			subject := contracts.AgentSubject(contracts.NoProject, "ses_late_denial_"+strconv.FormatBool(row.earlier))
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
			defer cancel()
			held := hold.Hold(subject)
			answered := make(chan error, 1)
			go func() {
				_, err := client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "late-denial"}, "late-denial")
				answered <- err
			}()
			testwait.Receive(t, "the hold to withhold the first send's acknowledgement", held.Withheld())
			if row.earlier {
				hold.Cut()
				held = hold.Hold(subject)
				hold.Restore()
				testwait.Receive(t, "the hold to withhold the resend's acknowledgement", held.Withheld())
			}
			client.mu.Lock()
			client.deniedPublishes = map[string][]publishViolation{subject: {{violation: nats.ErrPermissionViolation, at: time.Now()}}}
			client.mu.Unlock()
			cancel()
			err := testwait.Receive(t, "the publish to answer once its request ends", answered)
			if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrUnacknowledged) != row.earlier {
				t.Fatalf("the publish answered %v, want ErrPublishDenied, and ErrUnacknowledged: %t", err, row.earlier)
			}
		})
	}
}
