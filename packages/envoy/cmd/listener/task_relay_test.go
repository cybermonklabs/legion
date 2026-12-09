package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
)

// Task rigs keep the listener's maintenance period (taskRelayInterval). A row that needs a later
// pass drives its configuration's clocktest.Fake after the relay arms that period; other rows
// create the bucket before the relay's first pass. Lookups wait to the shared give-up
// (untilGiveUp), not a private bound. The scheduled-read rows use their own fake and await the
// read's armed deadline before moving it.

// taskRig is a listener's /v1 routes and session relays over the in-process server (relayRig),
// with its task relay running beside them.
type taskRig struct {
	*relayRig
	tasks *taskRelay
}

// newTaskRigOn is a task rig on url whose session relays and task relay run as machine machineID,
// its task relay's watcher reading the bucket whole again readInterval after each read that
// completed, not holding its machine's durable binding until the test calls
// rig.relays.setOwned(true). Its /v1 routes write every registration as test-machine's
// (newSessionConsumerRigOn), so a session registered through a rig of another machine id is not
// that rig's to relay.
func newTaskRigOn(t *testing.T, url, machineID string, readInterval time.Duration) *taskRig {
	t.Helper()
	return newTaskRigAs(t, url, machineID, readInterval, nil, nil)
}

// newTaskRigAs is newTaskRigOn with its session relays and task relay started under edge, an edge
// listener's grant (edgeGrant), or nil for every other listener, as main starts them, and on clk,
// the relays' configuration clock, which the task relay's interval runs on: a clocktest.Fake the row
// moves, or nil for the real clock's timers with held bounds (holdTaskRigBounds). Every connection it
// opens, the listener's main and session-consumer connections and the test's view of the session
// consumers, connects with credentials: the NATS user the listener connects as on a server that
// names its users, or none on a server with no users.
func newTaskRigAs(t *testing.T, url, machineID string, readInterval time.Duration, edge *edgeGrant, clk clock.Clock, credentials ...bus.ConnectOption) *taskRig {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, append([]bus.ConnectOption{bus.WithReplicas(1)}, credentials...)...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	consumers := newSessionConsumerRigWithConnections(t, client, url, url, credentials, credentials)
	config := consumers.harness.config
	config.machineID = machineID
	config.edge = edge
	holdTaskRigBounds(t, consumers, &config, clk)
	relays, err := startSessionRelays(consumers.deps.consumers, config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	relays.clock = newRelayBounds()
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	return &taskRig{
		relayRig: &relayRig{sessionConsumerRig: consumers, relays: relays, url: url},
		tasks:    startTestTaskRelay(t, relays, taskRelayInterval, readInterval, untilGiveUp(t)),
	}
}

// startTestTaskRelay starts the task relay beside relays, as main starts it, with the interval,
// the scheduled read's interval and the lookup wait given, and stops it when the test ends.
func startTestTaskRelay(t *testing.T, relays *sessionRelays, interval, readInterval, openWait time.Duration) *taskRelay {
	t.Helper()
	tasks := startTaskRelay(relays, interval, readInterval, openWait)
	t.Cleanup(tasks.stop)
	return tasks
}

// claimTaskRole has sessionID claim role through rig's /v1/roles/set, as a worker claims its
// claim's role once it is ready.
func claimTaskRole(t *testing.T, rig *sessionConsumerRig, sessionID, role string) {
	t.Helper()
	rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
}

// createTaskBucket creates the task bucket on the server url names, with one revision a key, on
// file and with no TTL, through a connection of its own, and returns the JetStream context it was
// created through and its handle.
func createTaskBucket(t *testing.T, url string) (jetstream.JetStream, jetstream.KeyValue) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream as the daemon: %v", err)
	}
	return js, createTaskBucketOn(t, js)
}

// createTaskBucketOn creates the task bucket through js, the JetStream context of the bucket's
// writer: the daemon's stand-in on a server with no users, the writer's user on one with them.
func createTaskBucketOn(t *testing.T, js jetstream.JetStream) jetstream.KeyValue {
	t.Helper()
	ctx := testnats.Context(t)
	kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: legiontasks.Bucket, History: 1, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("create the task bucket as its writer: %v", err)
	}
	return kv
}

// taskStreamInfo is the task bucket's stream as js reads it now.
func taskStreamInfo(t *testing.T, js jetstream.JetStream) *jetstream.StreamInfo {
	t.Helper()
	ctx := testnats.Context(t)
	stream, err := js.Stream(ctx, legiontasks.Stream)
	if err != nil {
		t.Fatalf("read the task bucket's stream: %v", err)
	}
	return stream.CachedInfo()
}

// taskEpoch is the bucket's epoch as every program spells it: its stream's creation time
// (legiontasks.Epoch), read as the daemon reads it.
func taskEpoch(t *testing.T, js jetstream.JetStream) string {
	t.Helper()
	return legiontasks.Epoch(taskStreamInfo(t, js).Created)
}

// lastTaskRevision is the revision of the task bucket's latest write, its stream's last sequence:
// a delete's, which the delete itself does not answer.
func lastTaskRevision(t *testing.T, js jetstream.JetStream) uint64 {
	t.Helper()
	return taskStreamInfo(t, js).State.LastSeq
}

// encodedTask is task number's value as the bucket holds it.
func encodedTask(t *testing.T, number uint64) []byte {
	t.Helper()
	data, err := legiontasks.Value{Task: number}.Encode()
	if err != nil {
		t.Fatalf("encode task %d: %v", number, err)
	}
	return data
}

// putTask writes task number as key's value, as the daemon does, and returns the write's revision.
func putTask(t *testing.T, kv jetstream.KeyValue, key string, number uint64) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	revision, err := kv.Put(ctx, key, encodedTask(t, number))
	if err != nil {
		t.Fatalf("write task %d as %s's value: %v", number, key, err)
	}
	return revision
}

// deleteTask deletes key's value, as the daemon does once the claim has no task.
func deleteTask(t *testing.T, kv jetstream.KeyValue, key string) {
	t.Helper()
	ctx := testnats.Context(t)
	if err := kv.Delete(ctx, key); err != nil {
		t.Fatalf("delete %s's value: %v", key, err)
	}
}

// taskFrame is a task frame a session stand-in received on its relay subject.
type taskFrame struct {
	claim    string
	epoch    string
	op       string
	revision uint64
	data     []byte
	reply    string
}

// require fails the test unless the frame relays claim's record of epoch at revision: op, and
// data, the value's bytes as the bucket holds them (none for a delete).
func (f taskFrame) require(t *testing.T, claim, op, epoch string, revision uint64, data []byte) {
	t.Helper()
	if f.claim != claim || f.op != op || f.epoch != epoch || f.revision != revision || !bytes.Equal(f.data, data) {
		t.Fatalf("the task frame relays claim %q op %q epoch %q revision %d data %q, want claim %q op %q epoch %q revision %d data %q",
			f.claim, f.op, f.epoch, f.revision, f.data, claim, op, epoch, revision, data)
	}
}

// taskStandIn takes a session's frames on its relay subject on a NATS connection of its own, as a
// plugin in consumer mode does: each task frame (one carrying legiontasks.HeaderClaim) on tasks,
// and each frame of the session's own consumer, unanswered, on messages. One subscription takes
// both, so each channel holds its frames in the order the session's connection delivered them.
type taskStandIn struct {
	id       string
	conn     *natsgo.Conn
	tasks    chan taskFrame
	messages chan *natsgo.Msg
}

func startTaskStandIn(t *testing.T, url, sessionID string) *taskStandIn {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	return startTaskStandInOn(t, conn, sessionID)
}

// startTaskStandInOn is the stand-in of sessionID on conn, a connection the test opened.
func startTaskStandInOn(t *testing.T, conn *natsgo.Conn, sessionID string) *taskStandIn {
	t.Helper()
	standIn := &taskStandIn{id: sessionID, conn: conn, tasks: make(chan taskFrame, 64), messages: make(chan *natsgo.Msg, 64)}
	subscription, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		claim := msg.Header.Get(legiontasks.HeaderClaim)
		if claim == "" {
			standIn.messages <- msg
			return
		}
		revision, err := strconv.ParseUint(msg.Header.Get(legiontasks.HeaderRevision), 10, 64)
		if err != nil {
			t.Errorf("a task frame for %s carries revision %q: %v", sessionID, msg.Header.Get(legiontasks.HeaderRevision), err)
		}
		standIn.tasks <- taskFrame{
			claim:    claim,
			epoch:    msg.Header.Get(legiontasks.HeaderEpoch),
			op:       msg.Header.Get(legiontasks.HeaderOp),
			revision: revision,
			data:     msg.Data,
			reply:    msg.Reply,
		}
	})
	if err != nil {
		t.Fatalf("subscribe the stand-in of %s to its relay subject: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	return standIn
}

// next is the next task frame, with the test binary's deadline as the only bound of its wait
// (testwait.Receive).
func (s *taskStandIn) next(t *testing.T) taskFrame {
	t.Helper()
	return testwait.Receive(t, "a task frame on the relay subject of "+s.id, s.tasks)
}

// none fails the test when a task frame has arrived already. It waits for nothing: a caller reads
// it once a marker of its own shows that every frame the row forbids would have arrived by then
// (putRelayed), or once a state read shows that nothing relays to the session.
func (s *taskStandIn) none(t *testing.T) {
	t.Helper()
	select {
	case frame := <-s.tasks:
		t.Fatalf("%s received a task frame, want none: claim %q op %q revision %d", s.id, frame.claim, frame.op, frame.revision)
	default:
	}
}

// message is the next frame of the session's own consumer, with the test binary's deadline as the
// only bound of its wait (testwait.Receive).
func (s *taskStandIn) message(t *testing.T) *natsgo.Msg {
	t.Helper()
	return testwait.Receive(t, "a frame of the own consumer of "+s.id+" on its relay subject", s.messages)
}

// logRecords counts the JSON records of logs whose msg is name and that match accepts.
func logRecords(logs, name string, match func(map[string]any) bool) int {
	count := 0
	for line := range strings.SplitSeq(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != name {
			continue
		}
		if match(record) {
			count++
		}
	}
	return count
}

// anyRecord accepts every record.
func anyRecord(map[string]any) bool { return true }

// awaitTaskRead waits for rig's task relay to have read the bucket whole once, its watch's warm-up
// line naming entries keys.
func awaitTaskRead(t *testing.T, rig *taskRig, entries int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the task relay's read of the bucket's %d keys", entries), func() (int, bool) {
		reads := logRecords(rig.harness.logs.String(), taskRelayName+" cache warm-up", func(record map[string]any) bool {
			return record["entries"] == float64(entries)
		})
		return reads, reads > 0
	})
}

// taskProbe is a key the task bucket never holds, which awaitTaskPassed makes pending on a task
// relay to learn where run's passes stand: relayKey passes over a key the relay holds no record of
// at once, as it passes over each role a role change hands it that is no key of the bucket.
const taskProbe = "task-relay-test-probe"

// awaitTaskPassed waits until rig's task relay is done with every record of the task bucket
// through revision: each key those records made pending has been relayed or passed over and its
// relayKey has returned, so each frame the relay published of them is out on its session-consumer
// connection, and each line it logged of them is in its log. First its watcher has applied the
// bucket's stream through revision, read with no wait (kvwatch.Watcher.WaitCaughtUp with a bound
// of 0), which the watcher marks only once the relay's Apply has returned, so only once each of
// those keys is pending (taskCache.Apply). Then taskProbe is made pending twice (taskRelay.enqueue),
// each time until run has taken it off the pending keys (relayPending): run relays one pass at a
// time over the keys pending as the pass began, so the pass that took the second probe began once
// the pass that took the first had returned, and that one began once every key those records made
// pending was pending.
func awaitTaskPassed(t *testing.T, rig *taskRig, revision uint64) {
	t.Helper()
	ctx := testnats.Context(t)
	testwait.Until(t, fmt.Sprintf("the task relay's watcher to apply the task bucket through revision %d", revision), func() (string, bool) {
		rig.tasks.mu.Lock()
		watcher := rig.tasks.watcher
		rig.tasks.mu.Unlock()
		if watcher == nil {
			return "the bucket not open yet", false
		}
		progress, err := watcher.WaitCaughtUp(ctx, 0)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("applied through revision %d", progress.Applied), progress.Applied >= revision
	})
	for _, probe := range []string{"first", "second"} {
		rig.tasks.enqueue(taskProbe)
		testwait.Until(t, "the task relay's pass to take its "+probe+" probe", func() (bool, bool) {
			rig.tasks.eventsMu.Lock()
			defer rig.tasks.eventsMu.Unlock()
			_, pending := rig.tasks.pending[taskProbe]
			return pending, !pending
		})
	}
}

// awaitRoleClaimApplied waits until rig's role claim watcher has applied role's claim record as the
// bucket holds it now. The watcher's Apply stores the claim in the registry's role claim view and
// hands role to each OnRoleHolderChange function, the task relay's enqueue among them, before it
// returns (store's roleCache.Apply), and the watcher raises what it has applied only once Apply has
// returned, which WaitCaughtUp with a bound of 0 reads with no wait, as awaitTaskPassed reads the
// task relay's watcher. The watcher is reached as roleClaimCopy reaches it.
func awaitRoleClaimApplied(t *testing.T, rig *taskRig, role string) {
	t.Helper()
	ctx := testnats.Context(t)
	registry := rig.harness.registry
	claim, err := registry.RoleClaim(ctx, role)
	if err != nil || claim.Revision == 0 {
		t.Fatalf("read role %s's claim: revision %d, %v; want the claim's record", role, claim.Revision, err)
	}
	_, _, watcher := roleClaimCopy(t, registry)
	testwait.Until(t, fmt.Sprintf("the role claim watcher to apply role %s's claim at revision %d", role, claim.Revision), func() (string, bool) {
		progress, err := watcher.WaitCaughtUp(ctx, 0)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("applied through revision %d", progress.Applied), progress.Applied >= claim.Revision
	})
}

// putRelayed writes task number as key's value, key a claim whose role session holds, requires the
// write to be session's next task frame, and returns its revision. It is the marker that proves
// session's absences with no quiet window. run relays one key at a time (relayKey) and publishes
// each frame on the relay's one session-consumer connection, whose frames reach session's
// subscription in the order they were published, so session takes before this one every frame
// published to it by a relay of a key that began before this write's relay did (the require then
// fails naming it): each relay that read an earlier revision of key, each relay whose frame to
// another session a stand-in had taken before the write, and each relay awaitTaskPassed waited for
// before it. A frame another listener's relay published keeps no order with this one.
func putRelayed(t *testing.T, session *taskStandIn, kv jetstream.KeyValue, key, epoch string, number uint64) uint64 {
	t.Helper()
	revision := putTask(t, kv, key, number)
	session.next(t).require(t, key, legiontasks.OpPut, epoch, revision, encodedTask(t, number))
	return revision
}

// A value written before anyone holds its claim's role is relayed to nobody, and the moment a
// session claims the role it is relayed the claim's current value, once, naming its revision and
// the bucket's epoch. What the session was relayed is read up to a marker each time (putRelayed):
// a value of another claim whose role it holds, written once the relay is done with the first
// value, and then the claim's next value, written once both of the claim's deliveries to the role
// view have been relayed.
func TestTaskRelayRelaysTheCurrentValueWhenTheRoleIsClaimed(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_task_claimed"
	// own is a claim whose role the session holds from its start, whose value is the first marker.
	claim, own := "legion-infra-infra-2811-1-implementer", "legion-infra-infra-2811-2-implementer"
	// The value is written before the listener starts. The relay opens the bucket only once the
	// listener gives consumer delivery (consumerGrantHeld), which its start learns, so its first
	// read of the bucket finds the value, the one key the bucket holds until the first marker.
	url := testnats.URL(t)
	js, kv := createTaskBucket(t, url)
	revision := putTask(t, kv, claim, 3)
	rig := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	rig.relays.setOwned(true)
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, own)
	epoch := taskEpoch(t, js)
	// The relay holds the value from its first read, and nobody holds the role yet: it relays
	// nothing, up to the marker written once the relay is done with the value.
	awaitTaskRead(t, rig, 1)
	awaitTaskPassed(t, rig, revision)
	putRelayed(t, session, kv, own, epoch, 1)

	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)

	session.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 3))
	// The claim reaches the role view twice, as this listener's own write and as the watch's copy
	// of it, each handing the relay the key (taskRelay.enqueue), and the value is relayed once, up
	// to the claim's next value. The own write reached the view before the claim route answered
	// (store.Registry.SetRoleWithPrevious), the watch's copy once the role claim watcher has applied
	// the claim (awaitRoleClaimApplied), and every relay of the key either made pending has
	// published its frame once awaitTaskPassed returns. So the next value, written after that, is
	// relayed after each of them, and is the next frame only if the current value was relayed once;
	// and no delivery of the claim is left to relay the claim's value again after it.
	awaitRoleClaimApplied(t, rig, claim)
	awaitTaskPassed(t, rig, revision)
	putRelayed(t, session, kv, claim, epoch, 4)
	session.none(t)
}

// An edge listener runs no task relay, since its grant holds none of the task bucket's reads
// (natsgrant.Edge): a session of its own that holds a claim's role, with the claim's value written,
// is relayed no task value, and the listener logs nothing of the task relay. That is read from the
// rig's state, with no quiet window: startTaskRelay gives the edge listener no relay at all, so
// nothing watches the bucket or publishes a task frame. The session's relay socket
// (relay_socket.go), which an edge replica serves on the same server and the session's client
// subscribes to its relay subject, is sent no frame either, and nothing at all is published on that
// subject for it to pass over. The same steps through a listener without the edge's grant relay the
// value, which shows the rig sees a relay when one is made: the session's stand-in takes the task
// frame, and the socket, offered that frame on the relay subject, passes it over, since it carries
// no reply and so no relay receipt naming the session (relayReceiptOf), and sends its client
// nothing.
func TestTaskRelayDoesNotRunAtTheEdge(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_task_edge"
	claim := "legion-priv-priv-1-1-implementer"
	// start is a listener under edge on a server of its own, holding its machine's durable
	// binding, whose session sessionID holds the role of claim, whose value is task 3, with the
	// session's relay socket open on an edge replica of that server and subscribed to its relay
	// subject before the role is claimed. It returns the rig, the session's stand-in, the socket
	// replica, the socket's client, the bucket's epoch and the value's revision.
	start := func(t *testing.T, edge *edgeGrant) (*taskRig, *taskStandIn, *relaySocketRig, *relaySocketClient, string, uint64) {
		t.Helper()
		url := testnats.URL(t)
		js, kv := createTaskBucket(t, url)
		revision := putTask(t, kv, claim, 3)
		rig := newTaskRigAs(t, url, "test-machine", taskRelayReadInterval, edge, nil)
		rig.relays.setOwned(true)
		session := startTaskStandIn(t, url, sessionID)
		replica := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
		socket, _ := replica.open(t, sessionID)
		socket.subscribeOwn(sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
		return rig, session, replica, socket, taskEpoch(t, js), revision
	}
	const passedOver = "listener: the relay socket passed over a message on its relay subject whose reply is no receipt of its session"
	t.Run("at the edge", func(t *testing.T) {
		rig, session, replica, socket, _, _ := start(t, testEdgeGrant(t, metrics.New()))
		if rig.tasks != nil {
			t.Fatalf("the edge listener runs a task relay, want none: its grant holds none of the task bucket's reads")
		}
		session.none(t)
		if logs := rig.harness.logs.String(); strings.Contains(logs, taskRelayName) {
			t.Fatalf("the edge listener logged of the task relay, which it does not run:\n%s", logs)
		}
		if logs := replica.logs.String(); strings.Contains(logs, passedOver) {
			t.Fatalf("the socket replica was offered a message on the edge session's relay subject, want none published there:\n%s", logs)
		}
		socket.requireNothingThroughPong("the edge session's relay socket")
	})
	t.Run("without the edge's grant", func(t *testing.T) {
		_, session, replica, socket, epoch, revision := start(t, nil)
		session.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 3))
		testwait.Until(t, "the socket replica passing over the task frame, which carries no reply", func() (int, bool) {
			passed := logRecords(replica.logs.String(), passedOver, func(record map[string]any) bool {
				return record["reply"] == ""
			})
			return passed, passed > 0
		})
		socket.requireNothingThroughPong("the relay socket offered a task frame")
	})
}

// Each newer value of the claim the session holds the role of is relayed as it is written: a new
// number, the same number written again (a value written again keeps its number and gets a
// revision of its own), and a delete, which carries no data. Each value is relayed once: a frame
// of a value relayed again would come before the next value's (putRelayed), and a last value is
// written to mark the end.
func TestTaskRelayRelaysEachNewerValue(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, kv := createTaskBucket(t, url)
	rig := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	rig.relays.setOwned(true)
	const sessionID = "ses_task_newer"
	claim := "legion-infra-infra-2811-1-reviewer"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
	epoch := taskEpoch(t, js)

	for _, number := range []uint64{1, 2, 2} {
		revision := putTask(t, kv, claim, number)
		session.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, number))
	}
	deleteTask(t, kv, claim)
	session.next(t).require(t, claim, legiontasks.OpDelete, epoch, lastTaskRevision(t, js), nil)
	revision := putTask(t, kv, claim, 3)
	session.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 3))
	putRelayed(t, session, kv, claim, epoch, 4)
	session.none(t)
}

// A session that does not hold the role of a claim is relayed none of its values: not a session
// holding another role, not a key whose role nobody holds, and not the session that held the role
// before another claimed it, while the session that claimed it is relayed the current value at its
// claim and each value after it. What each session was relayed is read up to a marker of its own
// (putRelayed), a value of another claim whose role it holds, written once the relay is done with
// the values it must not have relayed to it.
func TestTaskRelayRelaysNothingToASessionThatDoesNotHoldTheRole(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, kv := createTaskBucket(t, url)
	rig := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	rig.relays.setOwned(true)
	const holderID, bystanderID = "ses_task_holder", "ses_task_bystander"
	claim, nobodys := "legion-infra-infra-2811-1-tester", "legion-infra-infra-2811-3-tester"
	// The claims whose values are the markers: the bystander's other role, and one the holder holds
	// beside the claim.
	bystanderOwn, holderOwn := "legion-infra-infra-2811-2-tester", "legion-infra-infra-2811-4-tester"
	holder := startTaskStandIn(t, rig.url, holderID)
	bystander := startTaskStandIn(t, rig.url, bystanderID)
	rig.subscribe(t, consumerRegistration(holderID, "epoch-1"))
	rig.subscribe(t, consumerRegistration(bystanderID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, holderID, claim)
	claimTaskRole(t, rig.sessionConsumerRig, holderID, holderOwn)
	claimTaskRole(t, rig.sessionConsumerRig, bystanderID, bystanderOwn)
	epoch := taskEpoch(t, js)

	revision := putTask(t, kv, claim, 7)
	holder.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 7))
	// The relay is done with the claim's value and with that of a key whose role nobody holds.
	awaitTaskPassed(t, rig, putTask(t, kv, nobodys, 1))
	putRelayed(t, bystander, kv, bystanderOwn, epoch, 1)
	putRelayed(t, holder, kv, holderOwn, epoch, 1)

	// The role moves to the bystander: it is relayed the claim's current value, and each value
	// after it, and the session that held the role is relayed nothing more, up to markers written
	// once the bystander took the last value.
	claimTaskRole(t, rig.sessionConsumerRig, bystanderID, claim)
	bystander.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 7))
	revision = putTask(t, kv, claim, 8)
	bystander.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 8))
	putRelayed(t, holder, kv, holderOwn, epoch, 2)
	putRelayed(t, bystander, kv, bystanderOwn, epoch, 2)
	holder.none(t)
	bystander.none(t)
}

// The session a value is relayed to is the one the role's claim record names, never the one the
// listener's role claim copy names when the two differ, as for every listener act that turns on
// who holds a role: with the copy naming the bystander for the holder's role, a new value goes to
// the holder and the bystander hears nothing, and with the holder's claim lost from the copy, a new
// value still goes to the holder. What each session was relayed is read up to a marker of its own
// (putRelayed), a value of another claim whose role it holds, written once the holder took the
// value.
func TestTaskRelayRelaysToTheSessionTheClaimRecordNames(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, kv := createTaskBucket(t, url)
	rig := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	rig.relays.setOwned(true)
	const holderID, bystanderID = "ses_task_record", "ses_task_copy"
	claim := "legion-infra-infra-2811-1-planner"
	// The claims whose values are the markers, one each session holds beside the drift's.
	holderOwn, bystanderOwn := "legion-infra-infra-2811-2-planner", "legion-infra-infra-2811-3-planner"
	holder := startTaskStandIn(t, rig.url, holderID)
	bystander := startTaskStandIn(t, rig.url, bystanderID)
	rig.subscribe(t, consumerRegistration(holderID, "epoch-1"))
	rig.subscribe(t, consumerRegistration(bystanderID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, holderID, claim)
	claimTaskRole(t, rig.sessionConsumerRig, holderID, holderOwn)
	claimTaskRole(t, rig.sessionConsumerRig, bystanderID, bystanderOwn)
	epoch := taskEpoch(t, js)
	registry := rig.harness.registry

	// The surplus direction: the copy names the bystander, the record the holder.
	holdRoleInCopy(t, registry, claim, bystanderID)
	requireDrift(t, registry, claim, bystanderID, holderID)
	revision := putTask(t, kv, claim, 4)
	holder.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 4))
	putRelayed(t, bystander, kv, bystanderOwn, epoch, 1)

	// The lost direction: the copy names nobody, the record the holder.
	dropRoleFromCopy(t, registry, claim)
	requireDrift(t, registry, claim, "", holderID)
	revision = putTask(t, kv, claim, 5)
	holder.next(t).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 5))
	putRelayed(t, bystander, kv, bystanderOwn, epoch, 2)
	putRelayed(t, holder, kv, holderOwn, epoch, 1)
	bystander.none(t)
	holder.none(t)
}

// A task frame names the key's revision and the bucket's epoch, the RFC 3339 creation time of the
// bucket's stream, and carries no reply subject: the relay asks nothing of the session, so a client
// has no subject to answer it on, and no answer of a client reaches the listener. A bucket deleted
// and created again is a new epoch, whose revisions count from 1 again, and its frames say so; the
// new epoch's first value is relayed once, up to its next value (putRelayed).
func TestTaskRelayFrameNamesTheRevisionAndEpoch(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, kv := createTaskBucket(t, url)
	fake := clocktest.New(time.Now())
	rig := newTaskRigAs(t, url, "test-machine", taskRelayReadInterval, nil, fake)
	rig.relays.setOwned(true)
	const sessionID = "ses_task_epoch"
	claim := "legion-infra-infra-2811-1-planner"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
	created := taskStreamInfo(t, js).Created

	revision := putTask(t, kv, claim, 5)
	frame := session.next(t)
	frame.require(t, claim, legiontasks.OpPut, legiontasks.Epoch(created), revision, encodedTask(t, 5))
	if epoch, err := time.Parse(time.RFC3339Nano, frame.epoch); err != nil || !epoch.Equal(created) {
		t.Fatalf("the frame's epoch %q reads as %v (%v), want the stream's creation time %v", frame.epoch, epoch, err, created)
	}
	if frame.reply != "" {
		t.Fatalf("the task frame carries reply subject %q, want none", frame.reply)
	}
	awaitRoleClaimApplied(t, rig, claim)
	awaitTaskPassed(t, rig, revision)
	// The watcher's normal stream probe is two seconds. The old bucket's completed pass has no
	// claim read left on this clock when the probe fires.
	const probeInterval = 2 * time.Second
	fake.AwaitArmedAt(t, "the task watcher's next stream probe", fake.Now().Add(probeInterval))
	maintenance := fake.Now().Add(taskRelayInterval)
	fake.AwaitArmedAt(t, "the task relay's first maintenance period", maintenance)

	// The daemons create the bucket again: a new epoch, its revisions from 1.
	if err := js.DeleteKeyValue(testnats.Context(t), legiontasks.Bucket); err != nil {
		t.Fatalf("delete the task bucket: %v", err)
	}
	kv = createTaskBucketOn(t, js)
	epoch := taskEpoch(t, js)
	if epoch == legiontasks.Epoch(created) {
		t.Fatalf("the bucket created again carries the epoch %q of the one deleted", epoch)
	}
	revision = putTask(t, kv, claim, 6)
	if revision != 1 {
		t.Fatalf("the bucket created again wrote its first value at revision %d, want 1", revision)
	}
	// A live watcher detects the new epoch at its normal probe. If deletion ended the watcher,
	// only the relay's maintenance pass can replace it; drive that armed period after observing
	// the terminal state, when no watcher read can arm a claim bound during the move.
	fake.Advance(probeInterval)
	ended := testwait.Until(t, "the task watcher to read the new epoch or end with the deleted bucket", func() (error, bool) {
		rig.tasks.mu.Lock()
		watcher, current := rig.tasks.watcher, rig.tasks.epoch
		rig.tasks.mu.Unlock()
		err := watcher.Err()
		return err, current == epoch || err != nil
	})
	if ended != nil {
		fake.Set(maintenance)
	}
	session.next(t).require(t, claim, legiontasks.OpPut, epoch, 1, encodedTask(t, 6))
	putRelayed(t, session, kv, claim, epoch, 7)
	session.none(t)
}

// What the relay relayed of a key is kept only while it holds the key's record: a bucket deleted
// and created again drops it for every key of the earlier bucket, a key the new one lacks
// included, and a frame that was out when a read dropped its key's record records nothing.
func TestTaskRelayKeepsWhatItRelayedOnlyOfAKeyItHolds(t *testing.T) {
	t.Parallel()
	relay := &taskRelay{
		wake:    make(chan struct{}, 1),
		pending: map[string]struct{}{},
		records: map[string]taskRecord{},
		relayed: map[string]taskRelayed{},
	}
	cache := taskCache{relay}
	const kept, gone = "legion-infra-infra-2811-1-implementer", "legion-infra-infra-2811-2-implementer"
	// readBucket is one whole read of the bucket, delivering a put of each key in turn.
	readBucket := func(read kvwatch.Read, keys ...string) {
		cache.BeginRead(read)
		for index, key := range keys {
			cache.Apply(kvwatch.Entry{Key: key, Op: kvwatch.OpPut, Revision: uint64(index + 1)}, read)
		}
		cache.CompleteRead(read)
	}
	readBucket(kvwatch.Read{Epoch: 1, Stream: time.Unix(1, 0)}, kept, gone)
	firstEpoch := relay.epoch
	for _, key := range []string{kept, gone} {
		relay.relayedTo(key, taskRelayed{session: "ses_task_kept", epoch: firstEpoch, revision: relay.records[key].revision})
	}
	if len(relay.relayed) != 2 {
		t.Fatalf("the relay keeps %v as relayed, want both keys of the bucket", relay.relayed)
	}

	// The bucket is deleted and created again, holding kept alone.
	readBucket(kvwatch.Read{Epoch: 2, Recreated: true, Stream: time.Unix(2, 0)}, kept)
	if sent, ok := relay.relayed[gone]; ok {
		t.Fatalf("the relay keeps %+v as relayed of %s, which the bucket created again does not hold", sent, gone)
	}

	// A frame of gone, published from the earlier bucket's record before the read dropped it.
	relay.relayedTo(gone, taskRelayed{session: "ses_task_kept", epoch: firstEpoch, revision: 2})
	if sent, ok := relay.relayed[gone]; ok {
		t.Fatalf("the relay recorded %+v as relayed of %s after a read dropped its record", sent, gone)
	}
}

// relayedRecord is what rig's task relay holds of key: the op of its record, and whether it holds
// a record and what it relayed of it.
func relayedRecord(rig *taskRig, key string) (op string, held, relayed bool) {
	rig.tasks.mu.Lock()
	defer rig.tasks.mu.Unlock()
	record, held := rig.tasks.records[key]
	_, relayed = rig.tasks.relayed[key]
	return record.op, held, relayed
}

// A finished claim's value is deleted, and the delete is relayed to the session holding the
// claim's role. The bucket keeps one revision a key, on file, with no TTL, so the delete marker
// stays until the bucket's writer purges it once it is old, and a purge sends the watch nothing,
// so the relay still holds the delete's record and what it relayed of it. Its watcher's scheduled
// whole read of the bucket (taskRelayReadInterval, here a fifth of a second on a clocktest.Fake the
// row moves to the read once it has purged the marker) finds no record of the key, and both leave
// the relay's memory, while the record of a key the bucket still holds stays.
//
// Without the scheduled read (kvwatch.WithScheduledRead), the delete's record would stay until a
// rewatch, and the test would fail.
func TestTaskRelayForgetsAPurgedDeleteAtItsScheduledRead(t *testing.T) {
	t.Parallel()
	// The scheduled read's interval: short of the watcher's stream probe (two seconds), the first
	// of its other waits, so the move to the read fires no other wait of the watcher's.
	const readInterval = 200 * time.Millisecond
	// The relays' configuration clock, which the task relay's interval and its watcher's waits run
	// on (taskRelay.run, taskRelay.open): it moves only when the row moves it. The bucket is created
	// before the listener starts, so the relay opens it at its first look, which no tick makes.
	fake := clocktest.New(time.Now())
	url := testnats.URL(t)
	js, kv := createTaskBucket(t, url)
	rig := newTaskRigAs(t, url, "test-machine", readInterval, nil, fake)
	rig.relays.setOwned(true)
	const sessionID = "ses_task_purged"
	finished, held := "legion-infra-infra-2811-1-tester", "legion-infra-infra-2811-2-tester"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, finished)
	epoch := taskEpoch(t, js)

	revision := putTask(t, kv, finished, 1)
	session.next(t).require(t, finished, legiontasks.OpPut, epoch, revision, encodedTask(t, 1))
	putTask(t, kv, held, 1)
	deleteTask(t, kv, finished)
	session.next(t).require(t, finished, legiontasks.OpDelete, epoch, lastTaskRevision(t, js), nil)
	testwait.Until(t, "the relay's record of the relayed delete", func() (string, bool) {
		op, holds, relayed := relayedRecord(rig, finished)
		return fmt.Sprintf("op %q, held %v, relayed %v", op, holds, relayed), holds && relayed && op == legiontasks.OpDelete
	})

	// The writer's purge of the marker, by its key's subject.
	ctx := testnats.Context(t)
	stream, err := js.Stream(ctx, legiontasks.Stream)
	if err != nil {
		t.Fatalf("read the task bucket's stream: %v", err)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject("$KV."+legiontasks.Bucket+"."+finished)); err != nil {
		t.Fatalf("purge the delete marker of %s: %v", finished, err)
	}

	// The watcher's first read, made as the relay opened the bucket, completed at the fake's
	// moment, which the row has not moved, and armed the scheduled read one interval past it
	// (kvwatch.WithScheduledRead). The row moves the fake there now the marker is purged, so the
	// read the move fires is made after the purge.
	due := fake.Now().Add(readInterval)
	fake.AwaitArmedAt(t, "the task relay's scheduled read, armed once its first read of the bucket completed", due)
	fake.Advance(readInterval)
	testwait.Until(t, "the scheduled read to drop the purged key's record", func() (string, bool) {
		_, holds, relayed := relayedRecord(rig, finished)
		return fmt.Sprintf("held %v, relayed %v", holds, relayed), !holds && !relayed
	})
	if op, holds, _ := relayedRecord(rig, held); !holds || op != legiontasks.OpPut {
		t.Fatalf("the relay holds %s as op %q (held %v) after the scheduled read, want its put: the bucket still holds it", held, op, holds)
	}
	session.none(t)
}

// Every listener watches the bucket, and only the one that relays the session's own consumer
// relays its claim's value: the listener its entry names, while it holds its machine's durable
// binding. A listener of another machine id relays nothing, nor does a second task of the same
// machine id while it does not hold the binding; once the binding moves to it, it relays and the
// task that let go of it does not. What each listener relayed is read from its own record of the
// frames it published (relayedRevisions), once its relay is done with the value
// (awaitTaskPassed): a frame another listener publishes keeps no order with the owner's on the
// session's subscription, so no marker of the owner's reaches it.
func TestTaskRelayOnlyTheOwningListenerPublishes(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, kv := createTaskBucket(t, url)
	owner := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	owner.relays.setOwned(true)
	elsewhere := newTaskRigOn(t, url, "other-machine", taskRelayReadInterval)
	elsewhere.relays.setOwned(true)
	// A rolling deploy's second task of the owner's machine, which does not hold the binding yet.
	successor := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	const sessionID = "ses_task_owned"
	claim := "legion-infra-infra-2811-1-merger"
	session := startTaskStandIn(t, url, sessionID)
	owner.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, owner.sessionConsumerRig, sessionID, claim)
	awaitTaskRead(t, owner, 0)
	awaitTaskRead(t, elsewhere, 0)

	first := putTask(t, kv, claim, 1)
	session.next(t)
	awaitTaskPassed(t, owner, first)
	awaitTaskPassed(t, elsewhere, first)
	// The waiting task's relay opens the bucket only once a session consumer call of its own has
	// succeeded (consumerGrantHeld), and holds no record to relay until then.
	successor.tasks.mu.Lock()
	opened := successor.tasks.watcher != nil
	successor.tasks.mu.Unlock()
	if opened {
		awaitTaskPassed(t, successor, first)
	}
	if owned, other, waiting := relayedRevisions(owner, claim), relayedRevisions(elsewhere, claim), relayedRevisions(successor, claim); !slices.Equal(owned, []uint64{first}) || len(other) != 0 || len(waiting) != 0 {
		t.Fatalf("the task relays logged relaying revisions %v (the owner), %v (another machine's listener) and %v (the waiting task), want the owner's %d alone",
			owned, other, waiting, first)
	}
	session.none(t)

	owner.relays.setOwned(false)
	successor.relays.setOwned(true)
	awaitTaskRead(t, successor, 1)
	revision := putTask(t, kv, claim, 2)
	// The successor relays from here: the value written now, and the one it read at its open,
	// which the session already holds and takes once for its revision, when it relays that too.
	for {
		if frame := session.next(t); frame.revision == revision {
			break
		}
	}
	awaitTaskPassed(t, owner, revision)
	awaitTaskPassed(t, elsewhere, revision)
	awaitTaskPassed(t, successor, revision)
	owned, other, taken := relayedRevisions(owner, claim), relayedRevisions(elsewhere, claim), relayedRevisions(successor, claim)
	if !slices.Equal(owned, []uint64{first}) || len(other) != 0 || len(taken) == 0 || slices.Index(taken, revision) != len(taken)-1 {
		t.Fatalf("after the binding moved the task relays logged relaying revisions %v (the owner), %v (another machine's listener) and %v (the successor), want the successor alone to relay more, revision %d last and once",
			owned, other, taken, revision)
	}
	session.none(t)
}

// relayedRevisions is the revision of each record of claim that rig's task relay logged relaying
// (taskRelayRelayedLine), in the order it relayed them. The relay writes that line once the frame
// is published, so the lines tell which listener published each frame a session received.
func relayedRevisions(rig *taskRig, claim string) []uint64 {
	var revisions []uint64
	for _, record := range linesIn(rig.harness.logs.String(), taskRelayRelayedLine, map[string]any{"claim": claim}) {
		revisions = append(revisions, uint64(record["revision"].(float64)))
	}
	return revisions
}

// listenerGrantWithoutTaskBucket is a publish grant of a listener of machine machineID that gives
// consumer delivery and holds none of the task bucket's reads: natsgrant.Listener less those reads
// (natsgrant.KVRead of legiontasks.Bucket), less the listener state and last-seen buckets' calls
// (natsgrant.ListenerState, natsgrant.LastSeen) and less the known-session bucket's purge. It is
// spelled here from the names that grant is built from, as listenerGrantBeforeSessionConsumers
// spells the one before session consumers.
func listenerGrantWithoutTaskBucket(machineID string) []string {
	durable := bus.ListenerDurable(machineID)
	allow := []string{
		bus.NotificationTopicPrefix + ">",
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.STREAM.CREATE." + bus.Stream,
		"$JS.API.STREAM.UPDATE." + bus.Stream,
		"$JS.API.STREAM.MSG.GET." + bus.Stream,
		"$JS.API.CONSUMER.INFO." + bus.Stream + "." + durable,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + durable,
		"$JS.ACK." + bus.Stream + "." + durable + ".>",
		"$JS.API.INFO",
	}
	for _, bucket := range bus.ListenerBuckets() {
		stream := "KV_" + bucket
		allow = append(allow,
			"$JS.API.STREAM.INFO."+stream,
			"$JS.API.STREAM.CREATE."+stream,
			"$JS.API.STREAM.UPDATE."+stream,
			"$JS.API.DIRECT.GET."+stream+".>",
			"$JS.API.STREAM.MSG.GET."+stream,
			"$KV."+bucket+".>",
			"$JS.API.CONSUMER.CREATE."+stream+".>",
			"$JS.API.CONSUMER.DELETE."+stream+".>",
			"$JS.FC."+stream+".>",
		)
	}
	return append(allow,
		"$JS.API.STREAM.PURGE.KV_"+bus.InterestBucket,
		"$JS.API.CONSUMER.CREATE."+bus.Stream+".*",
		"$JS.API.CONSUMER.CREATE."+bus.Stream+".*.>",
		"$JS.API.CONSUMER.INFO."+bus.Stream+".*",
		"$JS.API.CONSUMER.DELETE."+bus.Stream+".*",
		"$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".*",
		"$JS.API.CONSUMER.LIST."+bus.Stream,
		"$JS.ACK."+bus.Stream+".*.>",
	)
}

// taskFirstIntervalRefusals counts the task relay's refusals stamped before the end of its first
// interval. The next tick is armed only after the first repair returns, so a refusal from the next
// interval cannot be earlier than the first refusal plus taskRelayInterval. These are the
// subprocess's stamps, not the moments the test happened to read its output.
func taskFirstIntervalRefusals(logs, subject string) (int, error) {
	var first time.Time
	count := 0
	for _, record := range linesIn(logs, taskRelayRefusedLine, map[string]any{"level": "ERROR", "missing_subject": subject}) {
		stamp, _ := record["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return 0, fmt.Errorf("read the task relay's refusal timestamp %q: %w", stamp, err)
		}
		if first.IsZero() {
			first = at
		}
		if at.Before(first.Add(taskRelayInterval)) {
			count++
		}
	}
	return count, nil
}

func TestTaskRelayFirstIntervalRefusalsUseTheProgramTimestamps(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO." + legiontasks.Stream
	first := time.Unix(0, 0)
	for _, row := range []struct {
		name   string
		stamps []time.Duration
		want   int
	}{
		{name: "one refusal", stamps: []time.Duration{0}, want: 1},
		{name: "the next interval begins at the exact boundary", stamps: []time.Duration{0, taskRelayInterval}, want: 1},
		{name: "one nanosecond short still belongs to the first interval", stamps: []time.Duration{0, taskRelayInterval - time.Nanosecond}, want: 2},
		{name: "a duplicate followed by the next interval", stamps: []time.Duration{0, time.Second, taskRelayInterval}, want: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logs strings.Builder
			for _, stamp := range row.stamps {
				fmt.Fprintf(&logs, "{\"time\":%q,\"msg\":%q,\"level\":\"ERROR\",\"missing_subject\":%q}\n",
					first.Add(stamp).Format(time.RFC3339Nano), taskRelayRefusedLine, subject)
			}
			if got, err := taskFirstIntervalRefusals(logs.String(), subject); err != nil || got != row.want {
				t.Fatalf("the task relay's first interval holds %d refusals (%v), want %d:\n%s", got, err, row.want, logs.String())
			}
		})
	}
}

// A listener whose NATS user was rendered without the task bucket's reads gives consumer delivery,
// so its task relay looks the bucket up and is refused: it logs the subject its grant is missing
// at ERROR, once an interval, and nothing else changes. The listener stays healthy, a session
// registers for consumer delivery, claims a role and is relayed its messages.
func TestTaskRelayWithoutTheGrantKeepsServingAndLogsTheGrant(t *testing.T) {
	// Not parallel: its once-an-interval row sets NATS_NKEY_SEED for the whole process (t.Setenv).
	// That row runs the task relay's interval on a clocktest.Fake and moves it one interval at a
	// time, ten times: the refusal is logged once at the first lookup and once at each interval,
	// never more often, counted against the moves the row made.
	refused := "$JS.API.STREAM.INFO." + legiontasks.Stream
	refusedRecord := func(record map[string]any) bool {
		return record["level"] == "ERROR" && record["missing_subject"] == refused
	}

	t.Run("the listener serves", func(t *testing.T) {
		const machineID = "task-relay-ungranted"
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, listenerGrantWithoutTaskBucket(machineID)...)
		listener := startListenerProcess(t, heldWindowsListenerBinary(t), grant.URL, machineID, "NATS_NKEY_SEED="+seed)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("listener %s:\n%s", machineID, listener.Output.String())
			}
		})
		listener.waitHealthy(t)
		refusals := func() int {
			got, err := taskFirstIntervalRefusals(listener.Output.String(), refused)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		testwait.Until(t, "the task relay's ERROR naming "+refused, func() (int, bool) {
			got := refusals()
			return got, got > 0
		})

		conn, err := testnats.ConnectSeed(t, grant.URL, seed)
		if err != nil {
			t.Fatalf("connect as the session: %v", err)
		}
		t.Cleanup(conn.Close)
		const sessionID = "ses_task_ungranted"
		session := startTaskStandInOn(t, conn, sessionID)
		postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
		postListener(t, listener.port, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"legion-infra-infra-2811-1-implementer"}`)
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream as the session's sender: %v", err)
		}
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "task-relay-ungranted")
		if _, err := js.Publish(contracts.LegacyAgentSubject(sessionID), marshalListenerEnvelope(t, item), natsgo.Context(testnats.Context(t))); err != nil {
			t.Fatalf("store a message for the session: %v", err)
		}
		var relayed contracts.Envelope
		if err := json.Unmarshal(session.message(t).Data, &relayed); err != nil || relayed.EventID != item.EventID {
			t.Fatalf("the session was relayed event %q (%v), want %q", relayed.EventID, err, item.EventID)
		}
		listener.waitHealthy(t)
		// Count the program's first interval even if setup outlasted it on the test's clock.
		if got := refusals(); got != 1 {
			t.Fatalf("the refusal was logged %d times within the task relay's first interval, want once", got)
		}
	})

	t.Run("once an interval", func(t *testing.T) {
		const interval = taskRelayInterval
		// The intervals the row moves the relays' clock through, one at a time.
		const ticks = 10
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, listenerGrantWithoutTaskBucket("test-machine")...)
		t.Setenv("NATS_NKEY_SEED", seed)
		client, err := bus.ConnectOwningStream([]string{grant.URL}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect the listener's user: %v", err)
		}
		t.Cleanup(client.Close)
		rig := newSessionConsumerRigOn(t, client, grant.URL)
		// The relays' configuration clock, which the task relay's interval runs on: it moves only
		// when the row moves it.
		fake := clocktest.New(time.Now())
		config := rig.harness.config
		holdTaskRigBounds(t, rig, &config, fake)
		relays, err := startSessionRelays(rig.deps.consumers, config)
		if err != nil {
			t.Fatalf("start the session relays: %v", err)
		}
		relays.clock = newRelayBounds()
		t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
		startTestTaskRelay(t, relays, interval, taskRelayReadInterval, untilGiveUp(t))
		relays.setOwned(true)
		refusals := func() int { return logRecords(rig.harness.logs.String(), taskRelayRefusedLine, refusedRecord) }
		// The relay arms each tick only once the lookup before it has been refused and that
		// refusal logged or passed over (taskRelay.run), so a tick armed is a count to read.
		due := fake.Now().Add(interval)
		fake.AwaitArmedAt(t, "the task relay's first tick, armed once its first lookup was refused", due)
		if got := refusals(); got != 1 {
			t.Fatalf("the refusal of the task relay's first lookup was logged %d times, want once", got)
		}
		for tick := 1; tick <= ticks; tick++ {
			fake.Advance(interval)
			due = due.Add(interval)
			fake.AwaitArmedAt(t, fmt.Sprintf("the task relay's tick %d, armed once the lookup of tick %d was refused", tick+1, tick), due)
			if got := refusals(); got != tick+1 {
				t.Fatalf("after %d intervals the refusal was logged %d times, want %d: once at the first lookup and again at each interval, never more often",
					tick, got, tick+1)
			}
		}
		if lines := logRecords(rig.harness.logs.String(), taskRelayFailedLine, anyRecord); lines != 0 {
			t.Fatalf("the refused lookup was also logged as another failure %d times", lines)
		}
	})
}

// The task relay opens and watches the bucket under the grant a hub renders for the listener's own
// NATS user (natsgrant.Listener), and relays a claim's value to the session holding its role, on a
// server where every client connects as a user of its own. The listener's main and
// session-consumer connections and the test's view of the session consumers connect as a user
// holding Listener's allow lists; the writer, which creates the bucket and writes the values, as a
// user holding the calls a writer of the bucket makes (natsgrant.KVWrite); and the session, which
// takes its frames on its relay subject, as a user holding its own grant (natsgrant.Session). The
// writer stands in for the daemon, the bucket's one writer: natsgrant.Daemon holds no subject of
// the bucket, and the daemon code that writes the bucket brings the daemon's grant. The other rows
// that relay a value run on a server with no users, so a subject that the relay's open
// (bus.OpenKeyValue) or its watch (kvwatch) sends and Listener lacks fails here alone.
//
// The row makes the watch send each of those subjects. Before the relay's first read the writer
// writes a burst of keys, claims no session holds, whose values come to 2.5 MiB, so every read of
// the bucket delivers them: the watch is an ordered consumer, which runs flow control, and the
// server asks it for a flow-control reply ($JS.FC.KV_legion_tasks.>) once more than 1 MiB of its
// deliveries is pending, half of its first window of 2 MiB, past which it delivers nothing until
// the reply comes (nats-server's consumer.go). The watcher reads the bucket whole again a fifth of
// a second after each read that completed, on the relays' configuration clock, here a
// clocktest.Fake the row moves to that read once the first read's completion has armed it, and the
// row waits for that second read to complete: a read after the first is made on a new consumer,
// and its watch deletes the consumer of the read before it
// ($JS.API.CONSUMER.DELETE.KV_legion_tasks.>) before it hands the relay anything the new one
// delivered (kvwatch's watch). The server refuses a subject the grant lacks and reports the
// refusal to the connection that sent it, a permissions violation the bus logs at ERROR ("envoy
// nats async error"). For the flow-control reply and the consumer delete that line is all there
// is: nats.go sends the reply as a publish nothing answers, and kvwatch drops the error of the
// delete. So every connection of the listener's user writes its bus lines to a log of the row's
// own (bus.WithLogger), and any permissions violation in it fails the row, as does a refusal or
// other failure the relay logs.
func TestTaskRelayRelaysUnderTheListenersOwnGrant(t *testing.T) {
	t.Parallel()
	const machineID, sessionID = "test-machine", "ses_task_granted"
	// The burst: 40 keys of 64 KiB each.
	const burstKeys, burstValueBytes = 40, 64 << 10
	// The scheduled read's interval: short of the watcher's stream probe (two seconds), the first
	// of its other waits, so the move to the read fires no other wait of the watcher's.
	const readInterval = 200 * time.Millisecond
	claim := "legion-infra-infra-2811-1-implementer"
	listenerSeed, listenerKey := testnats.User(t)
	writerSeed, writerKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	listener := natsgrant.Listener(machineID)
	// The writer's grant: JetStream's account info, which nats.go asks before it creates a bucket,
	// then the bucket's writes, and the reply inboxes the listener's user subscribes too.
	writerPublish := append([]string{"$JS.API.INFO"}, natsgrant.KVWrite(legiontasks.Bucket)...)
	own, err := natsgrant.Session(sessionID)
	if err != nil {
		t.Fatalf("natsgrant.Session(%q): %v", sessionID, err)
	}
	_, url := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: listenerKey, Publish: listener.Publish, Subscribe: listener.Subscribe},
		testnats.StaticUser{NKey: writerKey, Publish: writerPublish, Subscribe: []string{natsgo.InboxPrefix + ">"}},
		testnats.StaticUser{NKey: sessionKey, Publish: own.Publish, Subscribe: own.Subscribe},
	), []string{"-js"}, false)
	// connect is a NATS connection as the user whose seed is seed, closed when the test ends.
	connect := func(who, seed string) *natsgo.Conn {
		t.Helper()
		conn, err := testnats.ConnectSeed(t, url, seed)
		if err != nil {
			t.Fatalf("connect as the %s: %v", who, err)
		}
		t.Cleanup(conn.Close)
		return conn
	}

	// The writer creates the bucket and writes the burst before the listener starts, so the relay's
	// first read, and each read after it, delivers the whole burst. Each value of the burst is its
	// task's encoding padded with JSON whitespace, which legiontasks.Decode reads as that task.
	js, err := jetstream.New(connect("writer", writerSeed))
	if err != nil {
		t.Fatalf("open JetStream as the writer: %v", err)
	}
	kv := createTaskBucketOn(t, js)
	ctx := testnats.Context(t)
	for i := range burstKeys {
		value := encodedTask(t, uint64(i+1))
		value = append(value, bytes.Repeat([]byte(" "), burstValueBytes-len(value))...)
		if _, err := kv.Put(ctx, fmt.Sprintf("legion-infra-infra-%d-1-tester", 3000+i), value); err != nil {
			t.Fatalf("write key %d of the burst as the writer: %v", i, err)
		}
	}

	// The listener connects with its seed, as main does with NATS_NKEY_SEED, read from a lookup of
	// the test's own rather than the process environment, so the row runs beside the others. Each
	// connection the rig opens as the listener's user writes its bus lines to busLogs.
	busLogs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the bus log of the listener's connections:\n%s", busLogs.String())
		}
	})
	// The relays' configuration clock, which the task relay's interval and its watcher's waits run
	// on (taskRelay.run, taskRelay.open): it moves only when the row moves it. The writer created
	// the bucket before the listener starts, so the relay opens it at its first look, which no tick
	// makes.
	fake := clocktest.New(time.Now())
	rig := newTaskRigAs(t, url, machineID, readInterval, nil, fake,
		bus.WithEnvironment(testnats.SeedOnly(listenerSeed)), bus.WithLogger(slog.New(slog.NewJSONHandler(busLogs, nil))))
	rig.relays.setOwned(true)
	session := startTaskStandInOn(t, connect("session", sessionSeed), sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
	revision := putTask(t, kv, claim, 4)

	// refusedNothing fails the row on a permissions violation the server reported to a connection
	// of the listener's user.
	refusedNothing := func() {
		t.Helper()
		for _, record := range linesIn(busLogs.String(), "envoy nats async error", nil) {
			if text, _ := record["error"].(string); strings.HasPrefix(text, natsgo.ErrPermissionViolation.Error()) {
				t.Fatalf("the listener's connection %v reported a permissions violation: %s", record["name"], text)
			}
		}
	}
	// The watcher's first read, made as the relay opened the bucket, completed at the fake's
	// moment, which the row has not moved, and armed the scheduled read one interval past it
	// (kvwatch.WithScheduledRead): the move there makes the second read.
	due := fake.Now().Add(readInterval)
	fake.AwaitArmedAt(t, "the task relay's scheduled read, armed once its first read of the bucket completed", due)
	fake.Advance(readInterval)
	testwait.Until(t, "the task relay's second complete read of the bucket", func() (int, bool) {
		refusedNothing()
		reads := len(linesIn(rig.harness.logs.String(), taskRelayName+" cache warm-up", map[string]any{"outcome": "completed"}))
		return reads, reads >= 2
	})
	session.next(t).require(t, claim, legiontasks.OpPut, taskEpoch(t, js), revision, encodedTask(t, 4))
	logs := rig.harness.logs.String()
	if refused, failed := logRecords(logs, taskRelayRefusedLine, anyRecord), logRecords(logs, taskRelayFailedLine, anyRecord); refused != 0 || failed != 0 {
		t.Fatalf("the task relay logged %d refusals and %d other failures of its open or watch, want none:\n%s", refused, failed, logs)
	}
	refusedNothing()
}

// A bucket the Legion daemons have not created yet is waited for quietly: one INFO line, no
// warning and no error however many times the relay looks it up, and every other route serves.
// Once a daemon creates the bucket, the relay opens it on its next look and relays the value
// written to the role's holder. The relay's interval runs on a clocktest.Fake the row moves one
// interval at a time, and it looks the bucket up once at each: each look sends the bucket's stream
// INFO request (bus.OpenKeyValue), whose subject a subscription of the test's own account takes a
// copy of.
func TestTaskRelayWaitsQuietlyForAnAbsentBucket(t *testing.T) {
	t.Parallel()
	// The relays' configuration clock, which the task relay's interval runs on: it moves only when
	// the row moves it.
	fake := clocktest.New(time.Now())
	url := testnats.URL(t)
	// The copies of the looks come on a channel subscription of this connection, which the row
	// makes before the relay starts, so the relay's first look is one of them.
	lookups := testnats.Connect(t, url)
	t.Cleanup(lookups.Close)
	subscription, err := lookups.ChanSubscribe("$JS.API.STREAM.INFO."+legiontasks.Stream, make(chan *natsgo.Msg, 64))
	if err != nil {
		t.Fatalf("subscribe to the task bucket's lookups: %v", err)
	}
	ctx := testnats.Context(t)
	looks := func() int64 {
		t.Helper()
		if err := lookups.FlushWithContext(ctx); err != nil {
			t.Fatalf("flush the subscription to the task bucket's lookups: %v", err)
		}
		delivered, err := subscription.Delivered()
		if err != nil {
			t.Fatalf("count the task bucket's lookups: %v", err)
		}
		return delivered
	}
	opened := looks()
	rig := newTaskRigAs(t, url, "test-machine", taskRelayReadInterval, nil, fake)
	rig.relays.setOwned(true)
	const sessionID = "ses_task_absent"
	claim := "legion-infra-infra-2811-1-architect"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)

	// The relay arms each tick only once the look before it has been answered (taskRelay.run):
	// ten more looks, one at each interval the row moves the clock through. The copy of a look
	// comes to the subscription by the server's own delivery to this connection, which the relay's
	// answer does not order (the answer can come back while the server is still queueing the copy),
	// so a flush that returns does not say the copy is in. Each count is read as a fact the row
	// waits for: the count reaches its value (looksReach), and is then read to be that value and
	// no more; a look the relay made when it should not have shows at the tick after it as a count
	// above its value.
	looksReach := func(what string, want int64) int64 {
		t.Helper()
		var got int64
		testwait.Until(t, what, func() (int64, bool) {
			got = looks()
			return got, got >= want
		})
		return got
	}
	due := fake.Now().Add(taskRelayInterval)
	fake.AwaitArmedAt(t, "the task relay's first tick, armed once its first look was answered", due)
	before := looksReach("the copy of the task relay's first look", opened+1)
	for tick := int64(1); tick <= 10; tick++ {
		fake.Advance(taskRelayInterval)
		due = due.Add(taskRelayInterval)
		fake.AwaitArmedAt(t, fmt.Sprintf("the task relay's tick %d, armed once the look of tick %d was answered", tick+1, tick), due)
		if got := looksReach(fmt.Sprintf("the copy of the look of tick %d", tick), before+tick) - before; got != tick {
			t.Fatalf("after %d intervals the task relay looked the bucket up %d more times, want once at each interval", tick, got)
		}
	}
	if err := subscription.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe from the task bucket's lookups: %v", err)
	}

	logs := rig.harness.logs.String()
	if lines := logRecords(logs, taskRelayWaitLine, anyRecord); lines != 1 {
		t.Fatalf("the wait for the bucket was logged %d times, want once:\n%s", lines, logs)
	}
	for line := range strings.SplitSeq(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		if msg, _ := record["msg"].(string); strings.HasPrefix(msg, taskRelayName) && record["level"] != "INFO" {
			t.Fatalf("the task relay logged at %v while it waited for the bucket: %s", record["level"], line)
		}
	}
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "task-relay-absent")
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(sessionID), marshalListenerEnvelope(t, item), natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("store a message for the session: %v", err)
	}
	var relayed contracts.Envelope
	if err := json.Unmarshal(session.message(t).Data, &relayed); err != nil || relayed.EventID != item.EventID {
		t.Fatalf("the session was relayed event %q (%v), want %q", relayed.EventID, err, item.EventID)
	}
	session.none(t)

	js, kv := createTaskBucket(t, rig.url)
	revision := putTask(t, kv, claim, 9)
	// The relay's next look, at the next interval, opens the bucket.
	fake.Advance(taskRelayInterval)
	session.next(t).require(t, claim, legiontasks.OpPut, taskEpoch(t, js), revision, encodedTask(t, 9))
}

// holdTaskRigBounds holds the bounds a task rig's routes and relays arm, so none of them ends by
// itself on a loaded runner: the /v1 routes' own budget (holdRouteBounds), and the delivery
// configuration that the routes and the relays read, with its role forwarder and the claim read of
// the task relay and its publish budget among its bounds (holdRigDeliveryBounds). config is the copy of the rig's harness
// configuration that the session relays start under; it is made again from the held one, keeping
// its machine and edge. clk is the clocktest.Fake a row moves, which the relays' configuration
// takes in place of the held clock. A row moves it less than a claim-read bound, or only after
// the prior pass has settled with no claim read pending. With none (nil), the relays keep the
// held clock's real timers and the normal maintenance and scheduled-read periods.
func holdTaskRigBounds(t *testing.T, rig *sessionConsumerRig, config *listenerDeliveryHandlerConfig, clk clock.Clock) {
	t.Helper()
	holdRouteBounds(rig.deps)
	holdRigDeliveryBounds(t, rig)
	machineID, edge := config.machineID, config.edge
	*config = rig.harness.config
	config.machineID, config.edge = machineID, edge
	if clk != nil {
		config.clock = clk
	}
}
