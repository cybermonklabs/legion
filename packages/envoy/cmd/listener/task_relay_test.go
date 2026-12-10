package main

import (
	"bytes"
	"context"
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
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
)

// The task relay's interval and lookup wait in these rows: short, so a row that waits for the
// relay's next look at the bucket spends a tenth of a second rather than thirty. The watcher's
// scheduled whole read keeps the listener's minute (taskRelayReadInterval) but in the rows that
// need that read itself, the row about the read and the row about the listener's grant, so no
// other row meets a read it did not make.
const (
	taskTestInterval = 100 * time.Millisecond
	taskTestOpenWait = time.Second
)

// taskRig is a listener's /v1 routes and session relays over the in-process server (relayRig),
// with its task relay running beside them.
type taskRig struct {
	*relayRig
	tasks *taskRelay
}

// newTaskRig is a task rig on a server of its own, as machine test-machine, holding its machine's
// durable binding, so it relays the sessions that register through it.
func newTaskRig(t *testing.T) *taskRig {
	t.Helper()
	return newTaskRigReading(t, taskRelayReadInterval)
}

// newTaskRigReading is newTaskRig with its task relay's watcher reading the bucket whole again
// readInterval after each read that completed.
func newTaskRigReading(t *testing.T, readInterval time.Duration) *taskRig {
	t.Helper()
	rig := newTaskRigOn(t, testnats.URL(t), "test-machine", readInterval)
	rig.relays.setOwned(true)
	return rig
}

// newTaskRigOn is a task rig on url whose session relays and task relay run as machine machineID,
// its task relay's watcher reading the bucket whole again readInterval after each read that
// completed, not holding its machine's durable binding until the test calls
// rig.relays.setOwned(true). Its /v1 routes write every registration as test-machine's
// (newSessionConsumerRigOn), so a session registered through a rig of another machine id is not
// that rig's to relay.
func newTaskRigOn(t *testing.T, url, machineID string, readInterval time.Duration) *taskRig {
	t.Helper()
	return newTaskRigAs(t, url, machineID, readInterval, nil)
}

// newTaskRigAs is newTaskRigOn with its session relays and task relay started under edge, an edge
// listener's grant (edgeGrant), or nil for every other listener, as main starts them. Every
// connection it opens, the listener's main and session-consumer connections and the test's view of
// the session consumers, connects with credentials: the NATS user the listener connects as on a
// server that names its users, or none on a server with no users.
func newTaskRigAs(t *testing.T, url, machineID string, readInterval time.Duration, edge *edgeGrant, credentials ...bus.ConnectOption) *taskRig {
	t.Helper()
	return newTaskRigWith(t, url, machineID, readInterval, edge, nil, credentials...)
}

// newTaskRigWith is newTaskRigAs with stores on the Open of the listener's interest and role claim
// registry (newListenerDeliveryHarnessWith), so a row reaches the role claim watcher's clock and
// waits.
func newTaskRigWith(t *testing.T, url, machineID string, readInterval time.Duration, edge *edgeGrant, stores []store.OpenOption, credentials ...bus.ConnectOption) *taskRig {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, append([]bus.ConnectOption{bus.WithReplicas(1)}, credentials...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	consumers := newSessionConsumerRigOnHarness(t, newListenerDeliveryHarnessWith(t, client, stores), url, url, credentials, credentials)
	config := consumers.harness.config
	config.machineID = machineID
	config.edge = edge
	relays, err := startSessionRelays(consumers.deps.consumers, config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		relays.stop(ctx)
	})
	return &taskRig{
		relayRig: &relayRig{sessionConsumerRig: consumers, relays: relays, url: url},
		tasks:    startTestTaskRelay(t, relays, taskTestInterval, readInterval, taskTestOpenWait),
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: legiontasks.Bucket, History: 1, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("create the task bucket as its writer: %v", err)
	}
	return kv
}

// taskStreamInfo is the task bucket's stream as js reads it now.
func taskStreamInfo(t *testing.T, js jetstream.JetStream) *jetstream.StreamInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	revision, err := kv.Put(ctx, key, encodedTask(t, number))
	if err != nil {
		t.Fatalf("write task %d as %s's value: %v", number, key, err)
	}
	return revision
}

// deleteTask deletes key's value, as the daemon does once the claim has no task.
func deleteTask(t *testing.T, kv jetstream.KeyValue, key string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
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
// and each frame of the session's own consumer, unanswered, on messages.
type taskStandIn struct {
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
	standIn := &taskStandIn{conn: conn, tasks: make(chan taskFrame, 64), messages: make(chan *natsgo.Msg, 64)}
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
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	return standIn
}

// next is the next task frame, failing the test when none arrives within the bound.
func (s *taskStandIn) next(t *testing.T, within time.Duration) taskFrame {
	t.Helper()
	select {
	case frame := <-s.tasks:
		return frame
	case <-time.After(within):
		t.Fatalf("the session received no task frame within %s", within)
		return taskFrame{}
	}
}

// none fails the test when a task frame arrives within the window, or, for a window of 0, when one
// has arrived already.
func (s *taskStandIn) none(t *testing.T, window time.Duration) {
	t.Helper()
	var frame taskFrame
	if window == 0 {
		select {
		case frame = <-s.tasks:
		default:
			return
		}
	} else {
		select {
		case frame = <-s.tasks:
		case <-time.After(window):
			return
		}
	}
	t.Fatalf("the session received a task frame within %s, want none: claim %q op %q revision %d",
		window, frame.claim, frame.op, frame.revision)
}

// message is the next frame of the session's own consumer, failing the test when none arrives
// within the bound.
func (s *taskStandIn) message(t *testing.T, within time.Duration) *natsgo.Msg {
	t.Helper()
	select {
	case msg := <-s.messages:
		return msg
	case <-time.After(within):
		t.Fatalf("the session received no frame of its consumer within %s", within)
		return nil
	}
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
	waitFor(t, fmt.Sprintf("the task relay's read of the bucket's %d keys", entries), func() bool {
		return logRecords(rig.harness.logs.String(), taskRelayName+" cache warm-up", func(record map[string]any) bool {
			return record["entries"] == float64(entries)
		}) > 0
	})
}

// A value written before anyone holds its claim's role is relayed to nobody, and the moment a
// session claims the role it is relayed the claim's current value, once, naming its revision and
// the bucket's epoch.
func TestTaskRelayRelaysTheCurrentValueWhenTheRoleIsClaimed(t *testing.T) {
	t.Parallel()
	rig := newTaskRig(t)
	js, kv := createTaskBucket(t, rig.url)
	const sessionID = "ses_task_claimed"
	claim := "legion-infra-infra-2811-1-implementer"
	revision := putTask(t, kv, claim, 3)
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	// The relay holds the value, and nobody holds the role yet: it relays nothing.
	awaitTaskRead(t, rig, 1)
	session.none(t, 500*time.Millisecond)

	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)

	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, taskEpoch(t, js), revision, encodedTask(t, 3))
	// The claim reaches the role view twice, as this listener's own write and as the watch's copy
	// of it, and the value is relayed once.
	session.none(t, time.Second)
}

// An edge listener runs no task relay, since its grant holds none of the task bucket's reads
// (natsgrant.Edge): a session of its own that holds a claim's role, with the claim's value written,
// is relayed no task value, and the listener logs nothing of the task relay. The session's relay
// socket (relay_socket.go), which an edge replica serves on the same server and the session's
// client subscribes to its relay subject, is sent no frame either, and nothing at all is published
// on that subject for it to pass over. The same steps through a listener without the edge's grant
// relay the value, which shows the rig sees a relay when one is made: the session's stand-in takes
// the task frame, and the socket, offered that frame on the relay subject, passes it over, since it
// carries no reply and so no relay receipt naming the session (relayReceiptOf), and sends its
// client nothing.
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
		rig := newTaskRigAs(t, url, "test-machine", taskRelayReadInterval, edge)
		rig.relays.setOwned(true)
		js, kv := createTaskBucket(t, url)
		revision := putTask(t, kv, claim, 3)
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
		session.none(t, 2*time.Second)
		socket.none(500*time.Millisecond, "the edge session's relay socket")
		if logs := rig.harness.logs.String(); strings.Contains(logs, taskRelayName) {
			t.Fatalf("the edge listener logged of the task relay, which it does not run:\n%s", logs)
		}
		if logs := replica.logs.String(); strings.Contains(logs, passedOver) {
			t.Fatalf("the socket replica was offered a message on the edge session's relay subject, want none published there:\n%s", logs)
		}
	})
	t.Run("without the edge's grant", func(t *testing.T) {
		_, session, replica, socket, epoch, revision := start(t, nil)
		session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 3))
		waitFor(t, "the socket replica passing over the task frame, which carries no reply", func() bool {
			return logRecords(replica.logs.String(), passedOver, func(record map[string]any) bool {
				return record["reply"] == ""
			}) > 0
		})
		socket.none(500*time.Millisecond, "the relay socket offered a task frame")
	})
}

// Each newer value of the claim the session holds the role of is relayed as it is written: a new
// number, the same number written again (a value written again keeps its number and gets a
// revision of its own), and a delete, which carries no data.
func TestTaskRelayRelaysEachNewerValue(t *testing.T) {
	t.Parallel()
	rig := newTaskRig(t)
	js, kv := createTaskBucket(t, rig.url)
	const sessionID = "ses_task_newer"
	claim := "legion-infra-infra-2811-1-reviewer"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
	epoch := taskEpoch(t, js)

	for _, number := range []uint64{1, 2, 2} {
		revision := putTask(t, kv, claim, number)
		session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, number))
	}
	deleteTask(t, kv, claim)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpDelete, epoch, lastTaskRevision(t, js), nil)
	revision := putTask(t, kv, claim, 3)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 3))
	session.none(t, time.Second)
}

// A session that does not hold the role of a claim is relayed none of its values: not a session
// holding another role, not a key whose role nobody holds, and not the session that held the role
// before another claimed it, while the session that claimed it is relayed the current value at its
// claim and each value after it.
func TestTaskRelayRelaysNothingToASessionThatDoesNotHoldTheRole(t *testing.T) {
	t.Parallel()
	rig := newTaskRig(t)
	js, kv := createTaskBucket(t, rig.url)
	const holderID, bystanderID = "ses_task_holder", "ses_task_bystander"
	claim := "legion-infra-infra-2811-1-tester"
	holder := startTaskStandIn(t, rig.url, holderID)
	bystander := startTaskStandIn(t, rig.url, bystanderID)
	rig.subscribe(t, consumerRegistration(holderID, "epoch-1"))
	rig.subscribe(t, consumerRegistration(bystanderID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, holderID, claim)
	claimTaskRole(t, rig.sessionConsumerRig, bystanderID, "legion-infra-infra-2811-2-tester")
	epoch := taskEpoch(t, js)

	revision := putTask(t, kv, claim, 7)
	holder.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 7))
	putTask(t, kv, "legion-infra-infra-2811-3-tester", 1)
	bystander.none(t, time.Second)
	holder.none(t, 0)

	// The role moves to the bystander: it is relayed the claim's current value, and each value
	// after it, and the session that held the role is relayed nothing more.
	claimTaskRole(t, rig.sessionConsumerRig, bystanderID, claim)
	bystander.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 7))
	revision = putTask(t, kv, claim, 8)
	bystander.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 8))
	holder.none(t, time.Second)
	bystander.none(t, 0)
}

// The session a value is relayed to is the one the role's claim record names, never the one the
// listener's role claim copy names when the two differ, as for every listener act that turns on
// who holds a role: with the copy naming the bystander for the holder's role, a new value goes to
// the holder and the bystander hears nothing, and with the holder's claim lost from the copy, a new
// value still goes to the holder.
func TestTaskRelayRelaysToTheSessionTheClaimRecordNames(t *testing.T) {
	t.Parallel()
	rig := newTaskRig(t)
	js, kv := createTaskBucket(t, rig.url)
	const holderID, bystanderID = "ses_task_record", "ses_task_copy"
	claim := "legion-infra-infra-2811-1-planner"
	holder := startTaskStandIn(t, rig.url, holderID)
	bystander := startTaskStandIn(t, rig.url, bystanderID)
	rig.subscribe(t, consumerRegistration(holderID, "epoch-1"))
	rig.subscribe(t, consumerRegistration(bystanderID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, holderID, claim)
	epoch := taskEpoch(t, js)
	registry := rig.harness.registry

	// The surplus direction: the copy names the bystander, the record the holder.
	holdRoleInCopy(t, registry, claim, bystanderID)
	requireDrift(t, registry, claim, bystanderID, holderID)
	revision := putTask(t, kv, claim, 4)
	holder.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 4))
	bystander.none(t, time.Second)

	// The lost direction: the copy names nobody, the record the holder.
	dropRoleFromCopy(t, registry, claim)
	requireDrift(t, registry, claim, "", holderID)
	revision = putTask(t, kv, claim, 5)
	holder.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, revision, encodedTask(t, 5))
	bystander.none(t, time.Second)
	holder.none(t, 0)
}

// A role claim the copy missed reaches the task relay after the whole read its missed change
// starts. The listener's role claim watcher loses its consumer and is held so
// (testnats.HoldConsumerLost), so another listener's claim of a role whose value the task bucket
// holds never reaches the copy, and the relay, which the copy's changes wake, sends the claim's
// holder nothing. A probe finds the copy behind its bucket and arms the missed change; once it has
// passed, the watcher reads the bucket whole, which puts the claim in the copy and counts it put
// back, and the role's change in the copy has the relay send the holder the claim's current value.
func TestARoleClaimTheCopyMissedReachesTheTaskRelayAfterTheWholeReadItStarts(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_task_missed_claim"
	claim := "legion-acme-acme-41-1-reviewer"
	clock := &listenerClock{now: time.Now()}
	waits := &kvwatchtest.Waits{}
	rig := newTaskRigWith(t, testnats.URL(t), "test-machine", taskRelayReadInterval, nil,
		[]store.OpenOption{store.WithClock(clock.Now), store.WithRoleClaimWatch(kvwatch.WithAfterFunc(waits.After))})
	rig.relays.setOwned(true)
	registry := rig.harness.registry
	js, kv := createTaskBucket(t, rig.url)
	revision := putTask(t, kv, claim, 7)
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitTaskRead(t, rig, 1)

	// The watcher's consumer is held lost once it reports every record of the role bucket's
	// stream delivered and the registry's connection has read them, as the role claim view's row
	// of a recreated bucket holds it (roles_from_claims_test.go).
	admin := testnats.Connect(t, rig.url)
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	roleStream := "KV_" + bus.RoleClaimBucket
	watcherConsumer := cacheWatcherConsumer(t, adminJS, roleStream)
	testwait.Until(t, "the role claim watcher's consumer "+watcherConsumer+" to report every record of "+roleStream+" delivered", func() (string, bool) {
		stream, err := adminJS.Stream(testwait.Context(t), roleStream)
		if err != nil {
			t.Fatalf("read stream %s: %v", roleStream, err)
		}
		last := stream.CachedInfo().State.LastSeq
		for _, consumer := range consumerInfos(t, stream) {
			if consumer.Name == watcherConsumer {
				return fmt.Sprintf("delivered through stream sequence %d of %d, %d pending", consumer.Delivered.Stream, last, consumer.NumPending),
					consumer.Delivered.Stream == last && consumer.NumPending == 0
			}
		}
		t.Fatalf("%s no longer carries the role claim watcher's consumer %s", roleStream, watcherConsumer)
		return "", false
	})
	if err := rig.harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the registry's connection: %v", err)
	}
	testnats.HoldConsumerLost(t, admin, roleStream, watcherConsumer)

	roles, err := adminJS.KeyValue(testwait.Context(t), bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket as another listener: %v", err)
	}
	if _, err := roles.Put(testwait.Context(t), claim, storedClaim(t, sessionID)); err != nil {
		t.Fatalf("store %s's claim as another listener: %v", claim, err)
	}
	wait := testwait.Until(t, "a probe that found the copy behind to arm the missed change", func() (*kvwatchtest.Wait, bool) {
		wait := waits.Armed()
		return wait, wait != nil
	})
	if held, err := registry.RolesHeldBy(sessionID); err != nil || len(held) != 0 {
		t.Fatalf("with the claim missed, the copy gives %s the roles %v (%v), want none", sessionID, held, err)
	}
	session.none(t, 0)
	before := registry.RoleClaimRepair()

	// The missed change passes on the registry's clock, which the watcher measures on, a second
	// past the wait it armed, and the watcher reads the bucket whole.
	clock.Advance(wait.Delay() + time.Second)
	wait.Fire()
	session.next(t, 10*time.Second).require(t, claim, legiontasks.OpPut, taskEpoch(t, js), revision, encodedTask(t, 7))
	after := registry.RoleClaimRepair()
	if after.Completed <= before.Completed || after.PutBack != 1 {
		t.Fatalf("after the missed change's whole read the report is %+v, want a whole read after the %d before it that put the claim back", after, before.Completed)
	}
	if held, err := registry.RolesHeldBy(sessionID); err != nil || !slices.Equal(held, []string{claim}) {
		t.Fatalf("after the missed change's whole read the copy gives %s the roles %v (%v), want [%s]", sessionID, held, err, claim)
	}
	session.none(t, 0)
}

// A task frame names the key's revision and the bucket's epoch, the RFC 3339 creation time of the
// bucket's stream, and carries no reply subject: the relay asks nothing of the session, so a client
// has no subject to answer it on, and no answer of a client reaches the listener. A bucket deleted
// and created again is a new epoch, whose revisions count from 1 again, and its frames say so.
func TestTaskRelayFrameNamesTheRevisionAndEpoch(t *testing.T) {
	t.Parallel()
	rig := newTaskRig(t)
	js, kv := createTaskBucket(t, rig.url)
	const sessionID = "ses_task_epoch"
	claim := "legion-infra-infra-2811-1-planner"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
	created := taskStreamInfo(t, js).Created

	revision := putTask(t, kv, claim, 5)
	frame := session.next(t, 5*time.Second)
	frame.require(t, claim, legiontasks.OpPut, legiontasks.Epoch(created), revision, encodedTask(t, 5))
	if epoch, err := time.Parse(time.RFC3339Nano, frame.epoch); err != nil || !epoch.Equal(created) {
		t.Fatalf("the frame's epoch %q reads as %v (%v), want the stream's creation time %v", frame.epoch, epoch, err, created)
	}
	if frame.reply != "" {
		t.Fatalf("the task frame carries reply subject %q, want none", frame.reply)
	}

	// The daemons create the bucket again: a new epoch, its revisions from 1.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := js.DeleteKeyValue(ctx, legiontasks.Bucket)
	cancel()
	if err != nil {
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
	session.next(t, 15*time.Second).require(t, claim, legiontasks.OpPut, epoch, 1, encodedTask(t, 6))
	session.none(t, time.Second)
}

// A same-identity storage rollback relays a restored lower revision even to the session that
// already received the newer one. The real task stream keeps both equally sized revisions; its
// last message is cut away and the server restarts. The listener's reconnect repairs the task
// watcher in a new revision space, while the task frame's creation-time epoch stays unchanged.
func TestTaskRelayRelaysRestoredValuesAfterASameIdentityRollback(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	connect := func(role string) *natsgo.Conn {
		conn, err := natsgo.Connect(uri, natsgo.Name(t.Name()+" "+role),
			natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10*time.Millisecond))
		if err != nil {
			t.Fatalf("connect %s: %v", role, err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	writer := connect("writer")
	js, err := jetstream.New(writer, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{
		Bucket: legiontasks.Bucket, History: 2, Storage: jetstream.FileStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	rig := newTaskRigOn(t, uri, "test-machine", taskRelayReadInterval)
	rig.relays.setOwned(true)
	const sessionID = "ses_task_rollback"
	const claim = "legion-acme-acme-41-1-planner"
	session := startTaskStandInOn(t, connect("session"), sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
	created := taskStreamInfo(t, js).Created
	wireEpoch := legiontasks.Epoch(created)
	first := putTask(t, kv, claim, 5)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, wireEpoch, first, encodedTask(t, 5))
	newer := putTask(t, kv, claim, 6)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, wireEpoch, newer, encodedTask(t, 6))
	if first != 1 || newer != 2 {
		t.Fatalf("the two task writes are at %d and %d, want 1 and 2", first, newer)
	}
	var watcher *kvwatch.Watcher
	waitFor(t, "the task watcher to apply the newer revision", func() bool {
		rig.tasks.mu.Lock()
		watcher = rig.tasks.watcher
		rig.tasks.mu.Unlock()
		return watcher != nil && watcher.Following() && watcher.ReadPoint().Through >= newer
	})
	epoch := watcher.Epoch()
	before := writer.Stats().Reconnects
	server.CutStream(t, legiontasks.Stream, func(size int64) int64 { return size / 2 })
	waitFor(t, "the task writer to reconnect after the storage cut", func() bool {
		return writer.Stats().Reconnects > before && writer.IsConnected()
	})
	info := taskStreamInfo(t, js)
	if !info.Created.Equal(created) || info.State.LastSeq != first {
		t.Fatalf("the cut stream has Created %v LastSeq %d, want the same Created %v and restored sequence %d",
			info.Created, info.State.LastSeq, created, first)
	}
	session.next(t, 15*time.Second).require(t, claim, legiontasks.OpPut, wireEpoch, first, encodedTask(t, 5))
	if watcher.Epoch() != epoch+1 {
		t.Fatalf("the task watcher is in revision space %d after the rollback, want %d", watcher.Epoch(), epoch+1)
	}
	later := putTask(t, kv, claim, 7)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, wireEpoch, later, encodedTask(t, 7))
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
// whole read of the bucket (taskRelayReadInterval, here a fifth of a second) finds no record of
// the key, and both leave the relay's memory, while the record of a key the bucket still holds
// stays.
//
// Without the scheduled read (kvwatch.WithScheduledRead), the delete's record would stay until a
// rewatch, and the test would fail.
func TestTaskRelayForgetsAPurgedDeleteAtItsScheduledRead(t *testing.T) {
	t.Parallel()
	rig := newTaskRigReading(t, 200*time.Millisecond)
	js, kv := createTaskBucket(t, rig.url)
	const sessionID = "ses_task_purged"
	finished, held := "legion-infra-infra-2811-1-tester", "legion-infra-infra-2811-2-tester"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, finished)
	epoch := taskEpoch(t, js)

	revision := putTask(t, kv, finished, 1)
	session.next(t, 5*time.Second).require(t, finished, legiontasks.OpPut, epoch, revision, encodedTask(t, 1))
	putTask(t, kv, held, 1)
	deleteTask(t, kv, finished)
	session.next(t, 5*time.Second).require(t, finished, legiontasks.OpDelete, epoch, lastTaskRevision(t, js), nil)
	waitFor(t, "the relay's record of the relayed delete", func() bool {
		op, holds, relayed := relayedRecord(rig, finished)
		return holds && relayed && op == legiontasks.OpDelete
	})

	// The writer's purge of the marker, by its key's subject.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := js.Stream(ctx, legiontasks.Stream)
	if err != nil {
		t.Fatalf("read the task bucket's stream: %v", err)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject("$KV."+legiontasks.Bucket+"."+finished)); err != nil {
		t.Fatalf("purge the delete marker of %s: %v", finished, err)
	}

	waitFor(t, "the scheduled read to drop the purged key's record", func() bool {
		_, holds, relayed := relayedRecord(rig, finished)
		return !holds && !relayed
	})
	if op, holds, _ := relayedRecord(rig, held); !holds || op != legiontasks.OpPut {
		t.Fatalf("the relay holds %s as op %q (held %v) after the scheduled read, want its put: the bucket still holds it", held, op, holds)
	}
	session.none(t, 0)
}

// Every listener watches the bucket, and only the one that relays the session's own consumer
// relays its claim's value: the listener its entry names, while it holds its machine's durable
// binding. A listener of another machine id relays nothing, nor does a second task of the same
// machine id while it does not hold the binding; once the binding moves to it, it relays and the
// task that let go of it does not.
func TestTaskRelayOnlyTheOwningListenerPublishes(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	owner := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	owner.relays.setOwned(true)
	elsewhere := newTaskRigOn(t, url, "other-machine", taskRelayReadInterval)
	elsewhere.relays.setOwned(true)
	// A rolling deploy's second task of the owner's machine, which does not hold the binding yet.
	successor := newTaskRigOn(t, url, "test-machine", taskRelayReadInterval)
	_, kv := createTaskBucket(t, url)
	const sessionID = "ses_task_owned"
	claim := "legion-infra-infra-2811-1-merger"
	session := startTaskStandIn(t, url, sessionID)
	owner.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, owner.sessionConsumerRig, sessionID, claim)
	awaitTaskRead(t, owner, 0)
	awaitTaskRead(t, elsewhere, 0)

	first := putTask(t, kv, claim, 1)
	session.next(t, 5*time.Second)
	session.none(t, time.Second)
	if owned, other, waiting := relayedRevisions(owner, claim), relayedRevisions(elsewhere, claim), relayedRevisions(successor, claim); !slices.Equal(owned, []uint64{first}) || len(other) != 0 || len(waiting) != 0 {
		t.Fatalf("the task relays logged relaying revisions %v (the owner), %v (another machine's listener) and %v (the waiting task), want the owner's %d alone",
			owned, other, waiting, first)
	}

	owner.relays.setOwned(false)
	successor.relays.setOwned(true)
	awaitTaskRead(t, successor, 1)
	revision := putTask(t, kv, claim, 2)
	// The successor relays from here: the value written now, and the one it read at its open,
	// which the session already holds and takes once for its revision, when it relays that too.
	for {
		if frame := session.next(t, 5*time.Second); frame.revision == revision {
			break
		}
	}
	session.none(t, time.Second)
	owned, other, taken := relayedRevisions(owner, claim), relayedRevisions(elsewhere, claim), relayedRevisions(successor, claim)
	if !slices.Equal(owned, []uint64{first}) || len(other) != 0 || len(taken) == 0 || taken[len(taken)-1] != revision {
		t.Fatalf("after the binding moved the task relays logged relaying revisions %v (the owner), %v (another machine's listener) and %v (the successor), want the successor alone to relay more, revision %d last",
			owned, other, taken, revision)
	}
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

// A listener whose NATS user was rendered without the task bucket's reads gives consumer delivery,
// so its task relay looks the bucket up and is refused: it logs the subject its grant is missing
// at ERROR, once an interval, and nothing else changes. The listener stays healthy, a session
// registers for consumer delivery, claims a role and is relayed its messages.
func TestTaskRelayWithoutTheGrantKeepsServingAndLogsTheGrant(t *testing.T) {
	// Not parallel: its once-an-interval row sets NATS_NKEY_SEED for the whole process (t.Setenv),
	// and requires the refusal logged at least 3 and at most elapsed/interval+2 times at an
	// interval of 300 ms.
	refused := "$JS.API.STREAM.INFO." + legiontasks.Stream
	refusedRecord := func(record map[string]any) bool {
		return record["level"] == "ERROR" && record["missing_subject"] == refused
	}

	t.Run("the listener serves", func(t *testing.T) {
		const machineID = "task-relay-ungranted"
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, listenerGrantWithoutTaskBucket(machineID)...)
		listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), grant.URL, machineID, "NATS_NKEY_SEED="+seed)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("listener %s:\n%s", machineID, listener.Output.String())
			}
		})
		listener.waitHealthy(t)
		refusals := func() int { return countRecords(listener, taskRelayRefusedLine, refusedRecord) }
		waitFor(t, "the task relay's ERROR naming "+refused, func() bool { return refusals() > 0 })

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
		if _, err := js.Publish(contracts.LegacyAgentSubject(sessionID), marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store a message for the session: %v", err)
		}
		var relayed contracts.Envelope
		if err := json.Unmarshal(session.message(t, 10*time.Second).Data, &relayed); err != nil || relayed.EventID != item.EventID {
			t.Fatalf("the session was relayed event %q (%v), want %q", relayed.EventID, err, item.EventID)
		}
		listener.waitHealthy(t)
		// Within its first interval of thirty seconds the relay has logged the refusal once.
		if got := refusals(); got != 1 {
			t.Fatalf("the refusal was logged %d times within the task relay's first interval, want once", got)
		}
	})

	t.Run("once an interval", func(t *testing.T) {
		const interval = 300 * time.Millisecond
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, listenerGrantWithoutTaskBucket("test-machine")...)
		t.Setenv("NATS_NKEY_SEED", seed)
		client, err := bus.ConnectOwningStream([]string{grant.URL}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the listener's user: %v", err)
		}
		t.Cleanup(client.Close)
		rig := newSessionConsumerRigOn(t, client, grant.URL)
		relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
		if err != nil {
			t.Fatalf("start the session relays: %v", err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			relays.stop(ctx)
		})
		startTestTaskRelay(t, relays, interval, taskRelayReadInterval, 200*time.Millisecond)
		relays.setOwned(true)
		refusals := func() int { return logRecords(rig.harness.logs.String(), taskRelayRefusedLine, refusedRecord) }
		waitFor(t, "the task relay's first ERROR naming "+refused, func() bool { return refusals() > 0 })
		first := time.Now()

		time.Sleep(10 * interval)

		got, elapsed := refusals(), time.Since(first)
		if most := int(elapsed/interval) + 2; got < 3 || got > most {
			t.Fatalf("the refusal was logged %d times over %s at an interval of %s, want it again every interval and never more often (at least 3, at most %d)",
				got, elapsed, interval, most)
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
// a second after each read that completed, and the row waits for a second read to complete: a
// read after the first is made on a new consumer, and its watch deletes the consumer of the read
// before it ($JS.API.CONSUMER.DELETE.KV_legion_tasks.>) before it hands the relay anything the new
// one delivered (kvwatch's watch). The server refuses a subject the grant lacks and reports the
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
	for i := range burstKeys {
		value := encodedTask(t, uint64(i+1))
		value = append(value, bytes.Repeat([]byte(" "), burstValueBytes-len(value))...)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := kv.Put(ctx, fmt.Sprintf("legion-infra-infra-%d-1-tester", 3000+i), value)
		cancel()
		if err != nil {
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
	rig := newTaskRigAs(t, url, machineID, 200*time.Millisecond, nil,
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
	waitFor(t, "the task relay's second complete read of the bucket", func() bool {
		refusedNothing()
		return len(linesIn(rig.harness.logs.String(), taskRelayName+" cache warm-up", map[string]any{"outcome": "completed"})) >= 2
	})
	session.next(t, 10*time.Second).require(t, claim, legiontasks.OpPut, taskEpoch(t, js), revision, encodedTask(t, 4))
	logs := rig.harness.logs.String()
	if refused, failed := logRecords(logs, taskRelayRefusedLine, anyRecord), logRecords(logs, taskRelayFailedLine, anyRecord); refused != 0 || failed != 0 {
		t.Fatalf("the task relay logged %d refusals and %d other failures of its open or watch, want none:\n%s", refused, failed, logs)
	}
	refusedNothing()
}

// A bucket the Legion daemons have not created yet is waited for quietly: one INFO line, no
// warning and no error however many times the relay looks it up, and every other route serves.
// Once a daemon creates the bucket, the relay opens it on its next look and relays the value
// written to the role's holder.
func TestTaskRelayWaitsQuietlyForAnAbsentBucket(t *testing.T) {
	t.Parallel()
	rig := newTaskRig(t)
	const sessionID = "ses_task_absent"
	claim := "legion-infra-infra-2811-1-architect"
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, claim)
	waitFor(t, "the task relay's line that it waits for the bucket", func() bool {
		return logRecords(rig.harness.logs.String(), taskRelayWaitLine, anyRecord) > 0
	})

	// Ten more looks at the bucket.
	time.Sleep(10 * taskTestInterval)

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
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	var relayed contracts.Envelope
	if err := json.Unmarshal(session.message(t, 5*time.Second).Data, &relayed); err != nil || relayed.EventID != item.EventID {
		t.Fatalf("the session was relayed event %q (%v), want %q", relayed.EventID, err, item.EventID)
	}
	session.none(t, 0)

	js, kv := createTaskBucket(t, rig.url)
	revision := putTask(t, kv, claim, 9)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, taskEpoch(t, js), revision, encodedTask(t, 9))
}
