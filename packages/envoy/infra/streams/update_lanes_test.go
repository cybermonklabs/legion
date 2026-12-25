package streams_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	brokerLane   = "notifications.envoy.brokerwake.>"
	noticeLane   = "notifications.envoy.notice.>"
	updateStream = "$JS.API.STREAM.UPDATE." + bus.Stream
)

var lanesOwed = []topologyrecord.Owed{
	{Store: bus.Stream, Field: "subjects", Reason: topologyrecord.ReasonLaneKey},
	{Store: bus.Stream, Field: "subjects", Reason: topologyrecord.ReasonLaneKey},
}

func (u *updateHub) laneInput() streams.UpdateInput {
	in := heldInput(u.declared)
	in.Lanes, in.LaneDeny = true, func(context.Context, []string) error { return nil }
	return in
}

func (u *updateHub) lanes(t *testing.T) []string {
	t.Helper()
	info, err := u.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	return slices.DeleteFunc(info.Config.Subjects, func(subject string) bool { return subject != brokerLane && subject != noticeLane })
}

func owedLanes(outcome topologyrecord.Outcome) []topologyrecord.Owed {
	return slices.DeleteFunc(outcome.Owed, func(owed topologyrecord.Owed) bool { return owed.Reason != topologyrecord.ReasonLaneKey })
}

// reader makes a pull consumer of the notification stream that reads filters.
func (u *updateHub) reader(t *testing.T, name string, metadata map[string]string, filters ...string) {
	t.Helper()
	_, err := u.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy, FilterSubjects: filters, Metadata: metadata})
	require.NoError(t, err, "make %s", name)
}

// The keyed lanes are captured by an update given the lanes alone, both in one stream update, and
// kept by every update after it: one without them, which sets another subject back to the row's,
// leaves them as the hub holds them. An update without the lanes on a hub that lacks them adds
// neither, asks for no deny and pages nobody, and the record owes them; with both captured the record
// owes none, and each lane's publish is stored.
//
// Controls: an update that captures the lanes whatever it is given, one that adds each lane by an
// update of its own, and one that sets the row's whole list.
func TestStreamsUpdateCapturesTheLanesOnlyWhenGivenThem(t *testing.T) {
	u := startUpdateHub(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))

	without := heldInput(u.declared)
	without.LaneDeny = func(context.Context, []string) error {
		t.Error("an update without the lanes read their deny")
		return nil
	}
	report := u.update(t, without)
	requireUnchanged(t, report)
	require.Empty(t, report.Pages)
	require.Empty(t, u.lanes(t))
	require.Equal(t, lanesOwed, owedLanes(report.Outcome(nil)))
	require.Equal(t, "passed", report.Outcome(nil).Result())

	var asked []string
	in := u.laneInput()
	in.LaneDeny = func(_ context.Context, lanes []string) error { asked = lanes; return nil }
	report = u.update(t, in)
	require.Zero(t, report.ExitCode())
	require.Equal(t, []string{brokerLane, noticeLane}, asked)
	require.Equal(t, []string{updateStream}, u.writes.Take(t))
	require.Equal(t, []string{brokerLane, noticeLane}, u.lanes(t))
	requireFinding(t, report.Changes, bus.Stream, "", "captures "+brokerLane+", "+noticeLane)
	require.Empty(t, report.Pages)
	require.Empty(t, owedLanes(report.Outcome(nil)))
	for _, left := range report.Left {
		require.NotContains(t, left.What, "keyed lane")
	}
	for _, subject := range []string{"notifications.envoy.brokerwake.ses_a", "notifications.envoy.notice.INFRA.ses_a"} {
		_, err := u.js.Publish(subject, []byte("stored"))
		require.NoError(t, err)
	}
	requireUnchanged(t, u.update(t, in))

	u.change(t, bus.Stream, func(c *natsgo.StreamConfig) { c.Subjects = append(slices.Clone(c.Subjects), "notifications.old.>") })
	report = u.update(t, without)
	require.Zero(t, report.ExitCode())
	requireFinding(t, report.Changes, bus.Stream, "", "set subjects")
	require.Equal(t, []string{brokerLane, noticeLane}, u.lanes(t))
}

// Before the capture the update reads the stream's consumers: while one that no declaration names
// reads a lane, it captures neither, exits 0, names the consumer and the run to repeat on its page,
// and the record owes both lanes. A listener's durable, in its fixed name or in the fresh name that
// its selection record names, and a session's consumer whose lane filters are its own session's
// literal subjects are the lanes' own readers and stop no capture.
//
// Controls: an update with no consumer read; one that reads consumers of one lane alone; one that
// knows a listener by its metadata, one that takes every fresh listener's name without its record,
// and one that takes a record without OwnsFamily.
func TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads(t *testing.T) {
	u := startUpdateHub(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	records, err := consumernames.CreateSessionBucket(t.Context(), u.admin, bus.ConnRequester{Conn: u.admin}, 1,
		consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1})
	require.NoError(t, err)
	record := func(key, current string) {
		t.Helper()
		_, err := records.Write(t.Context(), key, consumernames.Record{Current: current, Start: 1}, 0)
		require.NoError(t, err)
	}
	own := func(session string) map[string]string {
		return map[string]string{consumernames.LogicalMetadataKey: session, consumernames.SessionIDMetadataKey: session}
	}
	listener := append(bus.StreamSubjects(), brokerLane, noticeLane)
	u.reader(t, "listener-a", nil, listener...)
	fresh := consumernames.FreshName("listener-b")
	record(consumernames.DurableKey("listener-b"), fresh)
	u.reader(t, fresh, nil, listener...)
	u.reader(t, "s-ses_a", nil, "notifications.team.>", "notifications.envoy.brokerwake.ses_a", "notifications.envoy.notice.INFRA.ses_a")
	session := consumernames.FreshName("session")
	record("ses_b", session)
	u.reader(t, session, own("ses_b"), "notifications.envoy.notice.INFRA.ses_b")
	u.reader(t, "elsewhere", nil, "notifications.team.>")
	record("ses_c", consumernames.FreshName("session"))
	taken := consumernames.FreshName("session")
	record("ses_d", taken)
	u.writes.Take(t)

	for _, c := range []struct {
		name, consumer string
		metadata       map[string]string
		filters        []string
	}{
		{"a wildcard over the broker's lane", "watch", nil, []string{"notifications.envoy.brokerwake.*"}},
		{"a wildcard over the notice lane", "watch", nil, []string{"notifications.envoy.notice.INFRA.>"}},
		{"every subject", "watch", nil, nil},
		{"the OSS Verify runner's durable", natsgrant.OSSVFindDurable, nil, []string{noticeLane}},
		{"a listener by its metadata", "watch", map[string]string{consumernames.LogicalMetadataKey: "listener-a"}, listener},
		{"a fresh listener that no record names", consumernames.FreshName("listener-x"), nil, listener},
		{"a session's consumer on another session's lane", "s-ses_c", nil, []string{"notifications.envoy.brokerwake.ses_a"}},
		{"a session's consumer on a wildcard", "s-ses_c", nil, []string{"notifications.envoy.notice.*.ses_c"}},
		{"a fresh session that its record does not name", consumernames.FreshName("session"), own("ses_c"), []string{"notifications.envoy.brokerwake.ses_c"}},
		{"a fresh session that another session's record names", taken, own("ses_a"), []string{"notifications.envoy.brokerwake.ses_d"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			u.reader(t, c.consumer, c.metadata, c.filters...)
			defer func() { require.NoError(t, u.js.DeleteConsumer(bus.Stream, c.consumer)) }()
			report := u.update(t, u.laneInput())
			require.Zero(t, report.ExitCode(), "%v", report.Lines())
			require.Empty(t, u.writes.Take(t), "the update wrote the stream past the consumer")
			require.Empty(t, u.lanes(t))
			require.Len(t, report.Pages, 1)
			requireFinding(t, report.Pages, bus.Stream, "", "consumer "+c.consumer)
			requireFinding(t, report.Pages, bus.Stream, "", "streams update --lanes")
			require.Equal(t, lanesOwed, owedLanes(report.Outcome(nil)))
			require.Equal(t, "passed", report.Outcome(nil).Result())
		})
	}

	report := u.update(t, u.laneInput())
	require.Zero(t, report.ExitCode())
	require.Empty(t, report.Pages)
	require.Equal(t, []string{brokerLane, noticeLane}, u.lanes(t))
}

// A read the capture rests on that fails captures no lane, and neither does a refused deny: each is
// named on the page, the lanes stay owed and the run exits 0. The selection records are read only for
// a consumer in a fresh name.
//
// Controls: an update that reads a failed record read as no record, or goes on past the deny's error.
func TestStreamsUpdateCapturesNoLaneOnAReadThatFails(t *testing.T) {
	u := startUpdateHub(t, without("$JS.API.STREAM.MSG.GET.KV_"+bus.SessionConsumersBucket))
	refuse := func(in streams.UpdateInput, why string) {
		t.Helper()
		report := u.update(t, in)
		require.Zero(t, report.ExitCode(), "%v", report.Lines())
		require.Empty(t, u.writes.Take(t))
		require.Empty(t, u.lanes(t))
		requireFinding(t, report.Pages, bus.Stream, "", why)
		require.Equal(t, lanesOwed, owedLanes(report.Outcome(nil)))
	}
	denied := u.laneInput()
	denied.LaneDeny = func(context.Context, []string) error { return errors.New("the auth service does not deny it") }
	refuse(denied, "the auth service does not deny it")

	fresh := consumernames.FreshName("listener-b")
	u.reader(t, fresh, nil, noticeLane)
	refuse(u.laneInput(), "selection record")
	require.NoError(t, u.js.DeleteConsumer(bus.Stream, fresh))

	report := u.update(t, u.laneInput())
	require.Zero(t, report.ExitCode())
	require.Equal(t, []string{brokerLane, noticeLane}, u.lanes(t))
}

// An update whose lanes' write draws no answer is UNKNOWN, since the hub may have made it, and names no
// lane captured.
func TestStreamsUpdateIsUnknownWhenTheLanesWriteDrawsNoAnswer(t *testing.T) {
	u := startUpdateHub(t, without(updateStream))
	report := u.update(t, u.laneInput())
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, "failed", report.Outcome(nil).Result())
	require.Empty(t, report.Changes)
}
