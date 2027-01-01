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
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
)

const eventsWaitMaxDeadline = 24 * time.Hour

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
		Long: "Read Envoy's notification stream from --since and print, as one line of JSON, the first envelope on --subject whose payload matches every --match and --contains.\n" +
			"--subject is a subject under notifications.github.; * and > stand for whole tokens. A kind a subscriber gets only by naming it, such as ci, is read only where the subject names it.\n" +
			"--since is an RFC 3339 time at most 24h back, compared with the time Envoy stored each event, inclusive: an event stored between your write and this wait is returned.\n" +
			"--match FIELD=VALUE takes a dotted path of payload keys whose string, number or boolean reads VALUE. --contains FIELD=TEXT takes one whose string holds TEXT.\n" +
			"The wait sends no request to GitHub. The deadline defaults to 10m and accepts up to 24h. Envoy credential expiry can end the wait sooner.\n" +
			"Exit 0: matched. Exit 1: Envoy or delivery error. Exit 2: invalid arguments. Exit 3: deadline, with deadline on standard output. Exit 130: interrupted.",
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
	if deadline <= 0 || deadline > eventsWaitMaxDeadline {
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

// runEventsWait asks the listener's event wait (listenerwire.EventWaitPath) and checks its answer
// against the wait before printing it. It reaches Envoy alone.
func runEventsWait(ctx context.Context, wait listenerwire.EventWait, stdout, stderr io.Writer) int {
	end := func(err error, message string) int {
		code := 1
		switch err {
		case context.DeadlineExceeded:
			fmt.Fprintln(stdout, "deadline")
			message, code = "no matching event before the deadline", 3
		case context.Canceled:
			message, code = "wait interrupted", 130
		}
		fmt.Fprintf(stderr, "legion events wait: %s on %s\n", message, wait.Subject)
		return code
	}
	endpoint, err := url.Parse(os.Getenv("ENVOY_URL"))
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		fmt.Fprintln(stderr, "legion events wait: ENVOY_URL must name the Envoy listener")
		return 1
	}
	endpoint = endpoint.JoinPath(listenerwire.EventWaitPath)
	waitCtx, cancel := context.WithTimeout(ctx, wait.Timeout)
	defer cancel()
	waitUntil, _ := waitCtx.Deadline()
	wait.Deadline = waitUntil
	endpoint.RawQuery = wait.Query().Encode()
	req, err := http.NewRequestWithContext(waitCtx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		fmt.Fprintln(stderr, "legion events wait: invalid Envoy request")
		return 1
	}
	if err := authorizeGhWait(req); err != nil {
		return end(waitCtx.Err(), err.Error())
	}
	if err := waitCtx.Err(); err != nil {
		return end(err, "Envoy event wait connection failed")
	}
	wait.Timeout = time.Until(waitUntil)
	if wait.Timeout <= 0 {
		return end(context.DeadlineExceeded, "")
	}
	req.URL.RawQuery = wait.Query().Encode()
	replyCtx, stopReply := context.WithDeadline(ctx, waitUntil.Add(ghWaitReplyGrace))
	defer stopReply()
	req = req.WithContext(replyCtx)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return end(waitCtx.Err(), "Envoy event wait connection failed")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusRequestTimeout {
		return end(context.DeadlineExceeded, "")
	}
	if response.StatusCode != http.StatusOK {
		var problem listenerwire.APIError
		_ = json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&problem)
		switch {
		case response.StatusCode == http.StatusBadRequest:
			fmt.Fprintf(stderr, "legion events wait: Envoy refused the wait: %s\n", problem.Error)
			return 2
		case response.StatusCode == http.StatusUnauthorized && problem.Code == listenerwire.CheckWaitCredentialExpired:
			return end(ctx.Err(), "Envoy credentials expired while waiting")
		}
		status := fmt.Sprintf("HTTP %d", response.StatusCode)
		if problem.Error != "" {
			status += ": " + problem.Error
		}
		return end(ctx.Err(), "Envoy event wait unavailable ("+status+")")
	}
	if !time.Now().Before(waitUntil) {
		stopReply()
		return end(context.DeadlineExceeded, "")
	}
	stopRead := context.AfterFunc(waitCtx, stopReply)
	defer stopRead()
	body, err := io.ReadAll(io.LimitReader(response.Body, listenerwire.EventWaitMaxPayload+1))
	if !time.Now().Before(waitUntil) {
		return end(context.DeadlineExceeded, "")
	}
	if err != nil {
		return end(waitCtx.Err(), "Envoy event wait closed before sending the event")
	}
	body = bytes.TrimSpace(body)
	envelope, err := listenerwire.DecodeEnvelope(body)
	if err != nil || len(body) > listenerwire.EventWaitMaxPayload || !wait.Matches(envelope) {
		return end(ctx.Err(), "Envoy returned no matching event")
	}
	if _, err := fmt.Fprintln(stdout, string(body)); err != nil {
		fmt.Fprintln(stderr, "legion events wait: could not write the event")
		return 1
	}
	return 0
}
