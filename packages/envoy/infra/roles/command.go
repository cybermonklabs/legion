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

const usageText = `usage: envoy-infra roles generation advance --object <address> --recovery-id <id> [--create-at <n>]
       envoy-infra roles generation show --object <address>
  The address names the generation authority: gs://<bucket>/<name>, a Cloud Storage object, or a
    postgres:// or postgresql:// address of the database that holds the authority's tables.
  advance raises the role's holder generation in the authority by one for the recovery
    --recovery-id names, and prints the generation the authority then holds: the count, never a
    token of the store. Where the authority's recovery_id is already --recovery-id it changes
    nothing and prints the current generation. With no copy it exits 1: give --create-at <n> to
    create it.
  --create-at <n> only creates: where no copy exists it writes generation n, from 1 to
    9007199254740991 (2^53-1), --recovery-id and state moving; where one exists it changes nothing
    and prints that copy's generation. On Postgres it first makes the authority's tables where they
    are missing, owned by the address's user, granting role_generation_writer, which must exist, what
    the role service needs.
  show prints one JSON object on one line: the body's generation, recovery_id, state, from and
    stamp (from and stamp null when unset), and the store's token of the copy, which is never
    written to the copy: for a Cloud Storage object, object_generation, its generation as a decimal
    string; for Postgres, token, the version's UUID.
  --object, the authority's address, is required by both commands, and --recovery-id by advance;
    neither has a default.
  Credentials: for Cloud Storage, Application Default Credentials, as the Cloud Storage client finds
    them; for Postgres, the address holds no password: a password file that its passfile=<path>
    names, or an RDS IAM token, minted for each connection, where it names an Aurora or RDS host with
    a user. Neither command opens a NATS connection or needs the role service.
  --help prints this help.
  Exit codes: 0 printed; 1 a refusal, an unreadable body, a failed request or a failed print;
    2 usage.
`

type shownBody struct {
	Generation int64                `json:"generation"`
	RecoveryID string               `json:"recovery_id"`
	State      rolegeneration.State `json:"state"`
	From       *int64               `json:"from"`
	Stamp      *string              `json:"stamp"`
}

type shownObject struct {
	shownBody
	ObjectGeneration string `json:"object_generation"`
}

type shownVersion struct {
	shownBody
	Token string `json:"token"`
}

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
	object := flags.String("object", "", "the generation authority's address")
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
		return usage("--object is neither gs://<bucket>/<name> with a bucket and an object name nor a postgres:// address with no password that it can read")
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	defer func() { _ = closeClient() }()
	if sub == "show" {
		return show(ctx, program, target, rolegeneration.IsCloudStorage(*object), stdout, stderr)
	}
	return advance(ctx, program, target, recoveryID, createAtGiven, createAt, stdout, stderr)
}

func advance(ctx context.Context, program string, authority *rolegeneration.Authority, recoveryID string, create bool, createAt int64, stdout, stderr io.Writer) int {
	var generation int64
	var err error
	if create {
		if err = authority.MakeStore(ctx); err == nil {
			generation, err = authority.CreateAt(ctx, recoveryID, createAt)
		}
	} else {
		generation, err = authority.Advance(ctx, recoveryID)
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
		fmt.Fprintf(stderr, "%s: the authority holds generation %d, which could not be printed: %v\n", program, generation, err)
		return 1
	}
	return 0
}

func show(ctx context.Context, program string, authority *rolegeneration.Authority, cloudStorage bool, stdout, stderr io.Writer) int {
	read, err := authority.Read(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	var shown any = shownVersion{shownBody: shownBody(read.Body), Token: read.Token}
	if cloudStorage {
		shown = shownObject{shownBody: shownBody(read.Body), ObjectGeneration: read.Token}
	}
	line, err := json.Marshal(shown)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	if _, err := stdout.Write(append(line, '\n')); err != nil {
		fmt.Fprintf(stderr, "%s: could not print the copy: %v\n", program, err)
		return 1
	}
	return 0
}
