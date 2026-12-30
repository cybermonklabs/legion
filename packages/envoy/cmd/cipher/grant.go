package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/helper"
)

func cmdGrantList(args []string, stdout, stderr io.Writer) int {
	const form = "grant list"
	flagArgs, positional := splitArgs(args, nil)
	flags := newFlagSet(form, stderr)
	asJSON := flags.Bool("json", false, jsonFlag)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, form)
	}
	base, signer, err := machineContext()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
		return exitUsageError
	}
	ctx := context.Background()
	c := newClient(base)
	grants, raw, err := c.OperatorGrants(ctx, signer)
	if err != nil {
		return operatorFail(stderr, form, c.source(ctx), signer.failure, err)
	}
	if *asJSON {
		writeVerbatim(stdout, raw)
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(grantColumns, "\t"))
	for _, g := range grants.Grants {
		fmt.Fprintln(tw, strings.Join(grantRow(c.baseURL, g), "\t"))
	}
	if err := tw.Flush(); err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
		return 1
	}
	fmt.Fprintf(stderr, "Every row is a grant from %s.\n", c.source(ctx))
	return 0
}

func grantExpiry(expires *time.Time) string {
	if expires == nil {
		return "session-end"
	}
	return expires.UTC().Format(time.RFC3339)
}

var grantColumns = []string{"GRANT_ID", "SECRETS", "GRANTED", "APPROVER", "DECIDED_BY", "SESSION", "OPERATOR", "EXPIRES"}

func grantRow(base cipheraddr.Address, g OperatorGrant) []string {
	session := g.Enrollment.Kind + "/" + g.Enrollment.RuntimeID
	if g.Enrollment.Slot != nil {
		session += "/" + *g.Enrollment.Slot
	}
	cells := []string{
		g.GrantID, strings.Join(g.Names, ","), g.Granted, orDashPtr(g.Approver), orDashPtr(g.DecidedBy),
		session, orDash(g.Enrollment.Operator), grantExpiry(g.ExpiresAt),
	}
	for i, cell := range cells {
		cells[i] = base.Words(cell)
	}
	cells[0] = idWords(base, g.GrantID)
	return cells
}

func orDashPtr(s *string) string {
	if s == nil {
		return "-"
	}
	return orDash(*s)
}

func inSession(dir string) bool {
	if launcherKeyDir(clock.Real(), dir) {
		return true
	}
	answer := probeHelper(clock.Real())
	if !answer.answered() {
		return false
	}
	return answer.resp.OK || answer.resp.Code == helper.CodeNotEnrolled
}

func cmdGrantRevoke(args []string, stdout, stderr io.Writer) int {
	const form = "grant revoke"
	flagArgs, positional := splitArgs(args, nil)
	if err := newFlagSet(form, stderr).Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) != 1 {
		fmt.Fprintf(stderr, "agent-secrets %s: exactly one GRANT_ID is required\n", form)
		return exitUsageError
	}
	grantID := positional[0]
	if requestSessionID() != "" || inSession(keyDir()) {
		return grantRevokeInSession(form, grantID, stdout, stderr)
	}
	base, signer, err := machineContext()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
		return exitUsageError
	}
	ctx := context.Background()
	c := newClient(base)
	if err := c.RevokeOperatorGrant(ctx, signer, grantID); err != nil {
		return operatorFail(stderr, form, c.source(ctx), signer.failure, err)
	}
	warnUnendedRecords(stderr, "agent-secrets "+form, grantID)
	fmt.Fprintf(stdout, "revoked %s at %s\n", grantID, brokerSource(base))
	return 0
}

func grantRevokeInSession(form, grantID string, stdout, stderr io.Writer) int {
	prefix := "agent-secrets " + form
	c, failed, err := revokeAsSession(prefix, grantID, stderr)
	var broker *apiError
	switch {
	case failed != nil:
		return sessionFailed(stderr, prefix, failed)
	case err == nil:
		fmt.Fprintf(stdout, "revoked %s at %s\n", grantID, brokerSource(c.baseURL))
		return 0
	case errors.As(err, &broker) && broker.Code == "NOT_YOURS":
		fmt.Fprintf(stderr, "%s: grant %s does not belong to this session; revoke it from the session that requested it, as its operator from their own shell (agent-secrets grant revoke %s), or as its approver on Dispatch's Live grants page\n", prefix, grantID, grantID)
		return 1
	default:
		refuse(stderr, prefix, c.source(context.Background()), err)
		return 1
	}
}
