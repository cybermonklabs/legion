//go:build testhooks

package bus

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestAnUpdateOfAConsumerTheStreamDoesNotHoldIsRefusedAndCreatesNothing(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	requireConsumerActions(t, client)
	const durable = "update-of-a-missing-consumer"
	config := nats.ConsumerConfig{
		Durable:        durable,
		DeliverSubject: "deliver." + durable,
		AckPolicy:      nats.AckExplicitPolicy,
		FilterSubject:  DispatchTopicPrefix + ">",
	}

	info, err := client.UpdateExistingConsumer(t.Context(), Stream, config)
	var refusal *nats.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != nats.ErrorCode(jetstream.JSErrCodeConsumerDoesNotExist) {
		t.Fatalf("an update of a consumer the stream does not hold = %+v, %v; want the server's refusal %d (consumer does not exist)",
			info, err, jetstream.JSErrCodeConsumerDoesNotExist)
	}
	if _, err := client.JS().ConsumerInfo(Stream, durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the read of consumer %s after the refused update = %v, want nats.ErrConsumerNotFound: the update created it", durable, err)
	}
}

func TestAnUpdateTheGrantRefusesEndsAtOnceNamingTheRefusal(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const stream, durable, filter = "ENVOY_DENIED_UPDATES", "denied", "denied.updates.>"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := Connect([]string{grant.URL})
	if err != nil {
		t.Fatalf("connect the granted client: %v", err)
	}
	t.Cleanup(client.Close)
	requireConsumerActions(t, client)
	ctx, cancel := context.WithTimeout(t.Context(), RequestTimeout)
	defer cancel()
	config := nats.ConsumerConfig{
		Durable:        durable,
		DeliverSubject: "deliver." + durable,
		AckPolicy:      nats.AckExplicitPolicy,
		FilterSubject:  filter,
	}

	waited := false
	replyWait := func() { waited = true }
	client.replyWaitBegins.Store(&replyWait)
	_, err = client.UpdateExistingConsumer(ctx, stream, config)
	// The bus does not send an update twice, since a second copy could overwrite a newer
	// configuration, so the refusal on the shared connection stays uncertain.
	if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
		t.Fatalf("an update the grant refuses = %v, want ErrPublishUncertain and not ErrPublishDenied", err)
	}
	if want := `Permissions Violation for Publish to "` + jsAPI("CONSUMER.CREATE", stream, durable, filter) + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refused update = %v, want it to name %q", err, want)
	}
	if waited {
		t.Fatalf("the refused update = %v only after it began its wait for a reply: the refusal answers the request as it arrives, not at the end of its own %s wait",
			err, RequestTimeout)
	}
}

func requireConsumerActions(t *testing.T, client *Client) {
	t.Helper()
	if version := client.Connection().ConnectedServerVersion(); !natsServerMinVersion(version, 2, 10, 0) {
		t.Fatalf("the test server reports version %q: this row needs one that reads a consumer request's action (2.10.0 or later)", version)
	}
}
