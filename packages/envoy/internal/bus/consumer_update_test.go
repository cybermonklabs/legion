//go:build testhooks

package bus

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
		t.Fatalf("an update the grant refuses = %v, want ErrPublishDenied from the probe of its subject on a connection of its own", err)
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
	refusedSubject := jsAPI("CONSUMER.CREATE", Stream, refused)
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, refusedSubject)
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	var sends sync.Mutex
	var bodies [][]byte
	relay := testnats.StartPublishRewriteRelayOn(t, uri, refusedSubject, func(body []byte) ([]byte, error) {
		sends.Lock()
		defer sends.Unlock()
		bodies = append(bodies, bytes.Clone(body))
		return body, nil
	})
	client := serverClient(t, relay.URL(), WithEnvironment(testnats.SeedOnly(seed)))
	requireConsumerActions(t, client)
	configOf := func(durable string) nats.ConsumerConfig {
		return nats.ConsumerConfig{Durable: durable, DeliverSubject: "deliver." + durable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: ">"}
	}
	type ownConnection struct {
		bodies [][]byte
		stats  nats.Statistics
	}
	var opened, opens int
	var own []ownConnection
	dialed := func(context.Context) {
		sends.Lock()
		defer sends.Unlock()
		opened = len(bodies)
	}
	openedConn := func(*nats.Conn) {
		sends.Lock()
		defer sends.Unlock()
		opens++
	}
	closing := func(nc *nats.Conn) {
		sends.Lock()
		defer sends.Unlock()
		own = append(own, ownConnection{bodies: slices.Clone(bodies[opened:]), stats: nc.Stats()})
	}
	client.definiteDialIn.Store(&dialed)
	client.definiteOpened.Store(&openedConn)
	client.definiteClose.Store(&closing)

	refusedConfig := configOf(refused)
	create, err := consumerActionBody(Stream, &refusedConfig, "create")
	if err != nil {
		t.Fatalf("encode the create of %s: %v", refused, err)
	}
	reads, ok := client.servedJS().(refusalReads)
	if !ok {
		t.Fatalf("the client's JetStream is a %T, want refusalReads: the retention durable's create would not go through refusalReads.createConsumer", client.servedJS())
	}
	for _, path := range []struct {
		name   string
		create func(context.Context) error
	}{
		{name: "Client.CreateConsumer", create: func(ctx context.Context) error {
			_, err := client.CreateConsumer(ctx, Stream, refusedConfig)
			return err
		}},
		{name: "refusalReads.createConsumer, as ensureRetentionDurable sends it", create: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
			defer cancel()
			_, err := reads.createConsumer(ctx, Stream, refusedConfig)
			return err
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			sends.Lock()
			bodies, own, opens = nil, nil, 0
			sends.Unlock()
			err := path.create(t.Context())
			if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
				t.Fatalf("a create the grant refuses = %v, want ErrPublishDenied from its second send on a connection of its own", err)
			}
			if want := `Permissions Violation for Publish to "` + refusedSubject + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused create = %v, want it to name %q", err, want)
			}
			if _, err := owner.JS().ConsumerInfo(Stream, refused); !errors.Is(err, nats.ErrConsumerNotFound) {
				t.Fatalf("the read of consumer %s after the refused create = %v, want nats.ErrConsumerNotFound", refused, err)
			}
			opens := testwait.Until(t, "each connection of the refused create's own to close", func() ([]ownConnection, bool) {
				sends.Lock()
				defer sends.Unlock()
				return slices.Clone(own), len(own) == opens
			})
			sends.Lock()
			sent := slices.Clone(bodies)
			sends.Unlock()
			if len(opens) != 1 {
				t.Fatalf("the refused create opened %d connections of its own, want 1: it goes again once, alone on a connection of its own", len(opens))
			}
			if got := opens[0]; got.stats.OutMsgs != 1 || len(got.bodies) != 1 {
				t.Fatalf("the refused create's own connection sent %d messages, %d of them to %s, want 1 to %s: the create sent again alone", got.stats.OutMsgs, len(got.bodies), refusedSubject, refusedSubject)
			}
			if got := opens[0]; !bytes.Equal(got.bodies[0], create) || got.stats.OutBytes != uint64(len(create)) {
				t.Fatalf("the send on the refused create's own connection carried %q (%d bytes), want the whole create body %q", got.bodies[0], got.stats.OutBytes, create)
			}
			if len(sent) != 2 || !bytes.Equal(sent[0], create) || !bytes.Equal(sent[1], create) {
				t.Fatalf("the sends of %s carried %q, want the create %q on the client's connection and then on a connection of its own, and no empty probe", refusedSubject, sent, create)
			}
		})
	}
	client.definiteDialIn.Store(nil)
	client.definiteOpened.Store(nil)
	client.definiteClose.Store(nil)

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

func requireConsumerActions(t *testing.T, client *Client) {
	t.Helper()
	if version := client.Connection().ConnectedServerVersion(); !natsServerMinVersion(version, 2, 10, 0) {
		t.Fatalf("the test server reports version %q: this row needs one that reads a consumer request's action (2.10.0 or later)", version)
	}
}

func TestACreateGoesOnceMoreOnlyToAServerThatReadsItsAction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version string
		again   bool
	}{{"2.9.25", false}, {"2.10.0", true}} {
		t.Run(row.version, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartAnnouncing(t, row.version)
			conn := testnats.Connect(t, uri)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			const stream, durable = "ACTION_READ", "created-once"
			if _, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"action-read.>"}}); err != nil {
				t.Fatalf("add the stream %s: %v", stream, err)
			}
			config := nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy}
			data, err := consumerActionBody(stream, &config, "create")
			if err != nil {
				t.Fatalf("encode the create of %s: %v", durable, err)
			}
			create := &nats.Msg{Subject: consumerCreateSubject(conn.ConnectedServerVersion(), stream, &config), Data: data}
			reply, err := DefiniteOn(testnats.Context(t), DialWith(uri), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
				return askDefinitely(ctx, nc, create, nil)
			})
			_, read := js.ConsumerInfo(stream, durable)
			if row.again {
				if err != nil || reply == nil || read != nil {
					t.Fatalf("the create of %s sent again to a server that reports %s = %v, %v, and the read of the consumer %v; want the server's answer and the consumer", durable, row.version, reply, err, read)
				}
				return
			}
			if !errors.Is(err, errNoDefiniteAnswer) || !errors.Is(err, errCreateActionUnread) || reply != nil {
				t.Fatalf("the create of %s sent again to a server that reports %s = %v, %v; want no definite answer, as a server before 2.10 reads no action and a second copy could update the consumer", durable, row.version, reply, err)
			}
			if !errors.Is(read, nats.ErrConsumerNotFound) {
				t.Fatalf("consumer %s after the create that went no second time = %v, want nats.ErrConsumerNotFound", durable, read)
			}
		})
	}
}
