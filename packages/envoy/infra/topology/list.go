package topology

import (
	"encoding/json"
	"errors"
	"flag"
	"io"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type listing struct {
	Version   string          `json:"version"`
	FileStore int64           `json:"fileStore"`
	Stores    []listedStore   `json:"stores"`
	Retired   []listedRetired `json:"retired"`
}

type listedRetired struct {
	Name      string   `json:"name"`
	MaxBytes  int64    `json:"maxBytes"`
	Replicas  int      `json:"replicas"`
	Consumers []string `json:"consumers"`
}

type listedStore struct {
	Name              string   `json:"name"`
	Kind              string   `json:"kind"`
	Owner             string   `json:"owner"`
	MaxBytes          int64    `json:"maxBytes"`
	MaxMsgs           int64    `json:"maxMsgs"`
	MaxAge            string   `json:"maxAge"`
	Replicas          int      `json:"replicas"`
	Consumers         []string `json:"consumers"`
	Subjects          []string `json:"subjects"`
	MaxMsgsPerSubject int64    `json:"maxMsgsPerSubject"`
}

func list(args []string, stdout, stderr io.Writer) int {
	const program = "envoy-infra topology list"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print the table as JSON")
	set := flags.String("set", todaySet, "the set of servers whose rows to print: today, native or one")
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
	if !isSet(*set) {
		return usage(setRefusal)
	}
	if *webhookIntake && *set == nativeSet {
		return usage(wrongSet(*set, "KV_"+topology.WebhookHandledBucket))
	}
	data, err := setListing(*set, *webhookIntake)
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

func setListing(set string, webhookIntake bool) ([]byte, error) {
	rows, _, err := divideRows(set, topology.Declared())
	if err != nil {
		return nil, err
	}
	retired, err := retiredOn(set)
	if err != nil {
		return nil, err
	}
	return listingJSON(selectedStores(rows, webhookIntake), retired)
}

func listingJSON(rows []topology.Store, retired []topology.RetiredStream) ([]byte, error) {
	out := listing{
		Version:   topology.Version,
		FileStore: reconcile.FileStore(rows, retired),
		Stores:    make([]listedStore, 0, len(rows)),
		Retired:   make([]listedRetired, 0, len(retired)),
	}
	for _, stream := range retired {
		out.Retired = append(out.Retired, listedRetired{Name: stream.Name, MaxBytes: stream.MaxBytes, Replicas: stream.Replicas, Consumers: stream.Consumers})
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
		perSubject := config.MaxMsgsPerSubject
		if perSubject == 0 {
			perSubject = -1
		}
		out.Stores = append(out.Stores, listedStore{
			Name: row.Name(), Kind: kind, Owner: row.Owner,
			MaxBytes: config.MaxBytes, MaxMsgs: config.MaxMsgs, MaxAge: config.MaxAge.String(),
			Replicas: config.Replicas, Consumers: consumers,
			Subjects: append(make([]string, 0, len(config.Subjects)), config.Subjects...), MaxMsgsPerSubject: perSubject,
		})
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
