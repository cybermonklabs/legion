package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// ledResponder answers STREAM.INFO of one stream on a plain server from a script: each read takes
// the next entry, an empty entry leaving that read unanswered, and the last entry answers every
// read after it.
type ledResponder struct {
	mu     sync.Mutex
	script []string
	reads  int
}

func newLedResponder(t *testing.T, url, stream string, script ...string) *ledResponder {
	t.Helper()
	r := &ledResponder{script: script}
	conn, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	_, err = conn.Subscribe(fmt.Sprintf(natsserver.JSApiStreamInfoT, stream), func(msg *nats.Msg) {
		r.mu.Lock()
		body := r.script[min(r.reads, len(r.script)-1)]
		r.reads++
		r.mu.Unlock()
		if body != "" {
			_ = msg.Respond([]byte(body))
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return r
}

// count is how many reads the responder was sent.
func (r *ledResponder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// ledInfo is the info of stream at three copies with leader, empty for none, and its other copies.
func ledInfo(t *testing.T, stream, leader string, copies ...jetstream.PeerInfo) string {
	t.Helper()
	cluster := &jetstream.ClusterInfo{Leader: leader}
	for i := range copies {
		cluster.Replicas = append(cluster.Replicas, &copies[i])
	}
	body, err := json.Marshal(jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: stream, Replicas: 3}, Cluster: cluster})
	require.NoError(t, err)
	return string(body)
}

// streamNotFound is a STREAM.INFO answer of err_code 10059.
const streamNotFound = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`

// After each pod's restart the hold waits for each present protected stream's group, read again
// until its info names a leader and every copy current (awaitStreamLed): nats-server answers a
// clustered stream's info from the group's leader alone, and a member whose JetStream started
// under 10 s ago answers nothing while its group has no leader (isGroupLeaderless), so a read
// sent then draws no answer within streams.RequestWait. Scripted on a
// plain server: two reads unanswered, then no leader, then a copy behind, then a copy offline,
// then led with every copy current, where the wait returns, at the sixth read. The control is the
// held command's one read of a stream whose group answers nothing: UNKNOWN when its wait ends. A
// group that never names a leader is UNKNOWN at the limit, naming the stream and why, and so is one
// that answers `stream not found` until then.
func TestHoldTheRestartWaitsForEachStreamsGroup(t *testing.T) {
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	const read = 300 * time.Millisecond

	sessions := kvStreamPrefix + bus.SessionBucket
	n2, n3 := jetstream.PeerInfo{Name: "n2", Current: true}, jetstream.PeerInfo{Name: "n3", Current: true}
	led := newLedResponder(t, url, sessions, "", "",
		ledInfo(t, sessions, ""),
		ledInfo(t, sessions, "n1", jetstream.PeerInfo{Name: "n2", Lag: 4}, n3),
		ledInfo(t, sessions, "n1", n2, jetstream.PeerInfo{Name: "n3", Offline: true}),
		ledInfo(t, sessions, "n1", n2, n3))
	require.NoError(t, awaitStreamLed(ctx, nc, "after pod envoy-nats-2's restart", sessions, read))
	require.Equal(t, 6, led.count(), "the wait returned before the group was led with every copy current")

	// The control: the held command's one read, of a stream whose group answers nothing.
	interests := kvStreamPrefix + bus.InterestBucket
	newLedResponder(t, url, interests, "")
	once, cancelOnce := context.WithTimeout(ctx, time.Second)
	defer cancelOnce()
	_, _, err = streams.StreamInfo(once, nc, interests)
	require.ErrorIs(t, err, context.DeadlineExceeded, "control: the one read of a group that answers nothing")
	t.Logf("control, the one read: %v", err)

	// A group that never names a leader is UNKNOWN at the limit.
	roles := kvStreamPrefix + bus.RoleClaimBucket
	newLedResponder(t, url, roles, ledInfo(t, roles, ""))
	limited, cancelLimited := context.WithTimeout(ctx, 2*time.Second)
	defer cancelLimited()
	err = awaitStreamLed(limited, nc, "after pod envoy-nats-0's restart", roles, read)
	unknown := requireUnknown(t, err, StepRestart, roles, "no leader yet", "after pod envoy-nats-0's restart")
	t.Logf("a group with no leader at the limit: %v", unknown)

	agents := kvStreamPrefix + bus.LegionAgentBucket
	newLedResponder(t, url, agents, streamNotFound)
	gone, cancelGone := context.WithTimeout(ctx, 2*time.Second)
	defer cancelGone()
	err = awaitStreamLed(gone, nc, "after pod envoy-nats-1's restart", agents, read)
	requireUnknown(t, err, StepRestart, agents, "stream not found")
}

// A wait that reaches its limit names the hub's last answer, and beside it a later read only when
// that read drew no answer in its own time: the read that the limit cut off says nothing of the hub.
func TestTheRestartNamesTheHubsLastAnswerAtItsLimit(t *testing.T) {
	stream := kvStreamPrefix + bus.LegionAgentBucket
	for _, row := range []struct {
		name       string
		limit      time.Duration
		unanswered bool
	}{
		{"the limit cuts off the read after it", time.Second, false},
		{"a read after it draws no answer", restartPoll + streamRead + time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := 0
			var err error
			onStandIn(t, func(string) string {
				if reads++; reads == 1 {
					return streamNotFound
				}
				return ""
			}, func(ctx context.Context, nc *nats.Conn) {
				within, cancel := context.WithTimeout(ctx, row.limit)
				defer cancel()
				err = awaitStreamLed(within, nc, "after pod envoy-nats-1's restart", stream, streamRead)
			})
			unknown := requireUnknown(t, err, StepRestart, stream, "it reads stream not found")
			require.Equal(t, row.unanswered, strings.Contains(unknown.Error(), "its last read: request "), "the UNKNOWN %v", unknown)
		})
	}
}

// Before the first eviction the hub's names say which protected streams are present, and one that
// they list is waited for though its first answer is `stream not found`, which a member without a
// copy gives while the stream's group has no leader. No other protected stream answers here, so a
// read of one that the names do not list would run to the limit.
func TestHoldTheRestartWaitsForAListedStreamThatAMemberAnswersNotFound(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	sessions := kvStreamPrefix + bus.SessionBucket
	lists := newListResponder(t, url)
	lists.streams = []jetstream.StreamInfo{{Config: jetstream.StreamConfig{Name: sessions}}}
	led := newLedResponder(t, url, sessions, streamNotFound,
		ledInfo(t, sessions, "n1", jetstream.PeerInfo{Name: "n2", Current: true}, jetstream.PeerInfo{Name: "n3", Current: true}))

	present, err := Restart{Limit: 20 * time.Second}.presentStreams(t.Context(), nc)
	require.NoError(t, err)
	require.Equal(t, []string{sessions}, present, "the protected streams that the restart waits for after each eviction")
	require.Equal(t, 2, led.count(), "the reads of the listed stream until its group was led")
}

// A `create-bucket --after-loss` that died during its restore leaves its bucket's assignment, which
// the hub's names list though no member has the stream, so a wait for its leader ends only at the
// limit. The hold of the workflow that recovers from it leaves that stream out, and any other hold
// is UNKNOWN. A member that has the stream puts it back among those that are waited for.
func TestTheRestartLeavesOutADeadRestoresStreamOnlyInTheWorkflowThatRecoversIt(t *testing.T) {
	bucket := kvStreamPrefix + bus.SessionConsumersBucket
	const limit = time.Minute
	for _, row := range []struct {
		name     string
		workflow holdrecord.Workflow
		info     string
		present  []string
		took     time.Duration
	}{
		{"the workflow that recovers it", holdrecord.WorkflowSelectionRecovery, streamNotFound, nil, streams.RequestWait},
		{"control: another workflow", holdrecord.WorkflowStreamsUpdate, streamNotFound, nil, limit},
		{"control: a member has it", holdrecord.WorkflowSelectionRecovery, ledInfo(t, bucket, "n1"), []string{bucket}, streams.RequestWait},
	} {
		t.Run(row.name, func(t *testing.T) {
			var present []string
			var err error
			var took time.Duration
			testwait.Bubble(t, func(t testing.TB) {
				nc, connectErr := nats.Connect(nats.DefaultURL, nats.NoReconnect(), nats.InProcessServer(standIn(func(subject string) string {
					if subject == natsserver.JSApiStreams {
						return `{"total":1,"offset":0,"limit":1024,"streams":["` + bucket + `"]}`
					}
					return row.info
				})))
				require.NoError(t, connectErr)
				defer nc.Close()
				start := time.Now()
				present, err = Restart{Limit: limit, MissingAccepted: MissingAccepted(row.workflow)}.presentStreams(context.Background(), nc)
				took = time.Since(start)
			})
			require.Equal(t, row.took, took, "the reading of the present streams ended with %v", err)
			if row.took == limit {
				requireUnknown(t, err, StepRestart, bucket, "stream not found")
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.present, present)
		})
	}
}
