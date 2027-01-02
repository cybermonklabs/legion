package bus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const CopiedBucketNoGrantBackoff = 10 * time.Minute

func WithCopiedBucketNoGrantBackoff(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.copiedBucketNoGrantBackoff = d })
}

func (c *Client) copiedBucketBackoff() time.Duration {
	if c.copiedBucketNoGrantBackoff > 0 {
		return c.copiedBucketNoGrantBackoff
	}
	return CopiedBucketNoGrantBackoff
}

func CopiedBucketNoGrantBackoffOf(conn *nats.Conn) time.Duration {
	if owner := clientOwning(conn); owner != nil {
		return owner.copiedBucketBackoff()
	}
	return CopiedBucketNoGrantBackoff
}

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

func (c *Client) tracksBucket(bucket string) bool {
	return tracksBucketIn(c.buckets(), bucket)
}

func tracksBucketIn(kept []string, bucket string) bool {
	return slices.Contains(CopiedBuckets(), bucket) || slices.Contains(kept, bucket)
}

func (c *Client) bucketSubjectKey(subject string) (bucketRequestKey, bool) {
	return bucketSubjectKeyIn(c.buckets(), subject)
}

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

func presenceCall(subject string) bool {
	return strings.HasPrefix(subject, "$KV."+native.PresenceBucket+".") ||
		strings.HasPrefix(subject, "$JS.API.") && strings.HasSuffix(subject, ".KV_"+native.PresenceBucket)
}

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

func (c *Client) setBucketBackoff(key bucketRequestKey, until time.Time) {
	if c.bucketRefusedUntil == nil {
		c.bucketRefusedUntil = make(map[bucketRequestKey]time.Time)
	}
	c.bucketRefusedUntil[key] = until
}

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

func (c *Client) bucketRefusalDeadline(key bucketRequestKey) time.Time {
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	return c.bucketRefusedUntil[key]
}

func (c *Client) bucketGrantWait(key bucketRequestKey) time.Duration {
	now := c.now()
	return max(0, c.bucketRefusalDeadline(key).Sub(now))
}

func CopiedBucketGrantWait(conn *nats.Conn, bucket string) time.Duration {
	if owner := clientOwning(conn); owner != nil {
		return owner.bucketGrantWait(bucketRequestKey{bucket, bucketStreamInfo})
	}
	return 0
}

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
