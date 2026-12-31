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
	if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) || !errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the publish answered %v, want ErrPublishUncertain and ErrUnacknowledged: the first send, unanswered across the reconnect, could have drawn the refusal too, and the stream holds its copy", err)
	}
	testwait.Eventually(t, "the client to retire the sends that could still draw a refusal of "+subject, func() bool {
		return client.unresolvedSendsOf(subject) == 0
	})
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

func TestARefusalWhileAnEarlierSendIsUnresolvedIsUncertainAndAloneIsDenied(t *testing.T) {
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
				before, _ := HookCoverage(client)
				hold.Cut()
				held = hold.Hold(subject)
				hold.Restore()
				testwait.Receive(t, "the hold to withhold the resend's acknowledgement", held.Withheld())
				testwait.Eventually(t, "the client to count the reconnect, which clears the denials it holds", func() bool {
					events, _ := HookCoverage(client)
					return events > before
				})
			}
			client.answerRefusal(client.Connection(), fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject))
			if row.earlier {
				cancel()
			}
			err := testwait.Receive(t, "the publish to answer", answered)
			if row.earlier {
				if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) || !errors.Is(err, ErrUnacknowledged) {
					t.Fatalf("the resend answered %v, want ErrPublishUncertain and ErrUnacknowledged, not ErrPublishDenied: the earlier send could have drawn the refusal", err)
				}
				return
			}
			if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("the publish answered %v, want ErrPublishDenied alone: it was the one send that could have drawn the refusal", err)
			}
		})
	}
}
