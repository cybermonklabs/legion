// Command early-provider-fixture is the release check's fixture driver
// (packages/envoy/infra/scripts/early-provider-release-check.sh). It owns the fake Kubernetes,
// IAM and OIDC endpoints and the isolated PostgreSQL that the released plugin, command and broker
// image run against, and decides whether what they did passes; it holds no provider logic.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
)

const (
	exitPass    = 0
	exitFail    = 1
	exitUsage   = 2
	exitPending = 3
)

type fixtureRecord struct {
	Verdict      string                      `json:"verdict"`
	Qualifying   bool                        `json:"qualifying"`
	Image        string                      `json:"image"`
	Version      string                      `json:"version"`
	Processes    []processResult             `json:"processes"`
	Observations observations                `json:"observations"`
	FixtureTrace []censusfixturetest.Request `json:"fixtureTrace"`
	Broker       brokerEvidence              `json:"broker"`
	Problems     string                      `json:"problems,omitempty"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	commands := map[string]func(context.Context, *flag.FlagSet, []string, io.Writer) error{
		"download":         fetchCommand(download),
		"attestations":     fetchCommand(attestations),
		"check-checksum":   checksumCommand,
		"check-provenance": provenanceCommand,
		"run":              runCommand,
	}
	if len(args) == 0 || commands[args[0]] == nil {
		fmt.Fprintln(stderr, "usage: early-provider-fixture download|attestations|check-checksum|check-provenance|run [flags]")
		return exitUsage
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	err := commands[args[0]](ctx, flags, args[1:], stdout)
	var pending *pendingError
	switch {
	case err == nil:
		return exitPass
	case errors.Is(err, flag.ErrHelp), errors.Is(err, errUsage):
		return exitUsage
	case errors.As(err, &pending):
		fmt.Fprintf(stderr, "early-provider-fixture %s: PENDING: %v\n", args[0], err)
		return exitPending
	default:
		fmt.Fprintf(stderr, "early-provider-fixture %s: %v\n", args[0], err)
		return exitFail
	}
}

var errUsage = errors.New("usage")

func parse(flags *flag.FlagSet, args []string, required ...string) error {
	if err := flags.Parse(args); err != nil {
		return errUsage
	}
	for _, name := range required {
		if flags.Lookup(name).Value.String() == "" {
			fmt.Fprintf(flags.Output(), "early-provider-fixture %s: --%s is required\n", flags.Name(), name)
			return errUsage
		}
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(flags.Output(), "early-provider-fixture %s: unexpected argument %q\n", flags.Name(), flags.Arg(0))
		return errUsage
	}
	return nil
}

func fetchCommand(fetch func(context.Context, *http.Client, string, string, int64) error) func(context.Context, *flag.FlagSet, []string, io.Writer) error {
	return func(ctx context.Context, flags *flag.FlagSet, args []string, _ io.Writer) error {
		url := flags.String("url", "", "the address to read")
		out := flags.String("out", "", "the file to write")
		limit := flags.Int64("max-bytes", 0, "the most bytes the answer may hold")
		if err := parse(flags, args, "url", "out"); err != nil {
			return err
		}
		if *limit <= 0 {
			return errUsage
		}
		return fetch(ctx, http.DefaultClient, *url, *out, *limit)
	}
}

func checksumCommand(_ context.Context, flags *flag.FlagSet, args []string, stdout io.Writer) error {
	archive := flags.String("archive", "", "the archive")
	sums := flags.String("sums", "", "the release's SHA256SUMS")
	if err := parse(flags, args, "archive", "sums"); err != nil {
		return err
	}
	listing, err := os.ReadFile(*sums)
	if err != nil {
		return err
	}
	digest, err := checkArchiveChecksum(*archive, listing)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, digest)
	return err
}

func provenanceCommand(_ context.Context, flags *flag.FlagSet, args []string, stdout io.Writer) error {
	file := flags.String("file", "", "gh attestation verify --format json output")
	identity := flags.String("identity", "", "the signing workflow's exact identity")
	source := flags.String("source-digest", "", "the commit every attestation must name, if known")
	if err := parse(flags, args, "file", "identity"); err != nil {
		return err
	}
	verified, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	commit, err := checkProvenance(verified, *identity, *source)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, commit)
	return err
}

func runCommand(ctx context.Context, flags *flag.FlagSet, args []string, stdout io.Writer) error {
	plugin := flags.String("plugin", "", "the installed pulumi-resource-envoy-infra")
	home := flags.String("pulumi-home", "", "the PULUMI_HOME the plugin is installed in")
	cli := flags.String("cli", "", "the released envoy-infra")
	image := flags.String("image", "", "the Envoy image, by digest")
	postgresImage := flags.String("postgres-image", "", "the PostgreSQL image, by digest")
	version := flags.String("version", "", "the release's version")
	commit := flags.String("commit", "", "the commit the command's census read names")
	out := flags.String("out", "", "the evidence directory")
	qualifying := flags.Bool("qualifying", false, "the artifacts are the published, verified release")
	if err := parse(flags, args, "plugin", "pulumi-home", "cli", "image", "postgres-image", "version", "commit", "out"); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "early-provider-fixture-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	record := fixtureRecord{Verdict: "fail", Qualifying: *qualifying, Image: *image, Version: *version}
	released := &releasedPlugin{plugin: *plugin, home: *home, work: work, out: *out}
	trace, pluginErr := runPluginAndCommand(ctx, released, *cli, *version, *commit, &record.Observations)
	record.Processes, record.FixtureTrace = released.processes, trace
	broker, brokerErr := runBroker(ctx, *image, *postgresImage, work, *out, &record.Observations)
	record.Broker = broker
	problems := errors.Join(pluginErr, brokerErr, checkObservations(record.Observations, baseGraphDigest))
	if problems == nil {
		record.Verdict = "pass"
	} else {
		record.Problems = problems.Error()
	}
	text, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, "fixture.json"), append(text, '\n'), 0o600); err != nil {
		return err
	}
	if problems != nil {
		return problems
	}
	_, err = fmt.Fprintf(stdout, "early-provider-fixture: every released interface behaved as reviewed (digest %s, mutated %s)\n",
		record.Observations.Digest, record.Observations.MutatedDigest)
	return err
}
