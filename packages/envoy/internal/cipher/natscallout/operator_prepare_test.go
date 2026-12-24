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

func TestThePrepareOperatorRaisesThresholdsAndWritesTheCohort(t *testing.T) {
	t.Parallel()
	r := newOperatorRig(t, nil)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	_, js := r.admin(t)
	r.makeStreams(t, 1, 16, 0)
	_, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Name: "session-a", AckPolicy: nats.AckExplicitPolicy, InactiveThreshold: time.Hour})
	require.NoError(t, err)
	operator := r.connectOperator(t, hourLong(operatorAccount))
	requireOperatorDecision(t, r.decisions.after(t, operatorName, 0), natsgrant.OperatorPhaseReleased)

	var info struct {
		Config map[string]any `json:"config"`
	}
	require.NoError(t, json.Unmarshal(succeeds(t, operator.Conn, "$JS.API.CONSUMER.INFO."+bus.Stream+".session-a", nil).raw, &info))
	info.Config["inactive_threshold"] = (2 * time.Hour).Nanoseconds()
	raise := map[string]any{"stream_name": bus.Stream, "config": info.Config, "action": "update"}
	subject := "$JS.API.CONSUMER.CREATE." + bus.Stream + ".session-a"
	operator.refused(t, subject, raise)

	r.setPhase(t, natsgrant.OperatorPhasePrepare)
	seen := r.decisions.count(operatorName)
	operator.reconnect(t)
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhasePrepare)
	succeeds(t, operator.Conn, subject, raise)
	consumer, err := js.ConsumerInfo(bus.Stream, "session-a")
	require.NoError(t, err)
	require.Equal(t, 2*time.Hour, consumer.Config.InactiveThreshold, "the prepare operator's update did not raise the threshold")

	operator.refused(t, "$JS.API.STREAM.DELETE."+kvBucket(bus.SessionBucket), nil)
	operator.refused(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+".x", nil)
	operator.refused(t, "$JS.API.STREAM.LIST", nil)
}

func TestThePrepareOperatorReadsEveryProtectedStream(t *testing.T) {
	t.Parallel()
	r := newOperatorRig(t, nil)
	testnats.Trace8440(t.Name(), "rig ready")
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	testnats.Trace8440(t.Name(), "phase released set")
	r.makeStreams(t, 1, 16, 0)
	testnats.Trace8440(t.Name(), "streams made")
	operator := r.connectOperator(t, hourLong(operatorAccount))
	testnats.Trace8440(t.Name(), "operator connected")
	requireOperatorDecision(t, r.decisions.after(t, operatorName, 0), natsgrant.OperatorPhaseReleased)
	testnats.Trace8440(t.Name(), "released decision read; refusals next")
	for _, bucket := range otherProtected {
		operator.refused(t, "$JS.API.STREAM.INFO."+kvBucket(bucket), nil)
	}
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
		r.setPhase(t, phase)
		seen := r.decisions.count(operatorName)
		operator.reconnect(t)
		requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), phase)
		for _, bucket := range otherProtected {
			msg, err := operator.Request("$JS.API.STREAM.INFO."+kvBucket(bucket), nil, 5*time.Second)
			require.NoError(t, err, "the %s operator's info of %s got no answer", phase, kvBucket(bucket))
			var answer apiAnswer
			require.NoError(t, json.Unmarshal(msg.Data, &answer))
			require.Nil(t, answer.Error, "the %s operator's info of %s: %s", phase, kvBucket(bucket), msg.Data)
		}
	}
}
