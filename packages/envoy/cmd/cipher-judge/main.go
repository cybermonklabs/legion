// Command cipher-judge is the secrets broker's model judge as a program of its own (R1). Its
// subcommand replay (R8) is the gate a key passes before it moves to the judge:
//
//	cipher-judge replay --key NAME [--key NAME ...] [--cases FILE] --admitted FILE --report FILE
//
// replay reads each key's current facts from cipherd as the caller judge, reads the past 30 days
// of the grant log once for every key as the caller access-review, decides again each request a
// person granted or refused that names the key (for a profile, the profile or its source), runs
// the hostile set and the cases of --cases, and writes the report of each key (--report) and the
// admitted-keys file (--admitted), which names each key that passed. It writes nothing to cipherd.
// Its settings are read from the environment (judgeconfig.LoadReplay). It exits 0 when every key
// passed, 1 when a key failed or the replay could not finish, and 2 for a command line, a setting
// or a cases file it refuses.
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
// bounds the broker's.
const dispatchTimeout = 10 * time.Second

const usage = `usage: cipher-judge replay --key NAME [--key NAME ...] [--cases FILE] --admitted FILE --report FILE`

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run is the program on args, reading its settings through getenv.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && slices.Contains([]string{"-h", "-help", "--help", "help"}, args[0]):
		fmt.Fprintln(stdout, usage)
		return exitPassed
	case len(args) == 0 || args[0] != "replay":
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	return replayCommand(args[1:], getenv, stdout, stderr)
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
		Model:       model(cfg),
		Dispatch:    judge.Dispatch{BaseURL: cfg.DispatchURL, Account: ciphertoken.NewAccountToken(judgeconfig.DispatchTokenFileSetting, cfg.DispatchTokenFile), HTTP: &http.Client{Timeout: dispatchTimeout}, Commit: buildRelease()},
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

// model is the judge's model as cmd/cipherd's wireJudge builds it: the configured endpoint, model
// and protocol, presenting the Google identity token of the machine's own identity, or of the
// service account BROKER_JUDGE_MODEL_ACCOUNT names, for BROKER_JUDGE_MODEL_AUDIENCE.
func model(cfg judgeconfig.Replay) judge.Model {
	account := ciphertoken.NewGoogleAccount(cfg.ModelAudience)
	account.ServiceAccount = cfg.ModelAccount
	return judge.NewModel(cfg.ModelURL, cfg.Model, cfg.ModelProtocol, account)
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
