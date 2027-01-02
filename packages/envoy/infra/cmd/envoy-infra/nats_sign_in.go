package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

const natsSignInTimeout = 10 * time.Second

func natsSignInUsage(stderr io.Writer) {
	stderrf(stderr, "usage: envoy-infra nats-sign-in --nats <URL>[,<URL>...] --user <user> --token-file <path>\n")
}

func runNATSSignIn(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("nats-sign-in", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("nats", "", "")
	user := flags.String("user", "", "")
	tokenFile := flags.String("token-file", "", "")
	if err := flags.Parse(args); err != nil {
		natsSignInUsage(stderr)
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		stderrf(stderr, "envoy-infra nats-sign-in: %v\n", err)
		return 2
	}
	urls, err := natsSignInSettings(flags.Args(), *servers, *user, *tokenFile)
	if err != nil {
		natsSignInUsage(stderr)
		stderrf(stderr, "envoy-infra nats-sign-in: %v\n", err)
		return 2
	}
	token, err := natscred.ServiceFile(*tokenFile, "--token-file").Read()
	if err != nil {
		stderrf(stderr, "envoy-infra nats-sign-in: %v\n", err)
		return 1
	}
	conn, err := nats.Connect(strings.Join(urls, ","), nats.UserInfo(*user, token), nats.Timeout(natsSignInTimeout), nats.NoReconnect(),
		nats.Name("envoy-infra nats-sign-in"))
	if err != nil {
		stderrf(stderr, "envoy-infra nats-sign-in: NATS did not admit the user %s with the token of %s at %s: %s\n",
			*user, *tokenFile, strings.Join(urls, ","), strings.ReplaceAll(err.Error(), token, "(the token, not echoed)"))
		return 1
	}
	conn.Close()
	if _, err := fmt.Fprintf(stdout, "envoy-infra nats-sign-in: NATS admitted the user %s with the token of %s\n", *user, *tokenFile); err != nil {
		stderrf(stderr, "envoy-infra nats-sign-in: could not print the result: %v\n", err)
		return 1
	}
	return 0
}

func natsSignInSettings(rest []string, servers, user, tokenFile string) ([]string, error) {
	switch {
	case len(rest) > 0:
		return nil, errors.New("the command takes no argument beside its flags")
	case servers == "":
		return nil, errors.New("--nats is required")
	case user == "":
		return nil, errors.New("--user is required")
	case strings.ContainsFunc(user, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return nil, errors.New("--user holds whitespace or a control character")
	case tokenFile == "":
		return nil, errors.New("--token-file is required")
	}
	urls := strings.Split(servers, ",")
	for i, u := range urls {
		switch {
		case strings.TrimSpace(u) == "":
			return nil, fmt.Errorf("--nats URL %d is empty", i)
		case strings.Contains(u, "@"):
			return nil, fmt.Errorf("--nats URL %d carries a user name or password, which the NATS client would present in place of the token (not echoed): give the URL without it", i)
		case strings.ContainsFunc(u, unicode.IsControl):
			return nil, fmt.Errorf("--nats URL %d holds a control character", i)
		}
	}
	return urls, nil
}
