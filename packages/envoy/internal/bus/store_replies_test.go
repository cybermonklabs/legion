package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReaderIsRefusedAtAnAddressThatDoesNotNameItsStreamsAccount(t *testing.T) {
	t.Parallel()
	const client, durable = "reader-address-client", "reader-address"
	const own, other = testInboxPrefix + ".own", testInboxPrefix + ".other"
	_, uri := testnats.Start(t)
	maker := bustest.HeldClient(t, uri)
	for _, bucket := range []string{"reader_own", "reader_other", "reader_unknown"} {
		bustest.OpenTestBucket(t, maker, nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		if _, err := maker.JS().AddConsumer("KV_"+bucket, &nats.ConsumerConfig{Durable: durable, DeliverSubject: nats.NewInbox(), AckPolicy: nats.AckExplicitPolicy}); err != nil {
			t.Fatalf("make the consumer that a reader moves: %v", err)
		}
	}
	unknown := errors.New("the rule holds no such stream")
	prefixes := map[string]string{"KV_reader_own": own, "KV_reader_other": other}
	named := bus.WithStoreReplies("KV_reader_own", func(stream string) (string, error) {
		if prefix, held := prefixes[stream]; held {
			return prefix, nil
		}
		return "", unknown
	})
	clients := []struct {
		name, bucket string
		option       bus.ConnectOption
		refused      []string
	}{
		{name: "the-streams-account", bucket: "reader_own", option: named},
		{name: "another-streams-account", bucket: "reader_other", option: named, refused: []string{"KV_reader_other", client, own, other}},
		{name: "a-stream-without-an-account", bucket: "reader_unknown", option: named, refused: []string{"KV_reader_unknown", client, unknown.Error()}},
		{name: "nothing-declared", bucket: "reader_own", option: bus.WithUndeclaredReadersRefused(), refused: []string{"KV_reader_own", client, "WithStoreReplies"}},
		{name: "declared-unnamed", bucket: "reader_other", option: bus.WithUnnamedStoreReplies()},
	}
	watch := func(call func(bus.KeyValue, context.Context) (*bus.KeyWatcher, error)) func(*testing.T, *bus.Client, string) error {
		return func(t *testing.T, held *bus.Client, bucket string) error {
			kv, err := bus.OpenKeyValue(testwait.Context(t), held.Connection(), held.JS(), bucket)
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			watcher, err := call(kv, testwait.Context(t))
			if err == nil {
				t.Cleanup(func() { _ = watcher.Stop() })
			}
			return err
		}
	}
	for _, reader := range []struct {
		name string
		make func(*testing.T, *bus.Client, string) error
	}{
		{"WatchKeys", watch(func(kv bus.KeyValue, ctx context.Context) (*bus.KeyWatcher, error) { return kv.WatchKeys(ctx, "a") })},
		{"WatchFilteredKeys", watch(func(kv bus.KeyValue, ctx context.Context) (*bus.KeyWatcher, error) {
			return kv.WatchFilteredKeys(ctx, []string{"a", "b"})
		})},
		{"AddConsumer", func(t *testing.T, held *bus.Client, bucket string) error {
			_, err := held.JS().AddConsumer("KV_"+bucket, &nats.ConsumerConfig{Durable: "added-" + strings.ReplaceAll(t.Name(), "/", "-"), DeliverSubject: held.NewInbox(), AckPolicy: nats.AckExplicitPolicy})
			return err
		}},
		{"UpdateConsumer", func(t *testing.T, held *bus.Client, bucket string) error {
			_, err := held.JS().UpdateConsumer("KV_"+bucket, &nats.ConsumerConfig{Durable: durable, DeliverSubject: held.NewInbox(), AckPolicy: nats.AckExplicitPolicy})
			return err
		}},
		{"UpdateExistingConsumer", func(t *testing.T, held *bus.Client, bucket string) error {
			_, err := held.UpdateExistingConsumer(testwait.Context(t), "KV_"+bucket, nats.ConsumerConfig{Durable: durable, DeliverSubject: held.NewInbox(), AckPolicy: nats.AckExplicitPolicy})
			return err
		}},
	} {
		for _, c := range clients {
			t.Run(reader.name+"/"+c.name, func(t *testing.T) {
				held := bustest.HeldClient(t, uri, c.option, bus.WithName(client))
				creates := testnats.FollowConsumerCreates(t, testnats.Connect(t, uri), "KV_"+c.bucket)
				err := reader.make(t, held, c.bucket)
				sent := slices.DeleteFunc(creates.Take(t), func(create testnats.ConsumerCreate) bool { return create.DeliverSubject == "" })
				if len(c.refused) == 0 {
					if err != nil || len(sent) != 1 || !held.OwnReply(sent[0].DeliverSubject) {
						t.Fatalf("the reader = %v, and asked for the consumers %+v; want it to ask for one at an address of its own connection", err, sent)
					}
					return
				}
				if err == nil || len(sent) != 0 {
					t.Fatalf("the reader = %v, and asked for the consumers %+v; want it refused before it asks", err, sent)
				}
				for _, part := range c.refused {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("the refusal %q does not name %s", err, part)
					}
				}
			})
		}
	}
	t.Run("a-correction-may-keep-the-address", func(t *testing.T) {
		held := bustest.HeldClient(t, uri, named)
		info, err := maker.JS().AddConsumer("KV_reader_own", &nats.ConsumerConfig{Durable: "kept-address", DeliverSubject: nats.NewInbox(), AckPolicy: nats.AckExplicitPolicy})
		if err != nil {
			t.Fatalf("make a consumer at an address without an account: %v", err)
		}
		corrected := info.Config
		corrected.MaxAckPending = 7
		read, err := held.JS().UpdateConsumer("KV_reader_own", &corrected)
		if err != nil || read.Config.MaxAckPending != 7 || read.Config.DeliverSubject != info.Config.DeliverSubject {
			t.Fatalf("correct a consumer and keep its address: %+v, %v", read, err)
		}
		corrected.DeliverSubject = nats.NewInbox()
		if _, err := held.JS().UpdateConsumer("KV_reader_own", &corrected); err == nil || !strings.Contains(err.Error(), own) {
			t.Fatalf("a correction that gives the consumer another address without an account = %v, want the refusal that names %s", err, own)
		}
	})
}

func TestAPublishTakesItsAnswerUnderTheStoresWordUnlessItsSubjectLeavesNoRoom(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team."
	prefix := "_INBOX_envoy.listener." + strings.Repeat("m", 246) + ".notifications"
	longest := topic + strings.Repeat("t", contracts.SubjectMaxBytes-len(topic))
	for place, hub := range testnats.StorePlaces(prefix + ".>") {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			_, uri := hub(t)
			client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), bus.WithName("long-publisher"),
				bus.WithStoreReplies(bus.Stream, func(string) (string, error) { return prefix, nil }))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			hearer := testnats.Connect(t, uri)
			hear := func(subject string) func() int {
				replies, err := hearer.SubscribeSync(subject)
				if err != nil {
					t.Fatalf("subscribe to %s: %v", subject, err)
				}
				return func() (acks int) {
					for {
						msg, err := replies.NextMsg(0)
						if err != nil {
							return acks
						}
						var ack struct {
							Type, Stream string
							Seq          uint64
						}
						if json.Unmarshal(msg.Data, &ack) == nil && ack.Type == "" && ack.Stream == bus.Stream && ack.Seq > 0 {
							acks++
						}
					}
				}
			}
			named, atRoot := hear(prefix+".>"), hear("_INBOX.>")
			if err := hearer.Flush(); err != nil {
				t.Fatalf("flush the subscriptions: %v", err)
			}
			for _, send := range []struct {
				name    string
				publish func(string, contracts.Envelope, string) (bus.StoredAck, error)
			}{
				{"publish", func(subject string, item contracts.Envelope, id string) (bus.StoredAck, error) {
					return client.PublishStoredAck(testwait.Context(t), subject, item, id)
				}},
				{"forward", func(subject string, item contracts.Envelope, id string) (bus.StoredAck, error) {
					forward, err := client.StartRequestStoredWithin(testwait.Context(t), subject, item, id, bus.Keep{})
					if err != nil {
						return bus.StoredAck{}, err
					}
					return forward.Wait()
				}},
			} {
				for _, row := range []struct {
					subject       string
					named, atRoot int
				}{
					{subject: topic + "usual", named: 1},
					{subject: longest, atRoot: 1},
				} {
					id := send.name + "-" + strconv.Itoa(len(row.subject))
					ack, err := send.publish(row.subject, contracts.Envelope{EventID: id, Source: "agent", SourceEventID: id, Topic: row.subject,
						DedupeKey: id, IssuedAt: contracts.NowMillis(), PayloadSummary: "a message"}, id)
					if err != nil || ack.Sequence == 0 {
						t.Fatalf("%s on a subject of %d bytes = %+v, %v; want it stored", send.name, len(row.subject), ack, err)
					}
					if err := hearer.Flush(); err != nil {
						t.Fatalf("flush the answers: %v", err)
					}
					if got, root := named(), atRoot(); got != row.named || root != row.atRoot {
						t.Errorf("%s on a subject of %d bytes was answered %d times under the store's word and %d times under _INBOX., want %d and %d",
							send.name, len(row.subject), got, root, row.named, row.atRoot)
					}
				}
				if _, err := send.publish(longest+"t", contracts.Envelope{EventID: "over", Topic: topic + "over"}, "over"); !errors.Is(err, bus.ErrTooLarge) {
					t.Errorf("%s on a subject one byte too long = %v, want it refused as too large", send.name, err)
				}
			}
		})
	}
}

func TestAConnectWhoseGrantRefusesItsStoreRepliesNamesTheRightItLacks(t *testing.T) {
	t.Parallel()
	const prefix = testInboxPrefix + ".store"
	seed, public := testnats.User(t)
	user := func(subscribe ...string) testnats.GrantedUser {
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: subscribe},
		}}
	}
	server := testnats.StartGranted(t, user("_INBOX.>"))
	connect := func() (*bus.Client, error) {
		return bus.ConnectOwningStream([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithName("store-replies-client"), bus.WithReplicas(1),
			bus.WithStoreReplies(bus.Stream, func(string) (string, error) { return prefix, nil }))
	}
	client, err := connect()
	if err == nil {
		client.Close()
		t.Fatal("the client connected without the right to hear what its store sends it")
	}
	var refused *bus.StoreRepliesRefused
	if !errors.As(err, &refused) || refused.Subject != prefix+".>" || !errors.Is(err, nats.ErrPermissionViolation) {
		t.Fatalf("the connect = %v, want the refusal of %s.> with the server's own error in it", err, prefix)
	}
	for _, part := range []string{public, "store-replies-client", prefix + ".>"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the refusal %q does not name %s", err, part)
		}
	}
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream as the server's administrator: %v", err)
	}
	if _, err := js.StreamInfo(bus.Stream); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the stream after the refused connect = %v, want it not made", err)
	}

	server.Regrant(t, user("_INBOX.>", prefix+".>"))
	client, err = connect()
	if err != nil {
		t.Fatalf("connect with the right: %v", err)
	}
	t.Cleanup(client.Close)
	if inbox := client.NewInbox(); !strings.HasPrefix(inbox, prefix+".") || !client.OwnReply(inbox) || client.OwnReply(nats.NewInbox()) || client.OwnReply(inbox+".more") {
		t.Fatalf("the client's inbox is %q, want its own replies to be the addresses of one token under %s", inbox, prefix)
	}
}
