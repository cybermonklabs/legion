package topology

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// listedStore is one store of `list --json`. Stream is the stream's configuration as
// topology.Store.Config gives it, a bucket's as its KV stream, so a reader compares it with what
// nats-server returns for that stream; Bucket is a bucket's own configuration and absent for a
// stream.
type listedStore struct {
	Name      string               `json:"name"`
	Kind      string               `json:"kind"`
	Owner     string               `json:"owner"`
	Source    string               `json:"source"`
	Stream    nats.StreamConfig    `json:"stream"`
	Bucket    *nats.KeyValueConfig `json:"bucket,omitempty"`
	Consumers []listedConsumer     `json:"consumers"`
	Limit     *topology.ByteLimit  `json:"limit,omitempty"`
}

// listedConsumer is one declared consumer of a listed store.
type listedConsumer struct {
	Config nats.ConsumerConfig `json:"config"`
	Owner  string              `json:"owner"`
	Source string              `json:"source"`
}

// list runs `envoy-infra topology list` with args, the words after "list".
func list(args []string, stdout, stderr io.Writer) int {
	const program = "envoy-infra topology list"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print the table as one JSON array")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		fmt.Fprintf(stderr, "%s: a flag it does not take\n", program)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: it takes no words after its flags\n", program)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	stores := topology.Declared()
	if !*asJSON {
		for _, store := range stores {
			kind := "stream"
			if store.Bucket != nil {
				kind = "bucket"
			}
			fmt.Fprintf(stdout, "%s %s owner %s\n", kind, store.Name(), store.Owner)
		}
		return 0
	}
	listed := make([]listedStore, 0, len(stores))
	for _, store := range stores {
		item := listedStore{Name: store.Name(), Kind: "stream", Owner: store.Owner, Source: store.Source,
			Stream: store.Config(), Bucket: store.Bucket, Consumers: []listedConsumer{}, Limit: store.Limit}
		if store.Bucket != nil {
			item.Kind = "bucket"
		}
		for _, consumer := range store.Consumers {
			item.Consumers = append(item.Consumers, listedConsumer{Config: consumer.Config, Owner: consumer.Owner, Source: consumer.Source})
		}
		listed = append(listed, item)
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(listed); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	return 0
}
