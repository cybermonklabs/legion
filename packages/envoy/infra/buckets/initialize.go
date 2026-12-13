package buckets

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/bus"
)

const initializeUsage = `usage: envoy-infra buckets initialize --nats URL [--replicas N]
       envoy-buckets-init --nats URL [--replicas N]

Create every missing copied bucket, leaving existing buckets unchanged.
  --nats URL      the hub, as its listener's NATS user (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED)
  --replicas N    copies for new buckets, 1 to 5 (default ENVOY_NATS_REPLICAS, else 1)
`

func initializeCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("envoy-infra buckets initialize", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var natsURL string
	replicaText := os.Getenv(bus.ReplicasEnvVar)
	flags.StringVar(&natsURL, "nats", "", "the NATS hub")
	flags.StringVar(&replicaText, "replicas", replicaText, "copies for new buckets")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, initializeUsage)
			return 0
		}
		fmt.Fprintln(stderr, "envoy-infra buckets initialize: invalid flags (values not echoed: a seed may have been pasted there)")
		fmt.Fprint(stderr, initializeUsage)
		return 2
	}
	if flags.NArg() != 0 || natsURL == "" || bus.HoldsSeed(natsURL) || bus.HoldsSeed(replicaText) {
		fmt.Fprintln(stderr, "envoy-infra buckets initialize: --nats is required; only --nats and --replicas are accepted, and neither may hold a seed")
		fmt.Fprint(stderr, initializeUsage)
		return 2
	}
	replicas, err := bus.ParseNATSReplicas(replicaText)
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra buckets initialize: --replicas: %v\n", err)
		return 2
	}
	// The listener's grant receives _INBOX.> replies, not the operator's InboxPrefix.
	nc := connect(stderr, natsURL, bus.WithName("envoy-buckets-init"), bus.WithEnvironment(operatorEnvironment))
	if nc == nil {
		return 1
	}
	defer nc.Close()
	js := nc.JS()
	missing, err := missingBuckets(js, bus.CopiedBuckets())
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra buckets initialize: %v\n", err)
		return 1
	}
	// A missing bucket can gain no acknowledged write until its create, so no writer proof is needed.
	for _, bucket := range missing {
		if _, err := bus.CreateMissingCopiedBucket(ctx, nc.Conn, js, bucket, replicas); errors.Is(err, bus.ErrBucketExists) {
			fmt.Fprintf(stdout, "%s exists; left as it is\n", bucket)
		} else if err != nil {
			fmt.Fprintf(stderr, "envoy-infra buckets initialize: create %s: %v\n", bucket, err)
			return 1
		} else {
			fmt.Fprintf(stdout, "created %s (%d copies)\n", bucket, replicas)
		}
	}
	fmt.Fprintln(stdout, "every copied bucket exists")
	return 0
}
