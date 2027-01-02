//go:build unix

package natscallout

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheReleasedOperatorReadsAndWritesNoStream(t *testing.T) {
	t.Parallel()
	r := newOperatorRig(t, nil)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	adminNC, js := r.admin(t)
	r.makeStreams(t, 20, 1024, 0)
	_, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Name: "session-a", AckPolicy: nats.AckExplicitPolicy, InactiveThreshold: time.Hour})
	require.NoError(t, err)

	operator := r.connectOperator(t, hourLong(operatorAccount))
	requireOperatorDecision(t, r.decisions.after(t, operatorName, 0), natsgrant.OperatorPhaseReleased)

	succeeds(t, operator.Conn, "$JS.API.INFO", nil)
	for _, stream := range append([]string{bus.Stream}, mapped(copiedBuckets, kvBucket)...) {
		succeeds(t, operator.Conn, "$JS.API.STREAM.INFO."+stream, nil)
	}
	var names struct {
		Consumers []string `json:"consumers"`
	}
	require.NoError(t, json.Unmarshal(succeeds(t, operator.Conn, "$JS.API.CONSUMER.NAMES."+bus.Stream, nil).raw, &names))
	require.Contains(t, names.Consumers, "session-a")
	succeeds(t, operator.Conn, "$JS.API.CONSUMER.INFO."+bus.Stream+".session-a", nil)

	snapshotVictim, measureVictim := putProtectedKey(t, js, "victim-snapshot"), putProtectedKey(t, js, "victim-measure")
	snapshot := map[string]any{"deliver_subject": snapshotVictim.subject, "no_consumers": true, "chunk_size": snapshotChunk}
	measure := map[string]any{"name": "ENVOY_MEASURE", "subjects": []string{"$JS.API.STREAM.INFO.ENVOY_MEASURE"}, "no_ack": true,
		"storage": "memory", "num_replicas": 1, "republish": map[string]any{"src": "$JS.API.STREAM.INFO.ENVOY_MEASURE", "dest": measureVictim.subject}}
	if err := operator.outcome(t, "$JS.API.STREAM.SNAPSHOT."+kvBucket(bus.CIStateBucket), snapshot); err != nil {
		t.Error(err)
	}
	if err := operator.outcome(t, "$JS.API.STREAM.CREATE.ENVOY_MEASURE", measure); err != nil {
		t.Error(err)
	}
	require.NoError(t, operator.Publish("$JS.API.STREAM.INFO.ENVOY_MEASURE", []byte("chosen by the released operator")))
	require.NoError(t, operator.FlushWithContext(testnats.Context(t)))
	snapshotVictim.checkUnchanged(t, js)
	measureVictim.checkUnchanged(t, js)
	if t.Failed() {
		t.FailNow()
	}
	absent := answered(t, operator.Conn, "$JS.API.STREAM.INFO.ENVOY_MEASURE", nil)
	require.NotNil(t, absent.Error, "ENVOY_MEASURE exists after the released operator's refused create: %s", absent.raw)
	require.Equal(t, 10059, absent.Error.ErrCode, "the info of the absent ENVOY_MEASURE: %s", absent.raw)

	states := streamConfig(t, adminNC, kvBucket(bus.CIStateBucket))
	for _, request := range []struct {
		subject string
		body    any
	}{
		{"$JS.API.STREAM.CREATE." + kvBucket(bus.CIStateBucket), states},
		{"$JS.API.STREAM.INFO." + kvBucket(bus.SessionBucket), nil},
		{"$JS.API.STREAM.CREATE." + kvBucket(bus.LegionAgentBucket), map[string]any{"name": kvBucket(bus.LegionAgentBucket)}},
		{"$JS.API.STREAM.UPDATE." + kvBucket(bus.CIStateBucket), states},
		{"$JS.API.STREAM.DELETE." + kvBucket(bus.CIStateBucket), nil},
		{"$JS.API.CONSUMER.CREATE." + bus.Stream + ".x", map[string]any{"stream_name": bus.Stream, "config": map[string]any{"name": "x"}}},
		{"$JS.API.STREAM.PURGE." + bus.Stream, nil},
		{"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES", map[string]any{"seq": 1}},
		{retiredHoldBucketKV, []byte("released")},
	} {
		operator.refused(t, request.subject, request.body)
	}
	info, err := js.StreamInfo(kvBucket(bus.CIStateBucket))
	require.NoError(t, err, "the released operator's refused delete removed %s", kvBucket(bus.CIStateBucket))
	require.EqualValues(t, 22, info.State.Msgs, "KV_envoy_ci_state holds other than its 20 entries and the two victim keys")
}
