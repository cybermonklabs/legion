// A start that finds a stream of more than one copy the provisioning step created or raised a
// moment ago answers once the stream has a leader that takes writes, on in-process three-server
// clusters (testnats.StartCluster).

package bus

import (
	"context"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// hasLeader reads stream within ctx and reports whether it names a leader then: the fact a start
// that answered must leave behind, read from one answer so that the row does not itself wait for
// it (rowRead). It reads the name alone, not whether that leader takes a write yet
// (leaderNotServing): a read a member other than the leader answers names the leader with no
// LeaderSince, so one read cannot tell, and each row's write after it is what shows the leader
// serves.
func hasLeader(t *testing.T, ctx context.Context, js nats.JetStreamContext, stream string) bool {
	t.Helper()
	info := rowRead(t, ctx, js, stream)
	return info.Cluster != nil && info.Cluster.Leader != ""
}

// raiseAsAnotherProgram raises bucket to three copies as the provisioning step does: one read of
// its stream (rowRead), then one update of it at three copies, both within ctx, the row's deadline.
// The update is answered at once, by the member that held the one copy, while the new group has
// no leader yet.
func raiseAsAnotherProgram(t *testing.T, ctx context.Context, js nats.JetStreamContext, bucket string) {
	t.Helper()
	raised := rowRead(t, ctx, js, "KV_"+bucket).Config
	raised.Replicas = 3
	if _, err := js.UpdateStream(&raised, nats.Context(ctx)); err != nil {
		t.Fatalf("the provisioning step's raise of %s: %v", bucket, err)
	}
}

// rowRead reads stream until a read is answered. Each read takes a context of its own, cut to
// RequestTimeout and to ctx, the row's deadline, and ends with it, so a read the server leaves
// unanswered (a member answers some reads with nothing at all, sentAgain) ends before the next is
// sent, and is logged. An answer that is an error, or the end of ctx, fails the row.
func rowRead(t *testing.T, ctx context.Context, js nats.JetStreamContext, stream string) *nats.StreamInfo {
	t.Helper()
	for {
		ask, cancel := context.WithTimeout(ctx, RequestTimeout)
		info, err := js.StreamInfo(stream, nats.Context(ask))
		cancel()
		switch {
		case err == nil:
			return info
		case !unanswered(err) || ctx.Err() != nil:
			t.Fatalf("read %s: %v", stream, err)
		default:
			t.Logf("read %s drew no answer (%v); reading it again", stream, err)
		}
	}
}

// A start's wait for a stream's leader does not end on a read that names the new leader before that
// leader takes a write: nats-server names it from its election on and stores a write only once it
// has applied its first entry as leader, which a read reports as Cluster.LeaderSince
// (leaderNotServing). A start that ended its wait on the name handed its caller a stream that
// dropped the first publish with no answer. Here the first two reads name n1 with no LeaderSince,
// and the wait must read until the third, which carries it. So must a start's check of a stream it
// finds (leaderless).
func TestAWaitForTheLeaderEndsOnlyOnceTheLeaderTakesWrites(t *testing.T) {
	t.Parallel()
	for _, step := range []streamStep{afterCreate, afterRaise, afterOpen} {
		reads := &scriptedReads{script: []string{"unserved", "unserved"}}
		if err := awaitStreamLeader(t.Context(), slog.New(slog.DiscardHandler), reads, step, "KV_envoy_unserved_test"); err != nil {
			t.Fatalf("after %s: the wait = %v, want nil once the leader serves", step, err)
		}
		if got := reads.reads.Load(); got != 3 {
			t.Fatalf("after %s: the wait read the stream %d times, want 3: it ended on a read whose leader took no write yet", step, got)
		}
	}
	unserved := servingStreamInfo("KV_envoy_unserved_test")
	unserved.Cluster.LeaderSince = nil
	if !leaderless(unserved) {
		t.Fatal("a start reads a stream whose named leader takes no write yet as led: its first write would draw no answer")
	}
	// A stream of one copy has no Raft node and reports no LeaderSince: its named member serves.
	unserved.Config.Replicas = 1
	if short := leaderNotServing(unserved); short != "" {
		t.Fatalf("a one-copy stream named with its member reads as %q, want serving: a wait on it would last to the hang guard", short)
	}
}

// A start that finds a bucket the provisioning step raised a moment ago, whose new group has not
// elected its leader yet, waits for that leader before it answers (OpenKeyValueAtStart). The raise
// was answered at once, with the stream leaderless, so a start that took the stream as it found it
// handed its caller a bucket whose first put drew no answer.
func TestAStartThatFindsAJustRaisedBucketAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_found_raised_test"
	wait := forgedWait(t)
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
	if _, err := OpenKeyValueAtStart(wait, conn, js, bucket); err != nil {
		t.Fatalf("open the one-copy bucket: %v", err)
	}
	raiseAsAnotherProgram(t, wait, js, bucket)
	kv, err := OpenKeyValueAtStart(wait, conn, js, bucket)
	if err != nil {
		t.Fatalf("a start that finds the raised bucket: %v", err)
	}
	if !hasLeader(t, wait, js, "KV_"+bucket) {
		t.Fatal("the start answered while the raised bucket's stream had no leader")
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("the first put after the start: %v", err)
	}
}
