package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// preferredHoldMember describes a cluster member held before creating its local stream copy while
// already holding the stream assignment.
type preferredHoldMember struct {
	serverName   string
	ownID        string
	preferredID  string
	stream       string
	groupName    string
	created      time.Time
	isMetaLeader bool
}

// armPreferredMemberHold, when set by an external forcing bridge, holds the recreated stream's
// preferred member before it builds its local copy and reports that member's identity with an
// idempotent release function. Nil on a stock server, where recreation runs unheld.
var armPreferredMemberHold func(stream string) (<-chan preferredHoldMember, func())

// streamInfoRead records one STREAM.INFO read made through routingStreams.
type streamInfoRead struct {
	member     string
	connServer string
	stream     string
	err        error
	errCode    jetstream.ErrorCode
	notFound   bool
}

// routingStreams wraps a jetstream.JetStream context on the handle's original connection and
// optionally routes one targeted Stream read to an already-open connection on a chosen member,
// recording the member's natural answer and running after before returning that answer.
type routingStreams struct {
	jetstream.JetStream

	mu       sync.Mutex
	target   jetstream.JetStream
	member   string
	after    func()
	routed   bool
	recorded []streamInfoRead
}

func (r *routingStreams) routeNextTo(member string, target jetstream.JetStream, after func()) {
	r.mu.Lock()
	r.member = member
	r.target = target
	r.after = after
	r.routed = false
	r.mu.Unlock()
}

func (r *routingStreams) Stream(ctx context.Context, stream string) (jetstream.Stream, error) {
	r.mu.Lock()
	target := r.JetStream
	member := r.JetStream.Conn().ConnectedServerName()
	var after func()
	if r.target != nil && !r.routed {
		target = r.target
		member = r.member
		after = r.after
		r.routed = true
	}
	r.mu.Unlock()

	if after != nil {
		defer after()
	}

	got, err := target.Stream(ctx, stream)
	rec := streamInfoRead{
		member:     member,
		connServer: target.Conn().ConnectedServerName(),
		stream:     stream,
		err:        err,
		notFound:   errors.Is(err, jetstream.ErrStreamNotFound),
	}
	var jsErr jetstream.JetStreamError
	if errors.As(err, &jsErr) && jsErr.APIError() != nil {
		rec.errCode = jsErr.APIError().ErrorCode
	}

	r.mu.Lock()
	r.recorded = append(r.recorded, rec)
	r.mu.Unlock()

	return got, err
}

func (r *routingStreams) reads() []streamInfoRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.recorded)
}

// awaitDroppedInterest waits until no member of c routes subject and the meta leader answers
// "stream not found" for stream: the state in which the next write draws ErrNoStreamResponse.
//
// It waits with Eventually, whose minute is this package's bounded wait, rather than with Until,
// whose only end is the test binary's deadline. A healthy cluster drops its interest in
// milliseconds (this row takes 2.9 s whole, 3.5 s beside sixteen busy loops, 10 runs each, build
// Job infra-legion-slowtest-zkqz9), and a run where a member never dropped it waited 27m59.9s in
// #9993's merge group (run 49950897272): that wait ended at the binary's deadline, which failed
// the 343 other rows of this package that were still to run. Each new reading goes to the test's
// log, so a give-up names the members that still routed the subject and what the stream read
// answered.
func awaitDroppedInterest(t *testing.T, c *testnats.Cluster, admin nats.JetStreamContext, stream, subject string) {
	t.Helper()
	last := ""
	testwait.Eventually(t, "all cluster members to drop interest and report stream gone after deletion", func() bool {
		without := c.WithoutInterest(subject)
		_, err := admin.StreamInfo(stream)
		var routing []string
		for i := range c.Servers {
			if !slices.Contains(without, c.Name(i)) {
				routing = append(routing, c.Name(i))
			}
		}
		reading := fmt.Sprintf("members still routing %s: %v; the read of %s answered %v", subject, routing, stream, err)
		if reading != last {
			t.Log(reading)
			last = reading
		}
		return len(routing) == 0 && errors.Is(err, nats.ErrStreamNotFound)
	})
}

// A put through a usable bucket handle on a stock three-member cluster, made after the bucket's
// stream is deleted, draws "no response from stream", and once the stream is recreated inside that
// first send it is sent again, stored and read back. The delete is waited for until no member
// routes the bucket's subjects and the meta leader answers "stream not found", so the first send
// draws no-stream; the recreate's one create is answered before that send returns, so the bus's
// read of the stream after it lets the put be sent again. A stock server holds no member, so this
// run shows no member lagging behind the recreated stream's assignment:
// TestABucketWriteRecoversWhenNotFoundInfoStillListsItsStream holds the bucket path to a read that
// answers "stream not found" while STREAM.NAMES still lists the stream.
//
// A forced control can set armPreferredMemberHold from outside the repository to hold the
// recreated stream's preferred member before that member builds its local copy. The test then
// routes the first STREAM.INFO read after the no-stream send to the held member while the
// cluster's routes are frozen, requires that member's own answer to be "stream not found" (10059)
// before it thaws the routes and releases the hold, and requires the put still to be sent again,
// stored and read back, which the meta leader's STREAM.NAMES listing of the recreated stream
// allows.
func TestAPutNoStreamTookOnAThreeMemberClusterIsSentAgainOnceItsStreamIsRecreated(t *testing.T) {
	// Not parallel: armPreferredMemberHold can arm a process-wide preferred-member hold gate.
	c := testnats.StartCluster(t, 3)

	const bucket = "envoy_lagging_member_test"
	const stream = "KV_" + bucket
	config := &nats.KeyValueConfig{
		Bucket:   bucket,
		Storage:  nats.MemoryStorage,
		Replicas: 3,
	}

	memberConns := make([]*nats.Conn, len(c.Servers))
	memberStreams := make([]jetstream.JetStream, len(c.Servers))
	for i, srv := range c.Servers {
		conn := testnats.Connect(t, srv.URL())
		t.Cleanup(conn.Close)
		streams, err := jetstream.New(conn, testnats.RequestTimeout(t))
		if err != nil {
			t.Fatalf("open jetstream context on member %s: %v", c.Name(i), err)
		}
		memberConns[i] = conn
		memberStreams[i] = streams
	}

	adminConn := testnats.Connect(t, c.URL())
	t.Cleanup(adminConn.Close)
	adminJS, err := adminConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open admin JetStream: %v", err)
	}

	recreateConn := testnats.Connect(t, c.URL())
	t.Cleanup(recreateConn.Close)
	recreateJS, err := recreateConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open recreate JetStream: %v", err)
	}

	writerConn := memberConns[0]
	legacy := c.CreateKeyValue(t, writerConn, config)
	initialInfo := testnats.AwaitSettledStream(t, adminJS, stream)

	watch, err := memberStreams[0].KeyValue(rowWait(t), bucket)
	if err != nil {
		t.Fatalf("open jetstream bucket handle on %s: %v", c.Name(0), err)
	}

	counted := &countedLegacy{KeyValue: legacy, conn: writerConn}
	routing := &routingStreams{JetStream: memberStreams[0]}
	kv := NewKeyValue(counted, watch, routing)
	kv.noStreamWait = noStreamRowWait

	// Confirm the handle is genuinely usable before any deletion or recreation.
	beforeRev, beforeErr := kv.Put("before", []byte("initial"))
	if beforeErr != nil {
		t.Fatalf("setup failed: initial write on usable handle failed: %v", beforeErr)
	}
	beforeEntry, err := kv.Get("before")
	if err != nil || string(beforeEntry.Value()) != "initial" {
		t.Fatalf("setup failed: initial read-back on usable handle = %v, %v; want initial", beforeEntry, err)
	}
	sendsBefore := counted.sends.Load()

	// Delete the initial bucket stream and wait until all three members drop route interest
	// and report the stream gone so the next real write draws ErrNoStreamResponse directly.
	if err := adminJS.DeleteStream(stream); err != nil {
		t.Fatalf("setup failed: delete initial bucket stream %s: %v", stream, err)
	}
	awaitDroppedInterest(t, c, adminJS, stream, "$KV."+bucket+".a")

	var gateMu sync.Mutex
	releaseHold := func() {}
	thawRoutes := func() {}
	unblockAll := func() {
		gateMu.Lock()
		thaw := thawRoutes
		rel := releaseHold
		gateMu.Unlock()
		thaw()
		rel()
	}

	var recreateWG sync.WaitGroup
	t.Cleanup(func() {
		unblockAll()
		recreateConn.Close()
		recreateWG.Wait()
	})

	var heldCh <-chan preferredHoldMember
	withHold := armPreferredMemberHold != nil
	if withHold {
		var rel func()
		heldCh, rel = armPreferredMemberHold(stream)
		gateMu.Lock()
		releaseHold = rel
		gateMu.Unlock()
	}

	var (
		firstWriteOnce  sync.Once
		firstWriteErr   error
		recreateOnce    sync.Once
		recreateStarted bool
		recreateJoined  bool
		recreateErr     error
		recreateDone    = make(chan error, 1)
		held            preferredHoldMember
		heldIdx         = -1
	)

	// startRecreate sends the bucket's create once, on a goroutine of its own, since under a hold its
	// answer waits for the held member. No refusal is expected: each member applies the delete before
	// the create's assignment, the two being entries of the meta group's log in that order, and a
	// memory bucket makes no store directory, so the delete's own cleanup goroutine cannot take one
	// from under it (the store failure testnats.RecreateKeyValue sends again for). recreateJS waits
	// for the answer as long as testnats.MaxWait lets it, so a slow answer is waited for rather than
	// sent for again, and any refusal fails the setup with the cluster's own answer.
	startRecreate := func() {
		recreateStarted = true
		recreateWG.Add(1)
		go func() {
			defer recreateWG.Done()
			_, err := recreateJS.CreateKeyValue(config)
			recreateDone <- err
		}()
	}

	counted.put = func(_ int32, key string, value []byte) (uint64, error) {
		revision, err := counted.KeyValue.Put(key, value)
		if key == "key" {
			firstWriteOnce.Do(func() {
				firstWriteErr = err
			})
		}
		if key == "key" && errors.Is(err, nats.ErrNoStreamResponse) {
			recreateOnce.Do(func() {
				startRecreate()
				if withHold {
					held = testwait.Receive(t, "preferred member to hold recreated stream assignment", heldCh)
					heldIdx = c.Member(held.serverName)
					if heldIdx < 0 || held.ownID == "" || held.ownID != held.preferredID {
						t.Fatalf("setup failed: held member %+v (idx %d) is not a known preferred member", held, heldIdx)
					}
					thaw := c.FreezeRoutes(t)
					gateMu.Lock()
					thawRoutes = thaw
					gateMu.Unlock()
					routing.routeNextTo(held.serverName, memberStreams[heldIdx], unblockAll)
				} else {
					recreateErr = testwait.Receive(t, "recreate bucket to finish", recreateDone)
					recreateWG.Wait()
					recreateJoined = true
				}
			})
		}
		return revision, err
	}

	putRev, putErr := kv.Put("key", []byte("value"))
	unblockAll()

	writeSends := counted.sends.Load() - sendsBefore
	reads := routing.reads()

	if recreateStarted && !recreateJoined {
		recreateErr = testwait.Receive(t, "recreate bucket to finish", recreateDone)
		recreateWG.Wait()
	}

	var recreatedInfo *nats.StreamInfo
	if recreateStarted && recreateErr == nil {
		c.AwaitBucket(t, bucket)
		recreatedInfo = testnats.AwaitSettledStream(t, adminJS, stream)
	}

	t.Logf("stream_read_trace initial stream=%s created=%s leader=%s copies=%d writer_conn=%s before_rev=%d before_err=%v before_val=%q",
		stream, initialInfo.Created.UTC().Format(time.RFC3339Nano), initialInfo.Cluster.Leader,
		testnats.Copies(initialInfo.Cluster), writerConn.ConnectedServerName(), beforeRev, beforeErr, string(beforeEntry.Value()))
	if withHold {
		t.Logf("stream_read_trace held server=%s idx=%d own=%s preferred=%s is_meta_leader=%t stream=%s group=%s created=%s",
			held.serverName, heldIdx, held.ownID, held.preferredID, held.isMetaLeader,
			held.stream, held.groupName, held.created.UTC().Format(time.RFC3339Nano))
	}
	t.Logf("stream_read_trace write first_err=%v final_rev=%d final_err=%v key_sends=%d total_sends=%d recreate_err=%v",
		firstWriteErr, putRev, putErr, writeSends, counted.sends.Load(), recreateErr)
	for i, rd := range reads {
		t.Logf("stream_read_trace info_read[%d] member=%s conn_server=%s stream=%s err=%v err_code=%d not_found=%t",
			i, rd.member, rd.connServer, rd.stream, rd.err, rd.errCode, rd.notFound)
	}
	if recreatedInfo != nil {
		t.Logf("stream_read_trace recreated_settled stream=%s created=%s leader=%s copies=%d",
			stream, recreatedInfo.Created.UTC().Format(time.RFC3339Nano),
			recreatedInfo.Cluster.Leader, testnats.Copies(recreatedInfo.Cluster))
	}

	if !errors.Is(firstWriteErr, nats.ErrNoStreamResponse) {
		t.Fatalf("setup failed: first write after deletion answered %v; want nats.ErrNoStreamResponse", firstWriteErr)
	}
	if len(reads) == 0 {
		t.Fatalf("setup failed: no STREAM.INFO read was recorded after first write error %v", firstWriteErr)
	}
	firstRead := reads[0]
	if withHold {
		if !recreateStarted || heldIdx < 0 || held.ownID == "" || held.ownID != held.preferredID {
			t.Fatalf("setup failed: recreated preferred hold did not establish valid preferred member (%+v)", held)
		}
		if firstRead.member != held.serverName || firstRead.connServer != held.serverName {
			t.Fatalf("setup failed: first STREAM.INFO read went to member=%q conn=%q; want held preferred member %q",
				firstRead.member, firstRead.connServer, held.serverName)
		}
		if !firstRead.notFound {
			t.Fatalf("setup failed: held preferred member %s answered STREAM.INFO with %v (code %d); want jetstream.ErrStreamNotFound",
				held.serverName, firstRead.err, firstRead.errCode)
		}
	}
	if recreateErr != nil {
		t.Fatalf("setup failed: recreate bucket failed after releasing hold: %v", recreateErr)
	}

	if putErr != nil {
		t.Fatalf("put after no-stream write and lagging preferred-member stream read failed: %v (sends %d, held %s, read err %v)",
			putErr, writeSends, held.serverName, firstRead.err)
	}
	if writeSends < 2 {
		t.Fatalf("put after no-stream write and lagging preferred-member stream read made %d sends; want at least 2", writeSends)
	}
	entry, err := kv.Get("key")
	if err != nil || string(entry.Value()) != "value" {
		t.Fatalf("read key after lagging preferred-member recovery = %v, %v; want value", entry, err)
	}
}
