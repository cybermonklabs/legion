package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
)

func newEventsCommand(stdout, stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "events", Short: "wait for Envoy events of GitHub's lane"},
		newEventsWaitCommand(stdout, stderr),
	)
}

func newEventsWaitCommand(stdout, stderr io.Writer) *cobra.Command {
	var subject, since string
	var match, contains []string
	var deadline time.Duration
	cmd := &cobra.Command{
		Use:   "wait --subject PATTERN --since TIME [--match FIELD=VALUE]... [--contains FIELD=TEXT]... [--deadline DURATION]",
		Short: "print the first Envoy event on a GitHub subject that matches every named field",
		Long: "Read Envoy's stored events from --since and print, as one line of JSON, the first envelope on --subject whose payload matches every --match and --contains.\n" +
			"--subject is a subject under notifications.github.; * and > stand for whole tokens. A kind a subscriber gets only by naming it is read only where the subject names it.\n" +
			"A ci subject that names an event, such as ci.check_run.completed, or ci.>, is read from Envoy's CI copy stream, which holds each CI delivery's copy while Envoy copies them, for the stream's retention (12h as Envoy declares it). " +
			"Where Envoy copies none, the wait ends at its deadline (exit 3), or at once with exit 4 where the copy stream does not exist. A ci subject must name an event and its action, or end in ci.>: Envoy's own ci.repair and ci.receipt lanes carry no GitHub event, and a wait on them is refused (exit 2).\n" +
			"--since is an RFC 3339 time at most 24h back, compared with the time Envoy stored each event, inclusive: an event stored between your write and this wait is returned. Envoy's NATS server clock sets that time, so take --since a few seconds before your write.\n" +
			"--match FIELD=VALUE takes a dotted path of payload keys whose string, number or boolean reads VALUE. --contains FIELD=TEXT takes one whose string holds TEXT.\n" +
			"The wait sends no request to GitHub. The deadline defaults to 10m and accepts up to 24h. Envoy credential expiry can end the wait sooner.\n" +
			"Exit 0: matched, with the envelope on standard output. Exit 1: Envoy or delivery error, where a retry can help (HTTP 5xx or 401, or a failed connection). " +
			"Exit 2: invalid arguments, or the listener refused this wait (HTTP 400, 403 or 404; 404 means the listener has no such route). " +
			"Exit 3: deadline, with deadline on standard output (HTTP 408 or the local deadline). " +
			"Exit 4: the CI copy stream no longer holds every copy since --since, or this Envoy has no CI copy stream (HTTP 410). Exit 130: interrupted.",
		Example: "  legion events wait --subject notifications.github.acme.site.pr.42.comment --match number=42 --contains body=run-1234 --since 2027-01-01T00:00:00Z --deadline 15m",
		Args:    clicmd.NoArguments,
	}
	flags := cmd.Flags()
	flags.StringVar(&subject, "subject", "", "subject pattern under notifications.github.")
	flags.StringVar(&since, "since", "", "earliest time Envoy stored the event, RFC 3339")
	flags.StringArrayVar(&match, "match", nil, "FIELD=VALUE the payload must hold (repeatable)")
	flags.StringArrayVar(&contains, "contains", nil, "FIELD=TEXT whose string must hold TEXT (repeatable)")
	flags.DurationVar(&deadline, "deadline", 10*time.Minute, "maximum time to wait")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		wait, err := eventsWaitOf(subject, since, match, contains, deadline)
		if err != nil {
			return clicmd.UsageError{Err: err}
		}
		if code := runEventsWait(cmd.Context(), wait, stdout, stderr); code != 0 {
			return clicmd.ExitCode(code)
		}
		return nil
	}
	return cmd
}

func eventsWaitOf(subject, since string, match, contains []string, deadline time.Duration) (listenerwire.EventWait, error) {
	start, err := time.Parse(time.RFC3339Nano, since)
	if err != nil {
		return listenerwire.EventWait{}, errors.New("--since needs an RFC 3339 time")
	}
	if deadline <= 0 || deadline > listenerwire.EventWaitMaxTimeout {
		return listenerwire.EventWait{}, errors.New("--deadline must be positive and at most 24h")
	}
	wait := listenerwire.EventWait{Subject: subject, Since: start, Timeout: deadline}
	for _, flag := range []struct {
		name   string
		texts  []string
		fields *[]listenerwire.EventField
	}{{"--match", match, &wait.Match}, {"--contains", contains, &wait.Contains}} {
		for _, text := range flag.texts {
			field, ok := listenerwire.ParseEventField(text)
			if !ok {
				return listenerwire.EventWait{}, fmt.Errorf("%s %q needs FIELD=VALUE", flag.name, text)
			}
			*flag.fields = append(*flag.fields, field)
		}
	}
	if problem := wait.Problem(); problem != "" {
		return listenerwire.EventWait{}, errors.New(problem)
	}
	return wait, nil
}

func runEventsWait(ctx context.Context, wait listenerwire.EventWait, stdout, stderr io.Writer) int {
	end := func(err error, message string) int {
		code := 1
		switch err {
		case context.DeadlineExceeded:
			if reply, err := http.Get("https://api.github.com/rate_limit"); err == nil {
				reply.Body.Close()
			}
			fmt.Fprintln(stdout, "deadline")
			message, code = "no matching event before the deadline", 3
		case context.Canceled:
			message, code = "wait interrupted", 130
		}
		fmt.Fprintf(stderr, "legion events wait: %s on %s\n", message, wait.Subject)
		return code
	}
	return envoyLongPoll{
		command:    "legion events wait",
		path:       listenerwire.EventWaitPath,
		timeout:    wait.Timeout,
		maxPayload: listenerwire.EventWaitMaxPayload,
		query: func(left time.Duration, deadline time.Time) url.Values {
			wait.Timeout, wait.Deadline = left, deadline
			return wait.Query()
		},
		end:              end,
		connectionFailed: "Envoy event wait connection failed",
		closedEarly:      "Envoy event wait closed before sending the event",
		noMatch:          "Envoy returned no matching event",
		refused: func(status int, body io.Reader) int {
			if status == http.StatusRequestTimeout {
				return end(context.DeadlineExceeded, "")
			}
			var problem listenerwire.APIError
			_ = json.NewDecoder(io.LimitReader(body, 4<<10)).Decode(&problem)
			switch status {
			case http.StatusBadRequest:
				fmt.Fprintf(stderr, "legion events wait: Envoy refused the wait: %s\n", problem.Error)
				return 2
			case http.StatusForbidden, http.StatusNotFound:
				refusal := fmt.Sprintf("Envoy refused the wait (HTTP %d)", status)
				if problem.Error != "" {
					refusal += ": " + problem.Error
				}
				fmt.Fprintf(stderr, "legion events wait: %s\n", refusal)
				return 2
			case http.StatusGone:
				_ = exec.Command(os.Getenv("LEGION_GH_PATH"), "api", "rate_limit").Run()
				if problem.Error == "" {
					problem.Error = "the stream no longer holds events from --since"
				}
				fmt.Fprintf(stderr, "legion events wait: %s on %s\n", problem.Error, wait.Subject)
				return 4
			}
			unavailable := fmt.Sprintf("HTTP %d", status)
			if problem.Error != "" {
				unavailable += ": " + problem.Error
			}
			return end(ctx.Err(), "Envoy event wait unavailable ("+unavailable+")")
		},
		match: func(body []byte) func() int {
			body = bytes.TrimSpace(body)
			envelope, err := listenerwire.DecodeEnvelope(body)
			if err != nil || len(body) > listenerwire.EventWaitMaxPayload || !wait.Matches(envelope) {
				return nil
			}
			return func() int {
				_ = exec.Command(os.Getenv("LEGION_GH_PATH"), "api", "rate_limit").Run()
				if _, err := fmt.Fprintln(stdout, string(body)); err != nil {
					fmt.Fprintln(stderr, "legion events wait: could not write the event")
					return 1
				}
				return 0
			}
		},
	}.run(ctx, stderr)
}
