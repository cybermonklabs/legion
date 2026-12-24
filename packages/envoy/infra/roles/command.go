// Package roles is `envoy-infra roles`: it raises and reads a role's holder generation in the Cloud
// Storage object package rolegeneration keeps it in.
package roles

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"

	"github.com/sjawhar/envoy/rolegeneration"
)

const usageText = `usage: envoy-infra roles generation advance --object gs://<bucket>/<name> --recovery-id <id> [--create-at <n>]
       envoy-infra roles generation show --object gs://<bucket>/<name>
  advance raises the role's holder generation in the object by one for the recovery --recovery-id
    names, and prints the generation the object then holds: the count, never the Cloud Storage
    generation. Where the object's recovery_id is already --recovery-id it changes nothing and
    prints the current generation. With no object it exits 1: give --create-at <n> to create it.
  --create-at <n> only creates: where no object exists it writes generation n, from 1 to
    9007199254740991 (2^53-1), --recovery-id and state moving; where one exists it changes nothing
    and prints that object's generation.
  show prints one JSON object on one line: the body's generation, recovery_id, state, from and
    stamp (from and stamp null when unset), and object_generation, the object's Cloud Storage
    generation as a decimal string, which is never written to the object.
  --object, the object's gs://<bucket>/<name>, is required by both commands, and --recovery-id by
    advance; neither has a default.
  Credentials are Application Default Credentials, as the Cloud Storage client finds them. Neither
    command opens a NATS connection or needs the role service.
  --help prints this help.
  Exit codes: 0 printed; 1 a refusal, an unreadable body, a failed request or a failed print;
    2 usage.
`

// shownBody is rolegeneration.Body under its stored keys, from and stamp null when unset. show
// fills it by a conversion from Body, which compiles only while the two hold the same fields.
type shownBody struct {
	Generation int64                `json:"generation"`
	RecoveryID string               `json:"recovery_id"`
	State      rolegeneration.State `json:"state"`
	From       *int64               `json:"from"`
	Stamp      *string              `json:"stamp"`
}

// shownGeneration is the line show prints: the body's five fields at the top level, and the Cloud
// Storage generation as a decimal string, since a JSON reader that keeps numbers as doubles would
// round one above 2^53.
type shownGeneration struct {
	shownBody
	ObjectGeneration string `json:"object_generation"`
}

// Command runs `envoy-infra roles` with args, the words after "roles", and returns its exit code.
// Its one command is generation advance|show, on the Cloud Storage object package rolegeneration
// keeps a role's holder generation in, reached with Application Default Credentials alone: neither
// subcommand opens a NATS connection or reaches the role service, so a recovery runs them with
// neither up.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	switch word {
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, usageText)
		return 0
	case "generation":
	default:
		// The word given is not echoed, as the rest of the command line echoes none.
		fmt.Fprintln(stderr, "envoy-infra roles: the command is generation")
		fmt.Fprint(stderr, usageText)
		return 2
	}
	sub := ""
	if len(args) > 1 {
		sub = args[1]
	}
	switch sub {
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, usageText)
		return 0
	case "advance", "show":
	default:
		fmt.Fprintln(stderr, "envoy-infra roles generation: the subcommand is advance or show")
		fmt.Fprint(stderr, usageText)
		return 2
	}
	program := "envoy-infra roles generation " + sub
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	object := flags.String("object", "", "the generation object, gs://<bucket>/<name>")
	var recoveryID, createAtText string
	if sub == "advance" {
		flags.StringVar(&recoveryID, "recovery-id", "", "the recovery the advance is for")
		flags.StringVar(&createAtText, "create-at", "", "the generation to create a missing object at")
	}
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		// flag's own error quotes the word or value it refused; this one does not.
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if *object == "" {
		return usage("--object is required; it has no default")
	}
	var createAt int64
	createAtGiven := false
	if sub == "advance" {
		if recoveryID == "" {
			return usage("--recovery-id is required; it has no default")
		}
		// Whether --create-at was given is read from the flags given, not from its value, so no
		// value it may be given stands for "not given".
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "create-at" {
				createAtGiven = true
			}
		})
		if createAtGiven {
			n, err := strconv.ParseInt(createAtText, 10, 64)
			if err != nil || n < 1 || n > rolegeneration.MaxGeneration {
				return usage(fmt.Sprintf("--create-at is a generation from 1 to %d (2^53-1), in decimal", rolegeneration.MaxGeneration))
			}
			createAt = n
		}
	}
	target, closeClient, err := rolegeneration.Open(ctx, *object)
	if errors.Is(err, rolegeneration.ErrInvalidURI) {
		// Open's error quotes the value; the usage error names only the flag.
		return usage("--object is not gs://<bucket>/<name> with a bucket and an object name")
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	// Close releases the client's idle connections; its error changes nothing the command did.
	defer func() { _ = closeClient() }()
	if sub == "show" {
		return show(ctx, program, target, stdout, stderr)
	}
	return advance(ctx, program, target, recoveryID, createAtGiven, createAt, stdout, stderr)
}

// advance runs Advance, or CreateAt where --create-at was given, and prints the generation the
// object holds after it.
func advance(ctx context.Context, program string, object *rolegeneration.Object, recoveryID string, create bool, createAt int64, stdout, stderr io.Writer) int {
	var generation int64
	var err error
	if create {
		generation, err = object.CreateAt(ctx, recoveryID, createAt)
	} else {
		generation, err = object.Advance(ctx, recoveryID)
	}
	if err != nil {
		hint := ""
		if !create && errors.Is(err, rolegeneration.ErrNoObject) {
			hint = "; give --create-at <n> to create it"
		}
		fmt.Fprintf(stderr, "%s: %v%s\n", program, err, hint)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%d\n", generation); err != nil {
		fmt.Fprintf(stderr, "%s: the object holds generation %d, which could not be printed: %v\n", program, generation, err)
		return 1
	}
	return 0
}

// show prints the object's body and its Cloud Storage generation as one JSON object on one line.
func show(ctx context.Context, program string, object *rolegeneration.Object, stdout, stderr io.Writer) int {
	read, err := object.Read(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	line, err := json.Marshal(shownGeneration{
		shownBody:        shownBody(read.Body),
		ObjectGeneration: strconv.FormatInt(read.ObjectGeneration, 10),
	})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if _, err := stdout.Write(append(line, '\n')); err != nil {
		fmt.Fprintf(stderr, "%s: could not print the object: %v\n", program, err)
		return 1
	}
	return 0
}
