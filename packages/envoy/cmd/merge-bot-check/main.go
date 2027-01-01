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
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
)

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

var requestTimeout = 2 * time.Minute

var requestClock = clock.Real()

type result struct {
	failures, unknown, summary []string
	decisiveFailure            bool
}

func (r *result) fail(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}
func (r *result) unread(format string, args ...any) {
	r.unknown = append(r.unknown, fmt.Sprintf(format, args...))
}

func (r *result) judged(check func()) bool {
	n := len(r.unknown)
	check()
	return len(r.unknown) == n
}

type subcommand struct {
	name         string
	description  string
	flags        func(*flag.FlagSet, *options)
	args         func(*options) error
	liveArgs     func(*options, *flag.FlagSet) error
	newRecord    func() any
	collect      func(context.Context, *apiClient, options, any) error
	decodeReplay func([]byte, any) (string, error)
	prepare      func(any, options, *flag.FlagSet) error
	check        func(any, options) result
	failFirst    bool
	// noRepo marks a command that reads no GitHub repository, so it takes no --repo.
	noRepo bool
	// liveOnlyFlags name the flags that select evidence a live run reads from a file or an API,
	// which a record cannot confirm because it holds the parsed evidence rather than its source.
	// A replay refuses them instead of taking them and answering about something else.
	liveOnlyFlags []string
	// replayArgs refuses a flag whose supplied value a replay can never honour, before the record
	// is read. prepare answers UNKNOWN about a record; this answers about the command line.
	replayArgs func(*options, *flag.FlagSet) error
}

func failingFirst(command subcommand) subcommand {
	command.failFirst = true
	return command
}

func newSubcommand[R any](name, description string, collect func(context.Context, *apiClient, options, *R) error, check func(*R, options) result) subcommand {
	return subcommand{
		name:        name,
		description: description,
		newRecord:   func() any { return new(R) },
		collect: func(ctx context.Context, c *apiClient, o options, data any) error {
			return collect(ctx, c, o, data.(*R))
		},
		check: func(data any, o options) result { return check(data.(*R), o) },
	}
}

var usage = "usage: merge-bot-check <" + strings.Join(subcommandNames(), "|") + "|failed-targets|executed-inputs> [flags]"

func subcommandNames() []string {
	names := make([]string, 0, len(subcommands))
	for _, command := range subcommands {
		names = append(names, command.name)
	}
	return names
}

const exitHelp = "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN (for example, unreadable or empty evidence)."

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runWith(ctx, args, stdout, stderr, nil, nil)
}

// runWith is run with a test's stand-ins for a live run: client replaces the API client that the
// flags and the environment give, and runner replaces the command runner. A nil one keeps the
// default.
func runWith(ctx context.Context, args []string, stdout, stderr io.Writer, client *apiClient, runner commandRunner) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if args[0] == "--help" || args[0] == "-h" {
		_, _ = fmt.Fprintln(stderr, usage+"\n\nSubcommands:")
		for _, command := range subcommands {
			description, _, _ := strings.Cut(command.description, "\n")
			_, _ = fmt.Fprintf(stderr, "  %-14s %s\n", command.name, description)
		}
		_, _ = fmt.Fprintf(stderr, "  %-14s %s\n", "failed-targets", failedTargetsSummary)
		_, _ = fmt.Fprintf(stderr, "  %-14s %s\n", "executed-inputs", executedInputsSummary)
		_, _ = fmt.Fprintln(stderr, "\n"+exitHelp)
		return 0
	}
	if args[0] == "failed-targets" {
		return runFailedTargets(args[1:], stdout, stderr)
	}
	if args[0] == "executed-inputs" {
		return runExecutedInputs(args[1:], stdout, stderr)
	}
	i := slices.IndexFunc(subcommands, func(candidate subcommand) bool { return candidate.name == args[0] })
	if i < 0 {
		_, _ = fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		return 2
	}
	command := &subcommands[i]
	fs := flag.NewFlagSet(command.name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: merge-bot-check %s [flags]\n\n%s\n\n%s\n\nFlags:\n", command.name, command.description, exitHelp)
		fs.PrintDefaults()
	}
	var o options
	if !command.noRepo {
		fs.StringVar(&o.repo, "repo", "", "GitHub owner/repository; required for a live run")
	}
	fs.StringVar(&o.fromFile, "from-file", "", "read recorded JSON instead of live APIs")
	fs.StringVar(&o.record, "record", "", "write the input JSON, including inputs that fail")
	fs.StringVar(&o.githubAPI, "github-api", "https://api.github.com", "GitHub REST API base URL")
	if command.flags != nil {
		command.flags(fs, &o)
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if !command.noRepo && (o.fromFile == "" || suppliedFlag(fs, "repo")) && !repoName.MatchString(o.repo) {
		_, _ = fmt.Fprintln(stderr, "--repo must name owner/repository")
		return 2
	}
	if command.args != nil {
		if err := command.args(&o); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
	}
	if o.fromFile != "" && (o.fault != "" || suppliedFlag(fs, "fault")) {
		_, _ = fmt.Fprintln(stderr, "a fault applies to a live run, not to --from-file: the record names its own fault")
		return 2
	}
	if o.fromFile != "" && (o.sourceManifest != "" || suppliedFlag(fs, "source-manifest")) {
		_, _ = fmt.Fprintln(stderr, "--source-manifest applies to a live run, not to --from-file: the record contains its own source manifest")
		return 2
	}
	if o.fromFile == "" {
		if command.liveArgs != nil {
			if err := command.liveArgs(&o, fs); err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 2
			}
		}
		if ref := fs.Lookup("main-ref"); ref != nil && (ref.Value.String() == "" || strings.HasPrefix(ref.Value.String(), "-")) {
			_, _ = fmt.Fprintln(stderr, "--main-ref must name a git ref")
			return 2
		}
	}
	if o.fromFile != "" {
		for _, name := range command.liveOnlyFlags {
			if suppliedFlag(fs, name) {
				_, _ = fmt.Fprintf(stderr, "--%s applies to a live run, not to --from-file: the record holds the evidence that file was read for, not its source\n", name)
				return 2
			}
		}
		if command.replayArgs != nil {
			if err := command.replayArgs(&o, fs); err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 2
			}
		}
	}
	data := command.newRecord()
	var collection struct {
		ReadError string `json:"read_error,omitempty"`
	}
	if o.fromFile != "" {
		b, err := os.ReadFile(o.fromFile)
		if err == nil {
			if command.decodeReplay != nil {
				collection.ReadError, err = command.decodeReplay(b, data)
				if err != nil {
					_, _ = fmt.Fprintf(stderr, "UNKNOWN: %v\n", err)
					return 3
				}
			} else if err = json.Unmarshal(b, data); err == nil {
				err = json.Unmarshal(b, &collection)
			}
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "UNKNOWN: cannot read recorded input: %v\n", err)
			return 3
		}
	} else {
		live, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		if client == nil {
			client = &apiClient{http: &http.Client{Timeout: requestTimeout}, clock: requestClock, github: strings.TrimRight(o.githubAPI, "/"), githubToken: os.Getenv("GH_TOKEN"), dispatch: strings.TrimRight(os.Getenv("DISPATCH_URL"), "/"), dispatchToken: os.Getenv("DISPATCH_TOKEN"), rateLimits: &rateLimits{stop: stop}}
		}
		if runner != nil {
			o.command = runner
		}
		if err := command.collect(live, client, o, data); err != nil {
			collection.ReadError = err.Error()
		}
		var refusal *rateLimitError
		if errors.As(context.Cause(live), &refusal) {
			collection.ReadError = refusal.Error()
		}
	}
	if command.prepare != nil && collection.ReadError == "" {
		if err := command.prepare(data, o, fs); err != nil {
			collection.ReadError = err.Error()
		}
	}
	if o.record != "" {
		b, err := json.MarshalIndent(data, "", "  ")
		if err == nil && collection.ReadError != "" {
			var fields map[string]json.RawMessage
			err = json.Unmarshal(b, &fields)
			if err == nil {
				fields["read_error"], err = json.Marshal(collection.ReadError)
			}
			if err == nil {
				b, err = json.MarshalIndent(fields, "", "  ")
			}
		}
		if err == nil {
			err = os.WriteFile(o.record, append(b, '\n'), 0600)
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "UNKNOWN: cannot write recording: %v\n", err)
			return 3
		}
	}
	if collection.ReadError != "" {
		_, _ = fmt.Fprintln(stderr, "UNKNOWN: "+collection.ReadError)
		return 3
	}
	r := command.check(data, o)
	for _, summary := range r.summary {
		_, _ = fmt.Fprintln(stdout, summary)
	}
	for _, failure := range r.failures {
		_, _ = fmt.Fprintln(stderr, "FAIL: "+failure)
	}
	for _, unknown := range r.unknown {
		_, _ = fmt.Fprintln(stderr, "UNKNOWN: "+unknown)
	}
	if (command.failFirst || r.decisiveFailure) && len(r.failures) > 0 {
		return 1
	}
	if len(r.unknown) > 0 {
		return 3
	}
	if len(r.failures) > 0 {
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "PASS: "+command.name)
	return 0
}
