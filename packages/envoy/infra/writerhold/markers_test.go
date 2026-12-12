package writerhold

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestHoldRefusesAProtectedStoreWithSubjectDeleteMarkers shows the hold's three reads of a
// protected store that the server writes with no client, on a store with subject_delete_marker_ttl:
// a client holding STREAM.UPDATE of the copied bucket KV_envoy_sessions (the topology service's,
// while streams are not operator-made; the hub's admin here) sets it before the hold, and
// nats-server then stores a delete marker in the bucket, with no client, each time it removes a
// key's last record by age. The preflight, under exactly the prepare grant, the census and the
// postcheck, each under exactly the held grant, refuse the bucket, naming it and the setting.
// A marker TTL needs allow_msg_ttl, which nats-server turns on with it, and the hold refuses an
// enabled allow_msg_ttl that the store's declaration does not name before it reads the store's
// server writes. So the test declares allow_msg_ttl for the bucket on its own context: the only
// finding left is the marker TTL's, and the missing-classification control reaches it.
// Control first: with no marker TTL, the preflight and the postcheck pass. The missing-
// classification control reads the same marker-enabled bucket with a classification that omits
// subject_delete_marker_ttl (classifyServerWrites without it), and the preflight, the census and
// the postcheck each let it through. It is not parallel, since it replaces classifyServerWrites.
func TestHoldRefusesAProtectedStoreWithSubjectDeleteMarkers(t *testing.T) {
	sessions := kvStreamPrefix + bus.SessionBucket
	declared := slices.Clone(streamset.Declared(streamset.Settings{}))
	row := slices.IndexFunc(declared, func(stream streamset.Stream) bool { return stream.Config.Name == sessions })
	require.GreaterOrEqual(t, row, 0, "%s has no declared row", sessions)
	declared[row].Config.AllowMsgTTL = true
	ctx := context.WithValue(t.Context(), declaredStreamsKey{}, declared)
	hub := startGrantHub(t)
	_, js, legacy := hub.admin(t)
	seedProtected(t, legacy)
	prepare := hub.operator(t, natsgrant.OperatorPhasePrepare)
	held := hub.operator(t, natsgrant.OperatorPhaseHeld)

	step1, err := ReadProtectedStreams(ctx, prepare, nil)
	require.NoError(t, err, "the preflight with no marker TTL")
	_, err = Postcheck(ctx, held, step1, nil)
	require.NoError(t, err, "the postcheck with no marker TTL")

	updateStream(t, js, sessions, func(config *jetstream.StreamConfig) { config.SubjectDeleteMarkerTTL = 30 * time.Second })
	info, found, err := StreamInfo(ctx, held, sessions)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 30*time.Second, info.Config.SubjectDeleteMarkerTTL, "the server kept no marker TTL on %s", sessions)

	_, err = ReadProtectedStreams(ctx, prepare, nil)
	requireRefusal(t, err, StepPreflight, sessions, "subject_delete_marker_ttl 30s", "no command removes subject_delete_marker_ttl")
	t.Logf("the preflight: %v", err)
	_, err = TakeCensus(ctx, held, nil, nil)
	requireRefusal(t, err, StepCensus, sessions, "subject_delete_marker_ttl 30s")
	t.Logf("the census: %v", err)
	_, err = Postcheck(ctx, held, step1, nil)
	requireRefusal(t, err, StepPostcheck, sessions, "subject_delete_marker_ttl 30s")
	t.Logf("the postcheck: %v", err)

	// Missing-classification control: the hold's classification without subject_delete_marker_ttl.
	classifyServerWrites = func(info streamset.Info) []streamset.ServerWrite {
		return slices.DeleteFunc(streamset.ServerWrites(info), func(write streamset.ServerWrite) bool {
			return write.Setting == streamset.SettingSubjectDeleteMarkerTTL
		})
	}
	t.Cleanup(func() { classifyServerWrites = streamset.ServerWrites })
	missed, err := ReadProtectedStreams(ctx, prepare, nil)
	require.NoError(t, err, "control: the preflight without the classification")
	_, err = TakeCensus(ctx, held, nil, nil)
	require.NoError(t, err, "control: the census without the classification")
	_, err = Postcheck(ctx, held, missed, nil)
	require.NoError(t, err, "control: the postcheck without the classification")
	t.Logf("control: without subject_delete_marker_ttl in the classification, the preflight, the census and the postcheck each pass %s", sessions)
}
