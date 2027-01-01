//go:build odatrace

package bus

import (
	"context"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func forcedSessionConsumers(t *testing.T, urls []string, conn *natsgo.Conn, replicas int) *SessionConsumers {
	t.Helper()
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, replicas, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	return forcedProcess(t, urls)
}

func forcedProcess(t *testing.T, urls []string) *SessionConsumers {
	t.Helper()
	consumers, err := ConnectSessionConsumers(urls, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh))...)
	if err != nil {
		t.Fatalf("connect session consumers in the fresh mode: %v", err)
	}
	t.Cleanup(consumers.Close)
	return consumers
}

func forcedName(start SessionConsumerStart, _ string) string { return start.Name }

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
		pull, err = consumers.Pull(ctx, sessionID, start.Name, nil)
		return err
	})
	return pull, err
}

func forcedLostState(err error) bool { return consumernames.IsSelectionStateLost(err) }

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

func forcedSessionNames(t *testing.T, consumers *SessionConsumers, sessionID string) []string {
	t.Helper()
	ctx := testwait.Context(t)
	var sets map[string][]*jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		sets, _, err = consumers.SessionConsumerSets(ctx)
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
