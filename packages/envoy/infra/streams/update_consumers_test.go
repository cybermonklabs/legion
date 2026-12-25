package streams_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// updateHub is a lone server on which update has nothing left to change but what a test sets: every
// declared store at one copy, ENVOY_MEASURE among them, each with its declared consumers but
// clickhouse-notifications.
type updateHub struct {
	*hub
	conn     *natsgo.Conn
	declared []streamset.Stream
}

func startUpdateHub(t *testing.T, grant natsgrant.Permissions) *updateHub {
	t.Helper()
	u := &updateHub{hub: startHub(t, 1, grant), declared: streamset.Declared(streamset.Settings{Replicas: 1})}
	u.makeDeclared(t, streamset.Settings{Replicas: 1})
	report, err := heldUpdate(t.Context(), u.admin, u.declared)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	u.conn = u.connect(t, operatorInbox, nil)
	u.writes.Take(t)
	return u
}

func (u *updateHub) update(t *testing.T, in streams.UpdateInput) streams.Report {
	t.Helper()
	report, err := streams.Update(t.Context(), u.conn, in)
	require.NoError(t, err)
	t.Logf("%s", strings.Join(append(report.Lines(), "PAGES"), "\n"))
	for _, page := range report.Pages {
		t.Log(page)
	}
	return report
}

// change updates stream as the hub's admin, and takes that write from the watch.
func (u *updateHub) change(t *testing.T, stream string, change func(*natsgo.StreamConfig)) {
	t.Helper()
	info, err := u.js.StreamInfo(stream)
	require.NoError(t, err)
	change(&info.Config)
	_, err = u.js.UpdateStream(&info.Config)
	require.NoError(t, err, "change %s", stream)
	u.writes.Take(t)
}

// calls watches the requests on subject until the test ends, and answers each since the last take.
func (u *updateHub) calls(t *testing.T, subject string) (take func() []string) {
	t.Helper()
	sub, err := u.admin.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, u.admin.Flush())
	return func() []string {
		require.NoError(t, u.admin.Flush())
		var subjects []string
		for {
			msg, err := sub.NextMsg(100 * time.Millisecond)
			if err != nil {
				return subjects
			}
			subjects = append(subjects, msg.Subject)
		}
	}
}

func (u *updateHub) row(t *testing.T, name string) topology.Store {
	t.Helper()
	stream, ok := streamset.Find(u.declared, name)
	require.True(t, ok, "%s is not declared", name)
	return *stream.Row
}

func (u *updateHub) consumer(t *testing.T, stream, durable string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := u.js.ConsumerInfo(stream, durable)
	require.NoError(t, err, "%s on %s", durable, stream)
	return info
}

var clickHouseOwed = topologyrecord.Owed{Store: bus.Stream, Consumer: topology.ClickHouseNotificationsDurable, Reason: topologyrecord.ReasonTopologyJob}

// The held update makes each declared consumer the hub lacks, with its declared settings and so from
// its declared start, under the grant the table gives the held operator. It sends no create of
// clickhouse-notifications, though the grant holds its subject, nor of a consumer whose create the
// grant lacks: each is owed to the topology Job, and the run ends passed. A rerun changes nothing.
//
// Controls: an update that drops its rows' consumers; one that sends every missing consumer's create.
func TestHeldStreamsUpdateMakesTheDeclaredConsumers(t *testing.T) {
	const denied = topology.CIEventsStream + "." + topology.ClickHouseCIDurable
	u := startUpdateHub(t, natsgrant.Permissions{
		Publish:   natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, topology.Declared()),
		Subscribe: natsgrant.Operator(natsgrant.OperatorPhaseHeld).Subscribe,
	})
	made := map[string]natsgo.ConsumerConfig{}
	for _, stream := range u.declared {
		if stream.Row == nil {
			continue
		}
		for _, consumer := range stream.Row.Consumers {
			if consumer.Config.Durable == topology.ClickHouseNotificationsDurable {
				continue
			}
			require.NoError(t, u.js.DeleteConsumer(stream.Name, consumer.Config.Durable), "%s on %s", consumer.Config.Durable, stream.Name)
			made[stream.Name+"."+consumer.Config.Durable] = consumer.Config
		}
	}
	require.Greater(t, len(made), 3)
	stored, err := u.js.Publish(strings.Replace(topology.CICopiesSubjects, ">", "a.b.check_run", 1), []byte("stored before the consumer"))
	require.NoError(t, err)
	creates := u.calls(t, "$JS.API.CONSUMER.CREATE.>")

	in := heldInput(u.declared)
	in.Publishes = func(subject string) bool {
		return !strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+denied) && publishes(natsgrant.Operator(natsgrant.OperatorPhaseHeld))(subject)
	}
	report := u.update(t, in)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Len(t, creates(), len(made)-1, "a create of each missing consumer but the two the run may not make")
	requireFinding(t, report.Changes, topology.CICopiesStream, bus.DispatchCIDurable, streams.Made)
	requireFinding(t, report.Left, bus.Stream, topology.ClickHouseNotificationsDurable, "only the topology Job")
	requireFinding(t, report.Left, topology.CIEventsStream, topology.ClickHouseCIDurable, "only the topology Job")
	outcome := report.Outcome(nil)
	require.Equal(t, "passed", outcome.Result())
	require.Contains(t, outcome.Owed, clickHouseOwed)
	require.Contains(t, outcome.Owed, topologyrecord.Owed{Store: topology.CIEventsStream, Consumer: topology.ClickHouseCIDurable, Reason: topologyrecord.ReasonTopologyJob})
	require.EqualValues(t, stored.Sequence, u.consumer(t, topology.CICopiesStream, bus.DispatchCIDurable).NumPending, "the consumer starts past a stored message")

	report = u.update(t, heldInput(u.declared))
	require.Zero(t, report.ExitCode())
	require.Equal(t, []string{"$JS.API.CONSUMER.CREATE." + denied + "." + topology.CIEventsSubjects}, creates())
	var rows []topology.Store
	for _, stream := range u.declared {
		if stream.Row != nil && stream.Name != bus.Stream && !stream.Row.Unresolved() {
			rows = append(rows, *stream.Row)
		}
	}
	differences, err := reconcile.Check(t.Context(), u.admin, rows)
	require.NoError(t, err)
	require.Empty(t, differences)
	requireUnchanged(t, u.update(t, heldInput(u.declared)))
	require.Empty(t, creates())
}

// A consumer whose fixed setting differs from its row is a refused difference that ends no run: the
// update names it, sends the consumer nothing, goes on to the rows after it and exits 0, and the
// record reads refused with the difference. envoy-intake-github keeps its pending deliveries, which a
// delete on that interest stream would drop. A clickhouse-notifications unlike its row is one too,
// even where the setting could be changed in place, since only the topology Job changes it.
//
// Controls: an update that stops at a consumer's difference; one that applies clickhouse-notifications.
func TestHeldStreamsUpdateKeepsAChangedConsumer(t *testing.T) {
	u := startUpdateHub(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	github := u.consumer(t, topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable).Config
	require.NoError(t, u.js.DeleteConsumer(topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable))
	github.DeliverPolicy = natsgo.DeliverNewPolicy
	_, err := u.js.AddConsumer(topology.IntakeDeliveriesStream, &github)
	require.NoError(t, err)
	clickHouse := u.row(t, bus.Stream).Consumers[0].Config
	clickHouse.AckWait = time.Second
	_, err = u.js.AddConsumer(bus.Stream, &clickHouse)
	require.NoError(t, err)
	for range 3 {
		_, err = u.js.Publish(strings.Replace(topology.IntakeGitHubSubjects, ">", "sender.attempt", 1), []byte("pending"))
		require.NoError(t, err)
	}
	after := "KV_" + topology.LastSeenBucket
	require.Less(t, slices.IndexFunc(u.declared, func(s streamset.Stream) bool { return s.Name == topology.IntakeDeliveriesStream }),
		slices.IndexFunc(u.declared, func(s streamset.Stream) bool { return s.Name == after }))
	require.NoError(t, u.js.DeleteStream(after))
	u.writes.Take(t)
	calls := u.calls(t, "$JS.API.CONSUMER.CREATE.>")

	report := u.update(t, heldInput(u.declared))
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.STREAM.CREATE." + after}, u.writes.Take(t))
	require.Empty(t, calls())
	requireFinding(t, report.Left, topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable, "deliver_policy")
	requireFinding(t, report.Left, bus.Stream, topology.ClickHouseNotificationsDurable, "ack_wait")
	outcome := report.Outcome(nil)
	require.Equal(t, "refused", outcome.Result())
	require.Equal(t, []topologyrecord.Refused{
		{Store: bus.Stream, Consumer: topology.ClickHouseNotificationsDurable, Field: "ack_wait", Hub: "1s", Row: "1m0s"},
		{Store: topology.IntakeDeliveriesStream, Consumer: topology.IntakeGitHubDurable, Field: "deliver_policy", Hub: `"new"`, Row: `"all"`},
	}, outcome.Refused)
	require.Equal(t, github.DeliverPolicy, u.consumer(t, topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable).Config.DeliverPolicy)
	require.EqualValues(t, 3, u.consumer(t, topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable).NumPending)
}

// What stops or ends an update is in its outcome as the record holds it: a limit below the journals',
// a capture whose deny no read shows and a bucket's setting are refused differences, a missing copied
// bucket is named, a lost notification stream is a refused absence owed for its inputs, and an error
// the caller met after the report, or a read that drew no answer, is a failure.
//
// Control: an outcome that takes every failure's text as an error.
func TestAnUpdatesOutcomeNamesWhatItRefused(t *testing.T) {
	u := startUpdateHub(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	refused := func(report streams.Report) topologyrecord.Outcome {
		t.Helper()
		require.Equal(t, 1, report.ExitCode())
		outcome := report.Outcome(nil)
		require.Equal(t, "refused", outcome.Result(), "%v", outcome.Failures)
		return outcome
	}

	sessions := "KV_" + bus.SessionBucket
	shorter := heldInput(u.declared)
	bucket, ok := streamset.Find(u.declared, sessions)
	require.True(t, ok)
	limits := streams.DeclaredLimits(bucket)
	limits.MaxAge *= 2
	shorter.Ledger.(*memoryLedger).set(sessions, holdrecord.StoreLimits{Applied: &limits})
	report := u.update(t, shorter)
	require.Equal(t, []topologyrecord.Refused{{Store: sessions, Field: "max_age", Hub: "4h0m0s", Row: "2h0m0s"}}, refused(report).Refused)
	require.NotContains(t, report.Applied, sessions)
	requireFinding(t, report.Failures, sessions, "", "no held command lowers it")

	u.change(t, bus.Stream, func(c *natsgo.StreamConfig) {
		c.Subjects = slices.DeleteFunc(slices.Clone(c.Subjects), func(subject string) bool { return subject == topology.NotificationsBarrier })
	})
	outcome := refused(u.update(t, heldInput(u.declared)))
	require.Equal(t, []topologyrecord.Refused{{Store: bus.Stream, Field: "subjects", Hub: "absent", Row: topology.NotificationsBarrier}}, outcome.Refused)
	require.Contains(t, outcome.Owed, topologyrecord.Owed{Store: bus.Stream, Field: "subjects", Reason: topologyrecord.ReasonDenyRead})

	require.NoError(t, u.js.DeleteStream(bus.Stream))
	require.NoError(t, u.js.DeleteKeyValue(bus.RoleClaimBucket))
	u.change(t, "KV_"+bus.MergeStateBucket, func(c *natsgo.StreamConfig) { c.MaxAge = time.Hour })
	report = u.update(t, heldInput(u.declared))
	outcome = refused(report)
	require.Equal(t, []topologyrecord.Refused{
		{Store: bus.Stream, Hub: "absent", Row: "declared"},
		{Store: "KV_" + bus.MergeStateBucket, Field: "max_age", Hub: "1h0m0s", Row: "0s"},
	}, outcome.Refused)
	require.Equal(t, []string{bus.RoleClaimBucket}, outcome.MissingBuckets)
	require.Contains(t, outcome.Owed, topologyrecord.Owed{Store: bus.Stream, Reason: topologyrecord.ReasonUnresolved})
	require.Contains(t, report.Applied, sessions)

	require.Equal(t, "failed", report.Outcome(errors.New("the postcheck")).Result())
	require.Equal(t, "failed", streams.Report{Unknown: []string{"no answer"}}.Outcome(nil).Result())
}
