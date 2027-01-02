package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/signinlog"
)

const compareMargin = 30 * time.Second

const compareUsage = `usage: envoy-admin hub compare --cipher <file> --judge <file> [flags]
  --cipher <file>   Cipher's log: a JSON object in each line, as a pod writes
                    it, or the array of "gcloud logging read --format=json".
  --judge <file>    The log of envoy-login, in either form.
  --paths <paths>   The paths that the stack lets sessions in on, as
                    BROKER_NATS_PATHS_LET_IN has them: legacy,native (the
                    default) or legacy. Leave it out where
                    BROKER_NATIVE_NATS_URLS is set too, and give native where
                    BROKER_NATS_URLS names the new servers alone.
  --expect <file>   More names that have to sign in, a "<name> <user>" in each
                    line, such as a service that is started by hand.

It compares what the two programs decided about the same sign-ins at the NATS
hub, during the time that both logs cover, less 30 seconds at each end. It
calls no server.
Exit codes: 0 no difference, 1 a difference, 2 usage, a file that cannot be
read or no time in common, 3 no difference, but too little was compared.
`

func hubCommand(args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, compareUsage)
		return signinlog.ExitUnread
	}
	if len(args) == 0 || args[0] != "compare" {
		return wrong("name the hub command compare")
	}
	flags := flag.NewFlagSet("envoy-admin hub compare", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cipherFile := flags.String("cipher", "", "Cipher's log")
	judgeFile := flags.String("judge", "", "the log of envoy-login")
	paths := flags.String("paths", "legacy,native", "the paths that the stack lets sessions in on")
	expectFile := flags.String("expect", "", "more names that have to sign in")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, compareUsage)
			return signinlog.ExitSame
		}
		return wrong("a flag or its value cannot be read")
	}
	if why := emptyFlag(flags); why != "" {
		return wrong(why)
	}
	if *cipherFile == "" || *judgeFile == "" || flags.NArg() > 0 {
		return wrong("--cipher and --judge are required, and nothing stands beside the flags")
	}
	var expected []signinlog.Who
	switch *paths {
	case "legacy,native", "legacy", "native":
		for path := range strings.SplitSeq(*paths, ",") {
			expected = append(expected, signinlog.SessionOn(path))
		}
	default:
		return wrong("--paths takes legacy,native, legacy or native")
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
