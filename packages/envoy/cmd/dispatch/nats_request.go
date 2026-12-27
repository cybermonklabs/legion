package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
)

const natsRequestUsage = `usage: envoy-dispatch nats-request --subject SUBJECT --timeout DURATION
Sends the bytes on standard input as one request to the role service, and prints the answer.
SUBJECT is envoy.roles.v1.send.dispatch.CALLER or envoy.roles.v1.read.dispatch.CALLER, where CALLER is one subject token.
The command refuses every other subject before it connects.
Connects to NATS as the server does: NATS_URLS or envoy.json, the server's NATS credential settings and DISPATCH_INBOX_PREFIX.
An answer is one line of JSON on standard output: reply_subject, subject, headers and body_base64.
Exit codes: 0 answered, 1 no answer (standard error gives the reason and the reply_subject), 2 refused before a connection.
`

type natsRequestAnswer struct {
	ReplySubject string              `json:"reply_subject"`
	Subject      string              `json:"subject"`
	Headers      map[string][]string `json:"headers"`
	Body         string              `json:"body_base64"`
}

func natsRequest(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	return runNATSRequest(ctx, args, env, os.Stdin, out, errOut)
}

func runNATSRequest(ctx context.Context, args []string, env settingValues, stdin io.Reader, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("nats-request", flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() { fmt.Fprint(errOut, natsRequestUsage) }
	subject := flags.String("subject", "", "")
	timeout := flags.Duration("timeout", 0, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *subject == "" || *timeout <= 0 {
		fmt.Fprint(errOut, "nats-request: give --subject, and --timeout above 0\n", natsRequestUsage)
		return 2
	}
	inboxPrefix, err := dispatchInboxPrefix(env)
	if err != nil {
		fmt.Fprintf(errOut, "nats-request: %v\n", err)
		return 2
	}
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(errOut, "nats-request: load NATS configuration: %v\n", err)
		return 2
	}
	roles, err := envoybus.ConnectRoleService("dispatch-nats-request", envoyConfig.Envoy.NatsURLs, env.lookup, inboxPrefix, *subject)
	if err != nil {
		fmt.Fprintf(errOut, "nats-request: %v\n", err)
		return 2
	}
	defer roles.Close()
	body, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(errOut, "nats-request: read the request from standard input: %v\n", err)
		return 1
	}
	wait, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	answer, err := roles.Request(wait, body)
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("timeout: no answer within %s: %w", *timeout, err)
	}
	if err != nil {
		fmt.Fprintf(errOut, "nats-request: %v\n", err)
		return 1
	}
	if err := json.NewEncoder(out).Encode(natsRequestAnswer{
		ReplySubject: answer.ReplySubject, Subject: answer.Subject, Headers: answer.Headers,
		Body: base64.StdEncoding.EncodeToString(answer.Body),
	}); err != nil {
		fmt.Fprintf(errOut, "nats-request: write the answer: %v\n", err)
		return 1
	}
	return 0
}
