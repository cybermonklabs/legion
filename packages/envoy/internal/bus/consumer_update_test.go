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

func TestACreateOfAConsumerNeverUpdatesItAndTheGrantsRefusalOfItIsDefinite(t *testing.T) {
	t.Parallel()
	const created, refused = "created-once", "create-refused"
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, jsAPI("CONSUMER.CREATE", Stream, refused))
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	client := serverClient(t, uri, WithEnvironment(testnats.SeedOnly(seed)))
	requireConsumerActions(t, client)
	configOf := func(durable string) nats.ConsumerConfig {
		return nats.ConsumerConfig{Durable: durable, DeliverSubject: "deliver." + durable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: ">"}
	}

	_, err = client.CreateConsumer(t.Context(), Stream, configOf(refused))
	if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
		t.Fatalf("a create the grant refuses = %v, want ErrPublishDenied from its second send on a connection of its own", err)
	}
	if want := `Permissions Violation for Publish to "` + jsAPI("CONSUMER.CREATE", Stream, refused) + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refused create = %v, want it to name %q", err, want)
	}
	if _, err := owner.JS().ConsumerInfo(Stream, refused); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the read of consumer %s after the refused create = %v, want nats.ErrConsumerNotFound", refused, err)
	}

	config := configOf(created)
	first, err := client.CreateConsumer(t.Context(), Stream, config)
	if err != nil {
		t.Fatalf("create consumer %s: %v", created, err)
	}
	if again, err := client.CreateConsumer(t.Context(), Stream, config); err != nil || !again.Created.Equal(first.Created) {
		t.Fatalf("a second create of %s with its config = %+v, %v; want the consumer the first made", created, again, err)
	}
	changed := config
	changed.MaxAckPending = first.Config.MaxAckPending / 2
	_, err = client.CreateConsumer(t.Context(), Stream, changed)
	var exists *nats.APIError
	if !errors.As(err, &exists) || exists.ErrorCode != nats.ErrorCode(jetstream.JSErrCodeConsumerExists) {
		t.Fatalf("a create of %s with another config = %v, want the server's refusal %d (consumer already exists)", created, err, jetstream.JSErrCodeConsumerExists)
	}
	if info, err := owner.JS().ConsumerInfo(Stream, created); err != nil || info.Config.MaxAckPending != first.Config.MaxAckPending {
		t.Fatalf("consumer %s after the refused create = %+v, %v; want MaxAckPending %d as the first create made it", created, info, err, first.Config.MaxAckPending)
	}
}

func TestTheGrantsAnswerForAConsumersCreateSubjectChangesNoConsumer(t *testing.T) {
	t.Parallel()
	const kept, absent, refused = "answer-kept", "answer-absent", "answer-refused"
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, jsAPI("CONSUMER.CREATE", Stream, refused))
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	client := serverClient(t, uri, WithEnvironment(testnats.SeedOnly(seed)))
	requireConsumerActions(t, client)
	configOf := func(durable string) nats.ConsumerConfig {
		return nats.ConsumerConfig{Durable: durable, DeliverSubject: "deliver." + durable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: ">"}
	}
	keptConfig := configOf(kept)
	held, err := owner.JS().AddConsumer(Stream, &keptConfig)
	if err != nil {
		t.Fatalf("create consumer %s: %v", kept, err)
	}
	changed := held.Config
	changed.MaxAckPending = held.Config.MaxAckPending / 2

	for _, config := range []nats.ConsumerConfig{changed, configOf(absent)} {
		if err := client.ConsumerWriteRefusal(t.Context(), Stream, config); err != nil {
			t.Fatalf("the grant's answer for consumer %s's create subject = %v, want nil: the grant admits it", config.Durable, err)
		}
	}
	if info, err := owner.JS().ConsumerInfo(Stream, kept); err != nil || info.Config.MaxAckPending != held.Config.MaxAckPending {
		t.Fatalf("consumer %s after the ask = %+v, %v; want MaxAckPending %d as it was", kept, info, err, held.Config.MaxAckPending)
	}
	if _, err := owner.JS().ConsumerInfo(Stream, absent); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the read of consumer %s after the ask = %v, want nats.ErrConsumerNotFound: the ask created it", absent, err)
	}
	if err := client.ConsumerWriteRefusal(t.Context(), Stream, configOf(refused)); !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the grant's answer for consumer %s's create subject = %v, want ErrPublishDenied", refused, err)
	} else if want := `Permissions Violation for Publish to "` + jsAPI("CONSUMER.CREATE", Stream, refused) + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the grant's refusal = %v, want it to name %q", err, want)
	}

	if _, err := client.UpdateExistingConsumer(t.Context(), Stream, changed); err != nil {
		t.Fatalf("control: update consumer %s: %v", kept, err)
	}
	if info, err := owner.JS().ConsumerInfo(Stream, kept); err != nil || info.Config.MaxAckPending != changed.MaxAckPending {
		t.Fatalf("control: consumer %s after its update = %+v, %v; want MaxAckPending %d, or the read cannot see a change", kept, info, err, changed.MaxAckPending)
	}
}

func requireConsumerActions(t *testing.T, client *Client) {
	t.Helper()
	if version := client.Connection().ConnectedServerVersion(); !natsServerMinVersion(version, 2, 10, 0) {
		t.Fatalf("the test server reports version %q: this row needs one that reads a consumer request's action (2.10.0 or later)", version)
	}
}
