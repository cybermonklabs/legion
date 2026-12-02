package buckets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// breakGlassCreate is `create --break-glass`: on a hub that runs no hold (the VM hub, one machine
// with no auth service or broker, and the clustered hub until the auth service's cutover), it
// connects as the user the environment names (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED, a listener's
// NATS user on a hub) and takes its replies on nats.go's default _INBOX. prefix, which a
// listener's grant may receive on. An environment that names a platform token it refuses before
// it connects.
//
// It reads each of the buckets' streams (STREAM.INFO KV_<bucket>). With every one there it changes
// nothing and exits 0, so every `up` of the single-node compose file after its first passes while
// the listener serves. A read that answers anything but "not found" refuses the run, and no bucket
// is created. Otherwise it creates each missing one, with its copied-bucket configuration at
// replicas copies, after one line on standard error naming the operator, the hub, the bucket and
// that the run is break-glass, and leaves each one there as it is.
//
// It takes no writer proof and stops no listener. A missing bucket only gains a create: the writes
// its deleted stream acknowledged were lost when it was deleted, and every listener has answered
// its writes 503 since, so a create while listeners run loses nothing more.
//
// It only creates: each create is bus.CreateMissingCopiedBucket's, which sends the normal path's
// create (bus.CreateCopiedBucket) with its resend of an unanswered request and its wait for the
// member answering to apply the create, and answers bus.ErrBucketExists, opening, raising and
// updating nothing, for a bucket another client made after the read: found by its own lookup, or
// in the answer to its create. The run then stops there, refused, and creates no bucket after it.
func breakGlassCreate(ctx context.Context, stdout, stderr io.Writer, o options) int {
	// A platform token in the environment (bus.ServiceTokenFileEnvVar or
	// bus.ServiceGoogleAudienceEnvVar, the two bus.WithEnvironment presents one from) refuses the
	// run before it connects: under a hold the auth service answers the operator's token with the
	// held grant, which holds the copied buckets' create, so a run with it would make a bucket
	// outside the hold's journal and postcheck. Without a token a run connects by a static user's
	// seed, and a held hub has no static user but the auth service's own (hold set's render check
	// refuses any other, and CheckReload stops the hold at the proof or report that reads a later
	// reload), so the hub refuses that connect itself.
	var tokens []string
	for _, name := range []string{bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar} {
		if _, set := operatorEnvironment(name); set {
			tokens = append(tokens, name)
		}
	}
	if len(tokens) > 0 {
		fmt.Fprintf(stderr, "envoy-infra buckets create --break-glass: refused: the environment sets %s, through which the run would present a platform token: a break-glass create is for a hub that runs no hold and connects by a static user's seed (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED), and under a hold the auth service answers the operator's token with the held grant, which holds the copied buckets' create, so the run would make a bucket outside the hold's journal and postcheck; unset it, or create the bucket inside a buckets-create hold (envoy-infra buckets create --reason R)\n", strings.Join(tokens, " and "))
		return 1
	}
	natsURL := o.NATS[0]
	nc, err := bus.Connect([]string{natsURL}, bus.WithName("envoy-infra-buckets-break-glass"), bus.WithEnvironment(operatorEnvironment))
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra buckets: connect to %s: %v\n", bus.NATSURLWithoutUserinfo(natsURL), err)
		return 1
	}
	defer nc.Close()
	js := nc.JS()
	var refusals, present []string
	exists := map[string]bool{}
	for _, bucket := range o.buckets {
		stream := "KV_" + bucket
		if _, err := js.StreamInfo(stream); err == nil {
			present = append(present, stream)
			exists[bucket] = true
		} else if !errors.Is(err, nats.ErrStreamNotFound) {
			refusals = append(refusals, fmt.Sprintf("STREAM.INFO %s did not answer that it is missing: %v", stream, err))
		}
	}
	if len(refusals) == 0 && len(present) == len(o.buckets) {
		fmt.Fprintf(stdout, "every bucket named exists (%s): nothing to create\n", strings.Join(o.buckets, ", "))
		return 0
	}
	if len(refusals) > 0 {
		fmt.Fprintln(stderr, "envoy-infra buckets create --break-glass: refused: it creates only buckets the server reports missing, and none at all while any --bucket's read is not whole")
		for _, refusal := range refusals {
			fmt.Fprintf(stderr, "  refused: %s\n", refusal)
		}
		return 1
	}
	hub := bus.NATSURLWithoutUserinfo(natsURL)
	for _, bucket := range o.buckets {
		if exists[bucket] {
			fmt.Fprintf(stdout, "%s exists; left as it is\n", bucket)
			continue
		}
		fmt.Fprintf(stderr, "envoy-infra buckets: break-glass: operator %s creates %s on %s, as the environment's NATS user and with no writer proof\n", o.operator, bucket, hub)
		if _, err := bus.CreateMissingCopiedBucket(ctx, nc.Conn, js, bucket, o.replicas); errors.Is(err, bus.ErrBucketExists) {
			fmt.Fprintf(stderr, "envoy-infra buckets create --break-glass: refused: KV_%s was made by another client after the read, and is left as it is: %v\n", bucket, err)
			return 1
		} else if err != nil {
			fmt.Fprintf(stderr, "envoy-infra buckets: create %s: %v\n", bucket, err)
			return 1
		}
		fmt.Fprintf(stdout, "created %s (%d copies)\n", bucket, o.replicas)
	}
	return 0
}
