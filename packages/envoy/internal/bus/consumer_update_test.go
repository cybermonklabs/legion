package bus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// An update of a consumer the stream does not hold is the server's refusal, and creates nothing:
// the request carries action update, where nats.go's legacy UpdateConsumer, which sends no action,
// creates the consumer at the config's start. Dispatch's take-over counts on that to leave a
// durable lost before its update to the next take-over (keepDurable).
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

// An update the connection's grant refuses ends at once with ErrPublishDenied, naming the refusal
// of the consumer's create subject, rather than at the end of the request's own wait: the server
// answers a refused request with nothing. Dispatch's take-over gives up a step the grant refuses
// as soon as it reads ErrPublishDenied (retryHeld), so the durable's consumer lease is released
// then, rather than held while each try waits out its bound.
func TestAnUpdateTheGrantRefusesEndsAtOnceNamingTheRefusal(t *testing.T) {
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

	started := time.Now()
	_, err = client.UpdateExistingConsumer(ctx, stream, config)
	took := time.Since(started)
	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("an update the grant refuses = %v (after %s), want ErrPublishDenied", err, took)
	}
	if want := `Permissions Violation for Publish to "` + jsAPI("CONSUMER.CREATE", stream, durable, filter) + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refused update = %v, want it to name %q", err, want)
	}
	if took > refusalAnswerBound {
		t.Fatalf("the refused update ended after %s, want within %s: the refusal answers the request as it arrives, not at the end of its own %s wait",
			took, refusalAnswerBound, RequestTimeout)
	}
}

// requireConsumerActions fails the test unless client's server reads a consumer request's action,
// which nats-server does from 2.10.0 on: an older one takes an update as a create or an update,
// and one older than 2.9.0 takes a consumer's create on another subject (consumerCreateSubject).
func requireConsumerActions(t *testing.T, client *Client) {
	t.Helper()
	if version := client.Connection().ConnectedServerVersion(); !natsServerMinVersion(version, 2, 10, 0) {
		t.Fatalf("the test server reports version %q: this row needs one that reads a consumer request's action (2.10.0 or later)", version)
	}
}
