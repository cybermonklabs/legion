package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
)

func projectRescheduleCheck(c *projectCall) clicmd.Action {
	issue := c.flags.String("issue", "", "issue key (required)")
	opened := c.flags.String("opened-at", "", "the check's openedAt from legion state --json, in RFC 3339 format (required)")
	looks := c.flags.Int("looks", -1, "the check's completed look count from legion state --json (required)")
	wake := c.flags.String("wake-at", "", "an earlier wake in RFC 3339 format, at least one minute from now (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file", "issue", "opened-at", "wake-at"); !ok {
			return code
		}
		if *looks < 0 {
			return clicmd.Refuse(c.cmd, "--looks must name the completed look count")
		}
		openedAt, err := time.Parse(time.RFC3339Nano, *opened)
		if err != nil {
			return clicmd.Refuse(c.cmd, "--opened-at must be an RFC 3339 timestamp")
		}
		wakeAt, err := time.Parse(time.RFC3339Nano, *wake)
		if err != nil {
			return clicmd.Refuse(c.cmd, "--wake-at must be an RFC 3339 timestamp")
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		print := printCheckReschedule
		if *c.asJSON {
			print = writeAnswer
		}
		return c.operatorCall.send(ctx, op, http.MethodPost, api.OperatorCheckRescheduleRoute,
			api.OperatorCheckRescheduleRequest{Issue: *issue, OpenedAt: openedAt, Looks: looks, WakeAt: wakeAt}, print)
	}
}

func printCheckReschedule(w io.Writer, answer []byte) error {
	var result api.CheckRescheduleResponse
	if err := decodeAnswer(answer, &result); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "next production check wake at %s\n", result.WakeAt.Format(time.RFC3339Nano))
	return err
}
