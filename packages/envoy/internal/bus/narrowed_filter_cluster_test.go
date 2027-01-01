package bus

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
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
	if _, err := consumers.UpdateFilter(ctx, session, updated); err != nil {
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
