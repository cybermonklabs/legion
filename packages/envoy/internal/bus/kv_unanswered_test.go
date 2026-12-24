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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const unansweredBucket = "envoy_unanswered_test"

func openSubject(bucket string) string { return "$JS.API.STREAM.INFO.KV_" + bucket }

func createSubject(bucket string) string { return "$JS.API.STREAM.CREATE.KV_" + bucket }

func updateSubject(bucket string) string { return "$JS.API.STREAM.UPDATE.KV_" + bucket }

func accountInfoSubject() string { return "$JS.API.INFO" }

func awaitSent(t *testing.T, relay *testnats.UnansweredRelay, n int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		sends := relay.Sent()
		return sends, sends >= n
	})
}

func relayedJetStream(t *testing.T, relay *testnats.UnansweredRelay, fake *clocktest.Fake, options ...ConnectOption) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	client := relayedClient(t, relay, append([]ConnectOption{WithClock(fake)}, options...)...)
	return client.Conn, fakeWaitJetStreamOn(t, client.Conn, fake)
}

func relayedClient(t *testing.T, relay *testnats.UnansweredRelay, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{relay.URL()}, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect the client whose connection the start opens the bucket on: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func fakeWaitJetStream(t *testing.T, js nats.JetStreamContext, fake *clocktest.Fake) nats.JetStreamContext {
	return fakeWaitRequests{JetStreamContext: js, rowEnded: t.Context(), fake: fake}
}

func fakeWaitJetStreamOn(t *testing.T, conn *nats.Conn, fake *clocktest.Fake) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return fakeWaitJetStream(t, js, fake)
}

type fakeWaitRequests struct {
	nats.JetStreamContext
	rowEnded context.Context
	fake     *clocktest.Fake
}

func fakeWait(rowEnded context.Context, fake *clocktest.Fake) (nats.JSOpt, context.CancelFunc) {
	ctx, cancel := clock.WithShownTimeout(fake, rowEnded, RequestTimeout)
	return nats.Context(ctx), cancel
}

func (r fakeWaitRequests) with(opts []nats.JSOpt) ([]nats.JSOpt, context.CancelFunc) {
	wait, release := fakeWait(r.rowEnded, r.fake)
	return append(slices.Clone(opts), wait), release
}

func (r fakeWaitRequests) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	opts, release := r.with(opts)
	defer release()
	return r.JetStreamContext.AccountInfo(opts...)
}

func (r fakeWaitRequests) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	opts, release := r.with(opts)
	defer release()
	return r.JetStreamContext.AddStream(cfg, opts...)
}

func (r fakeWaitRequests) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	opts, release := r.with(opts)
	defer release()
	return r.JetStreamContext.UpdateStream(cfg, opts...)
}

func untilGiveUp(t *testing.T) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return time.Until(end)
	}
	return 24 * time.Hour
}

func moveTo(t *testing.T, fake *clocktest.Fake, at time.Time, what string) {
	t.Helper()
	fake.AwaitArmedAt(t, what, at)
	fake.Set(at)
}

type running[T any] struct {
	done  chan struct{}
	value T
	err   error
}

func runCall[T any](call func() (T, error)) *running[T] {
	r := &running[T]{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.value, r.err = call()
	}()
	return r
}

func (r *running[T]) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *running[T]) await(t *testing.T, what string) (T, error) {
	t.Helper()
	testwait.Receive(t, what, r.done)
	return r.value, r.err
}

func untilOrEnded(t *testing.T, what string, ended func() bool, holds func() bool) bool {
	t.Helper()
	return testwait.Until(t, what+" (or the call to end)", func() (bool, bool) {
		if holds() {
			return true, true
		}
		return false, ended()
	})
}

func moveToUnlessEnded(t *testing.T, fake *clocktest.Fake, at time.Time, what string, ended func() bool) {
	t.Helper()
	if untilOrEnded(t, what+" armed", ended, func() bool { return slices.ContainsFunc(fake.Armed(), at.Equal) }) {
		fake.Set(at)
	}
}

func lookupsUntilTheGuard(t *testing.T, fake *clocktest.Fake, relay *testnats.UnansweredRelay, start time.Time, opened *running[KeyValue]) {
	t.Helper()
	guard := start.Add(startHangGuard)
	sentAt, limit := start, firstReadLimit
	for sends := 1; ; sends++ {
		end := sentAt.Add(limit)
		if !end.Before(guard) {
			// The fake arms no timer for a deadline that shares its parent's Done and is due at or
			// after the parent's, so this lookup's read limit, due at or past the hang guard, is
			// never armed.
			if !untilOrEnded(t, fmt.Sprintf("lookup %d, which the relay drops", sends), opened.ended, func() bool { return relay.Sent() >= sends }) {
				return
			}
			break
		}
		sent := untilOrEnded(t, fmt.Sprintf("lookup %d, which the relay drops, with its read limit armed %s after it was sent", sends, limit), opened.ended, func() bool {
			return relay.Sent() >= sends && slices.ContainsFunc(fake.Armed(), end.Equal)
		})
		if !sent {
			return
		}
		fake.Set(end)
		sentAt, limit = end, min(2*limit, RequestTimeout)
	}
	endsOnlyAt(t, fake, guard, "the start's hang guard", opened.done)
}

func startReads(ctx context.Context, fake *clocktest.Fake) context.Context {
	return withReadLimit(withWaitClock(ctx, fake))
}

func TestAnUnansweredBucketLookupIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_lookup"
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket the start looks up: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	awaitSent(t, relay, 1, "the start's first lookup, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost lookup's read limit")
	handle, err := opened.await(t, "the start to go on once the lost lookup's read limit passed")
	if err != nil {
		t.Fatalf("a start whose first bucket lookup drew no answer = %v, want it to go on", err)
	}

	if _, err := handle.Put("key", []byte("value")); err != nil {
		t.Fatalf("write a key through the handle the start was given: %v", err)
	}
	entry, err := handle.Get("key")
	if err != nil {
		t.Fatalf("read the key back through the handle the start was given: %v", err)
	}
	if got := string(entry.Value()); got != "value" {
		t.Fatalf("the key read back = %q, want %q", got, "value")
	}
	if sends := relay.Sent(); sends != 4 {
		t.Fatalf("lookups sent = %d, want 4: the lost lookup, the one that answered, the stream read, and the handle open", sends)
	}
}

func TestABucketLookupTheServerNeverAnswersEndsAtTheHangGuard(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_never"
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake, WithStartHangGuard(startHangGuard))
	relay.Arm(1 << 30)

	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(context.Background(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	lookupsUntilTheGuard(t, fake, relay, start, opened)
	_, err := opened.await(t, "the start to end at its hang guard")
	if !errors.Is(err, errHangGuard) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a start whose lookup the server never answers = %v, want the start's hang guard, with context.DeadlineExceeded", err)
	}
	for _, want := range []string{"KV_" + bucket + " STREAM.INFO", "sends drew no answer when the wait ended", "no answer within ", "hang guard passed after " + startHangGuard.String()} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("a start whose lookup the server never answers = %v, want it to name %q", err, want)
		}
	}
	if sends := relay.Sent(); sends < 2 {
		t.Fatalf("lookups sent = %d, want the lookup sent again after its read limit", sends)
	}
}

func TestAnUnansweredBucketCreateIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_create"
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), createSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	awaitSent(t, relay, 1, "the start's first create, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost create's wait")
	handle, err := opened.await(t, "the start to go on once the lost create's wait passed")
	if err != nil {
		t.Fatalf("a start whose first bucket create drew no answer = %v, want it to go on", err)
	}

	if _, err := js.KeyValue(bucket); err != nil {
		t.Fatalf("the bucket the start created is not on the server: %v", err)
	}
	if _, err := handle.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start was given: %v", err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that made the bucket", sends)
	}
}

func TestAnUnansweredRaiseIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_raise"
	start := time.Now()
	fake := clocktest.New(start)
	cluster := testnats.StartCluster(t, 3)
	relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), updateSubject(bucket))
	conn := relayedClient(t, relay).Conn
	raw, err := conn.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	js := fakeWaitJetStream(t, raw, fake)
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket the start raises: %v", err)
	}

	relay.Arm(1)
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	})
	awaitSent(t, relay, 1, "the start's first raise, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost raise's wait")
	if _, err := raised.await(t, "the start to go on once the lost raise's wait passed"); err != nil {
		t.Fatalf("a start whose first raise drew no answer = %v, want it to go on", err)
	}

	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the raised stream: %v", err)
	}
	if info.Config.Replicas != 3 {
		t.Fatalf("the raised stream has %d copies, want 3", info.Config.Replicas)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("raises sent = %d, want 2: the lost one and the one that landed", sends)
	}
}

func TestARaiseTheServerNeverAnswersEndsAtTheHangGuardNamingNoSetting(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_raise_never"
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), updateSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake, WithStartHangGuard(startHangGuard))
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the one-copy bucket the start raises: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.Arm(1 << 30)
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(context.Background(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Replicas: 3})
	})
	guard := start.Add(startHangGuard)
	for sends := 1; ; sends++ {
		awaitSent(t, relay, sends, fmt.Sprintf("raise %d, which the relay drops", sends))
		end := start.Add(time.Duration(sends) * RequestTimeout)
		fake.AwaitArmedAt(t, fmt.Sprintf("the wait of raise %d", sends), end)
		if !end.Before(guard) {
			break
		}
		fake.Set(end)
	}
	endsOnlyAt(t, fake, guard, "the start's hang guard", raised.done)
	_, err := raised.await(t, "the start to end at its hang guard")
	if !errors.Is(err, errHangGuard) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a start whose raise the server never answers = %v, want the start's hang guard, with context.DeadlineExceeded", err)
	}
	if want := "raise KV_" + bucket + ": the update drew no answer when the wait ended"; !strings.Contains(err.Error(), want) {
		t.Fatalf("a start whose raise the server never answers = %v, want it to name %q", err, want)
	}
	if strings.Contains(err.Error(), ReplicasEnvVar) {
		t.Fatalf("a start whose raise the server never answers = %v, want no setting named: the server refused nothing", err)
	}
	if sends, want := relay.Sent(), int(startHangGuard/RequestTimeout)+1; sends != want {
		t.Fatalf("raises sent = %d, want %d: the raise sent again after each of its own waits, and the guard passing during the last", sends, want)
	}
}

func TestAnUnansweredMaxAgeUpdateIsSentAgain(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_age"
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), updateSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket whose age is set: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.Arm(1)
	set := runCall(func() (time.Duration, error) { return SetKeyValueMaxAge(t.Context(), conn, js, bucket, time.Hour) })
	awaitSent(t, relay, 1, "the first update of the age, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost update's wait")
	age, err := set.await(t, "the setting of the age to land once the lost update's wait passed")
	if err != nil || age != time.Hour {
		t.Fatalf("a setting of the age whose first update drew no answer = %s, %v, want 1h and nil", age, err)
	}
	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if info.Config.MaxAge != time.Hour {
		t.Fatalf("the bucket's age = %s, want 1h", info.Config.MaxAge)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("updates sent = %d, want 2: the lost one and the one that landed", sends)
	}
}

func TestAnUnansweredAccountInfoIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_info"
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), accountInfoSubject())
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	awaitSent(t, relay, 1, "the start's first account info, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost account info's wait")
	handle, err := opened.await(t, "the start to go on once the lost account info's wait passed")
	if err != nil {
		t.Fatalf("a start whose first account info drew no answer = %v, want it to go on", err)
	}

	if _, err := js.KeyValue(bucket); err != nil {
		t.Fatalf("the bucket the start created is not on the server: %v", err)
	}
	if _, err := handle.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start was given: %v", err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("account infos sent = %d, want 2: the lost one and the one of the send that made the bucket", sends)
	}
}

func unansweredKeyValue(t *testing.T, relay *testnats.UnansweredRelay, fake *clocktest.Fake) (*nats.Conn, nats.JetStreamContext, nats.KeyValue) {
	t.Helper()
	conn, js := relayedJetStream(t, relay, fake)
	kv, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: unansweredBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(unansweredBucket) })
	return conn, js, kv
}

func TestAnUnansweredHandleOpenIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, _, kv := unansweredKeyValue(t, relay, fake)

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) {
		return wrapKeyValue(startReads(context.Background(), fake), conn, kv, true, startSendsAgain)
	})
	awaitSent(t, relay, 1, "the first handle open, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost open's read limit")
	handle, err := opened.await(t, "the open to go on once the lost open's read limit passed")
	if err != nil {
		t.Fatalf("a start whose first handle open drew no answer = %v, want it to go on", err)
	}

	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("handle opens sent = %d, want 2: the lost one and the one that answered", sends)
	}
	if handle.Bucket() != unansweredBucket {
		t.Fatalf("the handle is on bucket %q, want %q", handle.Bucket(), unansweredBucket)
	}
	if _, err := handle.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start was given: %v", err)
	}
}

func TestAnAnsweredHandleOpenIsSentOnce(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, _, kv := unansweredKeyValue(t, relay, fake)

	relay.Arm(0)
	if _, err := wrapKeyValue(startReads(context.Background(), fake), conn, kv, true, startSendsAgain); err != nil {
		t.Fatalf("a start whose handle open the server answered = %v, want it to go on", err)
	}

	if sends := relay.Sent(); sends != 1 {
		t.Fatalf("handle opens sent = %d, want 1: an answer is the server's and is not sent again", sends)
	}
}

func TestAnUnansweredHandleOpenOffAStartIsSentOnce(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, _, kv := unansweredKeyValue(t, relay, fake)

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) { return WrapKeyValue(conn, kv) })
	awaitSent(t, relay, 1, "the handle open, which the relay drops")
	endsOnlyAt(t, fake, start.Add(RequestTimeout), "the open's RequestTimeout", opened.done)
	_, err := opened.await(t, "the open to end at its RequestTimeout")

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an open the server left unanswered off a start = %v, want %v", err, context.DeadlineExceeded)
	}
	if sends := relay.Sent(); sends != 1 {
		t.Fatalf("handle opens sent = %d, want 1: this path is a request's, not a start's", sends)
	}
}

func TestAStartThatOpensAFoundBucketThroughEnsureKeyValueSendsTheOpenAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, js, _ := unansweredKeyValue(t, relay, fake)
	config := &nats.KeyValueConfig{Bucket: unansweredBucket, Storage: nats.MemoryStorage}

	relay.Arm(0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, config); err != nil {
		t.Fatalf("a start whose every request the server answered = %v, want it to go on", err)
	}
	answered := relay.Sent()
	if answered < 1 {
		t.Fatalf("a clean start sent %d requests on the bucket's stream, want at least the handle open itself", answered)
	}

	relay.PassThenDrop(answered-1, 1)
	opened := runCall(func() (KeyValue, error) { return EnsureKeyValue(t.Context(), conn, js, config) })
	awaitSent(t, relay, answered, "the start's handle open, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost open's read limit")
	if _, err := opened.await(t, "the start to go on once the lost open's read limit passed"); err != nil {
		t.Fatalf("a start that found its bucket and lost its handle open = %v, want it to go on", err)
	}
	if sends := relay.Sent(); sends != answered+1 {
		t.Fatalf("the start sent %d requests on the bucket's stream, want %d: a clean start's %d with the lost open sent again",
			sends, answered+1, answered)
	}
}
