package streams_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// sourceStores are the rows of a consumer source (testnats.SourceRows) at one copy, a lone
// server's.
func sourceStores() []topology.Store { return testnats.SourceRows(1) }

// sourceRows are the rows of a consumer source (testnats.SourceRows) at replicas copies, as
// declared streams at that count: sourceRows(1) is sourceStores as declared streams.
func sourceRows(replicas int) []streamset.Stream {
	stores := testnats.SourceRows(replicas)
	rows := make([]streamset.Stream, len(stores))
	for i, store := range stores {
		rows[i] = streamset.Row(store, streamset.Settings{Replicas: replicas})
	}
	return rows
}

// testSource is the destination row's consumer source.
func testSource() topology.ConsumerSource { return *sourceStores()[1].ConsumerSource }

// heldGrant is the held operator's grant over the table with stores beside it
// (natsgrant.OperatorPublish): the source's rows add the durable create and info of every origin
// consumer. Their marked origin also adds message gets on both streams and publishes to the
// origin's head and sync keys.
func heldGrant(stores []topology.Store) natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish:   natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, append(topology.Declared(), stores...)),
		Subscribe: []string{natsgrant.OperatorInbox + ".>"},
	}
}

// heldContext bounds a held command a source test runs.
func heldContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// streamInfo is the admin's read of stream whole (streamset.Info), its sources with their
// consumers.
func (h *hub) streamInfo(t *testing.T, stream string) streamset.Info {
	t.Helper()
	info, found, err := streams.StreamInfo(t.Context(), h.admin, stream)
	require.NoError(t, err)
	require.True(t, found, "stream %s is missing", stream)
	return info
}

// setSources has the admin update the destination with sources in place of its own, every other
// setting kept.
func (h *hub) setSources(t *testing.T, sources []topology.WireSource) {
	t.Helper()
	info := h.streamInfo(t, testnats.SourceDestination)
	update := info.UpdateConfig(info.Config)
	update.Sources = sources
	require.NoError(t, streamset.StreamAPI(t.Context(), h.admin, "UPDATE", testnats.SourceDestination, update, nil))
}

// makeOriginConsumer has conn make config on the origin with one raw durable create, the create
// the held operator's grant names, and returns the error the server answers.
func makeOriginConsumer(t *testing.T, conn *natsgo.Conn, config natsgo.ConsumerConfig) error {
	t.Helper()
	body := reconcile.ConsumerRequest{Stream: testnats.SourceOrigin, Config: config, Action: "create"}
	return streams.Request(t.Context(), conn, "$JS.API.CONSUMER.DURABLE.CREATE."+testnats.SourceOrigin+"."+config.Durable, body, nil)
}

// sourceConsumers are the origin's consumers of the source's prefix by name, as the admin reads
// them.
func (h *hub) sourceConsumers(t *testing.T) map[string]natsgo.ConsumerConfig {
	t.Helper()
	consumers := map[string]natsgo.ConsumerConfig{}
	for info := range h.js.Consumers(testnats.SourceOrigin) {
		if strings.HasPrefix(info.Name, testnats.SourceConsumerPrefix) {
			consumers[info.Name] = info.Config
		}
	}
	return consumers
}

// sourceConfigs are the origin's consumers of the source's prefix by name, each one's
// configuration as the server's CONSUMER.LIST answer holds it, key by key, read by the admin: the
// keys nats.go's typed read drops (pause_until among them) stay.
func (h *hub) sourceConfigs(t *testing.T) map[string]map[string]json.RawMessage {
	t.Helper()
	var page struct {
		Total     int `json:"total"`
		Consumers []struct {
			Name   string                     `json:"name"`
			Config map[string]json.RawMessage `json:"config"`
		} `json:"consumers"`
	}
	require.NoError(t, streams.Request(t.Context(), h.admin, "$JS.API.CONSUMER.LIST."+testnats.SourceOrigin, map[string]int{"offset": 0}, &page))
	require.Len(t, page.Consumers, page.Total, "one page of CONSUMER.LIST does not hold every consumer of the origin")
	configs := map[string]map[string]json.RawMessage{}
	for _, consumer := range page.Consumers {
		if strings.HasPrefix(consumer.Name, testnats.SourceConsumerPrefix) {
			configs[consumer.Name] = consumer.Config
		}
	}
	return configs
}

// sourceState is what a command must leave of a consumer source: the destination's sources and
// the origin's consumers of the source's prefix, each as the server lists it (sourceConfigs), as
// JSON.
func (h *hub) sourceState(t *testing.T) string {
	t.Helper()
	state, err := json.Marshal(map[string]any{"sources": h.streamInfo(t, testnats.SourceDestination).ConfigSources, "consumers": h.sourceConfigs(t)})
	require.NoError(t, err)
	return string(state)
}

// requireFirstEpoch fails t unless the destination holds the first epoch's source and the origin
// the first epoch's consumer in the declared shape at replicas copies, its filter subjects among
// it, started at sequence 1.
func (h *hub) requireFirstEpoch(t *testing.T, replicas int) {
	t.Helper()
	source := testSource()
	require.Equal(t, []topology.WireSource{source.Source(1)}, h.streamInfo(t, testnats.SourceDestination).ConfigSources, "the destination's sources")
	consumers := h.sourceConsumers(t)
	consumer, ok := consumers[source.ConsumerName(1)]
	require.True(t, ok, "the origin holds no %s: %v", source.ConsumerName(1), slices.Sorted(maps.Keys(consumers)))
	require.Equal(t, uint64(1), consumer.OptStartSeq, "the first epoch's start")
	require.Equal(t, source.Filters(), consumer.FilterSubjects, "the first epoch's filter subjects")
	require.Empty(t, source.JudgeConsumers(1, consumers, replicas), "the first epoch's consumer is not the declared shape")
}

// atSecondEpoch moves the hub, whose rows update made, to the second epoch, as a restore of the
// destination would: the second epoch's consumer in the declared shape and the destination's
// source through it. The first epoch's consumer stays, a leftover.
func (h *hub) atSecondEpoch(t *testing.T) {
	t.Helper()
	source := testSource()
	require.NoError(t, makeOriginConsumer(t, h.admin, source.Consumer(2, h.streamInfo(t, testnats.SourceOrigin).State.LastSeq+1, 1)))
	h.setSources(t, []topology.WireSource{source.Source(2)})
}

// The held route, envoy-infra streams update as the operator under its held grant built from the
// rows, makes a consumer source as a make step. On a hub with neither stream it makes the origin
// and the destination, then the first epoch's consumer on the origin with one raw durable create,
// in the declared shape with its filter subjects and at sequence 1, then the destination's source
// through it; a second update finds nothing to do and sends no stream write. On a hub whose
// destination is there without its source it makes the origin, the consumer and the source, and
// on a fresh three-member cluster all four at three copies, the consumer once the origin's
// assignment holds them. It
// refuses a source that differs from the declaration, naming it, and leaves it. The control runs
// update under a held grant built from the same rows with the source taken off: the server refuses
// the durable create as a publish the grant does not hold, and the origin holds no consumer and
// the destination no source.
func TestHeldStreamsUpdateMakesADeclaredConsumerSource(t *testing.T) {
	t.Parallel()
	source := testSource()
	t.Run("on a hub with neither stream", func(t *testing.T) {
		t.Parallel()
		h := startHub(t, 1, heldGrant(sourceStores()))
		conn := h.connect(t, operatorInbox, nil)
		report, err := streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
		require.Len(t, report.Changes, 4, "%v", report.Lines())
		require.Equal(t, []streams.Finding{
			{Stream: testnats.SourceOrigin, What: "made"},
			{Stream: testnats.SourceDestination, What: "made"},
			{Stream: testnats.SourceOrigin, Consumer: source.ConsumerName(1), What: "made"},
		}, report.Changes[:3], "%v", report.Lines())
		require.True(t, strings.HasPrefix(report.Changes[3].What, "source added: "), "%v", report.Lines())
		h.requireFirstEpoch(t, 1)

		h.writes.Take(t)
		report, err = streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, []string{"CLEAN"}, report.Lines())
		require.Empty(t, h.writes.Take(t), "a second update sent a stream write")
	})
	t.Run("on a hub whose destination is there without its source", func(t *testing.T) {
		t.Parallel()
		h := startHub(t, 1, heldGrant(sourceStores()))
		destination := sourceRows(1)[1].Config
		_, err := h.js.AddStream(&destination)
		require.NoError(t, err)
		conn := h.connect(t, operatorInbox, nil)
		report, err := streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
		require.Contains(t, report.Changes, streams.Finding{Stream: testnats.SourceOrigin, Consumer: source.ConsumerName(1), What: "made"}, "%v", report.Lines())
		h.requireFirstEpoch(t, 1)
	})
	t.Run("on a fresh three-member cluster", func(t *testing.T) {
		t.Parallel()
		h := startHub(t, 3, heldGrant(testnats.SourceRows(topology.Replicas)))
		conn := h.connect(t, operatorInbox, nil)
		report, err := streams.UpdateRows(heldContext(t), conn, sourceRows(topology.Replicas), phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
		require.Contains(t, report.Changes, streams.Finding{Stream: testnats.SourceOrigin, Consumer: source.ConsumerName(1), What: "made"}, "%v", report.Lines())
		testnats.AwaitConsumerCopies(t, h.js, testnats.SourceOrigin, source.ConsumerName(1), topology.Replicas)
		h.requireFirstEpoch(t, topology.Replicas)
	})
	t.Run("a source that differs", func(t *testing.T) {
		t.Parallel()
		h := startHub(t, 1, heldGrant(sourceStores()))
		conn := h.connect(t, operatorInbox, nil)
		report, err := streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
		moved := source.Source(1)
		moved.SubjectTransforms = []natsgo.SubjectTransformConfig{moved.SubjectTransforms[0], {Source: moved.SubjectTransforms[1].Source, Destination: "test.context.moved"}}
		h.setSources(t, []topology.WireSource{moved})
		before := h.sourceState(t)
		report, err = streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
		requireFailureNaming(t, report, testnats.SourceDestination, "sources is ")
		require.Equal(t, before, h.sourceState(t), "update changed the source it refused")
	})
	t.Run("control: a held grant without the source's calls", func(t *testing.T) {
		t.Parallel()
		stores := sourceStores()
		stores[1].ConsumerSource = nil
		h := startHub(t, 1, heldGrant(stores))
		errs := make(chan error, 16)
		conn := h.connect(t, operatorInbox, errs)
		report, err := streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
		requireFailureNaming(t, report, testnats.SourceDestination, "make consumer "+source.ConsumerName(1))
		refused := false
		for len(errs) > 0 {
			err := <-errs
			refused = refused || (errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), "$JS.API.CONSUMER.DURABLE.CREATE."+testnats.SourceOrigin))
		}
		require.True(t, refused, "the server did not refuse the durable create as a publish the grant lacks")
		require.Empty(t, h.sourceConsumers(t), "the origin holds a consumer the grant could not make")
		require.Empty(t, h.streamInfo(t, testnats.SourceDestination).ConfigSources, "the destination holds a source")
	})
}

// sourceCensus is a census hub under the held grant built from the source's rows, with the
// declared set and the source's rows made, the source at the second epoch and the first epoch's
// consumer left on the origin; the operator's connection; and the census's declared set, the
// table's with the source's rows.
func sourceCensus(t *testing.T) (*census, *natsgo.Conn, []streamset.Stream) {
	t.Helper()
	c := startCensus(t, heldGrant(sourceStores()))
	conn := c.connect(t, operatorInbox, nil)
	report, err := streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	c.atSecondEpoch(t)
	return c, conn, append(streamset.Declared(streamset.Settings{}), sourceRows(1)...)
}

// requireNoSourceChange fails t on a change report names of the source's streams.
func requireNoSourceChange(t *testing.T, report streams.Report) {
	t.Helper()
	for _, change := range report.Changes {
		require.NotContains(t, []string{testnats.SourceOrigin, testnats.SourceDestination}, change.Stream, "a change of the source's streams: %v", report.Lines())
	}
}

// With the source at the second epoch and the first epoch's consumer left on the origin, the
// census is clean and removes and updates nothing, update is clean, and lower, lowering the
// destination's byte limit, sends that one update with the destination's source kept whole: the
// source, the second epoch's consumer and the leftover stay as they were. It is each command's
// over-strict control: the leftover, made by update's own create and judged as the server lists
// it, every key the server fills among it, is proved safe.
func TestTheCensusUpdateAndLowerKeepADeclaredConsumerSource(t *testing.T) {
	t.Parallel()
	c, conn, declared := sourceCensus(t)
	before := c.sourceState(t)
	require.Contains(t, c.sourceConsumers(t), testSource().ConsumerName(1), "the fixture holds no leftover")

	report, err := streams.CensusWithDeclared(heldContext(t), conn, c.input(), declared)
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	requireNoSourceChange(t, report)
	require.Equal(t, before, c.sourceState(t), "the census changed the source")

	report, err = streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())

	rows := sourceRows(1)
	rows[1].Config.MaxBytes = 512 << 10
	lowered, err := streams.LowerRows(heldContext(t), conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	changed := slices.ContainsFunc(lowered.Readings, func(reading streams.LowerReading) bool {
		return reading.Store == testnats.SourceDestination && reading.Changed
	})
	require.True(t, changed, "lower did not lower the destination: %+v", lowered.Readings)
	require.Equal(t, int64(512<<10), c.streamInfo(t, testnats.SourceDestination).Config.MaxBytes)
	require.Equal(t, before, c.sourceState(t), "lower changed the source")
}

// The first epoch's consumer as update's own raw durable create made it, read back from the linked
// nats-server's CONSUMER.LIST answer key by key, is a leftover proved safe once the source moves to
// the second epoch: every key the server lists for it, the ones it writes beside the request among
// them, is one a leftover may hold, at the value it holds (topology.ConsumerSource.JudgeLeftover).
// It is the create-and-read fixture of the leftover rules on the release the package links, 2.15.3,
// or 2.15.1 through writerhold/run_2151_race.sh, and it logs the answer. The control is the same
// answer with priority_groups beside it, a key no rule admits, which is unproved.
func TestALeftoverAsTheServerListsItIsProvedSafe(t *testing.T) {
	t.Parallel()
	c, _, _ := sourceCensus(t)
	source := testSource()
	name := source.ConsumerName(1)
	configs := c.sourceConfigs(t)
	listed, ok := configs[name]
	require.True(t, ok, "the origin holds no %s: %v", name, slices.Sorted(maps.Keys(configs)))
	request, err := json.Marshal(source.Consumer(1, 1, 1))
	require.NoError(t, err)
	var requested map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(request, &requested))
	var filled []string
	for key := range listed {
		if _, ok := requested[key]; !ok {
			filled = append(filled, key)
		}
	}
	slices.Sort(filled)
	answer, err := json.Marshal(listed)
	require.NoError(t, err)
	t.Logf("nats-server %s lists %s as %s; the keys beside the request's: %v", c.admin.ConnectedServerVersion(), name, answer, filled)

	sources := []topology.WireSource{source.Source(2)}
	require.Empty(t, source.JudgeLeftover(1, name, listed, sources), "the declared consumer as the server lists it is not proved safe")

	planted := maps.Clone(listed)
	planted["priority_groups"] = json.RawMessage(`["planted"]`)
	findings := source.JudgeLeftover(1, name, planted, sources)
	require.Len(t, findings, 1, "%v", findings)
	require.Equal(t, "priority_groups", findings[0].Setting, "%v", findings)
	require.Equal(t, uint64(1), findings[0].Leftover, "%v", findings)
}

// Each row plants one wrong case of a consumer source at the second epoch, beside the first
// epoch's leftover, on its own hub, and the census, update and lower each name it, by the
// destination, or the origin and its consumer, and leave it: the census removes and updates
// nothing of the source, update stops, and lower refuses before it sends any update; each reads the
// source back as the server lists it whole. The rows: another origin, consumer, deliver subject or
// transform, a source of its own filter subject or start, a second source, the second epoch's
// consumer in another shape, a consumer above the epoch, no consumer of the epoch, and no source,
// which update makes instead (TestHeldStreamsUpdateMakesADeclaredConsumerSource) and lower leaves
// to it. Then the leftovers, each named with its epoch and the setting that keeps it from being
// proved safe: the first epoch's consumer delivering to the second epoch's subject, with an
// inactive threshold, above the declared MaxAckPending, with a positive MaxDeliver (made again with
// explicit acks, since AckFlowControl refuses one), and paused, a key nats.go's typed read drops;
// and, with no source, the second epoch's consumer with an inactive threshold, a leftover too.
func TestTheCensusUpdateAndLowerReportEachWrongCaseOfAConsumerSource(t *testing.T) {
	t.Parallel()
	source := testSource()
	declaredWith := func(change func(*topology.WireSource)) func(t *testing.T, c *census) {
		return func(t *testing.T, c *census) {
			planted := source.Source(2)
			change(&planted)
			c.setSources(t, []topology.WireSource{planted})
		}
	}
	leftoverWith := func(epoch uint64, change func(*natsgo.ConsumerConfig)) func(t *testing.T, c *census) {
		return func(t *testing.T, c *census) {
			config := c.sourceConsumers(t)[source.ConsumerName(epoch)]
			change(&config)
			_, err := c.js.UpdateConsumer(testnats.SourceOrigin, &config)
			require.NoError(t, err)
		}
	}
	other := "$KV." + testnats.SourceOriginBucket + ".other"
	for _, row := range []struct {
		name             string
		plant            func(t *testing.T, c *census)
		stream, consumer string
		what             string
		made             bool
	}{
		{"another origin", declaredWith(func(s *topology.WireSource) { s.Name = "KV_envoy_test_other" }), testnats.SourceDestination, "", "sources is ", false},
		{"another consumer", declaredWith(func(s *topology.WireSource) { s.Consumer.Name = "other_2" }), testnats.SourceDestination, "", "sources is ", false},
		{"another deliver subject", declaredWith(func(s *topology.WireSource) { s.Consumer.DeliverSubject = testnats.SourceDeliverPrefix + ".9" }), testnats.SourceDestination, "", "sources is ", false},
		{"another transform", declaredWith(func(s *topology.WireSource) {
			s.SubjectTransforms = []natsgo.SubjectTransformConfig{s.SubjectTransforms[0], {Source: s.SubjectTransforms[1].Source, Destination: "test.context.moved"}}
		}), testnats.SourceDestination, "", "sources is ", false},
		{"a filter of its own", func(t *testing.T, c *census) {
			c.setSources(t, []topology.WireSource{{StreamSource: natsgo.StreamSource{Name: testnats.SourceOrigin, FilterSubject: "$KV." + testnats.SourceOriginBucket + ".h.sync"}}})
		}, testnats.SourceDestination, "", "sources is ", false},
		{"a start of its own", func(t *testing.T, c *census) {
			c.setSources(t, []topology.WireSource{{StreamSource: natsgo.StreamSource{Name: testnats.SourceOrigin, OptStartSeq: 5, SubjectTransforms: source.Transforms}}})
		}, testnats.SourceDestination, "", "sources is ", false},
		{"a second source", func(t *testing.T, c *census) {
			c.setSources(t, []topology.WireSource{source.Source(2), {StreamSource: natsgo.StreamSource{
				Name: testnats.SourceOrigin, SubjectTransforms: []natsgo.SubjectTransformConfig{{Source: other, Destination: "test.context.other"}},
			}}})
		}, testnats.SourceDestination, "", "declared none beside the declared source", false},
		{"another consumer shape", func(t *testing.T, c *census) {
			config := c.sourceConsumers(t)[source.ConsumerName(2)]
			config.MaxAckPending = 500
			_, err := c.js.UpdateConsumer(testnats.SourceOrigin, &config)
			require.NoError(t, err)
		}, testnats.SourceOrigin, source.ConsumerName(2), "max_ack_pending is 500", false},
		{"a consumer above the epoch", func(t *testing.T, c *census) {
			require.NoError(t, makeOriginConsumer(t, c.admin, source.Consumer(3, 1, 1)))
		}, testnats.SourceOrigin, source.ConsumerName(3), "epoch is 3", false},
		{"no consumer of the epoch", func(t *testing.T, c *census) {
			require.NoError(t, c.js.DeleteConsumer(testnats.SourceOrigin, source.ConsumerName(2)))
		}, testnats.SourceOrigin, source.ConsumerName(2), "missing", false},
		{"no source", func(t *testing.T, c *census) { c.setSources(t, nil) }, testnats.SourceDestination, "", "sources is none", true},
		{"a leftover delivering into the second epoch's source", leftoverWith(1, func(config *natsgo.ConsumerConfig) { config.DeliverSubject = source.DeliverSubject(2) }),
			testnats.SourceOrigin, source.ConsumerName(1), fmt.Sprintf("leftover of epoch 1: deliver_subject is %q", source.DeliverSubject(2)), false},
		{"a leftover with an inactive threshold", leftoverWith(1, func(config *natsgo.ConsumerConfig) { config.InactiveThreshold = time.Hour }),
			testnats.SourceOrigin, source.ConsumerName(1), "leftover of epoch 1: inactive_threshold is 3600000000000", false},
		{"a leftover above the declared MaxAckPending", leftoverWith(1, func(config *natsgo.ConsumerConfig) { config.MaxAckPending = source.MaxAckPending + 1 }),
			testnats.SourceOrigin, source.ConsumerName(1), fmt.Sprintf("leftover of epoch 1: max_ack_pending is %d", source.MaxAckPending+1), false},
		{"a leftover with a positive MaxDeliver", func(t *testing.T, c *census) {
			config := source.Consumer(1, 1, 1)
			config.AckPolicy, config.MaxDeliver = natsgo.AckExplicitPolicy, 5
			require.NoError(t, c.js.DeleteConsumer(testnats.SourceOrigin, config.Durable))
			require.NoError(t, makeOriginConsumer(t, c.admin, config))
		}, testnats.SourceOrigin, source.ConsumerName(1), "leftover of epoch 1: max_deliver is 5", false},
		{"a paused leftover", func(t *testing.T, c *census) {
			pause := map[string]time.Time{"pause_until": time.Now().Add(time.Hour).UTC()}
			require.NoError(t, streams.Request(t.Context(), c.admin, "$JS.API.CONSUMER.PAUSE."+testnats.SourceOrigin+"."+source.ConsumerName(1), pause, nil))
		}, testnats.SourceOrigin, source.ConsumerName(1), "leftover of epoch 1: pause_until is ", false},
		{"no source, and a leftover with an inactive threshold", func(t *testing.T, c *census) {
			c.setSources(t, nil)
			leftoverWith(2, func(config *natsgo.ConsumerConfig) { config.InactiveThreshold = time.Hour })(t, c)
		}, testnats.SourceOrigin, source.ConsumerName(2), "leftover of epoch 2: inactive_threshold is 3600000000000", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, conn, declared := sourceCensus(t)
			row.plant(t, c)
			before := c.sourceState(t)
			named := func(report streams.Report) {
				t.Helper()
				if row.consumer != "" {
					requireConsumerFailure(t, report, row.stream, row.consumer, row.what)
					return
				}
				requireFailureNaming(t, report, row.stream, row.what)
			}

			report, err := streams.CensusWithDeclared(heldContext(t), conn, c.input(), declared)
			require.NoError(t, err)
			named(report)
			requireNoSourceChange(t, report)
			require.Equal(t, before, c.sourceState(t), "the census changed the source")
			if row.made {
				return
			}

			report, err = streams.UpdateRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
			require.NoError(t, err)
			require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
			if row.consumer == "" {
				requireFailureNaming(t, report, row.stream, strings.TrimPrefix(row.what, "declared "))
			} else {
				named(report)
			}
			requireNoSourceChange(t, report)
			require.Equal(t, before, c.sourceState(t), "update changed the source")

			_, err = streams.LowerRows(heldContext(t), conn, sourceRows(1), phase(natsgrant.OperatorPhaseHeld))
			require.ErrorIs(t, err, streams.ErrLowerRefused)
			prefix := row.stream + ": "
			if row.consumer != "" {
				prefix = row.stream + " consumer " + row.consumer + ": "
			}
			require.ErrorContains(t, err, prefix)
			require.ErrorContains(t, err, row.what)
			require.Equal(t, before, c.sourceState(t), "lower changed the source")
		})
	}
}

// The held operator's durable create admits any name on the origin, since NATS matches * only as
// a whole token. A durable of another name the held connection makes there, delivering onto a
// subject no stream captures, stores nothing in any stream while a client takes its deliveries,
// and the census removes it, naming it. The writer hold's census refuses one that delivers onto a
// protected subject (writerhold's TestTheHoldRefusesADurableOnTheOriginDeliveringOntoAProtectedSubject).
func TestTheCensusRemovesAnotherDurableOnTheOrigin(t *testing.T) {
	t.Parallel()
	c, conn, declared := sourceCensus(t)
	const deliver = "_test_planted.deliver"
	deliveries, err := c.admin.SubscribeSync(deliver)
	require.NoError(t, err)
	require.NoError(t, c.admin.FlushWithContext(testnats.Context(t)))
	planted := natsgo.ConsumerConfig{Durable: "planted", DeliverSubject: deliver, AckPolicy: natsgo.AckNonePolicy, DeliverPolicy: natsgo.DeliverAllPolicy}
	require.NoError(t, makeOriginConsumer(t, conn, planted), "the held grant refused a durable of another name on the origin")
	counts := func() map[string]uint64 {
		counted := map[string]uint64{}
		for info := range c.js.Streams() {
			counted[info.Config.Name] = info.State.Msgs
		}
		return counted
	}
	before := counts()
	kv, err := c.js.KeyValue(testnats.SourceOriginBucket)
	require.NoError(t, err)
	_, err = kv.Put("planted", []byte("record"))
	require.NoError(t, err)
	msg, err := deliveries.NextMsg(30 * time.Second)
	require.NoError(t, err, "the planted durable delivered nothing")
	require.Equal(t, "$KV."+testnats.SourceOriginBucket+".planted", msg.Subject)
	after := counts()
	before[testnats.SourceOrigin]++
	require.Equal(t, before, after, "a stream but the origin stored the planted durable's delivery")

	report, err := streams.CensusWithDeclared(heldContext(t), conn, c.input(), declared)
	require.NoError(t, err)
	requireConsumerFailure(t, report, testnats.SourceOrigin, "planted", "matches no declared consumer")
	require.Contains(t, report.Changes, streams.Finding{Stream: testnats.SourceOrigin, Consumer: "planted", What: "removed"})
	_, err = c.js.ConsumerInfo(testnats.SourceOrigin, "planted")
	require.ErrorIs(t, err, natsgo.ErrConsumerNotFound, "the census left the planted durable")
}
