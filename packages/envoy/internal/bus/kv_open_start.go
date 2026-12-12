// A start's open of a KV bucket it needs before it can serve (OpenKeyValueAtStart): the lookup of
// the bucket the provisioning step made, and the wait for its stream's leader, until the bucket
// answers reads and writes. No start creates a bucket or changes one.

package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// namedRequest is err, a JetStream request's answer, with request, the request that drew it, in
// front of it: `KV_envoy_webhook_redelivery STREAM.INFO: context deadline exceeded`. A caller
// wraps the whole of OpenKeyValueAtStart in one line of its own (`open envoy_webhook_redelivery
// KV bucket: ...`, internal/dispatch/redeliver/sweep.go), and that line names the bucket but not
// which of the bucket's requests went unanswered, which is the one thing a start that timed out
// is read for. The answer is wrapped with %w, so every errors.Is through the name still reads the
// server's own error. nil is returned as it is, so a call that answered is named nothing.
func namedRequest(request string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", request, err)
}

// OpenKeyValueAtStart opens the existing KV bucket named bucket on conn, through js, as a start
// does, and creates and raises nothing: the provisioning step makes every bucket at its row's
// copies and settings (internal/topology's Apply), and no serving grant allows a create or an
// update. A bucket the server does not hold is ErrBucketMissing, named for its stream
// (`KV_envoy_sessions STREAM.INFO: bucket is missing; ...`), which a caller reports and does not
// repair: the listener's start waits for a missing copied bucket (cmd/listener's openExisting), and
// every other caller fails its open naming the bucket.
//
// The bucket's stream is read once the bucket is found, and a stream with no leader that takes
// writes, as one the provisioning step raised or created a moment ago, is waited for until it has
// one (awaitStreamLeader), since a write to a stream with no leader draws no answer.
//
// Every wait of this call is on the cluster, and ends on what the cluster says: the fact it waits
// for, or the server's own error, which is returned at once. Nothing else ends it but ctx, the
// caller's context, or the start's hang guard (startHangGuard), which ctx is bounded by here: a
// cluster electing a leader takes as long as the machine makes it take, and no shorter clock may
// decide that a start failed. The error at the end of ctx or of the guard names the step that was
// waiting and what it last read, with ctx's cause wrapped (context.DeadlineExceeded,
// context.Canceled or the guard's errHangGuard). The guard is startHangGuard unless the client
// that owns conn set another (WithStartHangGuard).
//
// A lookup or a read the server leaves unanswered is sent again rather than waited out for longer
// (readAgain): nats.go sends each request once, and a member answers neither while its metadata
// group is younger than lostQuorumInterval nor while it has not yet seen its metadata leader go,
// and a member that is not an existing bucket's stream leader leaves its lookup unanswered while
// that stream's leader is gone. Each send waits the JetStream context's MaxWait, a bound of one
// send and not of one step, so where the server answers nothing at all the call costs its hang
// guard and ends naming the step that drew no answer.
//
// A request the server refuses under the connection's grant is not sent again, since it would be
// refused again: the server answers such a request with nothing and reports the refusal on the
// connection instead, where the client that owns conn records it (recordPublishDenial), and the
// send reads that record rather than take the silence for a member still working (refusedBy). A
// step whose request is refused therefore costs one send and ends with an error naming
// ErrPublishDenied and the subject. That reading needs the client conn belongs to: a connection
// opened outside a Client records nothing, so a request of its own the server refuses is sent
// again until ctx ends or the guard passes. Every request goes through js with its errors named
// (namedJetStream), so one nats.go refuses while it reconnects the connection names the
// reconnect: `KV_envoy_interests STREAM.INFO: bus: NATS is reconnecting`.
//
// The handle open this function ends with is sent again too when the server leaves it unanswered
// (wrapKeyValue, startSendsAgain). It is how a program opens a bucket it needs before it can
// serve: the listener's start, where losing that answer ends the program for the buckets it must
// hold before it serves, while the legion agent registry's open logs one ERROR, leaves the registry
// unavailable and is retried in the background (openLegionAgentRegistry), and Dispatch's webhook
// redelivery sweep (redeliver.OpenState), which logs the failure and tries again on its next pass.
// A caller that waits on a budget of its own, such as a request or a watcher's repair, opens a
// bucket through OpenKeyValue or WrapKeyValue instead, which send it once.
//
// ctx is the context the caller runs under, so a stop that ends it ends a start that waits. Its
// lines, the WARNs of its waits and of a request it sends again, go where the client that owns
// conn writes, and where slog.Default() points at each line when no client owns it
// (loggerOwning), and its hang guard and the limits of its reads run on that client's clock, the
// real one when no client owns conn (WithClock, ownClock): it looks that client up once
// (clientOwning), and its requests read that client's record of the server's refusals
// (readsOwnRefusals).
func OpenKeyValueAtStart(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string) (KeyValue, error) {
	owner := clientOwning(conn)
	return openKeyValueAtStart(withWaitClock(ctx, owner.ownClock()), owner.log(), owner.ownStartGuard(), owner, conn, js, bucket)
}

// openKeyValueAtStart is OpenKeyValueAtStart with guard, its hang guard, and logger, where its
// lines go, named by the caller: a test of the guard shortens it. owner is the client that owns
// conn, nil for none (clientOwning). The guard and the limits of its reads run on the clock ctx
// carries (withWaitClock), the real one when it carries none.
func openKeyValueAtStart(ctx context.Context, logger *slog.Logger, guard time.Duration, owner *Client, conn *nats.Conn, js nats.JetStreamContext, bucket string) (KeyValue, error) {
	ctx, cancel := hangGuard(ctx, guard)
	defer cancel()
	// One run of reads for every read of this open, so a delay one step measured holds for the
	// next (withReadLimit).
	ctx = withReadLimit(ctx)
	stream := "KV_" + bucket
	lookup := stream + " STREAM.INFO"
	js = owner.readsOwnRefusals(conn, namedJetStream(conn, js))
	kv, err := readAgain(ctx, logger, lookup, readLimitOf(ctx), func() (nats.KeyValue, error) { return js.KeyValue(bucket) })
	if errors.Is(err, nats.ErrBucketNotFound) {
		return KeyValue{}, namedRequest(lookup, ErrBucketMissing)
	}
	if err != nil {
		return KeyValue{}, namedRequest(lookup, err)
	}
	// nats.go's lookup answers a handle, not the stream's info, so the stream is read for its
	// leader, sent again while the server leaves the read unanswered as the lookup is.
	info, err := readAgain(ctx, logger, lookup, readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	if err != nil {
		return KeyValue{}, fmt.Errorf("read %s: %w", stream, namedRequest(lookup, err))
	}
	if leaderless(info) {
		// The provisioning step raised or created the bucket's stream just before this start read
		// it, and the stream's new group has no leader that takes writes yet: a write sent now
		// draws no answer. The start waits for that leader, and not for every copy current, so a
		// bucket with a member offline still opens.
		if err := awaitStreamLeader(ctx, logger, js, afterOpen, stream); err != nil {
			return KeyValue{}, err
		}
	}
	return wrapKeyValue(ctx, conn, kv, startSendsAgain)
}

// BucketMissing reports whether err is an answer that the bucket's stream is not there, however
// the legacy or the jetstream package names it: the answer to the lookup of a bucket nobody has
// made yet (the copied buckets' reads).
func BucketMissing(err error) bool {
	return errors.Is(err, nats.ErrBucketNotFound) || errors.Is(err, jetstream.ErrBucketNotFound) || streamNotFound(err)
}

// streamNotFound reports whether err is a read's answer that the stream is not there, from
// nats.go's legacy JetStream (nats.ErrStreamNotFound) or its jetstream package
// (jetstream.ErrStreamNotFound).
func streamNotFound(err error) bool {
	return errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, jetstream.ErrStreamNotFound)
}
