// Command merge-bot-runner is one architecture's runner of the merge bot: it tests a staging push
// with Bazel on the executor service an operator's file names, from a warm checkout with the
// whole history, and answers the bot over its API (packages/envoy/README.md, "Merge bot runner").
// Its API admits a caller by a projected token of an account MERGE_BOT_RUNNER_OIDC_ACCOUNTS lists,
// Dispatch's, from the cluster's issuer for the runner's own audience.
//
// It reads the settings of settingsTable alone; -help prints them. It refuses to start without an
// operator's file that it and the staging user can read, with a staging user that cannot execute
// bazel or enter the workdir, with an architecture that is not the host's, with a checkout whose
// .bazelrc names a remote executor, and without the issuer, audience and accounts its API admits a
// caller by.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runnerserver"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const (
	defaultOrigin      = "https://github.com"
	defaultListen      = ":8790"
	defaultRunBound    = 60 * time.Minute
	defaultDetectBound = 120 * time.Second
	required           = "always"
)

// settingsTable is every setting the runner reads: settings reads its environment through these
// rows and no others.
func settingsTable() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: "MERGE_BOT_RUNNER_REPO", Type: "string", Default: "none", RuleText: "owner/name", Required: required, Description: "the repository it tests"},
		{Name: "MERGE_BOT_RUNNER_ORIGIN", Type: "URL", Default: defaultOrigin, RuleText: "the URL of a git server", Description: "the server it fetches the repository from"},
		{Name: "MERGE_BOT_RUNNER_STAGING_USER", Type: "user", Default: "none", RuleText: "a user of the host who cannot read the runner's credentials, and can enter the workdir and execute bazel", Required: required, Description: "the user that runs the staging's Bazel clients and checks"},
		{Name: "MERGE_BOT_RUNNER_WORKDIR", Type: "path", Default: "none", RuleText: "an absolute path", Required: required, Description: "its volume: the checkouts, Bazel's output bases, the runs"},
		{Name: "MERGE_BOT_RUNNER_BAZELRC", Type: "file", Default: "none", RuleText: "a file the runner and the staging user can read; the checkout's .bazelrc names no remote executor", Required: required, Description: "the operator's file, which names the executor service"},
		{Name: "MERGE_BOT_RUNNER_ARCH", Type: "string", Default: "none", RuleText: "x86_64 or arm64, the host's uname -m", Required: required, Description: "the architecture of the host and of every test it runs"},
		{Name: "MERGE_BOT_RUNNER_EXCLUDE_TAGS", Type: "list", Default: "none", RuleText: "comma-separated tags", Description: "the tags of the tests it leaves out"},
		{Name: "MERGE_BOT_RUNNER_DETECT_BOUND", Type: "duration", Default: strconv.Itoa(int(defaultDetectBound/time.Second)) + "s", RuleText: "a positive duration", Description: "the time from a run's first Bazel command in which its executor must start its work, and from its request in which its history step must end"},
		{Name: "MERGE_BOT_RUNNER_RUN_BOUND", Type: "duration", Default: strconv.Itoa(int(defaultRunBound/time.Minute)) + "m", RuleText: "a positive duration", Description: "the time a run may take"},
		{Name: "MERGE_BOT_RUNNER_OIDC_ISSUER", Type: "URL", Default: "none", RuleText: "the cluster's ServiceAccount issuer, with no credential, query or fragment", Required: required, Description: "the issuer of the token its API admits a caller by"},
		{Name: "MERGE_BOT_RUNNER_OIDC_AUDIENCE", Type: "string", Default: "none", RuleText: "the runner's own in-cluster URL", Required: required, Description: "the audience of the token its API admits a caller by"},
		{Name: "MERGE_BOT_RUNNER_OIDC_ACCOUNTS", Type: "list", Default: "none", RuleText: "comma-separated system:serviceaccount:<namespace>:<name> subjects", Required: required, Description: "the accounts its API admits: Dispatch's"},
		{Name: "MERGE_BOT_RUNNER_LISTEN", Type: "listen address", Default: defaultListen, RuleText: "host:port", Description: "the address of its API"},
	}
}

// config is the runner's settings as settings read them.
type config struct {
	runner   runnerserver.Settings
	listen   string
	issuer   string
	audience string
	accounts []string
}

func main() {
	flags := flag.NewFlagSet("merge-bot-runner", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(os.Args[1:]); err != nil || flags.NArg() != 0 {
		if errors.Is(err, flag.ErrHelp) {
			usage(os.Stdout)
			return
		}
		usage(os.Stderr)
		os.Exit(2)
	}
	slog.SetDefault(slog.New(logging.NewCloudHandler(os.Stderr)))
	if err := run(); err != nil {
		slog.Error("merge bot runner: the runner stopped", "error", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: merge-bot-runner\n\nTest the merge bot's staging pushes on an executor service. It reads only these settings:\n\n")
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range settingsTable() {
		requirement := "default: " + row.Default
		if row.Required != "" {
			requirement = "required"
		}
		fmt.Fprintf(table, "  %s\t%s (%s; %s)\n", row.Name, row.Description, requirement, row.RuleText)
	}
	_ = table.Flush()
}

// settings reads the runner's settings from getenv through settingsTable, and the host's
// architecture from uname.
func settings(getenv func(string) string) (config, error) {
	value := map[string]string{}
	for _, row := range settingsTable() {
		value[row.Name] = getenv(row.Name)
		if row.Required == required && strings.TrimSpace(value[row.Name]) == "" {
			return config{}, fmt.Errorf("%s is required: %s", row.Name, row.Description)
		}
	}
	c := config{listen: cmp.Or(value["MERGE_BOT_RUNNER_LISTEN"], defaultListen), runner: runnerserver.Settings{
		Repo:        value["MERGE_BOT_RUNNER_REPO"],
		Origin:      cmp.Or(value["MERGE_BOT_RUNNER_ORIGIN"], defaultOrigin),
		Workdir:     value["MERGE_BOT_RUNNER_WORKDIR"],
		Bazelrc:     value["MERGE_BOT_RUNNER_BAZELRC"],
		Arch:        value["MERGE_BOT_RUNNER_ARCH"],
		StagingUser: value["MERGE_BOT_RUNNER_STAGING_USER"],
		RunBound:    defaultRunBound,
		DetectBound: defaultDetectBound,
		Path:        getenv("PATH"),
	}}
	host, err := hostArch()
	if err != nil {
		return config{}, err
	}
	if c.runner.Arch != host {
		return config{}, fmt.Errorf("MERGE_BOT_RUNNER_ARCH is %q, and this host is %s (uname -m): a runner runs its architecture's tests on a host of that architecture", c.runner.Arch, host)
	}
	for tag := range strings.SplitSeq(value["MERGE_BOT_RUNNER_EXCLUDE_TAGS"], ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			c.runner.ExcludeTags = append(c.runner.ExcludeTags, tag)
		}
	}
	for name, bound := range map[string]*time.Duration{"MERGE_BOT_RUNNER_RUN_BOUND": &c.runner.RunBound, "MERGE_BOT_RUNNER_DETECT_BOUND": &c.runner.DetectBound} {
		if value[name] == "" {
			continue
		}
		if *bound, err = time.ParseDuration(value[name]); err != nil || *bound <= 0 {
			return config{}, fmt.Errorf("%s must be a positive duration, got %q", name, value[name])
		}
	}
	if c.issuer, c.audience, err = oidc.ConfigFromEnv(func(name string) string { return value[name] }, "MERGE_BOT_RUNNER_OIDC_ISSUER", "MERGE_BOT_RUNNER_OIDC_AUDIENCE"); err != nil {
		return config{}, err
	}
	for account := range strings.SplitSeq(value["MERGE_BOT_RUNNER_OIDC_ACCOUNTS"], ",") {
		if account = strings.TrimSpace(account); !oidc.IsServiceAccount(account) {
			return config{}, fmt.Errorf("MERGE_BOT_RUNNER_OIDC_ACCOUNTS must be system:serviceaccount:<namespace>:<name> subjects separated by commas, got %q", account)
		}
		c.accounts = append(c.accounts, account)
	}
	if c.runner.Bazel, err = exec.LookPath("bazel"); err != nil {
		return config{}, fmt.Errorf("no bazel on PATH: %w", err)
	}
	return c, nil
}

// hostArch is the host's architecture as uname -m names it, in the runner's words.
func hostArch() (string, error) {
	out, err := exec.Command("uname", "-m").Output()
	if err != nil {
		return "", fmt.Errorf("uname -m: %w", err)
	}
	switch machine := strings.TrimSpace(string(out)); machine {
	case "x86_64", "amd64":
		return "x86_64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	default:
		return machine, nil
	}
}

func run() error {
	c, err := settings(os.Getenv)
	if err != nil {
		return err
	}
	r, err := runnerserver.Open(c.runner)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	verifier := oidc.NewLazyVerifier(c.issuer, c.audience)
	// The issuer is read in the background from the start, so the first call need not wait for
	// the read; a call while the issuer cannot be read is answered 503 with Retry-After.
	go verifier.Run(ctx)
	server := &http.Server{Addr: c.listen, Handler: r.API(verifier, c.accounts), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	listener, err := net.Listen("tcp", c.listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			slog.Warn("merge bot runner: requests were still in flight when the drain's time was up", "error", err)
		}
	}()
	slog.Info("merge bot runner: the runner serves", "address", listener.Addr().String(), "arch", c.runner.Arch, "repo", c.runner.Repo,
		"workdir", c.runner.Workdir, "exclude_tags", c.runner.ExcludeTags, "staging_user", c.runner.StagingUser, "audience", c.audience, "accounts", c.accounts)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	// A run in flight ends now as runner_lost, its Bazel interrupted, rather than at the next start.
	r.Close()
	return nil
}
