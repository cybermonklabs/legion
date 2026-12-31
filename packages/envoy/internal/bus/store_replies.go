package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

type storeReplies struct {
	heard      string
	prefixOf   func(stream string) (string, error)
	anyAddress bool
}

// WithStoreReplies makes a client's connection take its replies under prefixOf(heard), the reply
// prefix, without its last dot, that names the account holding the stream heard. JetStream delivers
// to a reader at the address the reader names, and a server that holds the store in another account
// than the reader's carries that delivery over the crossing of that account's prefix alone. The
// client then refuses, before it makes one, each reader that JetStream sends to (a watch, or a
// consumer with a deliver subject) whose address is not under prefixOf of the stream it reads. The
// refusal names the client, the stream, the address and the prefix. A publish whose subject leaves no
// room for the prefix takes its answer under nats.go's own root, _INBOX., so the connection's grant has
// to subscribe that root too.
//
// This package knows no account, so the program gives prefixOf (natslayout.SharedReplies,
// natslayout.ListenerReplies). A client connected with neither this option nor
// WithUnnamedStoreReplies makes no such reader at all, except in a Go test's own process.
//
// The connect fails with a *StoreRepliesRefused where the server refuses a subscription under
// prefixOf(heard), before the client reads or makes a stream. WithConnectInBackground asks nothing,
// since the connection can still be down when the connect returns.
func WithStoreReplies(heard string, prefixOf func(stream string) (string, error)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.storeReplies = storeReplies{heard: heard, prefixOf: prefixOf} })
}

// WithUnnamedStoreReplies lets a client make readers at an address that names no account: an edge
// listener's, whose grant subscribes under its own prefix alone (natsgrant.EdgeInboxPrefix).
func WithUnnamedStoreReplies() ConnectOption {
	return clientOption(func(o *connectOpts) { o.storeReplies = storeReplies{anyAddress: true} })
}

// StoreRepliesRefused is the server's refusal of the replies that WithStoreReplies takes. Subject is
// the subscribe subject that the connection's NATS grant lacks. It wraps the server's own error.
type StoreRepliesRefused struct {
	Subject    string
	client     string
	credential string
	err        error
}

func (e *StoreRepliesRefused) Error() string {
	return fmt.Sprintf("bus: the NATS grant of %s, which connects %s, lacks the subscribe right on %s, where the client takes its replies: %v",
		e.credential, e.client, e.Subject, e.err)
}

func (e *StoreRepliesRefused) Unwrap() error { return e.err }

func (o connectOpts) credentialName() string {
	if o.credential != nil {
		return "the credential that the program was given"
	}
	return natscred.CredentialName(o.environment)
}

func (c *Client) takesStoreReplies(nc *nats.Conn, opts connectOpts) error {
	if opts.storeReplies.prefixOf == nil {
		return nil
	}
	inbox := nc.NewInbox()
	sub, err := c.SubscribeAccepted(context.Background(), func() *nats.Conn { return nc }, inbox, func() (*nats.Subscription, error) {
		return nc.SubscribeSync(inbox)
	})
	if sub != nil {
		_ = sub.Unsubscribe()
	}
	if errors.Is(err, ErrSubscriptionRefused) {
		return &StoreRepliesRefused{Subject: c.replyPrefix() + ".>", client: c.name, credential: opts.credentialName(), err: err}
	}
	return err
}

func (c *Client) replyPrefix() string {
	if c != nil && c.inboxPrefix != "" {
		return c.inboxPrefix
	}
	return rootReplies
}

// NewInbox is a fresh reply address of the client's connection.
func (c *Client) NewInbox() string { return c.Connection().NewInbox() }

// OwnReply reports whether subject has the form of an address that NewInbox makes on this client:
// its reply prefix and one token.
func (c *Client) OwnReply(subject string) bool {
	token, under := strings.CutPrefix(subject, c.replyPrefix()+".")
	return under && token != "" && !strings.Contains(token, ".")
}

func (c *Client) refusesReader(stream, address string) error {
	name, replies := "a connection that no client owns", storeReplies{anyAddress: testing.Testing()}
	if c != nil {
		name, replies = c.name, c.storeReplies
	}
	switch {
	case replies.anyAddress:
		return nil
	case replies.prefixOf == nil:
		return fmt.Errorf("bus: %s may not have the messages of %s sent to it: it was connected without WithStoreReplies, so nothing says that its reply address names the account that holds the stream", name, stream)
	}
	prefix, err := replies.prefixOf(stream)
	if err != nil {
		return fmt.Errorf("bus: %s may not have the messages of %s sent to %s: %w", name, stream, address, err)
	}
	if !strings.HasPrefix(address, prefix+".") {
		return fmt.Errorf("bus: %s may not have the messages of %s sent to %s: the account that holds the stream delivers under %s. alone", name, stream, address, prefix)
	}
	return nil
}
