package bus_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testInboxPrefix = "_INBOX_bus_test"

func TestAWatchIsRefusedOverAConnectionOfAnotherPrefixThanItsStreams(t *testing.T) {
	t.Parallel()
	const bucket, client = "envoy_watch_prefix", "watch-prefix-client"
	const own, other = testInboxPrefix + ".own", testInboxPrefix + ".other"
	unknown := errors.New("the rule holds no such stream")
	prefixOf := func(stream string) (string, error) {
		if stream != "KV_envoy_watch_prefix" {
			return "", unknown
		}
		return own, nil
	}
	rule, noRow := bus.WithWatchPrefix(prefixOf), bus.WithWatchPrefix(func(string) (string, error) { return "", unknown })
	_, uri := testnats.Start(t)
	bustest.OpenTestBucket(t, bustest.HeldClient(t, uri), nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	creates := testnats.FollowConsumerCreates(t, testnats.Connect(t, uri), "KV_"+bucket)
	for _, watch := range []struct {
		name string
		call func(context.Context, bus.KeyValue) (*bus.KeyWatcher, error)
	}{
		{"WatchKeys", func(ctx context.Context, kv bus.KeyValue) (*bus.KeyWatcher, error) { return kv.WatchKeys(ctx, "a") }},
		{"WatchFilteredKeys", func(ctx context.Context, kv bus.KeyValue) (*bus.KeyWatcher, error) {
			return kv.WatchFilteredKeys(ctx, []string{"a", "b"})
		}},
	} {
		for _, c := range []struct {
			name    string
			options []bus.ConnectOption
			refused []string
		}{
			{name: "the-streams-prefix", options: []bus.ConnectOption{rule, bus.WithInboxPrefix(own)}},
			{name: "another-prefix", options: []bus.ConnectOption{rule, bus.WithInboxPrefix(other)}, refused: []string{"KV_" + bucket, client, own, other}},
			{name: "the-default-prefix", options: []bus.ConnectOption{rule}, refused: []string{"KV_" + bucket, client, own, `"_INBOX"`}},
			{name: "a-stream-without-a-prefix", options: []bus.ConnectOption{noRow, bus.WithInboxPrefix(own)}, refused: []string{"KV_" + bucket, client, unknown.Error()}},
			{name: "no-rule", options: []bus.ConnectOption{bus.WithInboxPrefix(other)}},
		} {
			t.Run(watch.name+"/"+c.name, func(t *testing.T) {
				held := bustest.HeldClient(t, uri, append(c.options, bus.WithName(client))...)
				kv, err := bus.OpenKeyValue(testwait.Context(t), held.Connection(), held.JS(), bucket)
				if err != nil {
					t.Fatalf("open the bucket: %v", err)
				}
				creates.Take(t)
				watcher, err := watch.call(testwait.Context(t), kv)
				if err == nil {
					t.Cleanup(func() { _ = watcher.Stop() })
				}
				if made := creates.Take(t); len(c.refused) == 0 {
					if err != nil || len(made) != 1 {
						t.Fatalf("the watch = %v, and made the consumers %+v; want it to make its one", err, made)
					}
					return
				} else if err == nil || len(made) != 0 {
					t.Fatalf("the watch = %v, and made the consumers %+v; want it refused before it makes one", err, made)
				}
				for _, named := range c.refused {
					if !strings.Contains(err.Error(), named) {
						t.Errorf("the refusal %q does not name %s", err, named)
					}
				}
			})
		}
	}
}

func TestAClientWithAnInboxPrefixTakesItsRepliesUnderIt(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, testInboxPrefix+".>"), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	ask := func(ctx context.Context, client *bus.Client) error {
		_, err := client.Connection().RequestWithContext(ctx, "$JS.API.INFO", nil)
		return err
	}

	t.Run("with the prefix", func(t *testing.T) {
		client, err := bus.Connect([]string{uri}, bus.WithInboxPrefix(testInboxPrefix))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		if inbox := client.Connection().NewInbox(); !strings.HasPrefix(inbox, testInboxPrefix+".") {
			t.Fatalf("the connection's inbox is %q, want one under %s", inbox, testInboxPrefix)
		}
		if err := ask(testwait.Context(t), client); err != nil {
			t.Fatalf("JetStream's account info under the prefix: %v", err)
		}
		consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil, bus.WithInboxPrefix(testInboxPrefix))
		if err != nil {
			t.Fatalf("connect the session consumers: %v", err)
		}
		t.Cleanup(consumers.Close)
		if inbox := consumers.NewInbox(); !strings.HasPrefix(inbox, testInboxPrefix+".") {
			t.Fatalf("the session consumers' inbox is %q, want one under %s", inbox, testInboxPrefix)
		}
		conn, err := bus.Dial("inbox-prefix-dial", []string{uri}, os.LookupEnv, bus.WithInboxPrefix(testInboxPrefix))
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(conn.Close)
		if inbox := conn.NewInbox(); !strings.HasPrefix(inbox, testInboxPrefix+".") {
			t.Fatalf("the dialled connection's inbox is %q, want one under %s", inbox, testInboxPrefix)
		}
	})
	t.Run("without it", func(t *testing.T) {
		client, err := bus.Connect([]string{uri})
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		asked := make(chan error, 1)
		go func() { asked <- ask(ctx, client) }()
		testwait.Until(t, "the server to refuse the client its _INBOX. reply subscription", func() (error, bool) {
			err := client.Connection().LastError()
			return err, errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), "_INBOX.")
		})
		cancel()
		if err := testwait.Receive(t, "the ask cancelled after the refusal to return", asked); err == nil {
			t.Fatal("a client whose replies come under _INBOX. was answered by a server that refuses it that subscription")
		}
	})
}
