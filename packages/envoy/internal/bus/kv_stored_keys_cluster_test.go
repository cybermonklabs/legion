package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// On a real three-member cluster, with the bucket's stream on all three, StoredKeys takes the
// list the stream's leader answers, whichever member the request reaches, and refuses one a member
// answers while the stream has no leader. The bucket is opened through a member that is not the
// stream's leader, so the list is asked through that member. With the leader running, the leader
// answers, naming itself, and the list holds every key. The third member stops first and the
// leader stops second: stopping the leader first lets the two left elect the member as the
// stream's leader, so it answers as leader and its list is rightly taken. With the third stopped
// first, the leader keeps quorum with the member until the leader stops too; once both have
// stopped, the member left is alone, cannot win an election and has no leader, and nats-server
// lets it answer from its own copy (jetstream_api.go:2100-2104), naming no leader: that list is
// refused (ErrKeyListBehind), however whole the member's copy is. Until the member sees that it
// has lost its leader it does not answer at all, or answers that the cluster is not available, and
// no answer before or after is taken as a list.
func TestStoredKeysOnAClusterTakesTheLeadersListAndRefusesAMemberWithNoLeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitReady(t)
	config := func() *nats.KeyValueConfig {
		return &nats.KeyValueConfig{Bucket: "stored-keys-cluster", Replicas: 3, Storage: nats.MemoryStorage}
	}
	client, err := Connect(cluster.URLs())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, config())
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	for _, key := range []string{"a", "b"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	barrier, err := kv.WriteBarrier(context.Background())
	if err != nil {
		t.Fatalf("write the barrier: %v", err)
	}
	info, err := js.StreamInfo("KV_" + config().Bucket)
	if err != nil || info.Cluster == nil || cluster.Member(info.Cluster.Leader) < 0 {
		t.Fatalf("read the bucket's stream for its leader: %+v, %v", info, err)
	}
	leader := cluster.Member(info.Cluster.Leader)
	member := (leader + 1) % len(cluster.Servers)
	memberConn, memberJS := memberJetStream(t, cluster, member)
	memberKV, err := EnsureKeyValue(t.Context(), memberConn, memberJS, config())
	if err != nil {
		t.Fatalf("open the bucket through member %s: %v", cluster.Name(member), err)
	}

	ctx := testwait.Context(t)
	keys, err := memberKV.StoredKeys(ctx, ">", barrier)
	slices.Sort(keys)
	if err != nil || !slices.Equal(keys, []string{"a", "b"}) {
		t.Fatalf("StoredKeys through member %s with %s leading = %v, %v; want [a b], the leader's list", cluster.Name(member), cluster.Name(leader), keys, err)
	}

	third := (leader + 2) % len(cluster.Servers)
	cluster.Servers[third].Stop(t)
	cluster.Servers[leader].Stop(t)
	// Until the member sees that it has lost its leader it leaves a list's STREAM.INFO unanswered
	// (jetstream_api.go:2104-2133), and nothing answers that request later. So each ask waits for
	// its own answer until the test ends, and one still unanswered after askAgain is joined by the
	// next ask rather than given up: an answer counts whenever it comes, however long a loaded
	// machine takes to carry it. The member's refusal ends the wait, and a list fails the test.
	type answer struct {
		keys []string
		err  error
	}
	answered := make(chan answer)
	ask := func() time.Time {
		go func() {
			keys, err := memberKV.StoredKeys(ctx, ">", barrier)
			select {
			case answered <- answer{keys: keys, err: err}:
			case <-ctx.Done():
			}
		}()
		return time.Now()
	}
	var answers []string
	asked := ask()
	refusal := testwait.Until(t, "member "+cluster.Name(member)+", the one left of three, to refuse its list for naming no leader", func() (string, bool) {
		select {
		case got := <-answered:
			if got.err == nil {
				t.Fatalf("StoredKeys through member %s, the one left of three, took the list %v; want no list from a member with no leader (answers before it: %q)", cluster.Name(member), got.keys, answers)
			}
			if errors.Is(got.err, ErrKeyListBehind) {
				return got.err.Error(), true
			}
			answers = append(answers, got.err.Error())
			asked = ask()
		default:
			if time.Since(asked) >= askAgain {
				asked = ask()
			}
		}
		return fmt.Sprintf("the answers so far: %q", answers), false
	})
	if !strings.Contains(refusal, "names no leader") {
		t.Fatalf("the member's list was refused for %v, want for naming no leader", refusal)
	}
	t.Logf("refused after %d earlier answers %q: %v", len(answers), answers, refusal)
}

// askAgain is how long an ask of the member left goes unanswered before the next one goes out
// beside it. It is a pace, and ends no ask and no wait: an ask the member answers later still
// counts.
const askAgain = 100 * time.Millisecond
