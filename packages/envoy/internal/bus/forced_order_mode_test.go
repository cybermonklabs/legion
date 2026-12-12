//go:build odatrace

package bus

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The steps of the forced-order rows that name the consumer naming mode: everything else in the
// forced_order*_test.go files is the bus's own API, which the fixed build has too, so the rows build
// and run against the fixed build with these swapped for its own (the race regressions' run at the
// base: SessionConsumers in the fixed mode, the fixed name, Pull by session id, the bucket made raw).

// forcedSessionConsumers is SessionConsumers in the fresh mode on urls, over a selection bucket at
// replicas copies conn makes as the operator's create-bucket does, its sentinel saying the cutover
// is done. The create is bounded by the test's give-up: the server picks a new stream's preferred
// leader at random among the online members, and a member that has not applied its assignment
// never campaigns. The create must wait for the election, not fail on a request's default timeout.
func forcedSessionConsumers(t *testing.T, urls []string, conn *natsgo.Conn, replicas int) *SessionConsumers {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	if _, err := consumernames.CreateSessionBucket(ctx, conn, replicas, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	return forcedProcess(t, urls)
}

// forcedProcess is another process's SessionConsumers on uri, in the build's mode, over the bucket
// the rig made.
func forcedProcess(t *testing.T, urls []string) *SessionConsumers {
	t.Helper()
	// Server progress, not a wall-clock heartbeat gap on a loaded runner, ends a read.
	consumers, err := ConnectSessionConsumers(urls, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh), WithPullClock(clocktest.New(time.Now())))...)
	if err != nil {
		t.Fatalf("connect session consumers in the fresh mode: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return consumers
}

// forcedName is the name of the consumer a call answered as start, for sessionID.
func forcedName(start SessionConsumerStart, _ string) string { return start.Name }

// forcedPull pulls the consumer a call answered as start, for sessionID, once its info shows a
// leader. A registration can answer a candidate before its members apply the assignment, so a
// read starts on that fact, not on the registration's answer. An INFO sent across the consumer's
// election can draw no answer, so each send waits at most storedMessageWait, the bus's own wait for
// a request that carries no deadline, inside ctx: an unanswered send ends alone and the shared
// wait reads again, while ctx, every caller's testwait.Context, keeps its give-up. A read whose
// send or ctx ended reads no leader.
func forcedPull(t *testing.T, ctx context.Context, consumers *SessionConsumers, start SessionConsumerStart, sessionID string) (*SessionPull, error) {
	t.Helper()
	testwait.Until(t, "consumer "+start.Name+" to have a leader", func() (string, bool) {
		attempt, cancel := clock.WithShownTimeout(clock.Real(), ctx, storedMessageWait)
		info, err := consumers.info(attempt, start.Name)
		if err == nil {
			err = attempt.Err()
		}
		cancel()
		return fmt.Sprintf("info %+v, error %v", info, err), err == nil && consumerLed(consumers, info)
	})
	return consumers.Pull(ctx, sessionID, start.Name)
}

// forcedLostState reports whether err refuses a call for lost selection state.
func forcedLostState(err error) bool { return consumernames.IsSelectionStateLost(err) }

// forcedCleanup deletes sessionID's retired consumers, as the listener's sweep does.
func forcedCleanup(t *testing.T, consumers *SessionConsumers, sessionID string) {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	if _, err := consumers.CleanRetired(ctx, sessionID); err != nil {
		t.Fatalf("delete the retired consumers of %s: %v", sessionID, err)
	}
}

// forcedSelection is sessionID's selection record as the bucket holds it, read on conn: its
// current, its open operation's candidate ("" with none open) and its retired names, within ctx.
func forcedSelection(t *testing.T, ctx context.Context, conn *natsgo.Conn, sessionID string) (current, candidate string, retired []string) {
	t.Helper()
	record, _, err := consumernames.NewKVStore(consumernames.ConnRequester{Conn: conn}).Read(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the selection record of %s: %v", sessionID, err)
	}
	if record.Op != nil {
		candidate = record.Op.Candidate
	}
	return record.Current, candidate, record.Retired
}

// forcedSessionNames is every consumer the stream holds for sessionID, current and retired alike,
// sorted, as the listener's sweep lists them (SessionConsumerSets).
func forcedSessionNames(t *testing.T, consumers *SessionConsumers, sessionID string) []string {
	t.Helper()
	sets, err := consumers.SessionConsumerSets(context.Background())
	if err != nil {
		t.Fatalf("list the session consumers: %v", err)
	}
	var names []string
	for _, info := range sets[sessionID] {
		names = append(names, info.Name)
	}
	slices.Sort(names)
	return names
}
