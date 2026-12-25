package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
)

const (
	podReleaseConfirmationRoute = "/legion/v1/operator/issues/pod-release-confirmation"
	podReleaseRecordsRoute      = "/legion/v1/operator/issues/pod-release-records"
)

func newIssueConfirmPodReleaseCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "confirm-pod-release <issue> --pod-uid <uid> --reason <text> --operator-token-file <file>",
		Short: "record a person's confirmation that the workspace of an issue pod no path can read may go",
		Args:  exactWords(1, "the issue"),
	}
	c := newOperatorCall(cmd, "file holding the operator bearer the daemon's operator_token_file names (required)", stdout, stderr)
	pod := c.flags.String("pod-uid", "", "the exact uid of the pod the daemon keeps, as its notice names it (required)")
	reason := c.flags.String("reason", "", "why the workspace may go: the record keeps it (required)")
	person := c.flags.String("confirmed-by", "", "the person who confirmed that the workspace may go (default: the record names operator)")
	source := c.flags.String("source", "", "the reference to that person's word, such as the answered Dispatch ask")
	cmd.RunE = podReleaseRun(c, func(issue string) (string, string, any) {
		return http.MethodPost, podReleaseConfirmationRoute, api.OperatorPodReleaseConfirmationRequest{
			Issue: issue, PodUID: *pod, Reason: *reason, ConfirmedBy: *person, Source: *source,
		}
	}, "operator-token-file", "pod-uid", "reason")
	return cmd
}

func newIssuePodReleaseRecordsCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pod-release-records <issue> --operator-token-file <file>",
		Short: "print what the daemon holds of an issue's pods that no path could read, and each person's confirmation",
		Args:  exactWords(1, "the issue"),
	}
	c := newOperatorCall(cmd, "file holding the operator bearer the daemon's operator_token_file names (required)", stdout, stderr)
	cmd.RunE = podReleaseRun(c, func(issue string) (string, string, any) {
		return http.MethodGet, podReleaseRecordsRoute + "?issue=" + url.QueryEscape(issue), nil
	}, "operator-token-file")
	return cmd
}

func podReleaseRun(c *operatorCall, request func(issue string) (method, path string, body any), required ...string) func(*cobra.Command, []string) error {
	asJSON := c.flags.Bool("json", false, "print the daemon's answer as it served it")
	return clicmd.Runs(func(ctx context.Context, args []string) int {
		if code, ok := c.check(required...); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		print := podReleaseRecordsPrinter(args[0])
		if *asJSON {
			print = writeAnswer
		}
		method, path, body := request(args[0])
		if method == http.MethodPost && path == podReleaseConfirmationRoute {
			op.OnSuccess = func(headers http.Header) {
				if warning := headers.Get(api.PodReleaseWarningHeader); warning != "" {
					fmt.Fprintf(c.stderr, "%s: warning: %s\n", c.name(), terminalText(warning))
				}
			}
		}
		return c.send(ctx, op, method, path, body, print)
	})
}

func podReleaseRecordsPrinter(issue string) func(io.Writer, []byte) error {
	return func(w io.Writer, answer []byte) error {
		var records api.PodReleaseRecordsView
		if err := decodeAnswer(answer, &records); err != nil {
			return err
		}
		var lines strings.Builder
		fmt.Fprintf(&lines, "%s: pods that no path could read: %d; confirmations: %d\n",
			issue, len(records.Observations), len(records.Confirmations))
		for _, o := range records.Observations {
			fmt.Fprintf(&lines, "pod %s: no path could read its workspace at %s (%s)\n",
				terminalText(o.PodUID), o.ObservedAt.Format(time.RFC3339), terminalText(o.Operation))
			for _, line := range o.Evidence {
				fmt.Fprintf(&lines, "  evidence: %s\n", terminalText(line))
			}
			if o.LastReadAt != nil {
				fmt.Fprintf(&lines, "  read again at %s, and no path could read it\n", o.LastReadAt.Format(time.RFC3339))
				for _, line := range o.LastEvidence {
					fmt.Fprintf(&lines, "  evidence of that read: %s\n", terminalText(line))
				}
			}
			fmt.Fprintf(&lines, "  architect's notice %s\n", noticeWords(o.ArchitectNotice))
			if o.ControllerNotice.OutboxID != 0 {
				fmt.Fprintf(&lines, "  controller's notice %s\n", noticeWords(o.ControllerNotice))
			}
		}
		for _, c := range records.Confirmations {
			fmt.Fprintf(&lines, "confirmation %d of pod %s: %s confirmed at %s, recorded by %s", c.ID, terminalText(c.PodUID),
				terminalText(c.ConfirmedBy), c.ConfirmedAt.Format(time.RFC3339), pauseActorWords(c.Caller))
			if c.Source != "" {
				fmt.Fprintf(&lines, ", source %s", terminalText(c.Source))
			}
			fmt.Fprintf(&lines, ": %s", terminalText(c.Reason))
			if c.UsedAt != nil {
				fmt.Fprintf(&lines, "; used by %s at %s", terminalText(c.UsedAct), c.UsedAt.Format(time.RFC3339))
			}
			lines.WriteString("\n")
		}
		_, err := io.WriteString(w, lines.String())
		return err
	}
}

func noticeWords(n api.NoReaderNoticeView) string {
	words := fmt.Sprintf("(row %d): ", n.OutboxID)
	switch {
	case n.Outcome != "" && n.DeliveredAt != nil:
		return words + terminalText(n.Outcome) + " at " + n.DeliveredAt.Format(time.RFC3339)
	case n.Outcome != "":
		return words + "ended undelivered: " + terminalText(n.Outcome)
	case n.Queued:
		words += fmt.Sprintf("queued, %d attempts", n.Attempts)
		if n.LastError != "" {
			words += ", last error: " + terminalText(n.LastError)
		}
		if n.NextAt != nil {
			words += ", next attempt at " + n.NextAt.Format(time.RFC3339)
		}
		return words
	default:
		return words + "no longer queued, and no outcome is recorded"
	}
}
