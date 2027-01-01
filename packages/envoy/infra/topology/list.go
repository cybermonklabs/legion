package topology

import (
	"encoding/json"
	"errors"
	"flag"
	"io"

	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type listing struct {
	FileStore int64         `json:"fileStore"`
	Stores    []listedStore `json:"stores"`
}

type listedStore struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Owner     string   `json:"owner"`
	MaxBytes  int64    `json:"maxBytes"`
	MaxMsgs   int64    `json:"maxMsgs"`
	MaxAge    string   `json:"maxAge"`
	Replicas  int      `json:"replicas"`
	Consumers []string `json:"consumers"`
	Subjects  []string `json:"subjects"`
}

func list(args []string, stdout, stderr io.Writer) int {
	const program = "envoy-infra topology list"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print the table as JSON")
	webhookIntake := flags.Bool("webhook-intake", false, "include the webhook repeat guard's bucket")
	usage := func(problem string) int {
		stderrf(stderr, "%s: %s\n", program, problem)
		stderrf(stderr, "%s", usageText)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			stderrf(stderr, "%s", usageText)
			return 0
		}
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if !*asJSON {
		return usage("--json is required: list prints JSON alone")
	}
	data, err := listingJSON(selectedStores(*webhookIntake))
	if err != nil {
		stderrf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if _, err := stdout.Write(data); err != nil {
		stderrf(stderr, "%s: write: %v\n", program, err)
		return 1
	}
	return 0
}

func listingJSON(rows []topology.Store) ([]byte, error) {
	out := listing{
		FileStore: reconcile.FileStore(rows),
		Stores:    make([]listedStore, 0, len(rows)),
	}
	for _, row := range rows {
		config := row.Config()
		kind := "stream"
		if row.Bucket != nil {
			kind = "bucket"
		}
		if row.Object != nil {
			kind = "object"
		}
		consumers := make([]string, 0, len(row.Consumers))
		for _, consumer := range row.Consumers {
			consumers = append(consumers, consumer.Config.Durable)
		}
		out.Stores = append(out.Stores, listedStore{
			Name: row.Name(), Kind: kind, Owner: row.Owner,
			MaxBytes: config.MaxBytes, MaxMsgs: config.MaxMsgs, MaxAge: config.MaxAge.String(),
			Replicas: config.Replicas, Consumers: consumers,
			Subjects: append(make([]string, 0, len(config.Subjects)), config.Subjects...),
		})
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
