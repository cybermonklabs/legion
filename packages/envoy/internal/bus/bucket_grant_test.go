package bus

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	c := &Client{keptBuckets: []string{"extra"}}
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
	c := &Client{keptBuckets: []string{"kept"}}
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

// TestKeptBucketRefusalsRemainTrackedDuringConcurrentBucketAdds adds buckets to the client's kept
// list (KeepBucket) while refusals of a bucket it already keeps are looked up, backed off and
// cleared. Each refusal stays tracked and each answer clears it, and every added bucket is tracked
// once the adds return. Under -race it catches a lookup that reads the kept list outside c.mu.
func TestKeptBucketRefusalsRemainTrackedDuringConcurrentBucketAdds(t *testing.T) {
	t.Parallel()
	const kept, adds = "kept", 200
	clk := keeperTestClock()
	c := &Client{reconnectErrClock: clk.Now, keptBuckets: []string{kept}}
	info := bucketOpenSubject(kept)
	infoKey := bucketRequestKey{kept, bucketStreamInfo}
	write := "$KV." + kept + ".key"
	writeKey := bucketRequestKey{kept, "KV"}
	start, added := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(added)
		<-start
		for i := range adds {
			c.KeepBucket("added_" + strconv.Itoa(i))
		}
	}()
	close(start)
	for i := range adds {
		c.backOffBucketRefusal(grantRefusalOf(info))
		if wait := c.bucketGrantWait(infoKey); wait != CopiedBucketNoGrantBackoff {
			t.Fatalf("round %d: backoff after a refused read of the kept bucket = %s, want %s", i, wait, CopiedBucketNoGrantBackoff)
		}
		if key, ok := c.bucketSubjectKey(write); !ok || key != writeKey {
			t.Fatalf("round %d: key for %q = %v, %t, want %v", i, write, key, ok, writeKey)
		}
		if !c.logBucketRefusal(writeKey) {
			t.Fatalf("round %d: a write refusal of the kept bucket was still logged after its answer", i)
		}
		c.clearBucketRefusals([]string{info, write})
		if wait := c.bucketGrantWait(infoKey); wait != 0 {
			t.Fatalf("round %d: backoff after the kept bucket's read was answered = %s, want none", i, wait)
		}
		if c.hasBucketRefusalLog.Load() {
			t.Fatalf("round %d: the answered write left its refusal logged", i)
		}
	}
	<-added
	for i := range adds {
		if bucket := "added_" + strconv.Itoa(i); !c.tracksBucket(bucket) {
			t.Errorf("bucket %s, added while refusals were looked up, is not tracked", bucket)
		}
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

func TestCopiedBucketStreamRefusalCostsAnsweredKeyRequestsNothing(t *testing.T) {
	t.Parallel()
	c := &Client{}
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
	watch := watchCreate{prefix: "$JS.API.CONSUMER.CREATE.KV_" + KnownSessionBucket + "."}
	if _, err := (KeyValue{owner: c}).watchRefused(t.Context(), watch, func(context.Context) (jetstream.KeyWatcher, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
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

func TestRefusedPresenceCallsLogOneLineForEachConnection(t *testing.T) {
	t.Parallel()
	const info, get, other = "$JS.API.STREAM.INFO.KV_" + native.PresenceBucket, "$JS.API.STREAM.MSG.GET.KV_" + native.PresenceBucket, "$KV." + native.PresenceBucket + "_other.key"
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{"$KV." + native.PresenceBucket + ".>", info, get, other}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}})
	logs := captureLogs()
	client, err := Connect([]string{server.URL()}, WithName("presence-refusal-test"), WithLogger(logs.logger), WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect with a grant that denies each presence call: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	marks := 0
	warned := func(subjects ...string) int {
		t.Helper()
		for _, subject := range append(slices.Clone(subjects), other) {
			if err := conn.Publish(subject, nil); err != nil {
				t.Fatalf("publish to %s: %v", subject, err)
			}
		}
		marks++
		return testwait.Until(t, "the refusal of another bucket's put, sent last, to be logged", func() (int, bool) {
			levels := map[any]int{}
			for _, record := range logs.recordsWithMsg(t, "envoy nats async error") {
				levels[record["level"]]++
			}
			return levels["WARN"], levels["ERROR"] >= marks
		})
	}

	var puts []string
	for i := range 20 {
		puts = append(puts, "$KV."+native.PresenceBucket+".ses_"+strconv.Itoa(i)+"._")
	}
	if got := warned(append(slices.Clone(puts), info, get)...); got != 1 {
		t.Fatalf("20 refused presence puts and both refused reads logged %d WARN lines, want 1:\n%s", got, logs.String())
	}
	if got := warned(puts...); got != 1 {
		t.Fatalf("20 more refused presence puts on the same connection brought the WARN lines to %d, want still 1:\n%s", got, logs.String())
	}
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	testwait.Eventually(t, "the client to log its reconnect", func() bool {
		return len(logs.recordsWithMsg(t, "envoy nats reconnected")) == 1
	})
	if got := warned(puts...); got != 2 {
		t.Fatalf("20 refused presence puts after a reconnect brought the WARN lines to %d, want 2:\n%s", got, logs.String())
	}
	if errs := len(logs.recordsWithMsg(t, "envoy nats async error")) - 2; errs != marks {
		t.Fatalf("the client logged %d ERROR lines, want the %d of another bucket's puts alone:\n%s", errs, marks, logs.String())
	}
}

func TestAnUncertainRefusalOfACopiedBucketsReadStartsNoBucketBackoff(t *testing.T) {
	t.Parallel()
	info := bucketOpenSubject(KnownSessionBucket)
	infoKey := bucketRequestKey{KnownSessionBucket, bucketStreamInfo}
	for _, row := range []struct {
		name      string
		outcome   error
		backedOff bool
	}{
		{"control: a refusal only the read could have drawn", grantRefusalOf(info), true},
		{"a refusal another send could have drawn as well", uncertainRefusalOf(info), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, back := range []struct {
				name string
				off  func(*Client, error)
			}{
				{"backOffDenied", backOffDenied},
				{"backOffBucketRefusal", (*Client).backOffBucketRefusal},
			} {
				c := &Client{reconnectErrClock: keeperTestClock().Now}
				back.off(c, row.outcome)
				if wait := c.bucketGrantWait(infoKey); (wait > 0) != row.backedOff || (row.backedOff && wait != CopiedBucketNoGrantBackoff) {
					t.Errorf("%s: the backoff of %s after %v = %s, want the bucket backoff: %t", back.name, info, row.outcome, wait, row.backedOff)
				}
			}
		})
	}
}

func TestASyncAfterAnUncertainRefusalOfThePrivateProjectsOpenAsksTheBucketAgain(t *testing.T) {
	t.Parallel()
	open := bucketOpenSubject(PrivateProjectsBucket)
	for _, row := range []struct {
		name      string
		outcome   error
		backedOff bool
	}{
		{"control: a refusal only the open could have drawn", grantRefusalOf(open), true},
		{"a refusal another send could have drawn as well", uncertainRefusalOf(open), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, uri := testnats.Start(t)
			projects, err := ConnectPrivateProjects([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatalf("connect the private projects writer: %v", err)
			}
			t.Cleanup(projects.Close)
			backOffDenied(projects.client, row.outcome)
			_, err = projects.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]ProjectPrivacy, error) {
				return nil, errors.New("this test reads no database")
			})
			if errors.Is(err, ErrCopiedBucketGrantBackoff) != row.backedOff || errors.Is(err, ErrPublishDenied) != row.backedOff {
				t.Fatalf("Sync after %v answered %v; want the refusal of the bucket's open and its backoff: %t", row.outcome, err, row.backedOff)
			}
		})
	}
}
