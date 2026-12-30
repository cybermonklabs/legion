package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPrivateProjectsResyncSharesTheFirstWriteDeadline(t *testing.T) {
	timers := clocktest.New(time.Now())
	ctx := WithPrivateProjectsWriteBudget(t.Context())
	first, cancelFirst := privateProjectsWrites(ctx, timers)
	defer cancelFirst()
	timers.Advance(1500 * time.Millisecond)
	second, cancelSecond := privateProjectsWrites(ctx, timers)
	defer cancelSecond()
	timers.Advance(499 * time.Millisecond)
	if first.Err() != nil || second.Err() != nil {
		t.Fatal("the shared write budget ended before two seconds")
	}
	timers.Advance(time.Millisecond)
	if !errors.Is(first.Err(), context.DeadlineExceeded) || !errors.Is(second.Err(), context.DeadlineExceeded) {
		t.Fatal("a resync received a second two-second budget")
	}
	third, cancelThird := privateProjectsWrites(ctx, timers)
	defer cancelThird()
	if !errors.Is(third.Err(), context.DeadlineExceeded) {
		t.Fatal("a later resync reopened an exhausted write budget")
	}
}

func TestPrivateProjectsConfirmationDoesNotWaitPastItsContextForAPass(t *testing.T) {
	var writer PrivateProjects
	if err := writer.mu.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer writer.mu.unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	confirmed, err := writer.Confirm(ctx, "ONE", "store", StoredPrivateProject{Revision: 5})
	if confirmed || !errors.Is(err, context.Canceled) {
		t.Fatalf("Confirm while a pass holds the lock = %t, %v", confirmed, err)
	}
}

func TestAWriteTheGrantRefusesAsksForNoPassAtOnceWhereTheWritesTimeEndsFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		projects map[string]ProjectPrivacy
	}{
		{"a project's key", map[string]ProjectPrivacy{"ONE": {Explained: true, Newest: 5, NewestState: "preparing"}}},
		{"the list's marker", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{"$KV." + PrivateProjectsBucket + ".>"}},
				Subscribe: testnats.GrantRules{Allow: []string{">"}},
			}})
			admin := testnats.Connect(t, server.AdminURL)
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open the admin's JetStream: %v", err)
			}
			if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: PrivateProjectsBucket, Storage: nats.MemoryStorage}); err != nil {
				t.Fatalf("create the list: %v", err)
			}
			timers := clocktest.New(time.Now())
			writer, err := ConnectPrivateProjects([]string{server.URL()}, WithName("refused-write"), WithEnvironment(testnats.SeedOnly(seed)), WithClock(timers))
			if err != nil {
				t.Fatalf("connect the writer: %v", err)
			}
			t.Cleanup(writer.Close)
			testwait.Eventually(t, "the writer's connection", writer.Connected)

			refused := writer.client.refusalSignal()
			type answer struct {
				synced PrivateProjectsSync
				err    error
			}
			done := make(chan answer, 1)
			ctx := testnats.Context(t)
			go func() {
				synced, err := writer.Sync(ctx, func(context.Context, map[string]int64) (map[string]ProjectPrivacy, error) {
					return row.projects, nil
				})
				done <- answer{synced, err}
			}()
			testwait.Receive(t, "the grant's refusal of the write", refused)
			timers.Advance(privateProjectsWriteWait)
			got := testwait.Receive(t, "the pass", done)
			if !errors.Is(got.err, ErrPublishDenied) {
				t.Fatalf("Sync = %v, want the grant's refusal", got.err)
			}
			if got.synced.Again {
				t.Error("a write that the grant refused asks for the next pass at once, as a slow one does")
			}
		})
	}
}
