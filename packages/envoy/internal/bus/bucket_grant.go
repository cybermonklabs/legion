package bus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// CopiedBucketNoGrantBackoff is the default wait after a scheduled bucket read or raise is refused.
const CopiedBucketNoGrantBackoff = 10 * time.Minute

// WithCopiedBucketNoGrantBackoff sets the wait after a scheduled bucket request is refused.
// A nonpositive duration keeps CopiedBucketNoGrantBackoff.
func WithCopiedBucketNoGrantBackoff(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.copiedBucketNoGrantBackoff = d })
}

func (c *Client) copiedBucketBackoff() time.Duration {
	if c.copiedBucketNoGrantBackoff > 0 {
		return c.copiedBucketNoGrantBackoff
	}
	return CopiedBucketNoGrantBackoff
}

// CopiedBucketNoGrantBackoffOf returns the wait after a refused scheduled bucket request on conn:
// the backoff of the bus Client that owns conn (WithCopiedBucketNoGrantBackoff), or
// CopiedBucketNoGrantBackoff when that Client set none or no Client owns conn.
func CopiedBucketNoGrantBackoffOf(conn *nats.Conn) time.Duration {
	if owner := clientOwning(conn); owner != nil {
		return owner.copiedBucketBackoff()
	}
	return CopiedBucketNoGrantBackoff
}

// ErrCopiedBucketGrantBackoff means a previous refusal is still in backoff; no request was sent.
var ErrCopiedBucketGrantBackoff = errors.New("bus: copied bucket grant backoff")

const (
	bucketStreamInfo   = "STREAM.INFO"
	bucketStreamUpdate = "STREAM.UPDATE"
)

func bucketOpenSubject(bucket string) string { return "$JS.API.STREAM.INFO.KV_" + bucket }

type bucketRequestKey struct{ bucket, kind string }

func (key bucketRequestKey) scheduled() bool {
	return key.kind == bucketStreamInfo || key.kind == bucketStreamUpdate
}

// tracksBucket reports whether bucket is a copied bucket (CopiedBuckets) or one the client keeps
// (WithKeptBuckets, KeepBucket). It reads the kept list under c.mu (buckets), so its caller holds
// neither c.mu nor bucketGrantMu.
func (c *Client) tracksBucket(bucket string) bool {
	return tracksBucketIn(c.buckets(), bucket)
}

// tracksBucketIn is tracksBucket against kept, a snapshot of the client's kept buckets (buckets).
func tracksBucketIn(kept []string, bucket string) bool {
	return slices.Contains(CopiedBuckets(), bucket) || slices.Contains(kept, bucket)
}

// bucketSubjectKey leaves keys and consumer names out of the refusal record. It reads the client's
// kept buckets under c.mu (buckets), so its caller holds neither c.mu nor bucketGrantMu.
func (c *Client) bucketSubjectKey(subject string) (bucketRequestKey, bool) {
	return bucketSubjectKeyIn(c.buckets(), subject)
}

// bucketSubjectKeyIn is bucketSubjectKey against kept, a snapshot of the client's kept buckets
// (buckets), for a caller that holds bucketGrantMu and so took the snapshot before it.
func bucketSubjectKeyIn(kept []string, subject string) (bucketRequestKey, bool) {
	if rest, ok := strings.CutPrefix(subject, "$KV."); ok {
		bucket, key, _ := strings.Cut(rest, ".")
		if key != "" && tracksBucketIn(kept, bucket) {
			return bucketRequestKey{bucket, "KV"}, true
		}
	} else if rest, ok := strings.CutPrefix(subject, "$JS.API."); ok {
		for offset := 0; ; {
			token, next, more := strings.Cut(rest[offset:], ".")
			if bucket, ok := strings.CutPrefix(token, "KV_"); ok {
				if offset > 0 && bucket != "" && tracksBucketIn(kept, bucket) {
					key := bucketRequestKey{bucket, rest[:offset-1]}
					if !key.scheduled() || !more {
						return key, true
					}
				}
				break
			}
			if !more {
				break
			}
			offset = len(rest) - len(next)
		}
	}
	return bucketRequestKey{}, false
}

// logBucketRefusal reports whether this is the first async warning for the bucket and kind.
// It sets hasBucketRefusalLog for every kind but a scheduled one, whose mark only the answer of
// its own STREAM.INFO or STREAM.UPDATE request clears (refusedByRecord), which reads no flag.
func (c *Client) logBucketRefusal(key bucketRequestKey) bool {
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	if _, logged := c.bucketRefusalLogged[key]; logged {
		return false
	}
	if c.bucketRefusalLogged == nil {
		c.bucketRefusalLogged = make(map[bucketRequestKey]struct{})
	}
	c.bucketRefusalLogged[key] = struct{}{}
	if !key.scheduled() {
		c.hasBucketRefusalLog.Store(true)
	}
	return true
}

// recordKeeperBucketRefusal reports whether the keeper started the episode. The request wrapper
// records the backoff before returning a refusal, so before is the deadline from before the send.
// The keeper also handles JetStream contexts without that wrapper.
func (c *Client) recordKeeperBucketRefusal(key bucketRequestKey, before time.Time) bool {
	now := c.now()
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	if !now.Before(c.bucketRefusedUntil[key]) {
		c.setBucketBackoff(key, now.Add(c.copiedBucketBackoff()))
	}
	if _, logged := c.bucketKeeperLogged[key]; logged || !before.IsZero() {
		return false
	}
	if c.bucketKeeperLogged == nil {
		c.bucketKeeperLogged = make(map[bucketRequestKey]struct{})
	}
	c.bucketKeeperLogged[key] = struct{}{}
	return true
}

// clearKeeperRefusals reports whether an answered request ends an episode the keeper logged.
// The request wrapper may already have cleared its backoff. Preserve any newer, active backoff
// recorded by another probe after the server answered the keeper.
func (c *Client) clearKeeperRefusals(answered [2]bucketRequestKey, denied bucketRequestKey) (ended bool) {
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	if len(c.bucketKeeperLogged) == 0 && len(c.bucketRefusedUntil) == 0 {
		return false
	}
	now := c.now()
	for _, key := range answered {
		if key.kind == "" || key == denied {
			continue
		}
		if !now.Before(c.bucketRefusedUntil[key]) {
			delete(c.bucketRefusedUntil, key)
		}
		if _, logged := c.bucketKeeperLogged[key]; logged {
			delete(c.bucketKeeperLogged, key)
			ended = true
		}
	}
	return ended
}

func (c *Client) backOffBucketRefusal(denial error) {
	subject, ok := RefusedPublishSubject(denial)
	if !ok {
		return
	}
	key, ok := c.bucketSubjectKey(subject)
	if !ok || !key.scheduled() {
		return
	}
	until := c.now().Add(c.copiedBucketBackoff())
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	c.setBucketBackoff(key, until)
}

// setBucketBackoff is called under bucketGrantMu.
func (c *Client) setBucketBackoff(key bucketRequestKey, until time.Time) {
	if c.bucketRefusedUntil == nil {
		c.bucketRefusedUntil = make(map[bucketRequestKey]time.Time)
	}
	c.bucketRefusedUntil[key] = until
}

// clearBucketRefusals drops the logged refusal and the backoff of the bucket and kind of each of
// subjects, requests the server answered. hasBucketRefusalLog stays set while a mark of a kind
// that is not scheduled remains, so marks of scheduled kinds alone leave it unset. It reads the
// client's kept buckets under c.mu before it takes bucketGrantMu, so it never holds the two at once.
func (c *Client) clearBucketRefusals(subjects []string) {
	kept := c.buckets()
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	for _, subject := range subjects {
		if key, ok := bucketSubjectKeyIn(kept, subject); ok {
			delete(c.bucketRefusalLogged, key)
			delete(c.bucketRefusedUntil, key)
		}
	}
	for key := range c.bucketRefusalLogged {
		if !key.scheduled() {
			return
		}
	}
	c.hasBucketRefusalLog.Store(false)
}

// bucketRefusalDeadline returns the episode's deadline even after the wait has ended.
func (c *Client) bucketRefusalDeadline(key bucketRequestKey) time.Time {
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	return c.bucketRefusedUntil[key]
}

func (c *Client) bucketGrantWait(key bucketRequestKey) time.Duration {
	now := c.now()
	return max(0, c.bucketRefusalDeadline(key).Sub(now))
}

// CopiedBucketGrantWait returns the remaining backoff for a bucket's STREAM.INFO subject on conn.
// It returns zero if the backoff has expired or no bus Client owns conn.
func CopiedBucketGrantWait(conn *nats.Conn, bucket string) time.Duration {
	if owner := clientOwning(conn); owner != nil {
		return owner.bucketGrantWait(bucketRequestKey{bucket, bucketStreamInfo})
	}
	return 0
}

// ProbeCopiedBucket runs a scheduled bucket read using the client that owns js. If two callers
// reach the end of a backoff together, the second waits to see whether the first was refused before
// sending. A raw JetStream context has no shared backoff.
func ProbeCopiedBucket[T any](ctx context.Context, js nats.JetStreamContext, bucket string, read func() (T, error)) (T, error) {
	if wrapped, ok := js.(refusalReads); ok && wrapped.owner != nil && wrapped.owner.tracksBucket(bucket) {
		return probeCopiedBucket(ctx, wrapped.owner, bucketRequestKey{bucket, bucketStreamInfo}, read)
	}
	return read()
}

func probeCopiedBucket[T any](ctx context.Context, c *Client, key bucketRequestKey, read func() (T, error)) (T, error) {
	var zero T
	var done chan struct{}
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		now := c.now()
		c.bucketGrantMu.Lock()
		if now.Before(c.bucketRefusedUntil[key]) {
			c.bucketGrantMu.Unlock()
			return zero, ErrCopiedBucketGrantBackoff
		}
		if pending := c.bucketProbes[key]; pending != nil {
			c.bucketGrantMu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return zero, ctx.Err()
			}
		}
		if c.bucketProbes == nil {
			c.bucketProbes = make(map[bucketRequestKey]chan struct{})
		}
		done = make(chan struct{})
		c.bucketProbes[key] = done
		c.bucketGrantMu.Unlock()
		break
	}
	defer func() {
		c.bucketGrantMu.Lock()
		delete(c.bucketProbes, key)
		close(done)
		c.bucketGrantMu.Unlock()
	}()
	return read()
}
