// packages/envoy/cmd/cipher/grant.go
//
// "agent-secrets grant list|revoke": the operator's grants, listed and ended under this machine's
// login (the broker's operator routes, signed by the helper's sign-launcher op), as Dispatch's Live
// grants page lists and ends them. grant list prints each live grant whose recorded approver is the
// operator or a group that lists the operator, and each live grant of a session that acts for the
// operator now. grant revoke ends a grant by its id, as Revoke on that page does, whether or not
// the list shows it. Inside a session, grant revoke is the session's own revoke instead
// (cmdGrantRevoke). groupForms (main.go) dispatches them.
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
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
)

// cmdGrantList implements "grant list": newest first, each live grant on any session whose recorded
// approver is the operator (the model judge's approvals in the operator's stead included) or a group
// that lists the operator, and each live grant of a session that acts for the operator now,
// automatic or approved. Any other grant, such as one whose recorded approver is "anyone" or one
// that records no approver, is listed only through that last relationship. --json prints the
// broker's answer verbatim, the body Dispatch's Live grants page reads.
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
	// The source line goes to stderr, so the table on stdout stays one row per grant for a
	// script. Every SECRETS cell names secrets of this one store, never another CLI's of the
	// same name.
	fmt.Fprintf(stderr, "Every row is a grant from %s.\n", c.source(ctx))
	return 0
}

// grantExpiry is a grant's EXPIRES cell: its expiry in RFC 3339, or session-end for a grant that
// lasts until its session ends. One word, so the table splits on white space.
func grantExpiry(expires *time.Time) string {
	if expires == nil {
		return "session-end"
	}
	return expires.UTC().Format(time.RFC3339)
}

// grantColumns is the table's header: one name for each cell grantRow builds, in that order.
var grantColumns = []string{"GRANT_ID", "SECRETS", "GRANTED", "APPROVER", "DECIDED_BY", "SESSION", "OPERATOR", "EXPIRES"}

// grantRow is one grant's cells, in grantColumns' order, each "-" where the grant carries no
// such value. Each cell is the broker's, so it prints as the broker's address base lets its answer
// print (cipheraddr.Address.Words): as the rule reads it on one line, with the credentials the
// list's request carried redacted (each field is held as redact.RemoteText with the answer's
// record), Go-quoted where a control character in it, a tab among them, would start a line of its
// own or split the cell, and not at all beside an address that carries a credential; the grant
// id, as every id the broker answers prints (idWordsOf), still whole there where it is a UUID the
// address does not hold. A cell of several fields - the secrets, the session - is each field's
// reading joined, read by the rule again as one cell.
//
// APPROVER and DECIDED_BY distinguish the recorded approver from whoever decided the request.
// For a human group approval, APPROVER names the group and DECIDED_BY names the deciding member.
// For a judged grant, APPROVER keeps the record's approver (the secret's owner, or anyone
// for a shared secret), while DECIDED_BY names the judge as "judge:<model id>".
// An automatic grant nobody decided prints "-" under both.
func grantRow(base cipheraddr.Address, g OperatorGrant) []string {
	session := g.Enrollment.Kind.String() + "/" + g.Enrollment.RuntimeID.String()
	if g.Enrollment.Slot != nil {
		session += "/" + g.Enrollment.Slot.String()
	}
	names := make([]string, len(g.Names))
	for i, name := range g.Names {
		names[i] = name.String()
	}
	cells := []string{
		"", strings.Join(names, ","), g.Granted.String(), orDashSaid(g.Approver), orDashSaid(g.DecidedBy),
		session, orDash(g.Enrollment.Operator.String()), grantExpiry(g.ExpiresAt),
	}
	for i, cell := range cells {
		cells[i] = base.Words(cell)
	}
	cells[0] = idWordsOf(base, g.GrantID)
	return cells
}

// orDashSaid is the rule's reading of what field points at (RemoteText.String), or "-" where it
// points at nothing or at no text: a cell the broker's answer leaves null.
func orDashSaid(field *redact.RemoteText) string {
	if field == nil {
		return "-"
	}
	return orDash(field.String())
}

// orDashPtr is what s points at, or "-" where it points at nothing or at no text.
func orDashPtr(s *string) string {
	if s == nil {
		return "-"
	}
	return orDash(*s)
}

// inSession reports whether this process is inside a session: its key dir is a launcher's
// (launcherKeyDir, the rule identity reads it by), or the helper's identity probe answers that it
// is (OK, or NOT_ENROLLED while it is still enrolling). It asks the broker nothing. A process in
// no session — the operator's own shell — is false, and takes the operator route below.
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

// cmdGrantRevoke implements "grant revoke GRANT_ID". Inside a session it is the session's own
// revoke, which `agent-secrets revoke` makes too (revokeAsSession): the broker ends only a grant
// of the enrollment that signs and refuses any other NOT_YOURS, or answers it as an unknown grant
// (NOT_FOUND) when it is a private project's grant the signing session does not name. So a session
// ends the grant its use command was given, and so does every session that signs as the same broker
// identity, such as each session of a person who ran `agent-secrets login`. Outside a session it is the
// operator's revoke, as Dispatch's Live grants page does it: the operator's revoke of a grant a
// session got automatically also withholds those secrets from that session, so it asks before it
// gets them again. One run never tries both routes.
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
	if inSession(keyDir()) {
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
	fmt.Fprintf(stdout, "revoked %s at %s\n", grantID, brokerSource(base))
	return 0
}

// grantRevokeInSession is grant revoke inside a session: the session's own revoke, with
// NOT_YOURS named for a reader and no operator route tried after it, so a session can never end
// another broker identity's grant by falling through to the operator's revoke.
func grantRevokeInSession(form, grantID string, stdout, stderr io.Writer) int {
	prefix := "agent-secrets " + form
	c, failed, err := revokeAsSession(grantID, stderr)
	var broker *apiError
	switch {
	case failed != nil:
		return sessionFailed(stderr, prefix, failed)
	case err == nil:
		fmt.Fprintf(stdout, "revoked %s at %s\n", grantID, brokerSource(c.baseURL))
		return 0
	case errors.As(err, &broker) && broker.hasCode("NOT_YOURS"):
		fmt.Fprintf(stderr, "%s: grant %s was given to another broker identity (enrollment) than the one this process signs as; its holder ends it, or its operator from their own shell (agent-secrets grant revoke %s), or its approver on Dispatch's Live grants page\n", prefix, grantID, grantID)
		return 1
	default:
		refuse(stderr, prefix, c.source(context.Background()), err)
		return 1
	}
}
