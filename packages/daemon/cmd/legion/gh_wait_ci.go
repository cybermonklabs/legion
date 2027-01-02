package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

func runGhWaitCI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("legion gh wait-ci", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: legion gh wait-ci --repo OWNER/REPO --pr NUMBER --sha SHA [--timeout DURATION]")
		fmt.Fprintln(stderr, "Wait for an Envoy check settlement and print its JSON. Use the full head SHA and the repository spelling from GitHub.")
		fmt.Fprintln(stderr, "The timeout defaults to 10m and accepts up to 24h. Envoy credential expiry can end the wait sooner.")
		fmt.Fprintln(stderr, "When Envoy already holds the most open waits it serves, the command waits the Retry-After it answers and asks Envoy again, until the timeout; it asks GitHub nothing.")
		fmt.Fprintln(stderr, "Exit 0: settled. Exit 1: Envoy or delivery error. Exit 2: invalid arguments. Exit 3: checks cancelled. Exit 4: deadline. Exit 130: interrupted.")
	}
	repo := flags.String("repo", "", "GitHub repository")
	pr := flags.String("pr", "", "pull request number")
	sha := flags.String("sha", "", "full head SHA")
	timeout := flags.Duration("timeout", 10*time.Minute, "maximum time to wait")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	wait := listenerwire.CheckWait{Repo: *repo, PR: *pr, SHA: strings.ToLower(*sha), Timeout: *timeout}
	if flags.NArg() != 0 || !wait.Valid() {
		flags.Usage()
		return 2
	}
	return envoyLongPoll{
		command:    "legion gh wait-ci",
		path:       listenerwire.CheckWaitPath,
		timeout:    wait.Timeout,
		maxPayload: listenerwire.CheckWaitMaxPayload,
		query: func(left time.Duration, deadline time.Time) url.Values {
			wait.Timeout, wait.Deadline = left, deadline
			return wait.Query()
		},
		full:             envoyWaitFull,
		about:            fmt.Sprintf("%s #%s at %s", wait.Repo, wait.PR, wait.SHA),
		end:              func(err error, message string) int { return ghWaitEnd(err, wait, stderr, message) },
		connectionFailed: "Envoy subscription connection failed",
		closedEarly:      "Envoy subscription closed before sending the result",
		noMatch:          "Envoy returned no matching settlement",
		refused: func(status int, body io.Reader) int {
			if status == http.StatusRequestTimeout {
				fmt.Fprintf(stderr, "legion gh wait-ci: timed out waiting for %s #%s at %s\n", wait.Repo, wait.PR, wait.SHA)
				return 4
			}
			if status == http.StatusUnauthorized {
				var problem listenerwire.APIError
				if json.NewDecoder(io.LimitReader(body, 4<<10)).Decode(&problem) == nil &&
					problem.Code == listenerwire.CheckWaitCredentialExpired {
					return ghWaitEnd(ctx.Err(), wait, stderr, "Envoy credentials expired while waiting")
				}
			}
			return ghWaitEnd(ctx.Err(), wait, stderr, fmt.Sprintf("Envoy subscription unavailable (HTTP %d)", status))
		},
		match: func(body []byte) func() int {
			settlement, ok := wait.Match(body)
			if !ok {
				return nil
			}
			return func() int {
				if _, err := fmt.Fprintln(stdout, string(bytes.TrimSpace(body))); err != nil {
					fmt.Fprintln(stderr, "legion gh wait-ci: could not write the settlement")
					return 1
				}
				if settlement.Cancelled.Count > 0 {
					fmt.Fprintf(stderr, "legion gh wait-ci: checks cancelled for %s #%s at %s\n", wait.Repo, wait.PR, wait.SHA)
					return 3
				}
				return 0
			}
		},
	}.run(ctx, stderr)
}

func ghWaitEnd(err error, wait listenerwire.CheckWait, stderr io.Writer, message string) int {
	code := 1
	switch err {
	case context.DeadlineExceeded:
		message, code = "timed out waiting for settlement", 4
	case context.Canceled:
		message, code = "wait interrupted", 130
	}
	fmt.Fprintf(stderr, "legion gh wait-ci: %s for %s #%s at %s\n", message, wait.Repo, wait.PR, wait.SHA)
	return code
}
