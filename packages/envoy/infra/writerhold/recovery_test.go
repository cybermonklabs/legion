package writerhold

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Each text is what the encoder of cybermonklabs/legion#9133 writes for the record beside it
// (encodeCatchup of CatchupRecoveryRecord, packages/contracts/src/envoy-catchup-codec.ts at
// a1880771), and it refuses each refused record.
func TestARecoveryRecordIsTheTextCatchupsEncoderWrites(t *testing.T) {
	t.Parallel()
	const most = 1<<53 - 1
	for _, c := range []struct {
		record RecoveryRecord
		text   string
	}{
		{RecoveryRecord{"J7Ge6lY74jslyOppV9afTV", "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210", 40},
			`{"recovery_id":"J7Ge6lY74jslyOppV9afTV","previous_stream_id":"0123456789abcdef0123456789abcdef","stream_id":"fedcba9876543210fedcba9876543210","restored_through":40}`},
		{RecoveryRecord{"mailbox-1", "mail-old", "mail-new", 0},
			`{"recovery_id":"mailbox-1","previous_stream_id":"mail-old","stream_id":"mail-new","restored_through":0}`},
		{RecoveryRecord{"fanout-1", "", "fan-new", 7},
			`{"recovery_id":"fanout-1","previous_stream_id":"","stream_id":"fan-new","restored_through":7}`},
		{RecoveryRecord{"é界\u0301Ⅷ—😀", "old", "new", most},
			"{\"recovery_id\":\"é界\u0301Ⅷ—😀\",\"previous_stream_id\":\"old\",\"stream_id\":\"new\",\"restored_through\":9007199254740991}"},
		{RecoveryRecord{`"\<>&/`, "old", "new", 1},
			`{"recovery_id":"\"\\<>&/","previous_stream_id":"old","stream_id":"new","restored_through":1}`},
	} {
		text, err := c.record.Encode()
		require.NoError(t, err)
		require.Equal(t, c.text, text)
	}
	longest, err := RecoveryRecord{strings.Repeat("é", 128), strings.Repeat("a", 64), strings.Repeat("b", 64), most}.Encode()
	require.NoError(t, err)
	require.Len(t, []rune(longest), 349)
	for name, refused := range map[string]RecoveryRecord{
		"no recovery id":                      {"", "old", "new", 1},
		"a recovery id of two words":          {"two words", "old", "new", 1},
		"a line separator":                    {"two\u2028words", "old", "new", 1},
		"a zero-width character":              {"word\u200b", "old", "new", 1},
		"a private-use character":             {"\ue000", "old", "new", 1},
		"a recovery id that is not UTF-8":     {"\xff", "old", "new", 1},
		"a recovery id past 256 bytes":        {strings.Repeat("é", 129), "old", "new", 1},
		"a previous identity of two words":    {"r", "bad identity", "new", 1},
		"no identity":                         {"r", "old", "", 1},
		"an identity that replaces itself":    {"r", "same", "same", 1},
		"a sequence past JSON's whole number": {"r", "old", "new", most + 1},
	} {
		text, err := refused.Encode()
		require.Error(t, err, "%s encoded as %s", name, text)
	}
}

const recoveredBefore = "0123456789abcdef0123456789abcdef"

// recoveredStream is ENVOY_NOTIFICATIONS of one copy on a server of the test's own, with the
// barrier's capture, an identity and the record of an earlier recovery, holding three messages.
func recoveredStream(t *testing.T) (uri string, js nats.JetStreamContext) {
	t.Helper()
	_, uri = testnats.Start(t)
	js = plantRecovered(t, uri)
	return uri, js
}

func plantRecovered(t *testing.T, uri string) nats.JetStreamContext {
	t.Helper()
	nc := testnats.Connect(t, uri)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{
		Name: topology.Stream, Subjects: []string{"notifications.agent.>", topology.NotificationsBarrier}, Storage: nats.MemoryStorage,
		Metadata: map[string]string{
			topology.StreamIDMetadataKey:                      recoveredBefore,
			topology.RecoveryMetadataPrefix + recoveredBefore: `{"recovery_id":"earlier","previous_stream_id":"","stream_id":"` + recoveredBefore + `","restored_through":1}`,
		},
	})
	require.NoError(t, err)
	for range 3 {
		storeHead(t, js)
	}
	return js
}

func storeHead(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	_, err := js.Publish("notifications.agent.recovered", []byte("stored"))
	require.NoError(t, err)
}

func recoveredInfo(t *testing.T, js nats.JetStreamContext) (own map[string]string, last uint64) {
	t.Helper()
	info, err := js.StreamInfo(topology.Stream)
	require.NoError(t, err)
	own = maps.Clone(info.Config.Metadata)
	maps.DeleteFunc(own, func(key, _ string) bool { return strings.HasPrefix(key, topology.ServerMetadataPrefix) })
	return own, info.State.LastSeq
}

func recoveryConn(t *testing.T, uri string) *nats.Conn {
	t.Helper()
	nc := testnats.Connect(t, uri)
	t.Cleanup(nc.Close)
	return nc
}

// A recovery that keeps a surviving copy gives it a new identity with a record through the last
// sequence the copy held, whatever the store took after that and before the barrier. Its rerun in
// the same hold writes nothing, and a later hold's recovery adds a record beside the ones there.
func TestARecoveryThatKeepsACopyRecordsWhatTheCopyHeld(t *testing.T) {
	t.Parallel()
	uri, js := recoveredStream(t)
	nc := recoveryConn(t, uri)
	planted, _ := recoveredInfo(t, js)
	storeHead(t, js)

	kept := Recovery{Stream: topology.Stream, HoldID: "hold-1", RestoredThrough: 3, Kept: true}
	record, err := RecordRecovery(t.Context(), nc, kept)
	require.NoError(t, err)
	require.Equal(t, RecoveryRecord{"hold-1", recoveredBefore, record.StreamID, 3}, record)
	require.NotEqual(t, recoveredBefore, record.StreamID)
	want := maps.Clone(planted)
	want[topology.StreamIDMetadataKey] = record.StreamID
	want[topology.RecoveryMetadataPrefix+record.StreamID] =
		`{"recovery_id":"hold-1","previous_stream_id":"` + recoveredBefore + `","stream_id":"` + record.StreamID + `","restored_through":3}`
	held, last := recoveredInfo(t, js)
	require.Equal(t, want, held)
	require.EqualValues(t, 5, last, "want the head at 4 and the barrier at 5")

	again, err := RecordRecovery(t.Context(), nc, kept)
	require.NoError(t, err, "the rerun")
	require.Equal(t, record, again)
	held, last = recoveredInfo(t, js)
	require.Equal(t, want, held, "the rerun gave the copy a second identity")
	require.EqualValues(t, 5, last)

	kept.RestoredThrough = 4
	_, err = RecordRecovery(t.Context(), nc, kept)
	require.ErrorContains(t, err, "through 3")

	later, err := RecordRecovery(t.Context(), nc, Recovery{Stream: topology.Stream, HoldID: "hold-2", RestoredThrough: 5, Kept: true})
	require.NoError(t, err)
	require.Equal(t, record.StreamID, later.PreviousStreamID)
	held, _ = recoveredInfo(t, js)
	require.Contains(t, held, topology.RecoveryMetadataPrefix+record.StreamID)
	require.Contains(t, held, topology.RecoveryMetadataPrefix+recoveredBefore)
	require.Equal(t, later.StreamID, held[topology.StreamIDMetadataKey])
}

// The barrier decides whether the last sequence a recovery states is the stream's: after a restore
// it lands at the next sequence, or a write came between, and on a kept copy it lands above it.
func TestARecoveryWhoseBarrierLandsElsewhereWritesNoRecord(t *testing.T) {
	t.Parallel()
	for name, r := range map[string]Recovery{
		"a write after the restore":            {RestoredThrough: 2},
		"a restore stated past the stream":     {RestoredThrough: 4},
		"a kept copy stated past its last one": {RestoredThrough: 4, Kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri, js := recoveredStream(t)
			planted, _ := recoveredInfo(t, js)
			r.Stream, r.HoldID = topology.Stream, "hold-1"
			_, err := RecordRecovery(t.Context(), recoveryConn(t, uri), r)
			require.ErrorContains(t, err, "writers stay held")
			held, _ := recoveredInfo(t, js)
			require.Equal(t, planted, held)
		})
	}
}

// A record that reads back otherwise than it was written stops the recovery, so its hold's writers
// stay held. The hub here stores what a relay makes of the update.
func TestARecoveryStopsOnARecordThatReadsBackOtherwise(t *testing.T) {
	t.Parallel()
	for name, rewrite := range map[string]func(update []byte) []byte{
		"no record": func(update []byte) []byte {
			return bytes.Replace(update, []byte(`"envoy_recovery.`), []byte(`"envoy_unread.`), 1)
		},
		"another restored_through": func(update []byte) []byte {
			return bytes.ReplaceAll(update, []byte(`\"restored_through\":3`), []byte(`\"restored_through\":9`))
		},
		"the old identity": func(update []byte) []byte {
			before, after, _ := bytes.Cut(update, []byte(`"envoy_stream_id":"`))
			return slices.Concat(before, []byte(`"envoy_stream_id":"`+recoveredBefore), after[len(recoveredBefore):])
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri, _ := recoveredStream(t)
			relay := testnats.StartPublishRewriteRelayOn(t, uri, "$JS.API.STREAM.UPDATE."+topology.Stream, func(update []byte) ([]byte, error) {
				rewritten := rewrite(update)
				if bytes.Equal(rewritten, update) {
					return nil, fmt.Errorf("the update holds nothing to rewrite: %s", update)
				}
				return rewritten, nil
			})
			_, err := RecordRecovery(t.Context(), recoveryConn(t, relay.URL()), Recovery{Stream: topology.Stream, HoldID: "hold-1", RestoredThrough: 3})
			require.ErrorContains(t, err, "reads back")
		})
	}
}

// Where the hub's grant refuses the barrier, a recovery stops with no record and says so.
func TestARecoveryStopsWhereTheGrantRefusesItsBarrier(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: held.Publish, Deny: []string{topology.NotificationsBarrier}},
		Subscribe: testnats.GrantRules{Allow: held.Subscribe},
	}})
	js := plantRecovered(t, granted.AdminURL)
	planted, _ := recoveredInfo(t, js)
	nc, err := testnats.ConnectSeed(t, granted.URL(), seed, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(nc.Close)

	_, err = RecordRecovery(t.Context(), nc, Recovery{Stream: topology.Stream, HoldID: "hold-1", RestoredThrough: 3})
	var refusal *Refusal
	require.ErrorAs(t, err, &refusal)
	require.ErrorContains(t, err, "the hub's grant refuses the hold's barrier on "+topology.NotificationsBarrier)
	require.ErrorContains(t, err, "writers stay held")
	after, last := recoveredInfo(t, js)
	require.Equal(t, planted, after)
	require.EqualValues(t, 3, last)
}

// Catch-up reads the epoch and the sync's end from the context bucket's record, which this build
// does not write, so no recovery of it starts.
func TestNoRecoveryOfTheContextRecordsStarts(t *testing.T) {
	t.Parallel()
	require.NoError(t, RecoveryRefused(topology.Stream))
	require.ErrorContains(t, RecoveryRefused("KV_envoy_context_records"), "KV_envoy_context_records")
	for _, kept := range []bool{false, true} {
		var unconnected *nats.Conn
		_, err := RecordRecovery(context.Background(), unconnected, Recovery{Stream: "KV_envoy_context_records", HoldID: "hold-1", Kept: kept})
		var refusal *Refusal
		require.ErrorAs(t, err, &refusal)
		require.ErrorContains(t, err, "KV_envoy_context_records")
	}
}
