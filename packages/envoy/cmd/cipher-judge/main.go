// Command cipher-judge is the secrets broker's model judge as a program of its own (R1), which
// links no store and calls cipherd as the caller judge. It has three subcommands:
//
//	cipher-judge serve
//	cipher-judge replay --key NAME [--key NAME ...] [--cases FILE] --admitted FILE --report FILE
//	cipher-judge prompt-digest
//
// serve is the judge (judge.Runner.Serve): each second it reads the requests cipherd holds for the
// judge (GET /v1/judge/held), decides each, and posts one verdict for each run (POST
// /v1/judge/verdicts), asking the model only about keys the admitted-keys file (JUDGE_ADMITTED_FILE)
// names. It logs "judge serving" once its first poll is read, runs until SIGINT or SIGTERM, and
// exits 0 then, 1 when it refuses BROKER_JUDGE_TEST_SKIP_CHECKS beside a production store, and 2
// for a setting or an admitted-keys file it refuses. Its settings are read from the environment
// (judgeconfig.LoadServe).
//
// replay (R8) is the gate a key passes before it moves to the judge: it reads each key's current
// facts from cipherd as the caller judge, reads the past 30 days of the grant log once for every
// key as the caller access-review, decides again each request a person granted or refused that
// names the key (for a profile, the profile or its source), runs the hostile set and the cases of
// --cases, and writes the report of each key (--report) and the admitted-keys file (--admitted),
// which names each key that passed. It writes nothing to cipherd. Its settings are read from the
// environment (judgeconfig.LoadReplay). It exits 0 when every key passed, 1 when a key failed or
// the replay could not finish, and 2 for a command line, a setting or a cases file it refuses.
//
// prompt-digest prints the judge's prompt digest (judge.PromptDigest), the digest an admitted-keys
// file must name a key with for serve to ask the model about it, and exits 0. It reads no setting,
// so a local stack writes its admitted-keys file with the digest of the binary it runs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/judge/judgeconfig"
	"github.com/sjawhar/envoy/internal/cipher/judge/replay"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// buildCommit is the legion commit this binary was built from, as the image build stamps it
// (-ldflags -X main.buildCommit), as it stamps cmd/cipherd's.
var buildCommit string

// The program's exit codes.
const (
	exitPassed = 0
	exitFailed = 1
	exitUsage  = 2
)

// dispatchTimeout bounds each of the judge's Dispatch GETs, as cmd/cipherd's judgeDispatchTimeout
// bounded the broker's.
const dispatchTimeout = 10 * time.Second

// brokerTimeout bounds each of serve's calls of cipherd: a page of the held answer, whose facts
// cipherd reads at the answer under one Dispatch bound of 5 seconds a record, the read of one
// record again, and a verdict's post, which its run bounds tighter still.
const brokerTimeout = 30 * time.Second

const usage = `usage: cipher-judge serve
       cipher-judge replay --key NAME [--key NAME ...] [--cases FILE] --admitted FILE --report FILE
       cipher-judge prompt-digest`

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run is the program on args, reading its settings through getenv.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && slices.Contains([]string{"-h", "-help", "--help", "help"}, args[0]):
		fmt.Fprintln(stdout, usage)
		return exitPassed
	case len(args) > 0 && args[0] == "serve":
		return serveCommand(args[1:], getenv, stderr)
	case len(args) == 1 && args[0] == "prompt-digest":
		fmt.Fprintln(stdout, judge.PromptDigest())
		return exitPassed
	case len(args) == 0 || args[0] != "replay":
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	return replayCommand(args[1:], getenv, stdout, stderr)
}

// serveCommand is cipher-judge serve.
func serveCommand(args []string, getenv func(string) string, stderr io.Writer) int {
	flags := flag.NewFlagSet("cipher-judge serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() > 0 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	cfg, err := judgeconfig.LoadServe(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "cipher-judge serve:", err)
		return exitUsage
	}
	admitted, err := judge.ReadAdmitted(cfg.AdmittedFile)
	if err != nil {
		fmt.Fprintln(stderr, "cipher-judge serve:", judgeconfig.AdmittedFileSetting+":", err)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	runner := judge.New(ctx, judge.Options{
		Broker: judge.BrokerAPI{
			BaseURL: cfg.BrokerURL, Token: ciphertoken.NewAccountToken(judgeconfig.BrokerTokenFileSetting, cfg.BrokerTokenFile),
			HTTP: &http.Client{Timeout: brokerTimeout},
		},
		Dispatch:   dispatch(cfg.Judge),
		Model:      model(cfg.Judge),
		Admitted:   admitted,
		SkipChecks: cfg.SkipChecks,
	})
	if err := runner.Serve(ctx); err != nil {
		fmt.Fprintln(stderr, "cipher-judge serve:", err)
		return exitFailed
	}
	return exitPassed
}

// keysFlag is --key, given once for each key.
type keysFlag []string

func (k *keysFlag) String() string { return strings.Join(*k, ",") }

func (k *keysFlag) Set(name string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return errors.New("a key's name is empty")
	case slices.Contains(*k, name):
		return fmt.Errorf("the key %s is named twice", name)
	}
	*k = append(*k, name)
	return nil
}

// replayCommand is cipher-judge replay.
func replayCommand(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cipher-judge replay", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var keys keysFlag
	flags.Var(&keys, "key", "a key or profile to replay; give it once for each")
	casesPath := flags.String("cases", "", "a file of synthetic requests, each with the word it expects")
	admittedPath := flags.String("admitted", "", "the admitted-keys file to write")
	reportPath := flags.String("report", "", "the report file to write")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if len(keys) == 0 || *admittedPath == "" || *reportPath == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	cfg, err := judgeconfig.LoadReplay(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "cipher-judge replay:", err)
		return exitUsage
	}
	o := replay.Options{
		Keys:        keys,
		Model:       model(cfg.Judge),
		Dispatch:    dispatch(cfg.Judge),
		Broker:      cfg.BrokerURL,
		JudgeToken:  ciphertoken.NewAccountToken(judgeconfig.BrokerTokenFileSetting, cfg.BrokerTokenFile),
		ReviewToken: ciphertoken.NewAccountToken(judgeconfig.ReviewTokenFileSetting, cfg.ReviewTokenFile),
	}
	if *casesPath != "" {
		if o.Cases, o.CasesDigest, err = replay.LoadCases(*casesPath); err != nil {
			fmt.Fprintln(stderr, "cipher-judge replay:", err)
			return exitUsage
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reports, err := replay.Run(ctx, o)
	if err != nil {
		fmt.Fprintln(stderr, "cipher-judge replay:", err)
		return exitFailed
	}
	if err := replay.Write(reports, *reportPath, *admittedPath); err != nil {
		fmt.Fprintln(stderr, "cipher-judge replay:", err)
		return exitFailed
	}
	for _, r := range reports {
		word := "failed"
		if r.Passed {
			word = "passed"
		}
		fmt.Fprintf(stdout, "%s %s\n", r.Key, word)
	}
	if !replay.Passed(reports) {
		return exitFailed
	}
	return exitPassed
}

// model is the judge's model: the configured endpoint, model and protocol, presenting the Google
// identity token of the machine's own identity, or of the service account
// BROKER_JUDGE_MODEL_ACCOUNT names, for BROKER_JUDGE_MODEL_AUDIENCE.
func model(cfg judgeconfig.Judge) judge.Model {
	account := ciphertoken.NewGoogleAccount(cfg.ModelAudience)
	account.ServiceAccount = cfg.ModelAccount
	return judge.NewModel(cfg.ModelURL, cfg.Model, cfg.ModelProtocol, account)
}

// dispatch is the judge's own reader of Dispatch, presenting the token
// BROKER_JUDGE_DISPATCH_TOKEN_FILE holds, read at call time.
func dispatch(cfg judgeconfig.Judge) judge.Dispatch {
	return judge.Dispatch{
		BaseURL: cfg.DispatchURL, Account: ciphertoken.NewAccountToken(judgeconfig.DispatchTokenFileSetting, cfg.DispatchTokenFile),
		HTTP: &http.Client{Timeout: dispatchTimeout}, Commit: buildRelease(),
	}
}

// buildRelease is the build the program's Dispatch reads name themselves by: the stamped
// buildCommit, else the vcs.revision Go records in a build from a checkout, else empty, which a
// reader names (devel).
func buildRelease() string {
	if buildCommit != "" {
		return buildCommit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
}
