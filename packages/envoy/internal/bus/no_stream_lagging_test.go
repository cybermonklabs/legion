package bus

import (
	"context"
	"errors"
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

// TestANoStreamWriteOnAnAssignedButLaggingMemberShowsItsStreamRead tests an already usable bucket
// handle on a real three-member cluster when its bucket stream is deleted and recreated while a
// preferred member lags behind the applied assignment. When armPreferredMemberHold is set, the
// recreated stream's preferred member is held before creating its local copy and the first
// STREAM.INFO read is routed to that member while routes are frozen so its natural 10059 answer
// is observed before thawing and releasing the hold; on a stock server with no hold, recreation
// runs unheld. In both cases the put after the delete and recreate lands and reads back.
func TestANoStreamWriteOnAnAssignedButLaggingMemberShowsItsStreamRead(t *testing.T) {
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
	recreateJS, err := recreateConn.JetStream(nats.MaxWait(10 * time.Second))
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
	testwait.Eventually(t, "all cluster members to drop interest and report stream gone after deletion", func() bool {
		if len(c.WithoutInterest("$KV."+bucket+".a")) != len(c.Servers) {
			return false
		}
		_, err := adminJS.StreamInfo(stream)
		return errors.Is(err, nats.ErrStreamNotFound)
	})

	recreateCtx, cancelRecreate := context.WithCancel(testwait.Context(t))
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
		cancelRecreate()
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

	startRecreate := func() {
		recreateStarted = true
		recreateWG.Add(1)
		go func() {
			defer recreateWG.Done()
			for {
				_, err := recreateJS.CreateKeyValue(config)
				if err == nil {
					recreateDone <- nil
					return
				}
				var apiErr *nats.APIError
				retryable := errors.Is(err, nats.ErrTimeout) ||
					errors.Is(err, context.DeadlineExceeded) ||
					(errors.As(err, &apiErr) && apiErr.ErrorCode == nats.ErrorCode(10049))
				if !retryable || recreateCtx.Err() != nil {
					recreateDone <- err
					return
				}
			}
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
