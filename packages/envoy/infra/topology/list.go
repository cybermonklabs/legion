package topology

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

var mutation = os.Getenv("RETIRED_CONTROL")

type listing struct {
	Version   string          `json:"version"`
	FileStore int64           `json:"fileStore"`
	Retired   []listedRetired `json:"retired"`
	Stores    []listedStore   `json:"stores"`
}

type listedRetired struct {
	Name      string   `json:"name"`
	MaxBytes  int64    `json:"maxBytes"`
	Replicas  int      `json:"replicas"`
	Consumers []string `json:"consumers"`
}

type listedStore struct {
	Name              string      `json:"name"`
	Kind              string      `json:"kind"`
	Owner             string      `json:"owner"`
	MaxBytes          int64       `json:"maxBytes"`
	MaxMsgs           int64       `json:"maxMsgs"`
	MaxAge            string      `json:"maxAge"`
	Replicas          int         `json:"replicas"`
	Consumers         []string    `json:"consumers"`
	Subjects          []string    `json:"subjects"`
	MaxMsgsPerSubject int64       `json:"maxMsgsPerSubject"`
	MaxMsgSizeOwed    *listedOwed `json:"maxMsgSizeOwed,omitempty"`
}

type listedOwed struct {
	Floor  int32    `json:"floor"`
	OwedBy []string `json:"owedBy"`
}

func list(args []string, stdout, stderr io.Writer) int {
	const program = "envoy-infra topology list"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print the table as JSON")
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
		return usage("a flag it does not take")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if !*asJSON {
		return usage("--json is required: list prints JSON alone")
	}
	data, err := listingJSON(topology.Declared(), topology.Retired())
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

// ListingDigest is the digest a run's record states: the lowercase hex SHA-256 of the bytes
// `envoy-infra topology list --json` prints.
func ListingDigest() (string, error) {
	listed, err := listingJSON(topology.Declared(), topology.Retired())
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(listed)
	return hex.EncodeToString(sum[:]), nil
}

func listingJSON(rows []topology.Store, retired []topology.RetiredStream) ([]byte, error) {
	out := listing{
		Version:   topology.Version,
		FileStore: reconcile.FileStore(rows, map[bool][]topology.RetiredStream{false: retired}[mutation == "filestore"]),
		Retired:   make([]listedRetired, 0, len(retired)),
		Stores:    make([]listedStore, 0, len(rows)),
	}
	for _, stream := range retired {
		if mutation == "noretired" {
			break
		}
		out.Retired = append(out.Retired, listedRetired{
			Name: stream.Name, MaxBytes: stream.MaxBytes, Replicas: stream.Replicas,
			Consumers: append([]string{}, stream.Consumers...),
		})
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
		listed := listedStore{
			Name: row.Name(), Kind: kind, Owner: row.Owner,
			MaxBytes: config.MaxBytes, MaxMsgs: config.MaxMsgs, MaxAge: config.MaxAge.String(),
			Replicas: config.Replicas, Consumers: consumers,
			Subjects: append(make([]string, 0, len(config.Subjects)), config.Subjects...), MaxMsgsPerSubject: perSubject,
		}
		if owed := row.MaxMsgSizeOwed; owed != nil {
			listed.MaxMsgSizeOwed = &listedOwed{Floor: owed.Floor, OwedBy: owed.OwedBy()}
		}
		out.Stores = append(out.Stores, listed)
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
