package bus

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// noLeaderWaitLine is the line a start logs once a request of its stream ensure draws the answer
// of a cluster with no JetStream leader (sentAgain). The test reads it as text, not through the
// product's name, so that the rows also build against code without the wait.
const noLeaderWaitLine = "envoy nats stream request answered that JetStream has no leader yet; sending it again"

// clusterNotAvailable is a member's answer to a JetStream API request it cannot serve because the
// cluster's meta group has no leader: nats-server's JSClusterNotAvailErr, which a member sends
// once its meta group has had no leader for longer than its lost-quorum interval
// (server/jetstream_cluster.go, isLeaderless).
const clusterNotAvailable = `{"type":"io.nats.jetstream.api.v1.stream_create_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

// noStreamAnswer is a member's answer to a read of a stream the cluster does not hold.
const noStreamAnswer = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`

// startMeetingNoLeader runs a start of a deployed program (ConnectOwningStream with options) on
// cluster through one member that does not lead its meta group, while that member hears no other
// (testnats.Cluster.FreezeRoutes), so it answers nothing that needs the meta leader. The start's
// read of the stream is answered "stream not found" and its first create of it the answer of a
// cluster with no JetStream leader (clusterNotAvailable), both from a subscriber on that member
// that then stops answering, as nats-server answers once its meta group has lost its leader for
// longer than its lost-quorum interval (the member itself answers so too a few seconds into the
// freeze). With elect, the routes are thawed as soon as the start has logged that it waits for a
// leader (noLeaderWaitLine) or has returned, so the members elect one; without it, they stay
// frozen and no member ever leads. It answers what the start returned.
func startMeetingNoLeader(t *testing.T, cluster *testnats.Cluster, elect bool, options ...ConnectOption) (*Client, error) {
	t.Helper()
	member := (max(cluster.MetaLeader(), 0) + 1) % len(cluster.Servers)
	if member == cluster.MetaLeader() {
		t.Fatalf("control: member %d leads the JetStream meta group, want a member that does not", member)
	}
	answering := testnats.Connect(t, cluster.Servers[member].URL())
	t.Cleanup(answering.Close)
	refused := make(chan struct{})
	var subs []*nats.Subscription
	var stop sync.Once
	stopAnswering := func() {
		stop.Do(func() {
			for _, sub := range subs {
				_ = sub.Unsubscribe()
			}
		})
	}
	read, err := answering.Subscribe("$JS.API.STREAM.INFO."+Stream, func(msg *nats.Msg) { _ = msg.Respond([]byte(noStreamAnswer)) })
	if err != nil {
		t.Fatal(err)
	}
	create, err := answering.Subscribe("$JS.API.STREAM.CREATE."+Stream, func(msg *nats.Msg) {
		select {
		case <-refused:
			return
		default:
		}
		_ = msg.Respond([]byte(clusterNotAvailable))
		close(refused)
	})
	if err != nil {
		t.Fatal(err)
	}
	subs = []*nats.Subscription{read, create}
	if err := answering.Flush(); err != nil {
		t.Fatal(err)
	}
	thaw := cluster.FreezeRoutes(t)
	t.Cleanup(thaw)

	logs := &logtest.Buffer{}
	type started struct {
		client *Client
		err    error
	}
	done := make(chan started, 1)
	go func() {
		client, err := ConnectOwningStream([]string{cluster.Servers[member].URL()},
			slices.Concat(options, []ConnectOption{WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))})...)
		done <- started{client, err}
	}()
	testwait.Receive(t, "the start's create to draw the answer of a cluster with no JetStream leader", refused)
	stopAnswering()
	var result started
	if elect {
		testwait.Until(t, "the start to say it waits for a JetStream leader, or to return", func() (string, bool) {
			select {
			case result = <-done:
				return "the start returned", true
			default:
			}
			return logs.String(), strings.Contains(logs.String(), noLeaderWaitLine)
		})
		thaw()
	}
	if result.client == nil && result.err == nil {
		result = testwait.Receive(t, "the start to return", done)
	}
	if result.client != nil {
		t.Cleanup(result.client.Close)
	}
	return result.client, result.err
}

// startOnClusterAfterNoLeader is startOnCluster through a cluster whose JetStream elects a leader
// only after the start's create drew the answer that it has none (startMeetingNoLeader).
func startOnClusterAfterNoLeader(t *testing.T, cluster *testnats.Cluster, options ...ConnectOption) *Client {
	t.Helper()
	client, err := startMeetingNoLeader(t, cluster, true, options...)
	if err != nil {
		t.Fatalf("start with %d options: %v", len(options), err)
	}
	return client
}

// A start whose create of the notification stream draws the answer of a cluster with no JetStream
// leader (10008, "JetStream system temporarily unavailable") creates the stream once the cluster
// has a leader again, within its hang guard: that answer is a cluster between leaders, which a
// loaded machine's missed heartbeats bring about, not a refusal of the create. A start on a cluster
// that never elects one ends at its hang guard, with an error that still names that answer. The
// rows run the start through a member cut off from the others (startMeetingNoLeader).
func TestAStartWhoseCreateMeetsAClusterWithNoLeaderCreatesTheStreamOnceOneIsElected(t *testing.T) {
	t.Parallel()
	t.Run("a leader is elected", func(t *testing.T) {
		t.Parallel()
		cluster, js := startClusterJetStream(t)
		startOnClusterAfterNoLeader(t, cluster, WithReplicas(1))
		if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 1 {
			t.Fatalf("the stream the start created has %d copies, want 1", info.Config.Replicas)
		}
	})
	t.Run("no leader is elected", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.StartCluster(t, 3)
		guard := 15 * time.Second
		_, err := startMeetingNoLeader(t, cluster, false, WithReplicas(1), WithStartHangGuard(guard))
		var refusal *nats.APIError
		switch {
		case err == nil:
			t.Fatal("the start on a cluster that never elected a JetStream leader returned no error")
		case !errors.Is(err, errHangGuard):
			t.Fatalf("the start on a cluster that never elected a JetStream leader answered %v, want its hang guard of %s to end it", err, guard)
		case !errors.As(err, &refusal) || refusal.ErrorCode != nats.JSErrCodeJetStreamNotAvailable:
			t.Fatalf("the start that its hang guard ended answered %v, want the error to name the cluster's answer that it had no leader (%d)", err, nats.JSErrCodeJetStreamNotAvailable)
		}
	})
}
