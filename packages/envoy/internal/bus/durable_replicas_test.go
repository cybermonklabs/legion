package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// The tests here run on an in-process three-server cluster whose members each take
// testnats.LargeFileStoreLimit, which holds three copies of the table's byte limits, with the
// table applied at three copies by the provisioning step's fixture (testnats.Provisioned).

// startProvisionedCluster starts a three-server cluster, applies the table to it at three copies,
// and waits until every member routes a publish to the notification stream (Cluster.AwaitStream,
// on subject, one the stream captures).
func startProvisionedCluster(t *testing.T, subject string) *testnats.Cluster {
	t.Helper()
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	testnats.Provisioned(t, cluster.URL(), testnats.WithReplicas(3))
	cluster.AwaitStream(t, Stream, subject)
	return cluster
}

// clusterAdmin is a JetStream context of a connection of its own to whichever running member of
// cluster answers, each request waiting as long as the test may (testnats.MaxWait), closed when the
// test ends.
func clusterAdmin(t *testing.T, cluster *testnats.Cluster) nats.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the cluster: %v", err)
	}
	return js
}

// copies is how many copies cluster information names: its leader and each other peer of its
// group, and 0 while it names no leader.
func copies(leader string, peers int) int {
	if leader == "" {
		return 0
	}
	return 1 + peers
}

// consumerCopies reads durable on stream through js until it names a leader and want copies, and
// returns what it read then.
func consumerCopies(t *testing.T, js nats.JetStreamContext, stream, durable string, want int) *nats.ConsumerInfo {
	t.Helper()
	type reading struct {
		info   *nats.ConsumerInfo
		copies int
		err    error
	}
	read := testwait.Until(t, fmt.Sprintf("consumer %s of %s to hold %d copies", durable, stream, want), func() (reading, bool) {
		info, err := js.ConsumerInfo(stream, durable)
		if err != nil || info.Cluster == nil {
			return reading{info: info, err: err}, false
		}
		n := copies(info.Cluster.Leader, len(info.Cluster.Replicas))
		return reading{info: info, copies: n}, n == want
	})
	return read.info
}

// requireFileStream fails the test unless stream, read through js, keeps its messages on file
// storage at three copies: a durable that names no storage of its own takes its stream's
// (nats-server keeps a consumer in memory only for MemoryStorage).
func requireFileStream(t *testing.T, js nats.JetStreamContext, stream string) {
	t.Helper()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	if info.Config.Storage != nats.FileStorage || info.Config.Replicas != 3 {
		t.Fatalf("stream %s keeps %d copies on %v, want 3 on file", stream, info.Config.Replicas, info.Config.Storage)
	}
}

// Every durable consumer Envoy makes keeps three copies on file storage, the stream's own: on a
// three-server cluster whose stores the provisioning step made at three copies on file, each one
// made as its maker makes it is read back with a leader and two other peers, and none keeps its
// state in memory. The inventory, by maker:
//
//   - Dispatch's three intakes (DispatchDeliveryConsumer, DispatchJobConsumer,
//     DispatchLegionStateConsumer): each builder names no copies and no storage, so the durable
//     takes its stream's (nats-server gives a durable that names 0 copies its stream's count, and
//     memory only for MemoryStorage); each is made as its intake makes it, with a reply inbox;
//   - the session consumers (SessionConsumers, through Ensure): the create names no copies and no
//     storage either (create, applySettings);
//   - every declared consumer of the table, Dispatch's dispatch-ci-revisions and intake's durables
//     among them: the provisioning step makes each at its row's copies, which name 3, on its file
//     stream.
//
// The listener's own durable is made in cmd/listener (startListenerSubscription), outside this
// package, and cmd/listener's TestTheListenersDurableKeepsThreeFileCopies reads it the same way.
// The consumer that counts what a session consumer's filter change passes over
// (passedOverConsumerPrefix) keeps one copy in memory and is no durable: it names no durable,
// holds no delivery position a reader resumes from, and lapses a minute after its count. Nor is an
// ordered consumer nats.go makes for a key-value watch or a read, which it makes again from the
// client's own position. A control row makes a durable at one copy and reads one copy, so the read
// tells the counts apart.
func TestEveryDurableEnvoyMakesKeepsThreeFileCopies(t *testing.T) {
	t.Parallel()
	builders := []struct {
		name   string
		config nats.ConsumerConfig
	}{
		{"Dispatch's delivery intake (DispatchDeliveryConsumer)", DispatchDeliveryConsumer()},
		{"Dispatch's job intake (DispatchJobConsumer)", DispatchJobConsumer()},
		{"Dispatch's Legion state intake (DispatchLegionStateConsumer)", DispatchLegionStateConsumer()},
	}
	for _, builder := range builders {
		if c := builder.config; c.Durable == "" || c.MemoryStorage || (c.Replicas != 0 && c.Replicas != 3) {
			t.Errorf("%s builds durable %q at %d copies (memory %t), want a durable that takes its stream's three file copies", builder.name, c.Durable, c.Replicas, c.MemoryStorage)
		}
	}
	const session = "ses_three_copies"
	agent := contracts.LegacyAgentSubject(session)
	cluster := startProvisionedCluster(t, agent)
	admin := clusterAdmin(t, cluster)
	requireFileStream(t, admin, Stream)

	for _, builder := range builders {
		config := builder.config
		config.DeliverSubject = nats.NewInbox()
		if _, err := admin.AddConsumer(Stream, &config); err != nil {
			t.Fatalf("make %s's durable %s: %v", builder.name, config.Durable, err)
		}
		if info := consumerCopies(t, admin, Stream, config.Durable, 3); info.Config.MemoryStorage {
			t.Errorf("%s's durable %s keeps its state in memory, want file", builder.name, config.Durable)
		}
	}

	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	ctx := testwait.Context(t)
	if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
		t.Fatalf("make the session consumer of %s: %v", session, err)
	}
	type sessionReading struct {
		copies int
		memory bool
		err    error
	}
	read := testwait.Until(t, "the session consumer to hold 3 copies", func() (sessionReading, bool) {
		info, err := consumers.Info(ctx, session)
		if err != nil || info.Cluster == nil {
			return sessionReading{err: err}, false
		}
		n := copies(info.Cluster.Leader, len(info.Cluster.Replicas))
		return sessionReading{copies: n, memory: info.Config.MemoryStorage}, n == 3
	})
	if read.memory {
		t.Errorf("the session consumer of %s keeps its state in memory, want file", session)
	}

	declared := 0
	for _, row := range topology.Declared() {
		if len(row.Consumers) == 0 {
			continue
		}
		requireFileStream(t, admin, row.Name())
		for _, consumer := range row.Consumers {
			declared++
			if info := consumerCopies(t, admin, row.Name(), consumer.Config.Durable, 3); info.Config.MemoryStorage {
				t.Errorf("the table's durable %s of %s keeps its state in memory, want file", consumer.Config.Durable, row.Name())
			}
		}
	}
	if declared == 0 {
		t.Fatal("the table declares no consumer, want dispatch-ci-revisions and intake's durables among them")
	}

	control := nats.ConsumerConfig{Durable: "control-one-copy", AckPolicy: nats.AckExplicitPolicy, FilterSubject: agent, Replicas: 1}
	if _, err := admin.AddConsumer(Stream, &control); err != nil {
		t.Fatalf("make the control's one-copy durable: %v", err)
	}
	consumerCopies(t, admin, Stream, control.Durable, 1)
}

// oneServerLossLimit is how long the hub may refuse a publish after it loses one server of three:
// the root's limit for the loss of one server (dispatch://INFRA-7052, R6).
const oneServerLossLimit = 2 * time.Minute

// publishTry bounds one try of the publish that follows the loss, so a try sent while the stream
// elects its next leader ends and the next try is sent.
const publishTry = 10 * time.Second

// On a three-server cluster whose stores the provisioning step made at three copies, every message
// the notification stream acknowledged before one server stopped is read back after it, at the
// sequence its acknowledgement named, with its subject and contents; and a new publish is
// acknowledged within oneServerLossLimit of the stop. The server stopped is the stream's leader,
// which leaves the stream to elect another from the two left: an acknowledgement says a quorum of
// two held the message, so one of them holds every message acknowledged. The client is a program's
// whose stores the provisioning step makes (Connect), on every member's URL, as a deployed one is.
func TestAnAcknowledgedMessageSurvivesTheLossOfOneServer(t *testing.T) {
	t.Parallel()
	envelope := func(i int) contracts.Envelope {
		return contracts.Envelope{
			EventID:        fmt.Sprintf("event-%d", i),
			Source:         "test",
			Topic:          fmt.Sprintf("notifications.agent.s%d", i),
			DedupeKey:      fmt.Sprintf("loss.%d", i),
			PayloadSummary: fmt.Sprintf("acknowledged %d", i),
		}
	}
	cluster := startProvisionedCluster(t, envelope(0).Topic)
	client, err := Connect(cluster.URLs(), answered(t)...)
	if err != nil {
		t.Fatalf("connect to the cluster: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })

	const acknowledged = 32
	sequences := make([]uint64, 0, acknowledged+1)
	for i := range acknowledged {
		ack, err := client.PublishAckWithin(t.Context(), envelope(i))
		if err != nil {
			t.Fatalf("publish %d before the loss: %v", i, err)
		}
		sequences = append(sequences, ack.Sequence)
	}

	info, err := clusterAdmin(t, cluster).StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream's leader: %v", err)
	}
	leader := cluster.Member(info.Cluster.Leader)
	if leader < 0 {
		t.Fatalf("stream %s is led by %q, which is no member of the cluster", Stream, info.Cluster.Leader)
	}
	if n := copies(info.Cluster.Leader, len(info.Cluster.Replicas)); n != 3 || info.Config.Storage != nats.FileStorage {
		t.Fatalf("stream %s keeps %d copies on %v, want 3 on file", Stream, n, info.Config.Storage)
	}
	cluster.Servers[leader].Stop(t)
	stopped := time.Now()

	type try struct {
		ack   StoredAck
		err   error
		after time.Duration
	}
	accepted := testwait.Until(t, fmt.Sprintf("a publish accepted after the stream's leader %s stopped", cluster.Name(leader)), func() (try, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), publishTry)
		defer cancel()
		ack, err := client.PublishAckWithin(ctx, envelope(acknowledged))
		sent := try{ack: ack, err: err, after: time.Since(stopped)}
		return sent, err == nil || sent.after > oneServerLossLimit
	})
	if accepted.err != nil || accepted.after > oneServerLossLimit {
		t.Fatalf("the publish after the stream's leader %s stopped was accepted %s after the stop (err %v), want within %s",
			cluster.Name(leader), accepted.after, accepted.err, oneServerLossLimit)
	}
	t.Logf("the publish after the stream's leader %s stopped was accepted %s after the stop", cluster.Name(leader), accepted.after)
	sequences = append(sequences, accepted.ack.Sequence)

	reader := clusterAdmin(t, cluster)
	for i, sequence := range sequences {
		want, err := json.Marshal(envelope(i))
		if err != nil {
			t.Fatal(err)
		}
		msg, err := reader.GetMsg(Stream, sequence)
		if err != nil {
			t.Fatalf("read message %d at sequence %d after the loss: %v", i, sequence, err)
		}
		if msg.Subject != envelope(i).Topic || !bytes.Equal(msg.Data, want) {
			t.Fatalf("sequence %d holds %s %s after the loss, want %s %s", sequence, msg.Subject, msg.Data, envelope(i).Topic, want)
		}
	}
}
