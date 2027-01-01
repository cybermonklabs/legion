package bus

import (
	"context"
	"errors"
	"fmt"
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

func TestAReplyThatIsNoStreamAnswerLeavesThePublishUnacknowledged(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	subject := contracts.AgentSubject(contracts.NoProject, "ses_foreign_reply")
	relay := testnats.StartUnansweredRelayOn(t, url, subject)
	client, err := ConnectOwningStream([]string{relay.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const elsewhere = "answered.by.no.stream"
	responder := testnats.Connect(t, url)
	if _, err := responder.Subscribe(elsewhere, func(msg *nats.Msg) { _ = msg.Respond([]byte("no stream answer")) }); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	relay.Misdirect(0, 1, elsewhere)
	_, err = client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "foreign-reply"}, "foreign-reply")
	if !errors.Is(err, nats.ErrInvalidJSAck) || !errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a publish answered by a reply that is no stream answer ended with %v, want nats.ErrInvalidJSAck and ErrUnacknowledged", err)
	}
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the client sent the publish %d times, want once: a reply that is no stream answer starts no resend", sent)
	}
}

// TestAHeardRefusalTheRepeatCannotPlaceLeavesAStoredPublishMaybeStored hears a refusal of the
// publish's subject on its connection after its send went out, then ends the publish while its repeat on
// a connection of its own still waits. The refusal can be another send's, and the stream can hold the
// publish, so the publish answers maybe stored (ErrUnacknowledged) and uncertain, never denied.
func TestAHeardRefusalTheRepeatCannotPlaceLeavesAStoredPublishMaybeStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		earlier bool
	}{
		{"after an earlier send that was stored and not acknowledged", true},
		{"at the first send", false},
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
			hearPublishRefusal(client.Connection(), fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject))
			testwait.Quiet(t, "an answer to the publish while its repeat waits", answered, 200*time.Millisecond,
				"the repeat on a connection of its own waits for its acknowledgement, which the hold withholds")
			cancel()
			err := testwait.Receive(t, "the publish to answer once its request ends", answered)
			if !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
				t.Fatalf("the publish answered %v, want ErrUnacknowledged and ErrPublishUncertain, and no ErrPublishDenied", err)
			}
		})
	}
}
