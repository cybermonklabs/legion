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

var pendingRequestWords = regexp.MustCompile(`\brequest ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) is still pending\b`)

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

type askEnd int

const (
	askGoesOn askEnd = iota
	askRefused
	askPolicyStale
	askStillWaiting
)

type waited struct {
	requestID, shownID, state string
	grantID, detail           *string
	pollErr                   error
}

func askAndWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, wait time.Duration, freshGrant bool, src func() source, stderr io.Writer) (waited, askEnd) {
	w := &waitClock{wait: wait}
	for retried := false; ; retried = true {
		result, end := askOrWait(ctx, c, signer, names, locations, reason, ttl, w, freshGrant, src, stderr)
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
				fmt.Fprintf(stderr, "agent-secrets: the broker joined this command to pending request %s to %s\n", got.shownID, src())
			}
			reportPending(stderr, c.baseURL, got.shownID, result.Approver, result.ApproveURL, result.JudgeDeciding, wait, src())
			keepPending(signer, got.requestID, stderr)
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

func askOrWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, w *waitClock, freshGrant bool, src func() source, stderr io.Writer) (RequestResult, askEnd) {
	var waitedOut []string
	for {
		asked, _, err := c.createRequest(ctx, signer, names, reason, ttl, requestSessionID(), locations, createRequestBody{FreshGrant: freshGrant})
		if err == nil {
			return asked, askGoesOn
		}
		id, pending := pendingRequestOf(err)
		if !pending || slices.Contains(waitedOut, id) {
			refuse(stderr, "agent-secrets", src(), err)
			if refusedExit(err) == exitPolicyStale {
				return RequestResult{}, askPolicyStale
			}
			return RequestResult{}, askRefused
		}
		waitedOut = append(waitedOut, id)
		end, read := waitBehind(ctx, c, signer, id, w, src, stderr)
		if !read {
			refuse(stderr, "agent-secrets", src(), err)
			return RequestResult{}, askRefused
		}
		if end != askGoesOn {
			return RequestResult{}, end
		}
	}
}

func waitBehind(ctx context.Context, c *client, signer Signer, id string, w *waitClock, src func() source, stderr io.Writer) (askEnd, bool) {
	status, _, err := c.GetRequest(ctx, signer, id, 0)
	if err != nil {
		return askRefused, false
	}
	shownID := idWords(c.baseURL, id)
	var pollErr error
	if status.State == "pending" {
		keepPending(signer, id, stderr)
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s holds one or more of these secrets, asks for other secrets, another --target or another --ttl, and is waiting for approval; this command asks for its own once it is decided, waiting up to %s\n", shownID, src(), w.wait)
		fmt.Fprintf(stderr, "agent-secrets: %s\n", waitingOn(c.baseURL, status.Approver, status.ApproveURL, status.JudgeDeciding))
		stopWatch := watchRenewer(signer)
		status, pollErr, err = awaitDecision(ctx, c, signer, id, shownID, status.JudgeDeciding, w.deadline(), src, stderr)
		stopWatch()
		if err != nil {
			refuse(stderr, "agent-secrets", src(), err)
			return askRefused, true
		}
	}
	if status.State == "pending" {
		if pollErr != nil {
			fmt.Fprintf(stderr, "agent-secrets: the wait for request %s to %s ran out while its status could not be read: %v; no new request was made and nothing was run. %s\n", shownID, src(), pollErr, statusHint(c.baseURL, id))
			return askStillWaiting, true
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s, which holds one or more of these secrets, is still waiting for approval; no new request was made and nothing was run. %s\n", shownID, src(), statusHint(c.baseURL, id))
		return askStillWaiting, true
	}
	fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", shownID, src(), c.baseURL.Words(status.State))
	return askGoesOn, true
}
