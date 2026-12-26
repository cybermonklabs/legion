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

// probe runs the command with args, reading facts from stdin when -facts is "-", and returns its
// exit code: 0 once every case is stored and printed, 1 for a run that failed, 2 for a usage error.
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

// probeFacts is the document the probe reads: the cases it stores, in order.
type probeFacts struct {
	Cases []probeCase `json:"cases"`
}

// probeCase is one case's controlled facts: the message Envoy dropped (Copy, whose source_session
// names the sender whose agent subject the letter goes to), the role it was published to, the key
// its sender gave it, when it was kept and dropped, why (reason, with the optional holder, mode,
// unreadable and forwarded of rolenotice.Drop), what its writer knows of whether a session read it
// (read_state: absent or null for none, any string, the empty one included, for a present value),
// and the complete notice id the letter goes under. Facts names where the facts came from, such as
// recovered-unsettled or rebuilt-orphan for a message recovery carried, and is printed back
// untouched.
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
	KeptAt     time.Time          `json:"kept_at"`
	DroppedAt  time.Time          `json:"dropped_at"`
	Copy       contracts.Envelope `json:"copy"`
}

// notice is what the production builder takes for c.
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

// readFacts is the cases of the document in: one JSON object, with no key the probe does not read,
// holding at least one case, each named once and holding every fact a letter needs. A document that
// does not hold all of that is refused whole, so a capture never stores part of its cases.
func readFacts(in io.Reader) ([]probeCase, error) {
	decoder := json.NewDecoder(in)
	decoder.DisallowUnknownFields()
	var facts probeFacts
	if err := decoder.Decode(&facts); err != nil {
		return nil, fmt.Errorf("read the facts: %w", err)
	}
	// More is false before a stray ] or }, so only a second read to the input's end refuses
	// everything after the document.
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
		case c.KeptAt.IsZero(), c.DroppedAt.IsZero():
			return nil, fmt.Errorf("case %s needs kept_at and dropped_at", c.Name)
		case c.Copy.EventID == "", c.Copy.SourceSession == "":
			return nil, fmt.Errorf("case %s needs the copy's event_id and source_session", c.Name)
		}
		named[c.Name] = true
	}
	return facts.Cases, nil
}

// probeResult is the line the probe prints for a case it stored: the subject it stored the letter
// on and the Nats-Msg-Id the stream holds it under, the stream it stored it in and the sequence the
// publish acknowledged, whether the stream already held a message under that id (a case that
// repeats an earlier case's complete id), and the envelope's bytes as the stream holds them at
// that sequence.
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

// store stores the dead letter of each of cases in turn and writes its line to out. A letter the
// builder makes that is no valid envelope, a publish that fails, and a read-back that does not find
// the acknowledged sequence on the letter's subject under the case's complete id each end the run
// with their error. The stream is the client's (bus.Stream), the one every stored publish of the
// bus goes to and every read of a stored message reads.
func store(ctx context.Context, client *bus.Client, cases []probeCase, out io.Writer) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	for _, c := range cases {
		letter := rolenotice.ServiceDeadLetter(c.notice(), c.NoticeID)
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
