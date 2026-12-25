package streams_test

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const measureReader = "measure-reader"

// interestTable is the topology table with ENVOY_MEASURE's row at interest retention and a declared
// consumer, so two rows declare interest, this one ahead of intake's delivery stream.
func interestTable() []topology.Store {
	table := topology.Declared()
	for i := range table {
		if table[i].Name() == topology.MeasureStream {
			stream := *table[i].Stream
			stream.Retention = natsgo.InterestPolicy
			table[i].Stream = &stream
			table[i].Consumers = []topology.Consumer{{Config: natsgo.ConsumerConfig{Durable: measureReader, AckPolicy: natsgo.AckExplicitPolicy}}}
		}
	}
	return table
}

func (u *updateHub) retention(t *testing.T, stream string) natsgo.RetentionPolicy {
	t.Helper()
	info, err := u.js.StreamInfo(stream)
	require.NoError(t, err)
	return info.Config.Retention
}

// startRetentionHub is a hub whose two rows of interest retention stand at limits by hand, under the
// grant that the table gives the held operator, less the publishes that begin with denied.
func startRetentionHub(t *testing.T, denied string) *updateHub {
	t.Helper()
	table := interestTable()
	grant := natsgrant.Permissions{Publish: natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, table), Subscribe: natsgrant.Operator(natsgrant.OperatorPhaseHeld).Subscribe}
	if denied != "" {
		grant.Publish = slices.DeleteFunc(grant.Publish, func(entry string) bool { return strings.HasPrefix(entry, denied) })
	}
	u := startUpdateHub(t, grant)
	u.declared = streamset.DeclaredFrom(table, streamset.Settings{Replicas: 1})
	_, err := u.js.AddConsumer(topology.MeasureStream, &natsgo.ConsumerConfig{Durable: measureReader, AckPolicy: natsgo.AckExplicitPolicy})
	require.NoError(t, err)
	u.change(t, topology.IntakeDeliveriesStream, func(c *natsgo.StreamConfig) { c.Retention = natsgo.LimitsPolicy })
	require.Equal(t, natsgo.LimitsPolicy, u.retention(t, topology.MeasureStream))
	return u
}

// An update given a row's name sets that stream's live retention to its row's, in place, though a row
// ahead of it stops the run, and makes the row's missing consumers first, since an interest stream
// with no consumer keeps no message: what the made consumer has not acknowledged stays. It leaves
// another row's hand-made retention, whose refused difference is all its record names.
//
// Controls: an update that changes the retention before it makes the consumer; one that changes every
// row's; one that applies the rows in the table's order.
func TestStreamsUpdateSetsTheNamedRowsRetention(t *testing.T) {
	u := startRetentionHub(t, "")
	require.NoError(t, u.js.DeleteConsumer(topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable))
	require.NoError(t, u.js.DeleteConsumer(topology.IntakeDeliveriesStream, topology.IntakeSlackDurable))
	for range 3 {
		_, err := u.js.Publish(strings.Replace(topology.IntakeGitHubSubjects, ">", "sender.attempt", 1), []byte("pending"))
		require.NoError(t, err)
	}
	report := u.update(t, heldInput(u.declared))
	require.Equal(t, 1, report.ExitCode())
	require.Equal(t, natsgo.LimitsPolicy, u.retention(t, topology.IntakeDeliveriesStream), "an update with no row named changed a retention")
	require.Empty(t, u.writes.Take(t))

	in := heldInput(u.declared)
	in.RetentionRow = topology.IntakeDeliveriesStream
	report = u.update(t, in)
	require.Equal(t, 1, report.ExitCode())
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + topology.IntakeDeliveriesStream}, u.writes.Take(t))
	require.Equal(t, natsgo.InterestPolicy, u.retention(t, topology.IntakeDeliveriesStream))
	requireFinding(t, report.Changes, topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable, streams.Made)
	requireFinding(t, report.Changes, topology.IntakeDeliveriesStream, topology.IntakeSlackDurable, streams.Made)
	requireFinding(t, report.Changes, topology.IntakeDeliveriesStream, "", "set retention from Limits to Interest")
	require.EqualValues(t, 3, u.consumer(t, topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable).NumPending)
	outcome := report.Outcome(nil)
	require.Equal(t, "refused", outcome.Result())
	require.Equal(t, []topologyrecord.Refused{{Store: topology.MeasureStream, Field: "retention", Hub: "Limits", Row: "Interest"}}, outcome.Refused)
	require.Equal(t, natsgo.LimitsPolicy, u.retention(t, topology.MeasureStream))

	in.RetentionRow = topology.MeasureStream
	report = u.update(t, in)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, "passed", report.Outcome(nil).Result())
	require.Equal(t, natsgo.InterestPolicy, u.retention(t, topology.MeasureStream))
	require.Contains(t, report.Applied, topology.MeasureStream)
}

// An update that must set a row to interest retention while a consumer the row declares is missing,
// and its create is not the held operator's, names the consumer and sends the hub no write.
//
// Control: an update that changes the retention with the consumer missing.
func TestStreamsUpdateKeepsTheRetentionOfARowWhoseConsumerItMayNotMake(t *testing.T) {
	denied := "$JS.API.CONSUMER.CREATE." + topology.MeasureStream + "."
	u := startRetentionHub(t, denied)
	require.NoError(t, u.js.DeleteConsumer(topology.MeasureStream, measureReader))
	creates := u.calls(t, "$JS.API.CONSUMER.CREATE.>")
	in := heldInput(u.declared)
	in.RetentionRow = topology.MeasureStream
	report := u.update(t, in)
	require.Equal(t, 1, report.ExitCode())
	requireFinding(t, report.Failures, topology.MeasureStream, measureReader, "missing")
	require.Equal(t, []topologyrecord.Refused{{Store: topology.MeasureStream, Consumer: measureReader, Hub: "absent", Row: "declared"}}, report.Outcome(nil).Refused)
	require.Equal(t, natsgo.LimitsPolicy, u.retention(t, topology.MeasureStream))
	require.Empty(t, u.writes.Take(t))
	require.Empty(t, creates())
}

// The notification stream, which a listener's setting can move to interest retention, is set back to
// its row's limits by the first write the update makes to it, and the page names the setting. Where
// the hub refuses that change the update makes no other: it captures no lane, and the record names the
// retention.
//
// Controls: an update that leaves the retention to Apply, which refuses the row; one that goes on past
// the refused change.
func TestStreamsUpdateReturnsTheNotificationStreamToLimits(t *testing.T) {
	u := startUpdateHub(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	u.change(t, bus.Stream, func(c *natsgo.StreamConfig) {
		c.Retention, c.Subjects = natsgo.InterestPolicy, append(slices.Clone(c.Subjects), "notifications.old.>")
	})
	report := u.update(t, u.laneInput())
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, natsgo.LimitsPolicy, u.retention(t, bus.Stream))
	require.Equal(t, []string{updateStream, updateStream, updateStream}, u.writes.Take(t), "the retention, the row's subjects and the lanes")
	require.Contains(t, report.Changes[0].What, "set retention from Interest to Limits")
	requireFinding(t, report.Pages, bus.Stream, "", "ENVOY_NOTIFICATIONS_RETENTION")
	require.Equal(t, []string{brokerLane, noticeLane}, u.lanes(t))

	info, err := u.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.NoError(t, u.js.DeleteStream(bus.Stream))
	queue := info.Config
	queue.Retention, queue.Subjects = natsgo.WorkQueuePolicy, slices.DeleteFunc(slices.Clone(queue.Subjects), func(subject string) bool { return subject == noticeLane })
	_, err = u.js.AddStream(&queue)
	require.NoError(t, err)
	u.writes.Take(t)
	report = u.update(t, u.laneInput())
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []topologyrecord.Refused{{Store: bus.Stream, Field: "retention", Hub: "WorkQueue", Row: "Limits"}}, report.Outcome(nil).Refused)
	require.Equal(t, []string{updateStream}, u.writes.Take(t))
	require.Equal(t, []string{brokerLane}, u.lanes(t))
}

// A change of retention that landed is on the update's report though the read after it drew no
// answer: the report is UNKNOWN, and the hold's stop names the change as one the run left.
//
// Control: a report that names what no read shows as nothing changed.
func TestAReportNamesARetentionChangeWhoseReadBackFails(t *testing.T) {
	u := startUpdateHub(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	u.change(t, bus.Stream, func(c *natsgo.StreamConfig) { c.Retention = natsgo.InterestPolicy })
	var report streams.Report
	_, ok := streams.SetReportRetention(&report, t.Context(), &unread{Conn: u.conn}, bus.Stream, natsgo.LimitsPolicy)
	require.False(t, ok)
	require.Equal(t, natsgo.LimitsPolicy, u.retention(t, bus.Stream))
	require.Equal(t, 2, report.ExitCode())
	require.Empty(t, report.Failures)
	requireFinding(t, report.Changes, bus.Stream, "", "set retention from Interest to Limits")
}
