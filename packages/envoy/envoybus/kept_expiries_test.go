package envoybus_test

import (
	"encoding/json"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The reader hands out the expiry notices the stream holds, and nothing else, from the sequence it
// is given on: a notice's whole stored id, its stream sequence, its subject and its body as stored.
// The stream holds, in order, a kept copy, a notice under a full id, a notice under no id, a message
// on another subject and a second notice.
func TestKeptExpiriesReadsOnlyExpiryNoticesFromItsStart(t *testing.T) {
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	js, err := testnats.Connect(t, url).JetStream()
	require.NoError(t, err)
	const role = "kept-expiries-reader"
	store := func(subject string, data []byte, options ...nats.PubOpt) uint64 {
		t.Helper()
		ack, err := js.Publish(subject, data, options...)
		require.NoError(t, err)
		return ack.Sequence
	}
	notice := func(sequence uint64) []byte {
		t.Helper()
		data, err := json.Marshal(bus.KeptCopyExpiry{
			EventID: "42", SourceEventID: "42", Role: role, Attempt: 1, DedupeKey: "dispatch-42", Sequence: sequence,
		})
		require.NoError(t, err)
		return data
	}

	kept := store(bus.KeptRoleSubject(role), []byte(`{"event_id":"42"}`), nats.MsgId(bus.KeptMsgID("dispatch-42", role)))
	firstData := notice(kept)
	first := store(bus.KeptExpiredSubject(role), firstData, nats.MsgId("role-expired:p:nonce-a"))
	headerlessData := notice(kept)
	headerless := store(bus.KeptExpiredSubject(role), headerlessData)
	store(contracts.LegacyAgentSubject("ses_kept_expiries_other"), []byte(`{"event_id":"other"}`), nats.MsgId("another-subject"))
	secondData := notice(kept)
	second := store(bus.KeptExpiredSubject(role), secondData, nats.MsgId("role-expired:p:nonce-b"))

	reader, err := envoybus.ConnectKeptExpiries(t.Name(), []string{url}, func(string) (string, bool) { return "", false }, "")
	require.NoError(t, err)
	t.Cleanup(reader.Close)
	bustest.AwaitKeptExpiries(t, reader.Next)

	read, err := reader.Next(ctx, 1)
	require.NoError(t, err)
	want := envoybus.KeptExpiryEvent{DeliveryID: "role-expired:p:nonce-a", Sequence: first, Subject: bus.KeptExpiredSubject(role), Data: firstData}
	require.Equal(t, want, read, "the first notice read from the stream's start")
	again, err := reader.Next(ctx, first)
	require.NoError(t, err)
	require.Equal(t, want, again, "the read from the first notice's own sequence")

	read, err = reader.Next(ctx, first+1)
	require.NoError(t, err)
	require.Equal(t, envoybus.KeptExpiryEvent{Sequence: headerless, Subject: bus.KeptExpiredSubject(role), Data: headerlessData}, read,
		"the notice stored under no id")

	read, err = reader.Next(ctx, headerless+1)
	require.NoError(t, err)
	require.Equal(t, envoybus.KeptExpiryEvent{DeliveryID: "role-expired:p:nonce-b", Sequence: second, Subject: bus.KeptExpiredSubject(role), Data: secondData}, read,
		"the read past the message of another subject")

	_, err = reader.Next(ctx, second+1)
	require.ErrorIs(t, err, nats.ErrMsgNotFound, "the read past the last notice")

	reader.Close()
	_, err = reader.Next(ctx, 1)
	require.ErrorIs(t, err, nats.ErrConnectionClosed, "a read after Close")
}

// A read never waits for the reader's connection: it answers that there is none while the reader has
// not connected, when the connection is lost under a read the server has not answered, and while it
// stays lost. Once the reader is connected again, it reads from the sequence it is given.
func TestKeptExpiriesAnswersAtOnceWhileItHasNoConnection(t *testing.T) {
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	js, err := testnats.Connect(t, url).JetStream()
	require.NoError(t, err)
	subject := bus.KeptExpiredSubject("kept-expiries-cut")
	stored, err := js.Publish(subject, []byte(`{}`), nats.MsgId("role-expired:p:nonce"))
	require.NoError(t, err)
	want := envoybus.KeptExpiryEvent{DeliveryID: "role-expired:p:nonce", Sequence: stored.Sequence, Subject: subject, Data: []byte(`{}`)}

	proxy := testnats.StartProxy(t, url)
	proxy.Cut()
	reader, err := envoybus.ConnectKeptExpiries(t.Name(), []string{proxy.URL()}, func(string) (string, bool) { return "", false }, "")
	require.NoError(t, err)
	t.Cleanup(reader.Close)
	_, err = reader.Next(ctx, 1)
	require.ErrorIs(t, err, nats.ErrDisconnected, "a read before the reader has connected")

	proxy.Restore()
	bustest.AwaitKeptExpiries(t, reader.Next)
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, "")
	lost := make(chan error, 1)
	go func() {
		_, err := reader.Next(ctx, 1)
		lost <- err
	}()
	testwait.Receive(t, "the read reaching the proxy", read.Held())
	proxy.Cut()
	require.ErrorIs(t, testwait.Receive(t, "the read under which the connection was lost", lost), nats.ErrDisconnected)
	_, err = reader.Next(ctx, 1)
	require.ErrorIs(t, err, nats.ErrDisconnected, "a read while the connection stays lost")

	read.Release()
	proxy.Restore()
	bustest.AwaitKeptExpiries(t, reader.Next)
	event, err := reader.Next(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, want, event, "the read once the reader is connected again")
}
