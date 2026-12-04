package bus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// CopiedBucketNoGrantBackoff is the default wait after a scheduled bucket read is refused.
const CopiedBucketNoGrantBackoff = 10 * time.Minute

// copiedBucketNoGrantBackoffBuild is set via -ldflags -X only in the listener test build
// that waits for a grant to arrive without a reconnect.
var copiedBucketNoGrantBackoffBuild string

var copiedBucketNoGrantBackoff = parseCopiedBucketNoGrantBackoff()

func parseCopiedBucketNoGrantBackoff() time.Duration {
	if copiedBucketNoGrantBackoffBuild == "" {
		return CopiedBucketNoGrantBackoff
	}
	d, err := time.ParseDuration(copiedBucketNoGrantBackoffBuild)
	if err != nil || d <= 0 {
		panic(fmt.Sprintf("bus.copiedBucketNoGrantBackoffBuild is %q, which is no positive duration", copiedBucketNoGrantBackoffBuild))
	}
	return d
}

// EffectiveCopiedBucketNoGrantBackoff returns the wait used by scheduled bucket reads after
// a grant refusal, including the override in the listener test build.
func EffectiveCopiedBucketNoGrantBackoff() time.Duration { return copiedBucketNoGrantBackoff }

// ErrCopiedBucketGrantBackoff means a previous refusal is still in backoff; no request was sent.
var ErrCopiedBucketGrantBackoff = fmt.Errorf("%w: copied bucket grant backoff", ErrPublishDenied)

func bucketOpenSubject(bucket string) string { return "$JS.API.STREAM.INFO.KV_" + bucket }

func (c *Client) tracksBucketSubject(subject string) bool {
	var bucket string
	switch {
	case strings.HasPrefix(subject, "$KV."):
		var hasKey bool
		bucket, _, hasKey = strings.Cut(subject[len("$KV."):], ".")
		if !hasKey {
			return false
		}
	case strings.HasPrefix(subject, "$JS.API."):
		_, rest, _ := strings.Cut(subject[len("$JS.API."):], ".")
		for token := range strings.SplitSeq(rest, ".") {
			if name, ok := strings.CutPrefix(token, "KV_"); ok {
				bucket = name
				break
			}
		}
	default:
		return false
	}
	return bucket != "" && (slices.Contains(CopiedBuckets(), bucket) || slices.Contains(c.keptBuckets, bucket))
}

// logBucketRefusal reports whether this is the first async warning for the subject in its episode.
func (c *Client) logBucketRefusal(subject string) bool {
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	if _, logged := c.bucketRefusalLogged[subject]; logged {
		return false
	}
	if c.bucketRefusalLogged == nil {
		c.bucketRefusalLogged = make(map[string]struct{})
	}
	c.bucketRefusalLogged[subject] = struct{}{}
	return true
}

func (c *Client) backOffBucketRefusal(denial error) {
	subject, ok := RefusedPublishSubject(denial)
	if !ok || !c.tracksBucketSubject(subject) {
		return
	}
	until := c.now().Add(copiedBucketNoGrantBackoff)
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	if c.bucketRefusedUntil == nil {
		c.bucketRefusedUntil = make(map[string]time.Time)
	}
	c.bucketRefusedUntil[subject] = until
}

func (c *Client) clearBucketRefusals(subjects []string) {
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	for _, subject := range subjects {
		delete(c.bucketRefusalLogged, subject)
		delete(c.bucketRefusedUntil, subject)
	}
}

func (c *Client) hasBucketRefusal(subject string) bool {
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	_, refused := c.bucketRefusedUntil[subject]
	return refused
}

func (c *Client) bucketGrantWait(subject string) time.Duration {
	now := c.now()
	c.bucketGrantMu.Lock()
	defer c.bucketGrantMu.Unlock()
	return max(0, c.bucketRefusedUntil[subject].Sub(now))
}

// CopiedBucketGrantWait returns the remaining backoff for a bucket's STREAM.INFO subject on conn.
// It returns zero if the backoff has expired or no bus Client owns conn.
func CopiedBucketGrantWait(conn *nats.Conn, bucket string) time.Duration {
	if owner := clientOwning(conn); owner != nil {
		return owner.bucketGrantWait(bucketOpenSubject(bucket))
	}
	return 0
}

// ProbeCopiedBucket runs a scheduled bucket read using the client that owns js. If two callers
// reach the end of a backoff together, the second waits to see whether the first was refused before
// sending. A raw JetStream context has no shared backoff. Explicit probes can call read directly.
func ProbeCopiedBucket[T any](ctx context.Context, js nats.JetStreamContext, bucket string, read func() (T, error)) (T, error) {
	if wrapped, ok := js.(refusalReads); ok && wrapped.owner != nil {
		return probeCopiedBucket(ctx, wrapped.owner, bucketOpenSubject(bucket), read)
	}
	return read()
}

func probeCopiedBucket[T any](ctx context.Context, c *Client, subject string, read func() (T, error)) (T, error) {
	var zero T
	var done chan struct{}
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		now := c.now()
		c.bucketGrantMu.Lock()
		if now.Before(c.bucketRefusedUntil[subject]) {
			c.bucketGrantMu.Unlock()
			return zero, ErrCopiedBucketGrantBackoff
		}
		if pending := c.bucketProbes[subject]; pending != nil {
			c.bucketGrantMu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return zero, ctx.Err()
			}
		}
		if c.bucketProbes == nil {
			c.bucketProbes = make(map[string]chan struct{})
		}
		done = make(chan struct{})
		c.bucketProbes[subject] = done
		c.bucketGrantMu.Unlock()
		break
	}
	defer func() {
		c.bucketGrantMu.Lock()
		delete(c.bucketProbes, subject)
		close(done)
		c.bucketGrantMu.Unlock()
	}()
	return read()
}
