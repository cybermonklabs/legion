package bus_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testInboxPrefix is the inbox prefix of this file's clients, and the one subject family their
// user may subscribe.
const testInboxPrefix = "_INBOX_bus_test"

// A client given an inbox prefix names every inbox under it, on its own connection and on the
// session consumers', and takes JetStream's replies there, under a user that may subscribe that
// prefix and no other inbox. The same user's connection without the prefix asks and is answered
// nothing: its replies come under _INBOX., which the server refuses it. The control uses Dial
// rather than a Client: a Client without the prefix would first wait out firstStreamSubjectsRead,
// the constructor's read of the stream's subjects, which this row does not test. The control waits
// for nats.go to record the server's permissions violation as the connection's last error. No
// reply can reach the ask after that, so the row cancels it and fails if the ask was answered.
func TestAClientWithAnInboxPrefixTakesItsRepliesUnderIt(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, testInboxPrefix+".>"), []string{"-js"}, false)
	lookup := func(name string) (string, bool) {
		if name == "NATS_NKEY_SEED" {
			return seed, true
		}
		return "", false
	}
	// ask waits for JetStream's account info on the connection's reply inbox.
	ask := func(ctx context.Context, conn *nats.Conn) error {
		_, err := conn.RequestWithContext(ctx, "$JS.API.INFO", nil)
		return err
	}

	t.Run("with the prefix", func(t *testing.T) {
		t.Parallel()
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(lookup), bus.WithInboxPrefix(testInboxPrefix))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		if inbox := client.Connection().NewInbox(); !strings.HasPrefix(inbox, testInboxPrefix+".") {
			t.Fatalf("the connection's inbox is %q, want one under %s", inbox, testInboxPrefix)
		}
		// No span of its own: the answer can come late on a loaded machine with nothing wrong.
		if err := ask(testwait.Context(t), client.Connection()); err != nil {
			t.Fatalf("JetStream's account info under the prefix: %v", err)
		}
		consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil, bus.WithEnvironment(lookup), bus.WithInboxPrefix(testInboxPrefix))
		if err != nil {
			t.Fatalf("connect the session consumers: %v", err)
		}
		t.Cleanup(consumers.Close)
		if inbox := consumers.NewInbox(); !strings.HasPrefix(inbox, testInboxPrefix+".") {
			t.Fatalf("the session consumers' inbox is %q, want one under %s", inbox, testInboxPrefix)
		}
		conn, err := bus.Dial("inbox-prefix-dial", []string{uri}, lookup, bus.WithInboxPrefix(testInboxPrefix))
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(conn.Close)
		if inbox := conn.NewInbox(); !strings.HasPrefix(inbox, testInboxPrefix+".") {
			t.Fatalf("the dialled connection's inbox is %q, want one under %s", inbox, testInboxPrefix)
		}
	})
	t.Run("without it", func(t *testing.T) {
		t.Parallel()
		conn, err := bus.Dial("inbox-prefix-control", []string{uri}, lookup)
		if err != nil {
			t.Fatalf("dial without the prefix: %v", err)
		}
		t.Cleanup(conn.Close)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		asked := make(chan error, 1)
		go func() { asked <- ask(ctx, conn) }()
		testwait.Until(t, "the server to refuse the client its _INBOX. reply subscription", func() (error, bool) {
			err := conn.LastError()
			return err, errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), "_INBOX.")
		})
		cancel()
		if err := testwait.Receive(t, "the ask cancelled after the refusal to return", asked); err == nil {
			t.Fatal("a client whose replies come under _INBOX. was answered by a server that refuses it that subscription")
		}
	})
}
