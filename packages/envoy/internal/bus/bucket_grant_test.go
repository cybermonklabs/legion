package bus

import (
	"errors"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go"
)

func TestCopiedBucketRefusalClearsOnAnyServerAnswer(t *testing.T) {
	t.Parallel()
	const info = "$JS.API.STREAM.INFO.KV_" + KnownSessionBucket
	const update = "$JS.API.STREAM.UPDATE.KV_" + KnownSessionBucket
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
			for _, subject := range []string{info, update} {
				c.logBucketRefusal(subject)
				c.backOffBucketRefusal(grantRefusalOf(subject))
			}
			_, err := refusedBy(c, []string{info}, func() (struct{}, error) { return struct{}{}, row.err })
			if err != row.err {
				t.Fatalf("read error = %v, want %v", err, row.err)
			}
			if wait := c.bucketGrantWait(info); (wait == 0) != row.answered {
				t.Errorf("backoff after %s = %s, answered = %t", row.name, wait, row.answered)
			}
			if logAgain := c.logBucketRefusal(info); logAgain != row.answered {
				t.Errorf("would log the next refusal after %s = %t, answered = %t", row.name, logAgain, row.answered)
			}
			if wait := c.bucketGrantWait(update); wait != CopiedBucketNoGrantBackoff || c.logBucketRefusal(update) {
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
		"notifications.KV_extra":                                   false,
	} {
		if got := c.tracksBucketSubject(subject); got != want {
			t.Errorf("tracksBucketSubject(%q) = %t, want %t", subject, got, want)
		}
	}
}

func TestSimultaneousCopiedBucketProbesShareARefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := &Client{}
		subject := bucketOpenSubject(KnownSessionBucket)
		denial := grantRefusalOf(subject)
		firstSent, releaseFirst := make(chan struct{}), make(chan struct{})
		first, second := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := probeCopiedBucket(t.Context(), c, subject, func() (struct{}, error) {
				close(firstSent)
				<-releaseFirst
				c.backOffBucketRefusal(denial)
				return struct{}{}, denial
			})
			first <- err
		}()
		<-firstSent
		go func() {
			_, err := probeCopiedBucket(t.Context(), c, subject, func() (struct{}, error) {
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
