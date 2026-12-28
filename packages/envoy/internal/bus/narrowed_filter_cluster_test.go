package bus

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionConsumerKeepsANarrowedFilterSubjectOnAThreeCopyStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	ctx := testwait.Context(t)
	const session = "ses_a"
	agent := contracts.LegacyAgentSubject(session)
	const teamT, teamU, teamOther = "notifications.team.t", "notifications.team.u", "notifications.team.other"

	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info := testnats.AwaitSettledStream(t, js, Stream)
	if info.Config.Replicas != 3 || info.Cluster == nil || info.Cluster.Leader == "" {
		t.Fatalf("the stream holds %d copies with cluster %+v, want three copies and a leader", info.Config.Replicas, info.Cluster)
	}

	original := info.Config
	narrowed := original
	narrowed.Subjects = slices.Clone(original.Subjects)
	for i, subject := range narrowed.Subjects {
		if subject == "notifications.team.>" {
			narrowed.Subjects[i] = narrowedAsTheQuiesce([]string{subject})[0]
		}
	}
	narrowed.Metadata = map[string]string{}
	for key, value := range original.Metadata {
		narrowed.Metadata[key] = value
	}
	narrowed.Metadata[generationKey] = frozenGeneration
	if _, err := js.UpdateStream(&narrowed); err != nil {
		t.Fatalf("narrow notifications.team.>: %v", err)
	}
	settled := testnats.AwaitSettledStream(t, js, Stream)
	if read := settled.Config.Subjects; slices.Contains(read, "notifications.team.>") ||
		!slices.Contains(read, "notifications.team.__envoy_move_frozen.>") {
		t.Fatalf("the server reads the stream's subjects as %v, want notifications.team.> narrowed", read)
	}
	_, err = js.Publish(teamT, []byte("narrowed"), nats.AckWait(RequestTimeout))
	if last := testnats.AwaitSettledStream(t, js, Stream).State.LastSeq; last != settled.State.LastSeq {
		t.Fatalf("a JetStream publish on %s while narrowed returned %v, and the stream's last sequence moved from %d to %d: the stream stored it",
			teamT, err, settled.State.LastSeq, last)
	}
	t.Logf("a JetStream publish on %s while narrowed returned %v, and the stream's last sequence stayed %d", teamT, err, settled.State.LastSeq)

	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	requireFilters := func(step string, subjects []string) {
		t.Helper()
		want := slices.Sorted(slices.Values(SessionConsumerFilters(SessionOwnSubjects(session), subjects)))
		read := testwait.Until(t, step+": the server to hold the filter "+strings.Join(want, " "), func() ([]string, bool) {
			info, err := consumers.Info(ctx, session)
			if err != nil {
				return []string{"the consumer could not be read: " + err.Error()}, false
			}
			read := slices.Sorted(slices.Values(info.Config.FilterSubjects))
			return read, slices.Equal(read, want)
		})
		if !slices.Contains(read, teamT) {
			t.Fatalf("%s: the server holds the filter %v, without %s", step, read, teamT)
		}
	}
	created := []string{agent, teamT}
	if _, err := consumers.Ensure(ctx, session, created, 0); err != nil {
		t.Fatalf("create the consumer of %s with %v while narrowed: %v", session, created, err)
	}
	requireFilters("after the create", created)
	requireAckWait(t, consumers, session, consumers.ackWait)
	updated := []string{agent, teamT, teamU}
	if err := consumers.UpdateFilter(ctx, session, updated); err != nil {
		t.Fatalf("update the consumer of %s to %v while narrowed: %v", session, updated, err)
	}
	requireFilters("after the update", updated)

	restored := original
	restored.Metadata = narrowed.Metadata
	if _, err := js.UpdateStream(&restored); err != nil {
		t.Fatalf("restore the stream's subjects: %v", err)
	}
	if read := testnats.AwaitSettledStream(t, js, Stream).Config.Subjects; !slices.Contains(read, "notifications.team.>") {
		t.Fatalf("the server reads the restored subjects as %v, want notifications.team.> back", read)
	}
	var want []string
	var wantSequences []uint64
	for i, subject := range []string{teamT, teamOther, teamU, agent} {
		sequence := publishStored(t, owner, subject, "after the restore on "+subject)
		if i == 0 && sequence != settled.State.LastSeq+1 {
			t.Fatalf("the first publish after the restore was stored at %d, want %d, the sequence after the narrowed stream's last: the stream stored something since step 2", sequence, settled.State.LastSeq+1)
		}
		if subject != teamOther {
			want = append(want, subject)
			wantSequences = append(wantSequences, sequence)
		}
	}
	pull := pullSession(t, consumers, session)
	var got []string
	var gotSequences []uint64
	for range want {
		msg, err := pull.Next(testwait.Context(t))
		if err != nil {
			break
		}
		got, gotSequences = append(got, msg.Subject), append(gotSequences, msg.StreamSeq)
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %s: %v", msg.Subject, err)
		}
	}
	if !slices.Equal(got, want) || !slices.Equal(gotSequences, wantSequences) {
		t.Fatalf("the consumer delivered [%s] at %v, want [%s] at %v",
			strings.Join(got, ", "), gotSequences, strings.Join(want, ", "), wantSequences)
	}
	requireMarkerNext(t, owner, pull, agent)
}

func TestARestartOnAThreeCopyStreamPutsUnackedMessagesBackInStreamOrder(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	ctx := testwait.Context(t)
	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	const session = "ses_three_copies"
	filters := []string{contracts.LegacyAgentSubject(session)}
	created, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var stored []uint64
	for i := range 40 {
		stored = append(stored, publishStored(t, owner, filters[0], strconv.Itoa(i)))
	}
	pull := pullSession(t, consumers, session)
	for _, want := range stored {
		requireNext(t, pull, want, "the messages stored for the session")
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, len(stored))

	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	if start.Created || start.Requeued == 0 || !start.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("RestartAtFloor = %+v, want the consumer created at %s kept with its messages put back", start, created.CreatedAt)
	}
	stored = append(stored, publishStored(t, owner, filters[0], "later"))
	again := pullSession(t, consumers, session)
	for _, want := range stored {
		requireNext(t, again, want, "each unacknowledged message in stream order, then the new one")
	}
}

// The pull request of a lost pod waits on an idle session's consumer, whose ack floor lies before
// many messages of other sessions. A restart leaves the consumer alone while the request waits.
// Once it took a message, the consumer is made again after the position the first restart found
// confirmed, not at the ack floor, and hands over that message and one that the request takes just
// before the old consumer is deleted.
func TestARestartBehindALostPodsRequestStartsAfterWhatWasConfirmed(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	ctx := testwait.Context(t)
	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.pullExpires = pastTheDeadline(t)
	const session = "ses_idle_after_a_loss"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	// Right after a create, the client's server can answer that no server serves the consumer.
	pullOnceServed := func(want uint64) (*SessionPull, SessionMessage) {
		for {
			pull := pullSession(t, consumers, session)
			msg, err := pull.Next(ctx)
			if errors.Is(err, ErrSessionConsumerNotFound) {
				pull.Stop()
				continue
			}
			if err != nil || msg.StreamSeq != want {
				t.Fatalf("the new pull was handed %d, %v; want %d", msg.StreamSeq, err, want)
			}
			return pull, msg
		}
	}
	confirmed := publishStored(t, owner, filters[0], "confirmed")
	first, msg := pullOnceServed(confirmed)
	if err := msg.Ack(); err != nil {
		t.Fatalf("ack %d: %v", confirmed, err)
	}
	waitForAckPending(t, consumers, session, 0)
	first.Stop()
	publishOtherSessions(t, owner, 20)
	other := publishStored(t, owner, contracts.LegacyAgentSubject("ses_other"), "the last of another session")

	lost := pullSession(t, consumers, session)
	idle := testwait.Until(t, "the lost pod's request to move the consumer past the other sessions' messages", func() (*jetstream.ConsumerInfo, bool) {
		info, err := consumers.Info(ctx, session)
		if err != nil {
			t.Fatalf("read the consumer: %v", err)
		}
		return info, info.Delivered.Stream >= other && info.NumWaiting == 1 && info.NumAckPending == 0
	})
	if idle.AckFloor.Stream != confirmed {
		t.Fatalf("the idle consumer's ack floor is %d, want %d, before the other sessions' messages", idle.AckFloor.Stream, confirmed)
	}

	_, err = consumers.RestartAtFloorBehindRequests(ctx, session, filters, nil, true)
	var waits *RequestWaits
	if !errors.As(err, &waits) || waits.Confirmed != idle.Delivered.Stream {
		t.Fatalf("a restart behind the lost pod's request answered %v, want a RequestWaits confirmed through %d", err, idle.Delivered.Stream)
	}

	take := func(body string) uint64 {
		stored := publishStored(t, owner, filters[0], body)
		if got := next(t, lost); got.StreamSeq != stored {
			t.Errorf("the lost pod's request was handed %d, want %d", got.StreamSeq, stored)
		}
		return stored
	}
	taken := []uint64{take("taken by the lost pod's request")}
	consumers.SetDeleteSendFault(func(string) error {
		taken = append(taken, take("taken just before the delete"))
		return nil
	})
	start, err := consumers.RestartAtFloorBehindRequests(ctx, session, filters, waits, true)
	consumers.SetDeleteSendFault(nil)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !start.Created || start.StartSeq != waits.Confirmed+1 {
		t.Fatalf("the restart answered %+v, want a consumer made again at %d, after what was confirmed", start, waits.Confirmed+1)
	}
	again, _ := pullOnceServed(taken[0])
	for _, want := range append(taken[1:], publishStored(t, owner, filters[0], "after the restart")) {
		requireNext(t, again, want, "what the lost pod's request took, then the next message")
	}
}
