// packages/envoy/cmd/cipher/pending_join.go
//
// The use form's ask beside a request already pending for one of its names. The broker keeps at
// most one pending request for each name of an enrollment, and every session of one person's
// sign-in on a machine signs with that sign-in's one enrollment. The use form asks the broker
// before anything else, and the broker answers the ask in this order (requests.Machine.Create): a
// live grant of the same names, target and lifetime; else the pending request of the same names,
// target and lifetime, which it joins the ask to; else, while a pending request holds one of the
// names, a REQUEST_PENDING refusal naming that request. So a live grant serves the command before
// any pending request does, and a request of another lifetime never decides the command. On that
// refusal the use form asks nothing more until the request it names is decided, and then asks for
// its own.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"time"
)

// pendingRequest is a request the broker refused the use form's ask over (REQUEST_PENDING): its id,
// and its status when the command read it.
type pendingRequest struct {
	id     string
	status RequestStatus
}

// pendingRequestWords is how the broker's REQUEST_PENDING names the pending request in its
// sentence (requests.Machine.Create), the one place its answer names it; the id is a request id of
// the broker's shape (brokerIDShape).
var pendingRequestWords = regexp.MustCompile(`\brequest ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) is still pending\b`)

// pendingRequestOf is the id of the request err, an answer to POST /v1/requests, names as the
// pending request it was refused over (409 REQUEST_PENDING), and false for any other answer and for
// a refusal whose sentence names none.
func pendingRequestOf(err error) (string, bool) {
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.said == nil {
		return "", false
	}
	match := pendingRequestWords.FindStringSubmatch(*refusal.said)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// refusedOver is request id, which the broker refused the use form's ask over, as the command
// reads it, and false where it cannot be read. A request still pending is recorded for the
// sign-in's renewer (keepPending), which keeps the enrollment while it waits.
func refusedOver(ctx context.Context, c *client, signer Signer, id string, stderr io.Writer) (pendingRequest, bool) {
	status, _, err := c.GetRequest(ctx, signer, id, 0)
	if err != nil {
		return pendingRequest{}, false
	}
	if status.State == "pending" {
		keepPending(signer, id, stderr)
	}
	return pendingRequest{id: id, status: status}, true
}

// askEnd is how the use form's ask ended: with a request to go on with, or said and over, the
// command to exit 1 or exitPending.
type askEnd int

const (
	askGoesOn askEnd = iota
	askRefused
	askStillWaiting
)

// waited is the request the use form's ask and wait ended on, as cmdExec reads it: its id and the
// id as the lines print it (idWords), its state, grant and broker's detail, and the last status
// poll's failure where the reads were failing when --wait ran out (awaitDecision).
type waited struct {
	requestID, shownID, state string
	grantID, detail           *string
	pollErr                   error
}

// askAndWait asks for names and locations (askOrWait), and waits up to wait for the decision of
// the request the broker answered with: the command's own, or the pending request of the same
// names, target and lifetime that the broker joined the ask to. A joined request that comes back
// expired or cancelled was no person's answer to it: a pending request past its deadline still
// reads as pending until the sweep expires it, and its session may cancel it. The command then
// asks once for its own request, under the same --wait.
func askAndWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, wait time.Duration, src func() source, stderr io.Writer) (waited, askEnd) {
	w := &waitClock{wait: wait}
	for retried := false; ; retried = true {
		result, end := askOrWait(ctx, c, signer, names, locations, reason, ttl, w, src, stderr)
		if end != askGoesOn {
			return waited{}, end
		}
		if err := grantedLifetime(ctx, c, signer, result, ttl); err != nil {
			fmt.Fprintf(stderr, "agent-secrets: %s; nothing was run\n", refusalText(src(), err))
			return waited{}, askRefused
		}
		joined := result.Coalesced
		got := waited{requestID: result.RequestID, shownID: idWords(c.baseURL, result.RequestID), state: result.State, grantID: result.GrantID, detail: result.Detail}
		if got.state == "pending" {
			if joined {
				fmt.Fprintf(stderr, "agent-secrets: request %s to %s, made earlier under this broker identity, asks for the same secrets, --target and --ttl, so the broker joined this command to it\n", got.shownID, src())
			}
			reportPending(stderr, c.baseURL, got.shownID, result.Approver, result.ApproveURL, result.JudgeDeciding, wait, src())
			keepPending(signer, got.requestID, stderr)
			// A renewer killed while the command waits is started again within a second: the
			// request waits on the enrollment, which nothing else renews while no other command
			// runs.
			stopWatch := watchRenewer(signer)
			status, failed, err := awaitDecision(ctx, c, signer, got.requestID, got.shownID, result.JudgeDeciding, w.deadline(), src, stderr)
			stopWatch()
			if err != nil {
				refuse(stderr, "agent-secrets", src(), err)
				return waited{}, askRefused
			}
			got.state, got.grantID, got.detail, got.pollErr = status.State, status.GrantID, status.Detail, failed
		}
		if !joined || retried || (got.state != "expired" && got.state != "cancelled") {
			return got, askGoesOn
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", got.shownID, src(), got.state)
	}
}

// askOrWait answers the broker's answer to the command's POST /v1/requests for names and
// locations: a live grant, the command's own request, or the pending request the broker joined the
// ask to. While a request that holds one of names and asks for anything else waits for a
// decision, the broker refuses the ask REQUEST_PENDING naming it; the command then asks nothing
// more until that request is decided (waitBehind), and asks again.
func askOrWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, w *waitClock, src func() source, stderr io.Writer) (RequestResult, askEnd) {
	// waitedOut is each request the command has waited out: a refusal that names one of them
	// again is refused as it came, so a broker that answers otherwise than the requests it reads
	// never keeps the command asking.
	var waitedOut []string
	for {
		asked, _, err := c.CreateRequest(ctx, signer, names, reason, ttl, requestSessionID(), locations)
		if err == nil {
			return asked, askGoesOn
		}
		var blocker pendingRequest
		found := false
		if id, pending := pendingRequestOf(err); pending && !slices.Contains(waitedOut, id) {
			blocker, found = refusedOver(ctx, c, signer, id, stderr)
		}
		if !found {
			refuse(stderr, "agent-secrets", src(), err)
			return RequestResult{}, askRefused
		}
		waitedOut = append(waitedOut, blocker.id)
		if end := waitBehind(ctx, c, signer, blocker, w, src, stderr); end != askGoesOn {
			return RequestResult{}, end
		}
	}
}

// waitBehind waits for the decision of blocker, a request the broker refused the command's ask
// over: it holds one of the command's names and asks for other names, another target or another
// lifetime, so its grant is not one the command may run on and its denial may be of another name.
// The command asks nothing meanwhile, and says so. It answers askGoesOn once the request is
// decided, for the command to ask for its own; else how the command ends, where --wait ran out
// first or a read was refused.
func waitBehind(ctx context.Context, c *client, signer Signer, blocker pendingRequest, w *waitClock, src func() source, stderr io.Writer) askEnd {
	shownID := idWords(c.baseURL, blocker.id)
	status := blocker.status
	var pollErr error
	if status.State == "pending" {
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s holds one or more of these secrets, asks for other secrets, another --target or another --ttl, and is waiting for approval; this command asks for its own once it is decided, waiting up to %s\n", shownID, src(), w.wait)
		fmt.Fprintf(stderr, "agent-secrets: %s\n", waitingOn(c.baseURL, status.Approver, status.ApproveURL, status.JudgeDeciding))
		stopWatch := watchRenewer(signer)
		var err error
		status, pollErr, err = awaitDecision(ctx, c, signer, blocker.id, shownID, status.JudgeDeciding, w.deadline(), src, stderr)
		stopWatch()
		if err != nil {
			refuse(stderr, "agent-secrets", src(), err)
			return askRefused
		}
	}
	if status.State == "pending" {
		if pollErr != nil {
			fmt.Fprintf(stderr, "agent-secrets: the wait for request %s to %s ran out while its status could not be read: %v; no new request was made and nothing was run. %s\n", shownID, src(), pollErr, statusHint(c.baseURL, blocker.id))
			return askStillWaiting
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s, which holds one or more of these secrets, is still waiting for approval; no new request was made and nothing was run. %s\n", shownID, src(), statusHint(c.baseURL, blocker.id))
		return askStillWaiting
	}
	fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", shownID, src(), c.baseURL.Words(status.State))
	return askGoesOn
}
