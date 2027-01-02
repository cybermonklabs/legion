package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/hubend"
	"github.com/sjawhar/envoy/natscred"
)

const compareMargin = 30 * time.Second

const compareUsage = `usage: envoy-admin hub compare --cipher <file> --judge <file> [flags]
  --cipher <file>   Cipher's log: a JSON object in each line, as a pod writes
                    it, or the array of "gcloud logging read --format=json".
  --judge <file>    The log of envoy-login, in either form.
  --paths <paths>   The paths that the stack lets sessions in on, as
                    BROKER_NATS_PATHS_LET_IN has them: legacy,native (the
                    default) or legacy.
  --expect <file>   More names that have to sign in, a "<name> <user>" in each
                    line, such as a service that is started by hand.

It compares what the two programs decided about the same sign-ins at the NATS
hub, during the time that both logs cover, less 30 seconds at each end. It
calls no server.
Exit codes: 0 no difference, 1 a difference, 2 usage, a file that cannot be
read or no time in common, 3 no difference, but too little was compared.
`

const endUsage = `usage: envoy-admin hub end --pod <uid> [flags]
       envoy-admin hub end --account <account> [flags]
  --pod <uid>           The pod that ends for ever, by its metadata.uid.
  --account <account>   The account whose tokens end, each one that was made up
                        to now: google:<email> for a Google service account, or
                        the whole ARN of an AWS role.
  --reason <why>        Why, which is stored with the end (required).
  --cipher-url <url>    The secrets broker that signs connections in at the hub
                        (required). Not one that does not cut connections, such
                        as cipherd: it answers cut_off.
  --login-url <url>     The login of the hub, where the stack has it as a
                        program of its own. Its port has no TLS, so name what
                        stands in front of it with https, or forward the port
                        to this machine and name http://127.0.0.1:<port>.
  --without-cipher      The stack has no secrets broker, so the hub's half alone
                        is the whole end. It goes with --login-url, in place of
                        --cipher-url.
  --token-file <path>   The operator's platform identity token (required). It
                        goes to these two addresses and nowhere else.

The end is stored in two halves, for the routes of the broker and for the hub.
The last line says "out" only where an answer proves each of them. The command
sends the end once to each address, and you send it again.
Repeat the end of an account within two hours at most: a later one also ends
the tokens that were made in between. An ended pod goes on running, so delete
it too.
Exit codes: 0 out, 1 not out and the same command does not help, 2 usage,
75 not out yet.
`

func hubCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "compare":
			return hubCompare(args[1:], stdout, stderr)
		case "end":
			return hubEnd(ctx, args[1:], stdout, stderr)
		}
	}
	fmt.Fprintf(stderr, "envoy-admin: name the hub command compare or end\n%s", usage)
	return hubend.ExitUsage
}

func hubEnd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, endUsage)
		return hubend.ExitUsage
	}
	flags := flag.NewFlagSet("envoy-admin hub end", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var end hubend.End
	var at hubend.Programs
	var tokenFile string
	flags.StringVar(&end.PodUID, "pod", "", "the pod that ends")
	flags.StringVar(&end.Account, "account", "", "the account whose tokens end")
	flags.StringVar(&end.Reason, "reason", "", "why")
	flags.StringVar(&at.Cipher, "cipher-url", "", "the secrets broker's URL")
	flags.StringVar(&at.Login, "login-url", "", "the login program's URL")
	flags.BoolVar(&end.WithoutCipher, "without-cipher", false, "the stack has no secrets broker")
	flags.StringVar(&tokenFile, "token-file", "", "the operator's token file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, endUsage)
			return hubend.ExitOut
		}
		return wrong("a flag or its value cannot be read")
	}
	switch {
	case flags.NArg() > 0:
		return wrong("nothing stands beside the flags")
	case (end.PodUID == "") == (end.Account == ""):
		return wrong("--pod or --account is required, and not both")
	case end.WithoutCipher && (at.Cipher != "" || at.Login == ""):
		return wrong("--without-cipher goes with --login-url, in place of --cipher-url")
	case strings.TrimSpace(end.Reason) == "" || at.Cipher == "" && !end.WithoutCipher || tokenFile == "":
		return wrong("--reason, --cipher-url and --token-file are required")
	}
	if at.Cipher != "" {
		if err := hubend.CheckAddress(at.Cipher); err != nil {
			return wrong("--cipher-url: " + err.Error())
		}
	}
	if at.Login != "" {
		if err := hubend.CheckAddress(at.Login); err != nil {
			return wrong("--login-url: " + err.Error())
		}
	}
	token := natscred.ServiceFile(tokenFile, "--token-file")
	if _, err := token.Read(); err != nil {
		return wrong(err.Error())
	}
	text, code := hubend.Run(ctx, end, at, token).Told(end, at)
	fmt.Fprint(stdout, text)
	return code
}

func hubCompare(args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, compareUsage)
		return signinlog.ExitUnread
	}
	flags := flag.NewFlagSet("envoy-admin hub compare", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cipherFile := flags.String("cipher", "", "Cipher's log")
	judgeFile := flags.String("judge", "", "the log of envoy-login")
	paths := flags.String("paths", "legacy,native", "the paths that the stack lets sessions in on")
	expectFile := flags.String("expect", "", "more names that have to sign in")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, compareUsage)
			return signinlog.ExitSame
		}
		return wrong("a flag or its value cannot be read")
	}
	if *cipherFile == "" || *judgeFile == "" || flags.NArg() > 0 {
		return wrong("--cipher and --judge are required, and nothing stands beside the flags")
	}
	expected := []signinlog.Who{signinlog.SessionOn("legacy")}
	switch *paths {
	case "legacy":
	case "legacy,native":
		expected = append(expected, signinlog.SessionOn("native"))
	default:
		return wrong("--paths takes legacy,native or legacy")
	}
	failed := func(err error) int {
		fmt.Fprintln(stderr, "envoy-admin:", err)
		return signinlog.ExitUnread
	}
	if *expectFile != "" {
		named, err := os.ReadFile(*expectFile)
		if err != nil {
			return failed(err)
		}
		for line := range strings.Lines(string(named)) {
			words := strings.Fields(line)
			if len(words) == 0 {
				continue
			}
			if len(words) != 2 {
				return failed(fmt.Errorf("%s: %q is no name with its user", *expectFile, strings.TrimSpace(line)))
			}
			expected = append(expected, signinlog.Who{Name: words[0], User: words[1]})
		}
	}
	cipher, err := readLog(*cipherFile, signinlog.Cipher)
	if err != nil {
		return failed(err)
	}
	judge, err := readLog(*judgeFile, signinlog.Judge)
	if err != nil {
		return failed(err)
	}
	comparison, err := signinlog.Compare(cipher, judge, expected, compareMargin)
	if err != nil {
		return failed(err)
	}
	fmt.Fprint(stdout, comparison.Text())
	return comparison.Code()
}

func readLog(name, program string) (signinlog.Log, error) {
	file, err := os.Open(name)
	if err != nil {
		return signinlog.Log{}, err
	}
	defer func() { _ = file.Close() }()
	log, err := signinlog.ReadLog(file, program)
	if err != nil {
		return signinlog.Log{}, fmt.Errorf("%s: %w", name, err)
	}
	return log, nil
}
