// Command role-notice-probe stores role dead letters that the production builder,
// internal/rolenotice, makes from controlled facts, for the notice-meaning capture of the role
// proof. It is a proof's tool alone: no image, release or installation carries it, it has no
// formatting of its own, and it serves nothing.
//
// It reads a JSON document of cases from the file -facts names, or from stdin. For each case it
// builds the role service's dead letter (rolenotice.ServiceDeadLetter) under the case's complete
// notice id, role-expired:<publication id>:<nonce>, and stores it on the sender's agent subject
// through the stored publish the listener sends its own dead letters through
// (bus.Client.PublishStoredAck, which bus.Client.PublishStoredAs answers through), with that id as
// its Nats-Msg-Id. It reads the stored message back from the stream at the sequence the publish
// acknowledged, and prints one JSON line for the case: its name and facts, the subject, the
// message id, the stream, the sequence, whether the stream already held a message under that id,
// and the stored envelope's bytes.
//
// A lost case may leave out kept_at, or set it to null, for a message whose storage time is
// unknown. Every other case needs kept_at, every case needs dropped_at, and a zero time is refused.
//
// It reads the NATS servers from envoy.natsUrls in ${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json,
// or from NATS_URLS, and connects as the nkey user NATS_NKEY_SEED_FILE (or NATS_NKEY_SEED) names,
// as natstail does. It touches no stream configuration: the stream is the deployment's.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/rolenotice"
)

func main() {
	os.Exit(probe(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func probe(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("role-notice-probe", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "usage: role-notice-probe [-facts <file>|-] [-timeout <duration>]")
		fmt.Fprintln(flags.Output(), "Stores the role dead letter of each case of the facts and prints one JSON line for each.")
		fmt.Fprintln(flags.Output(), "Reads the NATS servers from envoy.natsUrls in envoy.json or NATS_URLS, and connects as the")
		fmt.Fprintln(flags.Output(), "nkey user NATS_NKEY_SEED_FILE (or NATS_NKEY_SEED) names.")
		flags.PrintDefaults()
	}
	factsPath := flags.String("facts", "-", "the JSON file of the cases to store, or - for stdin")
	timeout := flags.Duration("timeout", time.Minute, "the longest the whole run may take")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *timeout <= 0 || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "role-notice-probe: a positive -timeout is required, and no argument beside the flags")
		return 2
	}
	in := stdin
	if *factsPath != "-" {
		file, err := os.Open(*factsPath)
		if err != nil {
			fmt.Fprintf(stderr, "role-notice-probe: %v\n", err)
			return 1
		}
		defer file.Close()
		in = file
	}
	cases, err := readFacts(in)
	if err != nil {
		fmt.Fprintf(stderr, "role-notice-probe: %v\n", err)
		return 1
	}
	cfg, err := config.Load(os.LookupEnv, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "role-notice-probe: load envoy config: %v\n", err)
		return 1
	}
	for _, warning := range cfg.Warnings {
		fmt.Fprintf(stderr, "role-notice-probe: %s\n", warning.Fix)
	}
	client, err := bus.Connect(cfg.Envoy.NatsURLs)
	if err != nil {
		fmt.Fprintf(stderr, "role-notice-probe: connect NATS: %v\n", err)
		return 1
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := store(ctx, client, cases, stdout); err != nil {
		fmt.Fprintf(stderr, "role-notice-probe: %v\n", err)
		return 1
	}
	return 0
}

type probeFacts struct {
	Cases []probeCase `json:"cases"`
}

type probeCase struct {
	Name       string             `json:"name"`
	Facts      string             `json:"facts,omitempty"`
	NoticeID   string             `json:"notice_id"`
	Role       string             `json:"role"`
	Reason     string             `json:"reason"`
	ReadState  *string            `json:"read_state,omitempty"`
	Holder     string             `json:"holder,omitempty"`
	Mode       string             `json:"mode,omitempty"`
	Unreadable bool               `json:"unreadable,omitempty"`
	Forwarded  bool               `json:"forwarded,omitempty"`
	Key        string             `json:"key"`
	KeptAt     *time.Time         `json:"kept_at"`
	DroppedAt  time.Time          `json:"dropped_at"`
	Copy       contracts.Envelope `json:"copy"`
}

func (c probeCase) notice() rolenotice.Notice {
	return rolenotice.Notice{
		Role:      c.Role,
		Copy:      c.Copy,
		Key:       c.Key,
		KeptAt:    c.KeptAt,
		DroppedAt: c.DroppedAt,
		Drop: rolenotice.Drop{
			Reason:     rolenotice.Reason(c.Reason),
			Forwarded:  c.Forwarded,
			Holder:     c.Holder,
			Mode:       c.Mode,
			Unreadable: c.Unreadable,
			ReadState:  c.ReadState,
		},
	}
}

func readFacts(in io.Reader) ([]probeCase, error) {
	decoder := json.NewDecoder(in)
	decoder.DisallowUnknownFields()
	var facts probeFacts
	if err := decoder.Decode(&facts); err != nil {
		return nil, fmt.Errorf("read the facts: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		if err == nil {
			return nil, errors.New("read the facts: the document holds more than one JSON value")
		}
		return nil, fmt.Errorf("read the facts: after the document: %w", err)
	}
	if len(facts.Cases) == 0 {
		return nil, errors.New("the facts hold no case")
	}
	named := make(map[string]bool, len(facts.Cases))
	for i, c := range facts.Cases {
		switch {
		case c.Name == "":
			return nil, fmt.Errorf("case %d has no name", i+1)
		case named[c.Name]:
			return nil, fmt.Errorf("case %s is named twice", c.Name)
		case c.NoticeID == "", c.Role == "", c.Reason == "", c.Key == "":
			return nil, fmt.Errorf("case %s needs notice_id, role, reason and key", c.Name)
		case c.Copy.EventID == "", c.Copy.SourceSession == "":
			return nil, fmt.Errorf("case %s needs the copy's event_id and source_session", c.Name)
		}
		if _, err := rolenotice.ServiceDeadLetter(c.notice(), c.NoticeID); err != nil {
			return nil, fmt.Errorf("case %s: %w", c.Name, err)
		}
		named[c.Name] = true
	}
	return facts.Cases, nil
}

type probeResult struct {
	Name      string `json:"name"`
	Facts     string `json:"facts,omitempty"`
	Subject   string `json:"subject"`
	NatsMsgID string `json:"nats_msg_id"`
	Stream    string `json:"stream"`
	Sequence  uint64 `json:"sequence"`
	Duplicate bool   `json:"duplicate"`
	Envelope  string `json:"envelope"`
}

func store(ctx context.Context, client *bus.Client, cases []probeCase, out io.Writer) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	for _, c := range cases {
		letter, err := rolenotice.ServiceDeadLetter(c.notice(), c.NoticeID)
		if err != nil {
			return fmt.Errorf("case %s: build the dead letter: %w", c.Name, err)
		}
		if err := letter.Validate(); err != nil {
			return fmt.Errorf("case %s: the dead letter is no valid envelope: %w", c.Name, err)
		}
		ack, err := client.PublishStoredAck(ctx, letter.Topic, letter, c.NoticeID)
		if err != nil {
			return fmt.Errorf("case %s: store the dead letter on %s: %w", c.Name, letter.Topic, err)
		}
		held, err := client.NextStoredMessage(ctx, letter.Topic, ack.Sequence)
		if err != nil {
			return fmt.Errorf("case %s: read back the dead letter at %d on %s: %w", c.Name, ack.Sequence, letter.Topic, err)
		}
		if held.Sequence != ack.Sequence || held.MsgID != c.NoticeID {
			return fmt.Errorf("case %s: the stream holds %d under %q on %s, not the acknowledged %d under %q",
				c.Name, held.Sequence, held.MsgID, letter.Topic, ack.Sequence, c.NoticeID)
		}
		if err := encoder.Encode(probeResult{
			Name: c.Name, Facts: c.Facts, Subject: letter.Topic, NatsMsgID: held.MsgID,
			Stream: bus.Stream, Sequence: ack.Sequence, Duplicate: ack.Duplicate, Envelope: string(held.Data),
		}); err != nil {
			return fmt.Errorf("case %s: write its line: %w", c.Name, err)
		}
	}
	return nil
}
