package writerhold

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// streamConfigOf is stream's configuration as its STREAM.INFO on nc answers it, each setting kept
// as the server sent it.
func streamConfigOf(t *testing.T, nc *nats.Conn, stream string) map[string]json.RawMessage {
	t.Helper()
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	require.NoError(t, streams.Request(t.Context(), nc, "$JS.API.STREAM.INFO."+stream, nil, &info), "STREAM.INFO of %s", stream)
	return info.Config
}

// A protected stream that the server writes stops `hold set` at its preflight, which names the
// stream, the setting, and the command that removes it before the hold with the credential that
// holds its update: a republish that the topology service's own grant (natsgrant.Topology) set on
// KV_envoy_interests, on a hub whose auth service answers that grant whole (its
// BROKER_NATS_STREAMS_OPERATOR_MADE false), stops `hold set --workflow streams-census` naming
// KV_envoy_interests, the republish, `nats stream edit KV_envoy_interests --no-republish --force
// --inbox-prefix` with the topology service's inbox prefix, and the topology service's token: no
// serving grant, a listener's or Dispatch's, holds the update. What that command sends, as the same
// service (STREAM.INFO, then STREAM.UPDATE of the configuration it read without the republish),
// removes it, and the rerun `hold set --hold` is admitted. In that hold `streams census`, through
// StreamsCommand, updates ENVOY_MEASURE, a declared stream the preflight does not read, back to the
// build's configuration without its republish, and changes no stream the preflight reads.
func TestHoldSetNamesHowToRemoveAProtectedStreamsRepublish(t *testing.T) {
	t.Parallel()
	h := newHeldStackWith(t, holdtest.Options{StreamsNotOperatorMade: true})
	h.seedProtectedStreams()
	ctx := context.Background()
	interests := kvStreamPrefix + bus.InterestBucket
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		measure, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 3}), streamset.MeasureStream)
		require.True(t, ok)
		config := measure.Config
		config.RePublish = &nats.RePublish{Source: "envoy-measure.k", Destination: "plant.measure"}
		require.NoError(t, streams.Request(ctx, nc, "$JS.API.STREAM.CREATE."+streamset.MeasureStream, config, nil), "make %s republishing", streamset.MeasureStream)
	})

	topologyService, err := h.s.Connect(h.s.Cluster.URL(), h.s.TopologyCredential()...)
	require.NoError(t, err)
	config := streamConfigOf(t, topologyService, interests)
	config["republish"] = json.RawMessage(`{"src":"$KV.` + bus.InterestBucket + `.>","dest":"plant.interests.>"}`)
	require.NoError(t, streams.Request(ctx, topologyService, "$JS.API.STREAM.UPDATE."+interests, config, nil), "the topology service's own grant gives %s a republish", interests)

	code, _, stderr := h.run(actionSet, "--workflow", string(holdrecord.WorkflowStreamsCensus), "--reason", "a census over a republish")
	require.Equal(t, 1, code, "hold set over a protected stream's republish")
	require.Contains(t, stderr, "the protected stream "+interests+` has republish "$KV.`+bus.InterestBucket+`.> -> plant.interests.>"`)
	require.Contains(t, stderr, "nats stream edit "+interests+" --no-republish --force --inbox-prefix "+natsgrant.TopologyInbox)
	require.Contains(t, stderr, "the topology service's token through the auth service, while the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is false")
	require.Contains(t, stderr, "no client outside a hold can remove it, and a person decides")
	id := h.row().HoldID
	require.Equal(t, natsgrant.OperatorPhasePrepare, h.row().Phase, "the refused set moved the row")

	// What `nats stream edit KV_envoy_interests --no-republish --force --inbox-prefix ...` sends, as
	// the topology service.
	config = streamConfigOf(t, topologyService, interests)
	delete(config, "republish")
	require.NoError(t, streams.Request(ctx, topologyService, "$JS.API.STREAM.UPDATE."+interests, config, nil), "the topology service's own grant removes %s's republish", interests)
	topologyService.Close()

	code, _, _ = h.run(actionSet, "--hold", id, "--reason", "the republish is removed")
	require.Zero(t, code, "hold set after the republish's removal")

	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }
	code, _, _ = h.streamsRunWith(stub, noStores, "census", "--hold", id)
	require.Equal(t, 1, code, "the census before the family is converted")
	_, err = h.s.Records.PutCutover(ctx, "session", "done", id)
	require.NoError(t, err)
	code, stdout, _ := h.streamsRunWith(stub, noStores, "census", "--hold", id, "--family", "session")
	require.Equal(t, 1, code, "the census that found %s's republish", streamset.MeasureStream)
	require.Contains(t, stdout, "CHANGED "+streamset.MeasureStream+": updated back to the build's configuration, without republish")
	require.NotContains(t, stdout, "CHANGED "+interests, "the census changed a protected stream")
}

// The held operator's durable create on a consumer source's origin admits any name
// (natsgrant.OperatorPublish), since NATS matches * only as a whole token. A durable of another name
// a held connection makes on the origin of a test's source (testnats.SourceRows), delivering onto
// a protected subject, is a writer inside the server aimed at what the hold protects, and the
// writer census refuses it, naming the consumer and the subject. The control is the same durable
// delivering onto a subject no stream protects, which the writer census admits and the streams
// census removes (infra/streams' TestTheCensusRemovesAnotherDurableOnTheOrigin).
func TestTheHoldRefusesADurableOnTheOriginDeliveringOntoAProtectedSubject(t *testing.T) {
	t.Parallel()
	stores := testnats.SourceRows(1)
	adminSeed, adminKey := testnats.User(t)
	operatorSeed, operatorKey := testnats.User(t)
	grant := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	grant.Publish = natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, append(topology.Declared(), stores...))
	config := testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: operatorKey, Publish: grant.Publish, Subscribe: grant.Subscribe, PublishDeny: grant.PublishDeny},
	)
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	admin := testnats.Connect(t, url, testnats.SeedOption(t, adminSeed))
	declared := streamset.Declared(streamset.Settings{})
	for _, store := range stores {
		testnats.CreateStreamOn(t, admin, store.Config())
		declared = append(declared, streamset.Row(store, streamset.Settings{Replicas: 1}))
	}
	held := testnats.Connect(t, url, testnats.SeedOption(t, operatorSeed), nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	ctx := context.WithValue(t.Context(), declaredStreamsKey{}, declared)
	for _, row := range []struct {
		name, deliver string
		refused       bool
	}{
		{"control: onto a subject no stream protects", "_test_planted.deliver", false},
		{"onto a protected subject", "$KV.envoy_test_other.k", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			durable := nats.ConsumerConfig{Durable: "planted", DeliverSubject: row.deliver, AckPolicy: nats.AckNonePolicy}
			body := map[string]any{"stream_name": testnats.SourceOrigin, "config": durable, "action": "create"}
			require.NoError(t, streams.Request(ctx, held, "$JS.API.CONSUMER.DURABLE.CREATE."+testnats.SourceOrigin+".planted", body, nil),
				"the held grant refused a durable of another name on the origin")
			t.Cleanup(func() {
				require.NoError(t, streams.Request(context.Background(), admin, "$JS.API.CONSUMER.DELETE."+testnats.SourceOrigin+".planted", nil, nil))
			})
			_, err := TakeCensus(ctx, held, nil, nil)
			if !row.refused {
				require.NoError(t, err)
				return
			}
			requireRefusal(t, err, StepCensus, "planted", row.deliver)
		})
	}
}
