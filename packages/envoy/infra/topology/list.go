package topology

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// listing is what list prints, in the shape the hub's storage sizing reads: the table's version,
// the digest of the inputs its rows are declared for, the file store each hub member needs for
// them (reconcile.FileStore), in bytes, and every row.
type listing struct {
	Version      string        `json:"version"`
	InputsDigest string        `json:"inputsDigest"`
	FileStore    int64         `json:"fileStore"`
	Stores       []listedStore `json:"stores"`
}

// listedStore is one row as list prints it: its stream's name (topology.Store.Name); its kind,
// stream or bucket; its owner; its rendered byte limit, message limit, age and copies
// (topology.Store.Config), a limit of -1 or 0 being none and an age of 0s none; and its declared
// durables.
type listedStore struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Owner     string   `json:"owner"`
	MaxBytes  int64    `json:"maxBytes"`
	MaxMsgs   int64    `json:"maxMsgs"`
	MaxAge    string   `json:"maxAge"`
	Replicas  int      `json:"replicas"`
	Consumers []string `json:"consumers"`
}

// list runs `envoy-infra topology list` with args, the words after "list": it prints the
// declared rows as JSON (listing) and connects to nothing.
func list(args []string, stdout, stderr io.Writer) int {
	const program = "envoy-infra topology list"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print the table as JSON")
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		return usage("a flag it does not take")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if !*asJSON {
		return usage("--json is required: list prints JSON alone")
	}
	rows := topology.Declared()
	out := listing{
		Version:      topology.Version,
		InputsDigest: topology.InputsDigest(),
		FileStore:    reconcile.FileStore(rows),
		Stores:       make([]listedStore, 0, len(rows)),
	}
	for _, row := range rows {
		config := row.Config()
		kind := "stream"
		if row.Bucket != nil {
			kind = "bucket"
		}
		consumers := make([]string, 0, len(row.Consumers))
		for _, consumer := range row.Consumers {
			consumers = append(consumers, consumer.Config.Durable)
		}
		out.Stores = append(out.Stores, listedStore{
			Name: row.Name(), Kind: kind, Owner: row.Owner,
			MaxBytes: config.MaxBytes, MaxMsgs: config.MaxMsgs, MaxAge: config.MaxAge.String(),
			Replicas: config.Replicas, Consumers: consumers,
		})
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if _, err := stdout.Write(append(data, '\n')); err != nil {
		fmt.Fprintf(stderr, "%s: write: %v\n", program, err)
		return 1
	}
	return 0
}
