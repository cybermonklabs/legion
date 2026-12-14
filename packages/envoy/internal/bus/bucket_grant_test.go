package bus

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCopiedBucketRefusalClearsOnAnyServerAnswer(t *testing.T) {
	t.Parallel()
	const info = "$JS.API.STREAM.INFO.KV_" + KnownSessionBucket
	const update = "$JS.API.STREAM.UPDATE.KV_" + KnownSessionBucket
	infoKey := bucketRequestKey{KnownSessionBucket, bucketStreamInfo}
	updateKey := bucketRequestKey{KnownSessionBucket, bucketStreamUpdate}
	for _, row := range []struct {
		name     string
		err      error
		answered bool
	}{
		{"success", nil, true},
		{"missing bucket", nats.ErrBucketNotFound, true},
		{"API error", &nats.APIError{Code: 400}, true},
		{"timeout", nats.ErrTimeout, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			clk := keeperTestClock()
			c := &Client{reconnectErrClock: clk.Now}
			for key, subject := range map[bucketRequestKey]string{infoKey: info, updateKey: update} {
				c.logBucketRefusal(key)
				c.backOffBucketRefusal(grantRefusalOf(subject))
			}
			_, err := refusedBy(c, []string{info}, func() (struct{}, error) { return struct{}{}, row.err })
			if err != row.err {
				t.Fatalf("read error = %v, want %v", err, row.err)
			}
			if wait := c.bucketGrantWait(infoKey); (wait == 0) != row.answered {
				t.Errorf("backoff after %s = %s, answered = %t", row.name, wait, row.answered)
			}
			if logAgain := c.logBucketRefusal(infoKey); logAgain != row.answered {
				t.Errorf("would log the next refusal after %s = %t, answered = %t", row.name, logAgain, row.answered)
			}
			if wait := c.bucketGrantWait(updateKey); wait != CopiedBucketNoGrantBackoff || c.logBucketRefusal(updateKey) {
				t.Errorf("read of %s cleared the refusal of %s (backoff %s)", info, update, wait)
			}
		})
	}
}

func TestCopiedAndKeptBucketRefusalsMatchWholeSubjectTokens(t *testing.T) {
	t.Parallel()
	c := &Client{kept: []string{"extra"}}
	for subject, want := range map[string]bool{
		"$JS.API.STREAM.INFO.KV_" + KnownSessionBucket:             true,
		"$JS.API.CONSUMER.CREATE.KV_" + KnownSessionBucket + ".id": true,
		"$JS.API.DIRECT.GET.KV_extra.key.with.dots":                true,
		"$KV." + KnownSessionBucket + ".key":                       true,
		"$KV.extra.key.with.dots":                                  true,
		"$JS.API.STREAM.INFO.KV_extra_prefix":                      false,
		"$JS.API.STREAM.INFO.extra":                                false,
		"$JS.API.STREAM.INFO.KV_unknown":                           false,
		"$KV.extra_prefix.key":                                     false,
		"$KV.extra":                                                false,
		"$KV.extra.":                                               false,
		"$JS.API.KV_extra":                                         false,
		"$JS.API.STREAM.INFO.KV_extra.extra":                       false,
		"$JS.API.STREAM.UPDATE.KV_extra.extra":                     false,
		"notifications.KV_extra":                                   false,
	} {
		if _, got := c.bucketSubjectKey(subject); got != want {
			t.Errorf("bucketSubjectKey(%q) matched = %t, want %t", subject, got, want)
		}
	}
}

func TestCopiedAndKeptBucketRefusalsAreBoundedByRequestKind(t *testing.T) {
	t.Parallel()
	c := &Client{kept: []string{"kept"}}
	for _, bucket := range []string{KnownSessionBucket, "kept"} {
		for _, row := range []struct{ prefix, kind string }{
			{"$KV." + bucket + ".", "KV"},
			{"$JS.API.DIRECT.GET.KV_" + bucket + ".", "DIRECT.GET"},
			{"$JS.API.CONSUMER.CREATE.KV_" + bucket + ".", "CONSUMER.CREATE"},
		} {
			for i := range 100 {
				subject := row.prefix + strconv.Itoa(i)
				key, ok := c.bucketSubjectKey(subject)
				if !ok || key != (bucketRequestKey{bucket, row.kind}) {
					t.Fatalf("key for %q = %v, %t, want %s/%s", subject, key, ok, bucket, row.kind)
				}
				if logged := c.logBucketRefusal(key); logged != (i == 0) {
					t.Fatalf("logged refusal for %q = %t, want only the first", subject, logged)
				}
				c.backOffBucketRefusal(grantRefusalOf(subject))
			}
		}
	}
	if got := len(c.bucketRefusalLogged); got != 6 {
		t.Errorf("%d log-once marks, want 2 buckets × 3 request kinds", got)
	}
	if got := len(c.bucketRefusedUntil); got != 0 {
		t.Errorf("%d backoff entries, want none for key and consumer requests", got)
	}
}

func TestCopiedBucketKeyAnswersClearOnlyTheirLoggedRefusal(t *testing.T) {
	t.Parallel()
	c := &Client{}
	kv := bucketRequestKey{KnownSessionBucket, "KV"}
	get := bucketRequestKey{KnownSessionBucket, "DIRECT.GET"}
	for _, row := range []struct {
		key      bucketRequestKey
		other    bucketRequestKey
		subject  string
		err      error
		answered bool
	}{
		{kv, get, "$KV." + KnownSessionBucket + ".another_key", nil, true},
		{get, kv, "$JS.API.DIRECT.GET.KV_" + KnownSessionBucket + ".another_key", nil, true},
		{get, kv, "$JS.API.DIRECT.GET.KV_" + KnownSessionBucket + ".missing_key", nats.ErrKeyNotFound, true},
		{get, kv, "$JS.API.DIRECT.GET.KV_" + KnownSessionBucket + ".missing_key", nats.ErrTimeout, false},
	} {
		c.logBucketRefusal(row.key)
		c.logBucketRefusal(row.other)
		_, _ = refusedAfter(c, func() []string { return []string{row.subject} }, func() (struct{}, error) {
			return struct{}{}, row.err
		})
		if got := c.logBucketRefusal(row.key); got != row.answered {
			t.Errorf("log another %s refusal after %v = %t, want %t", row.key.kind, row.err, got, row.answered)
		}
		if c.logBucketRefusal(row.other) {
			t.Errorf("the %s answer cleared the %s refusal", row.key.kind, row.other.kind)
		}
	}
	c.clearBucketRefusals([]string{"$KV." + KnownSessionBucket + ".key", "$JS.API.DIRECT.GET.KV_" + KnownSessionBucket + ".key"})
	if c.hasBucketRefusalLog.Load() {
		t.Fatal("the last marks were cleared, but the hot path still checks subjects")
	}
	_, _ = refusedAfter(c, func() []string {
		t.Fatal("an answered key request built its subjects without any logged refusals")
		return nil
	}, func() (struct{}, error) { return struct{}{}, nil })
}

func copiedBucketWatchHandle(t *testing.T, ctx context.Context) (*Client, KeyValue) {
	t.Helper()
	c := sharedServerClient(t, WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
	CreateCopiedBucketsOn(c.Connection())
	kv, err := EnsureKeyValue(ctx, c.Connection(), c.JS(), &nats.KeyValueConfig{
		Bucket: KnownSessionBucket, Storage: nats.MemoryStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c, kv
}

func TestCopiedBucketWatchAnswerClearsLoggedConsumerCreate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	c, kv := copiedBucketWatchHandle(t, ctx)
	key := bucketRequestKey{KnownSessionBucket, "CONSUMER.CREATE"}
	c.logBucketRefusal(key)
	watcher, err := kv.WatchKeys(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	defer kv.retireRead(watcher, watcher.Updates())
	if c.hasBucketRefusalLog.Load() || !c.logBucketRefusal(key) {
		t.Fatal("a successful watch did not clear the consumer create refusal")
	}
}

// TestCopiedBucketStreamRefusalCostsAnsweredKeyRequestsNothing catches a STREAM.INFO or
// STREAM.UPDATE refusal that sets hasBucketRefusalLog, or keeps it set once the marks the flag
// reads are cleared. Only the answer of that stream request clears its mark (refusedByRecord), so
// for as long as a hub's grant lacks the bucket every key read and write the bus serves would
// build its subjects and clear nothing (refusedAfter). A consumer create's refusal still sets the
// flag, and the watch the server answers still clears it (watchRefused).
func TestCopiedBucketStreamRefusalCostsAnsweredKeyRequestsNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	c, kv := copiedBucketWatchHandle(t, ctx)
	info := bucketRequestKey{KnownSessionBucket, bucketStreamInfo}
	update := bucketRequestKey{KnownSessionBucket, bucketStreamUpdate}
	c.logBucketRefusal(info)
	c.logBucketRefusal(update)
	_, _ = refusedAfter(c, func() []string {
		t.Fatal("an answered key request built its subjects while only stream refusals were logged")
		return nil
	}, func() (struct{}, error) { return struct{}{}, nil })
	create := bucketRequestKey{KnownSessionBucket, "CONSUMER.CREATE"}
	c.logBucketRefusal(create)
	if !c.hasBucketRefusalLog.Load() {
		t.Fatal("a consumer create refusal left unset the flag an answered watch reads")
	}
	watcher, err := kv.WatchKeys(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	defer kv.retireRead(watcher, watcher.Updates())
	if c.hasBucketRefusalLog.Load() {
		t.Error("the stream refusals kept the flag set once the watch cleared the consumer create refusal")
	}
	if !c.logBucketRefusal(create) {
		t.Error("a successful watch did not clear the consumer create refusal")
	}
	if c.logBucketRefusal(info) || c.logBucketRefusal(update) {
		t.Error("an answered key or watch request cleared a stream refusal it never sent")
	}
}

func TestSimultaneousCopiedBucketProbesShareARefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := &Client{}
		key := bucketRequestKey{KnownSessionBucket, bucketStreamInfo}
		denial := grantRefusalOf(bucketOpenSubject(KnownSessionBucket))
		firstSent, releaseFirst := make(chan struct{}), make(chan struct{})
		first, second := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := probeCopiedBucket(t.Context(), c, key, func() (struct{}, error) {
				close(firstSent)
				<-releaseFirst
				c.backOffBucketRefusal(denial)
				return struct{}{}, denial
			})
			first <- err
		}()
		<-firstSent
		go func() {
			_, err := probeCopiedBucket(t.Context(), c, key, func() (struct{}, error) {
				return struct{}{}, errors.New("sent a duplicate probe")
			})
			second <- err
		}()
		synctest.Wait()
		close(releaseFirst)
		if err := <-first; err != denial {
			t.Errorf("first probe = %v, want %v", err, denial)
		}
		if err := <-second; !errors.Is(err, ErrCopiedBucketGrantBackoff) {
			t.Errorf("second probe = %v, want the first probe's backoff", err)
		}
	})
}
