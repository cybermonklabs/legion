package streams_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// asked is a connection that keeps each request's subject, in order, and answers a request with
// refuse's answer, sending the hub none, where refuse gives one.
type asked struct {
	*natsgo.Conn
	subjects []string
	refuse   func(subject string) []byte
}

func (a *asked) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	a.subjects = append(a.subjects, subject)
	if a.refuse != nil {
		if answer := a.refuse(subject); answer != nil {
			return &natsgo.Msg{Data: answer}, nil
		}
	}
	return a.Conn.RequestWithContext(ctx, subject, data)
}

func (a *asked) deletes() []string {
	return slices.DeleteFunc(slices.Clone(a.subjects), func(subject string) bool {
		return !strings.HasPrefix(subject, "$JS.API.CONSUMER.DELETE.") && !strings.HasPrefix(subject, "$JS.API.STREAM.DELETE.")
	})
}

// moving answers each update of the notification stream as nats-server does while it moves the stream.
func moving(subject string) []byte {
	if subject != "$JS.API.STREAM.UPDATE."+bus.Stream {
		return nil
	}
	return []byte(`{"error":{"code":500,"err_code":10052,"description":"stream move already in progress"}}`)
}

func (c *census) consumer(t *testing.T, stream string, config natsgo.ConsumerConfig) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := c.js.AddConsumer(stream, &config)
	require.NoError(t, err)
	return info
}

// atInterest puts the notification stream at interest retention, as a session listener does.
func (c *census) atInterest(t *testing.T) {
	t.Helper()
	info, err := c.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	info.Config.Retention = natsgo.InterestPolicy
	_, err = c.js.UpdateStream(&info.Config)
	require.NoError(t, err)
}

func (c *census) stored(t *testing.T, stream string) uint64 {
	t.Helper()
	info, err := c.js.StreamInfo(stream)
	require.NoError(t, err)
	return info.State.Msgs
}

// The census deletes a consumer no declaration names only on a stream whose live retention is
// limits, and records the delete as a change, so the run is clean. On intake's delivery stream, at
// its row's interest retention, it leaves one with why, and every message stays. A declared consumer
// of another configuration it leaves and names on either retention. No delete reaches a consumer of
// KV_envoy_context_records, whatever its name.
//
// Controls: a census that deletes on every retention, which takes the message only the interest
// stream's stray consumer covers; one that deletes a declared consumer of another configuration; one
// that records the delete as a failure.
func TestHeldStreamsCensusDeletesOnlyOnALimitsStream(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	const contextRecords = "KV_envoy_context_records"
	declared := append(streamset.Declared(streamset.Settings{Replicas: 1}), streamset.Stream{Name: contextRecords, Protected: true})
	_, err := c.js.AddStream(&natsgo.StreamConfig{Name: contextRecords, Subjects: []string{"$KV.envoy_context_records.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	stray := natsgo.ConsumerConfig{Durable: "stray", AckPolicy: natsgo.AckExplicitPolicy}
	c.consumer(t, topology.CIEventsStream, stray)
	kept := map[string][]*natsgo.ConsumerInfo{
		contextRecords:          {c.consumer(t, contextRecords, stray)},
		topology.CIEventsStream: {c.consumer(t, topology.CIEventsStream, natsgo.ConsumerConfig{Durable: topology.ClickHouseCIDurable, FilterSubject: "notifications.ci.other.>", AckPolicy: natsgo.AckExplicitPolicy})},
		topology.IntakeDeliveriesStream: {
			c.consumer(t, topology.IntakeDeliveriesStream, natsgo.ConsumerConfig{Durable: topology.IntakeGitHubDurable, AckPolicy: natsgo.AckAllPolicy, FilterSubject: topology.IntakeGitHubSubjects}),
			c.consumer(t, topology.IntakeDeliveriesStream, natsgo.ConsumerConfig{Durable: "stray", AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: topology.IntakeSlackSubjects}),
		},
	}
	_, err = c.js.Publish(strings.TrimSuffix(topology.IntakeSlackSubjects, ">")+"only-the-stray-wants-it", []byte("delivery"))
	require.NoError(t, err)
	require.EqualValues(t, 1, c.stored(t, topology.IntakeDeliveriesStream))
	for stream, consumers := range kept {
		for i, made := range consumers {
			consumers[i], err = c.js.ConsumerInfo(stream, made.Name)
			require.NoError(t, err)
		}
	}
	conn := &asked{Conn: c.connect(t, operatorInbox, nil)}

	report, err := streams.CensusWithDeclared(t.Context(), conn, c.input(), declared)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.CONSUMER.DELETE." + topology.CIEventsStream + ".stray"}, conn.deletes())
	requireFinding(t, report.Changes, topology.CIEventsStream, "stray", "removed: its name matches no declared consumer")
	require.Len(t, report.Changes, 1)
	requireFinding(t, report.Left, contextRecords, "stray", "matches no declared consumer")
	requireFinding(t, report.Left, topology.CIEventsStream, topology.ClickHouseCIDurable, "its filter subjects are")
	requireFinding(t, report.Left, topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable, "its ack policy is")
	requireFinding(t, report.Left, topology.IntakeDeliveriesStream, "stray", "Interest retention")
	for stream, consumers := range kept {
		for _, before := range consumers {
			c.requireConsumerKept(t, stream, before)
		}
	}
	require.EqualValues(t, 1, c.stored(t, topology.IntakeDeliveriesStream), "the census lost the message only the stray consumer covers")
}

// Dispatch's durable of the CI repair answers and the webhook listener's, each made by its whole
// configuration, stay in place under the census, which declares both. Control: a census whose
// declared consumers leave one out deletes it on the notification stream at limits retention, and
// leaves it, named, where the stream stands at interest.
func TestTheCensusKeepsTheDurablesOfTheCIRepairAnswers(t *testing.T) {
	for _, config := range []natsgo.ConsumerConfig{
		bus.ListenerCIRepairsDurableConfig(),
		{Durable: bus.DispatchCINotificationsDurable, FilterSubject: contracts.GithubCIRepairFilter(), AckPolicy: natsgo.AckExplicitPolicy},
	} {
		t.Run(config.Durable, func(t *testing.T) {
			t.Parallel()
			c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
			before := c.consumer(t, bus.Stream, config)
			conn := &asked{Conn: c.connect(t, operatorInbox, nil), refuse: moving}

			report, err := streams.Census(t.Context(), conn, c.input())
			require.NoError(t, err)
			require.Equal(t, []string{"CLEAN"}, report.Lines())
			c.requireConsumerKept(t, bus.Stream, before)

			undeclared := c.input()
			undeclared.Consumers = slices.DeleteFunc(undeclared.Consumers, func(shape streams.ConsumerShape) bool { return shape.Name == config.Durable })
			c.atInterest(t)
			report, err = streams.Census(t.Context(), conn, undeclared)
			require.NoError(t, err)
			require.Empty(t, report.Changes)
			requireFinding(t, report.Left, bus.Stream, config.Durable, "matches no declared consumer")
			c.requireConsumerKept(t, bus.Stream, before)

			conn.refuse = nil
			report, err = streams.Census(t.Context(), conn, undeclared)
			require.NoError(t, err)
			requireFinding(t, report.Changes, bus.Stream, config.Durable, "removed: its name matches no declared consumer")
			require.NotContains(t, c.consumers(t, bus.Stream), config.Durable)
		})
	}
}

// Where the notification stream stands at interest retention, the census's first write to it, before
// it reads or deletes a consumer of it, is an update that sets limits, so a consumer's delete then
// takes no message. The run is clean and pages the setting that moved the stream. Where the hub
// refuses the update the census deletes nothing on that stream, still judges every other, and fails;
// the rerun makes the change. Where the hub makes it and the read back fails, the census records the
// change, deletes nothing on the stream and is UNKNOWN.
//
// Controls: a census that lists the consumers first; one that deletes at interest, which loses the
// message only the stray consumer covers; one that goes on as clean over the refusal.
func TestTheCensusSetsTheNotificationStreamToLimitsFirst(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	for _, name := range []string{bus.ListenerDurable("hub"), c.listenerFresh, sessionConsumer} {
		require.NoError(t, c.js.DeleteConsumer(bus.Stream, name))
	}
	c.consumer(t, bus.Stream, natsgo.ConsumerConfig{Durable: "stray", FilterSubject: "notifications.team.>", AckPolicy: natsgo.AckExplicitPolicy})
	c.consumer(t, topology.CIEventsStream, natsgo.ConsumerConfig{Durable: "stray", AckPolicy: natsgo.AckExplicitPolicy})
	c.atInterest(t)
	_, err := c.js.Publish("notifications.team.only-the-stray-wants-it", []byte("event"))
	require.NoError(t, err)
	require.EqualValues(t, 1, c.stored(t, bus.Stream))
	conn := &asked{Conn: c.connect(t, operatorInbox, nil), refuse: moving}

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, bus.Stream, "", "stream move already in progress")
	requireFinding(t, report.Left, bus.Stream, "stray", "matches no declared consumer")
	requireFinding(t, report.Changes, topology.CIEventsStream, "stray", "removed")
	require.Equal(t, []string{"$JS.API.CONSUMER.DELETE." + topology.CIEventsStream + ".stray"}, conn.deletes())
	require.Contains(t, c.consumers(t, bus.Stream), "stray")

	conn.refuse, conn.subjects = nil, nil
	report, err = streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Changes, bus.Stream, "", "set retention from Interest to Limits")
	requireFinding(t, report.Changes, bus.Stream, "stray", "removed")
	requireFinding(t, report.Pages, bus.Stream, "", bus.NotificationsRetentionEnvVar)
	require.Less(t, slices.Index(conn.subjects, "$JS.API.STREAM.UPDATE."+bus.Stream), slices.Index(conn.subjects, "$JS.API.CONSUMER.LIST."+bus.Stream),
		"the census read the consumers before it set the retention: %v", conn.subjects)
	info, err := c.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, natsgo.LimitsPolicy, info.Config.Retention)
	require.EqualValues(t, 1, info.State.Msgs, "the census lost the message only the stray consumer covered")

	c.consumer(t, bus.Stream, natsgo.ConsumerConfig{Durable: "stray", AckPolicy: natsgo.AckExplicitPolicy})
	c.atInterest(t)
	updated := false
	conn.subjects, conn.refuse = nil, func(subject string) []byte {
		updated = updated || subject == "$JS.API.STREAM.UPDATE."+bus.Stream
		if !updated || subject != "$JS.API.STREAM.INFO."+bus.Stream {
			return nil
		}
		return []byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
	}
	report, err = streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Failures)
	requireFinding(t, report.Changes, bus.Stream, "", "set retention from Interest to Limits")
	requireFinding(t, report.Left, bus.Stream, "stray", "not read at limits")
	require.Empty(t, conn.deletes())
}

// The OSS Verify runner's durable takes the filters its Job chooses, but none that reads a private
// family. On limits retention the census deletes one that does, a change that names the filter and
// the family, once the report holds the consumer's info, and pages. Where the notification stream
// stays at interest it leaves the durable, named the same way, and pages. One that reads no private
// family it keeps. A consumer with no filter reads every family.
//
// Controls: a census that never compares the durable's filters; one that deletes it at interest.
func TestTheCensusDeletesAnOSSVFindDurableThatReadsAPrivateFamily(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	conn := &asked{Conn: c.connect(t, operatorInbox, nil), refuse: moving}
	durable := func(filters ...string) natsgo.ConsumerConfig {
		return natsgo.ConsumerConfig{Durable: natsgrant.OSSVFindDurable, FilterSubjects: filters, AckPolicy: natsgo.AckExplicitPolicy}
	}
	family := topology.PrivateFamilies()[0]
	filter := strings.TrimSuffix(family, ">") + "example"

	before := c.consumer(t, bus.Stream, durable("notifications.github.>", filter))
	c.atInterest(t)
	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, conn.deletes())
	for _, findings := range [][]streams.Finding{report.Left, report.Pages} {
		requireFinding(t, findings, bus.Stream, natsgrant.OSSVFindDurable, filter)
		requireFinding(t, findings, bus.Stream, natsgrant.OSSVFindDurable, family)
	}
	c.requireConsumerKept(t, bus.Stream, before)

	conn.refuse = nil
	for _, filters := range [][]string{{"notifications.github.>", filter}, nil} {
		if filters == nil {
			c.consumer(t, bus.Stream, durable())
		}
		conn.subjects = nil
		report, err = streams.Census(t.Context(), conn, c.input())
		require.NoError(t, err)
		require.Zero(t, report.ExitCode(), "%v", report.Lines())
		for _, findings := range [][]streams.Finding{report.Changes, report.Pages} {
			requireFinding(t, findings, bus.Stream, natsgrant.OSSVFindDurable, family)
		}
		require.Len(t, report.Infos, 1)
		var info natsgo.ConsumerInfo
		require.NoError(t, json.Unmarshal([]byte(report.Infos[0].What), &info))
		require.Equal(t, natsgrant.OSSVFindDurable, info.Name)
		require.ElementsMatch(t, filters, info.Config.FilterSubjects)
		read := slices.Index(conn.subjects, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+natsgrant.OSSVFindDurable)
		require.GreaterOrEqual(t, read, 0)
		require.Less(t, read, slices.Index(conn.subjects, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+natsgrant.OSSVFindDurable))
		require.NotContains(t, c.consumers(t, bus.Stream), natsgrant.OSSVFindDurable)
	}

	before = c.consumer(t, bus.Stream, durable("notifications.github.>"))
	report, err = streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	require.Empty(t, report.Pages)
	c.requireConsumerKept(t, bus.Stream, before)
}

// The census leaves a stream of the retired list, its durable and its messages alone, and says so,
// and so it does where the table declares a stream of that name, whose row has no such durable. Only
// another consumer of the declared stream is deleted. Control: with the name off the list the same
// stream is an undeclared one, a failure the census removes.
func TestTheCensusLeavesARetiredStreamAlone(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	retired := topology.RetiredStream{Name: cievidence.RevisionsStream, Consumers: []string{cievidence.DispatchDurable}, MaxBytes: 1 << 20, Replicas: 1}
	config := natsgo.StreamConfig{Name: retired.Name, Subjects: []string{cievidence.RevisionsSubjects}, Storage: natsgo.MemoryStorage}
	_, err := c.js.AddStream(&config)
	require.NoError(t, err)
	durable := c.consumer(t, retired.Name, natsgo.ConsumerConfig{Durable: retired.Consumers[0], AckPolicy: natsgo.AckExplicitPolicy})
	_, err = c.js.Publish(cievidence.RevisionsSubjectPrefix+"example", []byte("revision"))
	require.NoError(t, err)
	durable, err = c.js.ConsumerInfo(retired.Name, durable.Name)
	require.NoError(t, err)
	conn := &asked{Conn: c.connect(t, operatorInbox, nil)}
	in := c.input()
	in.Retired = []topology.RetiredStream{retired}
	kept := func(report streams.Report) {
		t.Helper()
		require.Zero(t, report.ExitCode(), "%v", report.Lines())
		c.requireConsumerKept(t, retired.Name, durable)
		require.EqualValues(t, 1, c.stored(t, retired.Name))
	}

	report, err := streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	kept(report)
	require.Empty(t, conn.deletes())
	requireFinding(t, report.Left, retired.Name, "", "retired")

	c.consumer(t, retired.Name, natsgo.ConsumerConfig{Durable: "stray", AckPolicy: natsgo.AckExplicitPolicy})
	declared := append(streamset.Declared(streamset.Settings{Replicas: 1}), streamset.Stream{Name: retired.Name, Protected: true, Config: config})
	report, err = streams.CensusWithDeclared(t.Context(), conn, in, declared)
	require.NoError(t, err)
	kept(report)
	require.Equal(t, []string{"$JS.API.CONSUMER.DELETE." + retired.Name + ".stray"}, conn.deletes())

	in.Retired = []topology.RetiredStream{}
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireFinding(t, report.Failures, retired.Name, "", "undeclared")
	_, err = c.js.StreamInfo(retired.Name)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound)
}
