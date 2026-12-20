//go:build odatrace

package bus

import (
	"context"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The steps of the forced-order rows that name the consumer naming mode: everything else in the
// forced_order*_test.go files is the bus's own API, which the fixed build has too, so the rows build
// and run against the fixed build with these swapped for its own (the race regressions' run at the
// base: SessionConsumers in the fixed mode, the fixed name, Pull by session id, the bucket made raw).

// forcedSessionConsumers is SessionConsumers in the fresh mode on urls, over a selection bucket at
// replicas copies conn makes as the operator's create-bucket does, its sentinel saying the cutover
// is done. The create is made under the shared wait's context (testwait.Context), not under a
// request's default 5 s or a span of the row's own: the server picks a new stream's preferred
// leader at random among the online members, and a preferred member that has not applied the
// stream's assignment never campaigns, so the stream is led, and its create answered, only after
// an election timeout (nats-server v2.15.1 jetstream_cluster.go:11096-11097, setPreferredMember
// :3945-3985), and a loaded machine makes the election later still.
func forcedSessionConsumers(t *testing.T, urls []string, conn *natsgo.Conn, replicas int) *SessionConsumers {
	t.Helper()
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, replicas, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	return forcedProcess(t, urls)
}

// forcedProcess is another process's SessionConsumers on uri, in the build's mode, over the bucket
// the rig made. It is built through answered, so, while the test's give-up is still ahead, its
// request wait (WithRequestWait) and start hang guard are the time left to that give-up, not the
// bus's ten seconds and 36 s; and its stored writes' bound (publishBound), a resume record's among
// them, runs on an acknowledgement clock held until that give-up (WithPublishAcknowledgementClock),
// not on the wall clock's five seconds.
func forcedProcess(t *testing.T, urls []string) *SessionConsumers {
	t.Helper()
	consumers, err := ConnectSessionConsumers(urls, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh), WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect session consumers in the fresh mode: %v", err)
	}
	t.Cleanup(consumers.Close)
	return consumers
}

// forcedName is the name of the consumer a call answered as start, for sessionID.
func forcedName(start SessionConsumerStart, _ string) string { return start.Name }

// forcedPull pulls the consumer a call answered as start, for sessionID, once the consumer is ready
// for a pull on the session consumers' connection (awaitPullReady), or answers ctx's end, or
// forcedLed's where ctx holds no deadline, which is a row's context under -timeout 0: a read makes
// its own deadline and keeps the whole read inside the consumers' ack wait (deliveredAfter).
// A pull started while the session consumers' client reads its connection down sends nothing and
// answers the loss at once (Pull), which a loaded runner can read for a connection that is up
// (connForRequest), so it is started again once the connection is back within ctx
// (madeAgainOnceBack).
func forcedPull(t *testing.T, ctx context.Context, consumers *SessionConsumers, start SessionConsumerStart, sessionID string) (*SessionPull, error) {
	t.Helper()
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, forcedLed)
		defer cancel()
	}
	read := func(ctx context.Context) (*jetstream.ConsumerInfo, error) { return consumers.info(ctx, start.Name) }
	if err := awaitPullReady(t, ctx, consumers.client.Connection, start.Name, read); err != nil {
		return nil, err
	}
	var pull *SessionPull
	err := madeAgainOnceBack(ctx, func() (err error) {
		pull, err = consumers.Pull(ctx, sessionID, start.Name)
		return err
	})
	return pull, err
}

// forcedLostState reports whether err refuses a call for lost selection state.
func forcedLostState(err error) bool { return consumernames.IsSelectionStateLost(err) }

// forcedCleanup deletes sessionID's retired consumers, as the listener's sweep does, under the
// shared wait's context (testwait.Context), made again once the connection is back where it sent
// nothing (madeAgainOnceBack).
func forcedCleanup(t *testing.T, consumers *SessionConsumers, sessionID string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.CleanRetired(ctx, sessionID)
		return err
	}); err != nil {
		t.Fatalf("delete the retired consumers of %s: %v", sessionID, err)
	}
}

// forcedSelection is sessionID's selection record as the bucket holds it, read on conn: its
// current, its open operation's candidate ("" with none open) and its retired names. The read is
// made under the shared wait's context (testwait.Context), not the five seconds the store gives a
// read whose context has no deadline.
func forcedSelection(t *testing.T, conn *natsgo.Conn, sessionID string) (current, candidate string, retired []string) {
	t.Helper()
	record, _, err := consumernames.NewKVStore(ConnRequester{Conn: conn}).Read(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the selection record of %s: %v", sessionID, err)
	}
	if record.Op != nil {
		candidate = record.Op.Candidate
	}
	return record.Current, candidate, record.Retired
}

// forcedSessionNames is every consumer the stream holds for sessionID, current and retired alike,
// sorted, as the listener's sweep lists them (SessionConsumerSets). The list is read under the
// shared wait's context (testwait.Context), and read again once the connection is back where the
// read sent nothing (madeAgainOnceBack).
func forcedSessionNames(t *testing.T, consumers *SessionConsumers, sessionID string) []string {
	t.Helper()
	ctx := testwait.Context(t)
	var sets map[string][]*jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		sets, err = consumers.SessionConsumerSets(ctx)
		return err
	}); err != nil {
		t.Fatalf("list the session consumers: %v", err)
	}
	var names []string
	for _, info := range sets[sessionID] {
		names = append(names, info.Name)
	}
	slices.Sort(names)
	return names
}
