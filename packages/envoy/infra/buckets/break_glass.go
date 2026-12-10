package buckets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// breakGlassCreate is `create --break-glass`: on a hub that runs no hold (the VM hub, one machine
// with no auth service or broker, and the clustered hub until the auth service's cutover), it
// connects as the user the environment names (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED, a listener's
// NATS user on a hub), or as the user the --nats URL's user info names, and takes its replies on
// nats.go's default _INBOX. prefix, which a listener's grant may receive on. A run that would
// present a service's credential, by its environment or by its URL's user info, it refuses before
// it connects.
//
// It reads each of the buckets' streams (STREAM.INFO KV_<bucket>). With every one there it changes
// nothing and exits 0, so every `up` of the single-node compose file after its first passes while
// the listener serves. A read that answers anything but "not found" refuses the run, and no bucket
// is created. Otherwise it creates each missing one, with its copied-bucket configuration at
// replicas copies, after one line on standard error naming the operator, the hub, the bucket, the
// connected NATS user and that the run is break-glass, and leaves each one there as it is.
//
// It takes no writer proof and stops no listener. A missing bucket only gains a create: the writes
// its deleted stream acknowledged were lost when it was deleted, and every listener has answered
// its writes 503 since, so a create while listeners run loses nothing more.
//
// It only creates: each create is bus.CreateMissingBucket's, at the bucket's row of the table
// (bucketConfig), the configuration `create` makes it with and `envoy-infra streams update` holds
// it to, with bus.CreateCopiedBucket's resend of an unanswered request and its wait for the member
// answering to apply the create, and answers bus.ErrBucketExists, opening, raising and updating
// nothing, for a bucket another client made after the read: found by its own lookup, or in the
// answer to its create. The run then stops there, refused, and creates no bucket after it.
func breakGlassCreate(ctx context.Context, stdout, stderr io.Writer, o options) int {
	// A service's credential refuses the run before it connects: a platform token in the
	// environment (the service variables bus.WithEnvironment presents one from), or a --nats URL
	// whose user info names a service's user with a password, which nats.go sends in its CONNECT in
	// place of the environment's credential (bus.ServiceCredentialSources). Under a hold the auth
	// service answers the operator's token with the held grant, which holds the copied buckets'
	// create, so a run with it would make a bucket outside the hold's journal and postcheck.
	// Without one a run connects by a static user's seed, or by the URL's user info when that names
	// no service's user. A held hub has no static user but the auth service's own (hold set's render
	// check refuses any other, and CheckReload stops the hold at the proof or report that reads a
	// later reload), so the hub refuses a seed's connect itself; and a URL user it lists no static
	// user for goes to the auth service, which admits no user that is not a service's
	// (natscallout.Decide refuses it as no credential), so the hub refuses that connect too.
	natsURL := o.NATS[0]
	variables, positions := bus.ServiceCredentialSources(operatorEnvironment, o.NATS)
	var presents []string
	if len(variables) > 0 {
		presents = append(presents, "the environment sets "+strings.Join(variables, " and "))
	}
	if len(positions) > 0 {
		presents = append(presents, "the user info of --nats "+bus.NATSURLWithoutUserinfo(natsURL)+" names a service user")
	}
	if len(presents) > 0 {
		fmt.Fprintf(stderr, "envoy-infra buckets create --break-glass: refused: %s, through which the run would present a platform token: a break-glass create is for a hub that runs no hold and connects by a static user's seed (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED) or by a --nats user that is no service's, and under a hold the auth service answers the operator's token with the held grant, which holds the copied buckets' create, so the run would make a bucket outside the hold's journal and postcheck; remove it, or create the bucket inside a buckets-create hold (envoy-infra buckets create --reason R)\n", strings.Join(presents, ", and "))
		return 1
	}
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
	user := breakGlassUser(natsURL, nc)
	for _, bucket := range o.buckets {
		if exists[bucket] {
			fmt.Fprintf(stdout, "%s exists; left as it is\n", bucket)
			continue
		}
		fmt.Fprintf(stderr, "envoy-infra buckets: break-glass: operator %s creates %s on %s, %s and with no writer proof\n", o.operator, bucket, hub, user)
		config, err := bucketConfig(bucket, o.replicas)
		if err != nil {
			fmt.Fprintf(stderr, "envoy-infra buckets: create %s: %v\n", bucket, err)
			return 1
		}
		if _, err := bus.CreateMissingBucket(ctx, nc.Conn, js, *config); errors.Is(err, bus.ErrBucketExists) {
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

// breakGlassUser describes the NATS credential the break-glass run connected with, in nats.go's
// precedence order (URL userinfo over environment nkey seed, else no credential), never returning
// a password, auth token or seed.
func breakGlassUser(natsURL string, nc *bus.Client) string {
	server := strings.TrimSpace(natsURL)
	if !strings.Contains(server, "://") {
		server = "nats://" + server
	}
	if parsed, err := url.Parse(server); err == nil && parsed.User != nil {
		if _, hasPassword := parsed.User.Password(); hasPassword {
			if name := parsed.User.Username(); name != "" {
				return fmt.Sprintf("as URL user %q", name)
			}
			return "as the --nats URL's auth token"
		}
		return "as the --nats URL's auth token"
	}
	if nc != nil && nc.Conn != nil && nc.Conn.Opts.Nkey != "" {
		return "as the environment's NATS nkey user " + nc.Conn.Opts.Nkey
	}
	return "with no NATS credential"
}
