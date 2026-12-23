package bus_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// operatorMade is a program's environment beside the auth service: ENVOY_STREAMS_OPERATOR_MADE=1,
// and nothing else set.
func operatorMade(name string) (string, bool) {
	if name == bus.StreamsOperatorMadeEnvVar {
		return "1", true
	}
	return "", false
}

// makeNotificationStream makes ENVOY_NOTIFICATIONS on js as the operator would: the stream's own
// subjects, on file, at one copy.
func makeNotificationStream(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	_, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamSubjects(), Storage: natsgo.FileStorage, MaxAge: time.Hour})
	require.NoError(t, err)
}

// Beside the auth service (ENVOY_STREAMS_OPERATOR_MADE=1) a start reads its streams and makes
// none: with ENVOY_NOTIFICATIONS missing, ConnectOwningStream stops naming it and the operator's
// command, and once the operator has made it, a start's open of a missing KV_legion_agents, a
// bucket no listener copies, stops the same way. The start asks the server for no stream create
// and no update, and a bucket the operator made then opens as it is.
func TestAStartStopsOnAMissingStream(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, uri)

	_, err = bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	require.ErrorIs(t, err, bus.ErrStreamNotMade, "a start with no notification stream went on")
	require.ErrorContains(t, err, bus.Stream)
	require.ErrorContains(t, err, "envoy-infra streams update")
	require.Empty(t, writes.Take(t), "the start asked for a stream write")
	_, err = adminJS.StreamInfo(bus.Stream)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made the notification stream")

	makeNotificationStream(t, adminJS)
	writes.Take(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err, "a start found the stream the operator made and did not go on")
	t.Cleanup(client.Close)

	bucket := &natsgo.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: natsgo.FileStorage}
	_, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), bucket)
	require.ErrorIs(t, err, bus.ErrStreamNotMade, "a start with no agent bucket went on")
	require.ErrorContains(t, err, "KV_"+bus.LegionAgentBucket)
	require.ErrorContains(t, err, "envoy-infra streams update")
	_, err = adminJS.StreamInfo("KV_" + bus.LegionAgentBucket)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made the agent bucket")
	require.Empty(t, writes.Take(t), "the start asked for a stream write")

	made, err := adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: natsgo.FileStorage, TTL: time.Hour})
	require.NoError(t, err)
	_, err = made.Put("agent.a", []byte("ses_a"))
	require.NoError(t, err)
	writes.Take(t)
	kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), bucket)
	require.NoError(t, err, "a start did not open the bucket the operator made")
	entry, err := kv.Get("agent.a")
	require.NoError(t, err)
	require.Equal(t, "ses_a", string(entry.Value()))
	require.Empty(t, writes.Take(t), "the start asked for a stream write")
	info, err := adminJS.StreamInfo("KV_" + bus.LegionAgentBucket)
	require.NoError(t, err)
	require.Equal(t, time.Hour, info.Config.MaxAge, "the start changed the bucket the operator made")
}

// Beside the auth service a missing copied bucket (bus.CopiedBuckets) is ErrBucketMissing, as it
// is everywhere: only `envoy-infra buckets` makes one, never `envoy-infra streams update`, and a
// listener's start waits for it again on that error alone (cmd/listener's openExisting), so the
// start holds at its gates rather than ending. The start asks the server for no stream write.
// Control: the operator-made case read before the copied bucket's, which answered
// ErrStreamNotMade naming `envoy-infra streams update`.
func TestAnOperatorMadeStartAnswersAMissingCopiedBucketAsMissing(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	makeNotificationStream(t, adminJS)
	writes := testnats.WatchStreamWrites(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	writes.Take(t)

	bucket := &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage}
	_, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), bucket)
	require.ErrorIs(t, err, bus.ErrBucketMissing, "a missing copied bucket was not answered missing")
	require.NotErrorIs(t, err, bus.ErrStreamNotMade, "a missing copied bucket named the streams command, which makes none")
	require.ErrorContains(t, err, "KV_"+bus.RoleClaimBucket)
	require.ErrorContains(t, err, "envoy-infra buckets")
	_, err = adminJS.StreamInfo("KV_" + bus.RoleClaimBucket)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made the copied bucket")
	require.Empty(t, writes.Take(t), "the start asked for a stream write")
}

// Beside the auth service the program runs no keeper and sets no bucket's age: a stream whose
// age, duplicate window and discard differ from this binary's, which a keeper puts back within one
// period, is left as the operator made it, and SetKeyValueMaxAge answers the age the bucket
// carries and writes none. The keeper's period runs on a clocktest.Fake (WithKeepClock), on which a
// keeper arms its first period as it starts (keep), and Close returns only once a keeper the start
// began has ended (awaitKeeper): a fake on which nothing was ever armed once the client has closed
// shows that no keeper ran.
func TestAnOperatorMadeStartKeepsNothing(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	makeNotificationStream(t, adminJS)
	_, err = adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.SessionBucket, Storage: natsgo.FileStorage, TTL: 5 * time.Minute})
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, uri)

	keeps := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade),
		bus.WithKeepClock(keeps), bus.WithKeptBuckets(bus.SessionBucket))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	age, err := bus.SetKeyValueMaxAge(ctx, client.Conn, client.JS(), bus.SessionBucket, time.Hour)
	require.NoError(t, err)
	require.Equal(t, 5*time.Minute, age, "SetKeyValueMaxAge answered an age the bucket does not carry")
	client.Close()
	require.Zero(t, keeps.Arms(), "the program ran a keeper: it armed a period on the keeper's clock")
	require.Empty(t, writes.Take(t), "the program wrote a stream the operator made")
	info, err := adminJS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, time.Hour, info.Config.MaxAge, "the keeper put back the stream's age")
}

// Beside the auth service a start that asks for per-message TTL (WithStreamMessageTTL) checks the
// stream the operator made as an owning start checks its own, and changes nothing: a stream that
// does not allow TTL stops it, naming the setting and the operator's command, and once the
// operator's stream allows TTL it goes on. A start with the setting off goes on either way, and
// one asking for TTL on a stream of interest retention stops naming Limits retention. No start
// asks for a stream write.
func TestAnOperatorMadeStartChecksTheStreamsMessageTTL(t *testing.T) {
	t.Parallel()
	start := func(uri string, ttl bool) error {
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade), bus.WithStreamMessageTTL(ttl))
		if err == nil {
			client.Close()
		}
		return err
	}
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	makeNotificationStream(t, adminJS)
	writes := testnats.WatchStreamWrites(t, uri)

	err = start(uri, true)
	require.ErrorContains(t, err, bus.NotificationsAllowMsgTTLEnvVar+"=true: "+bus.Stream+" does not report allow_msg_ttl=true")
	require.ErrorContains(t, err, "envoy-infra streams update")
	require.NoError(t, start(uri, false), "a start with the setting off stopped on a stream without TTL")
	require.Empty(t, writes.Take(t), "a start asked for a stream write")
	info, err := adminJS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.False(t, info.Config.AllowMsgTTL, "a start enabled TTL on the operator's stream")

	enabled := info.Config
	enabled.AllowMsgTTL = true
	_, err = adminJS.UpdateStream(&enabled)
	require.NoError(t, err)
	writes.Take(t)
	require.NoError(t, start(uri, true), "a start asking for TTL stopped on a stream that allows it")
	require.NoError(t, start(uri, false), "a start with the setting off stopped on a stream that allows TTL")
	require.Empty(t, writes.Take(t), "a start asked for a stream write")

	_, interestURI := testnats.Start(t)
	interestAdmin := testnats.Connect(t, interestURI)
	t.Cleanup(interestAdmin.Close)
	interestJS, err := interestAdmin.JetStream()
	require.NoError(t, err)
	_, err = interestJS.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamSubjects(), Storage: natsgo.FileStorage, MaxAge: time.Hour, Retention: natsgo.InterestPolicy})
	require.NoError(t, err)
	require.ErrorContains(t, start(interestURI, true), bus.NotificationsAllowMsgTTLEnvVar+"=true requires Limits retention on "+bus.Stream)
	require.NoError(t, start(interestURI, false), "a start with the setting off stopped on an interest stream")
}

// The setting reads "1" as on, "0", unset or blank as off, and refuses anything else by name,
// before any dial: a "true" read as off would have the start make its streams.
func TestTheOperatorMadeSettingIsReadStrictly(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{"": false, " ": false, "0": false, "1": true, " 1 ": true} {
		got, err := bus.ParseStreamsOperatorMade(raw)
		require.NoError(t, err, "%q", raw)
		require.Equal(t, want, got, "%q", raw)
	}
	for _, raw := range []string{"true", "yes", "2", "on"} {
		_, err := bus.ParseStreamsOperatorMade(raw)
		require.ErrorContains(t, err, bus.StreamsOperatorMadeEnvVar, "%q", raw)
		require.ErrorContains(t, err, raw, "%q", raw)
	}
	_, err := bus.ConnectOwningStream([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(func(name string) (string, bool) {
		if name == bus.StreamsOperatorMadeEnvVar {
			return "yes", true
		}
		return "", false
	}))
	require.ErrorContains(t, err, bus.StreamsOperatorMadeEnvVar)
}
