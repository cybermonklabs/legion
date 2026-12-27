package envoybus_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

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
	require.Error(t, err, "a read after Close")

	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>"}},
	}})
	bustest.ProvisionStream(t, []string{hub.AdminURL}, testnatsstream.Settings{})
	stored, err := testnats.Connect(t, hub.AdminURL).JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	ack, err := stored.Publish(bus.KeptExpiredSubject(role), firstData, nats.MsgId(want.DeliveryID))
	require.NoError(t, err)
	prefixed, err := envoybus.ConnectKeptExpiries(t.Name()+"/prefixed", []string{hub.URL()}, testnats.SeedOnly(seed), prefix)
	require.NoError(t, err)
	defer prefixed.Close()
	read, err = prefixed.Next(ctx, 1)
	require.NoError(t, err)
	want.Sequence = ack.Sequence
	require.Equal(t, want, read)
	control, err := envoybus.ConnectKeptExpiries(t.Name()+"/control", []string{hub.URL()}, testnats.SeedOnly(seed), "")
	require.NoError(t, err)
	defer control.Close()
	request, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err = control.Next(request, 1)
	require.Error(t, err)
}
