package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

const ttlFlag = "how long the grant lasts, a whole number of seconds such as 2m or 90s; unset, it lasts 15 minutes when any secret is human tier and 12 hours otherwise, or until this session ends when every secret is tagged default-grant=session"

func ttlSeconds(flags *flagSet, ttl time.Duration) (*int, error) {
	if !flagGiven(flags, "ttl") {
		return nil, nil
	}
	if ttl%time.Second != 0 || !record.ValidLifetime(int(min(ttl/time.Second, math.MaxInt32+1))) {
		return nil, fmt.Errorf("--ttl %s is not a whole number of seconds from 1s to %ds", ttl, math.MaxInt32)
	}
	seconds := int(ttl / time.Second)
	return &seconds, nil
}

func grantedLifetime(ctx context.Context, c *client, signer Signer, result RequestResult, ttl *int) error {
	if ttl == nil || result.State == "denied" || (result.LifetimeSeconds != nil && *result.LifetimeSeconds == *ttl) {
		return nil
	}
	given := "no lifetime"
	if result.LifetimeSeconds != nil {
		given = fmt.Sprintf("a lifetime of %ds", *result.LifetimeSeconds)
	}
	words := func(id string) string { return idWords(c.baseURL, id) }
	mismatch := fmt.Sprintf("the broker gave request %s %s, not --ttl %ds", words(result.RequestID), given, *ttl)
	const why = "the broker or this machine's agent-secrets-helper is from before --ttl; restart the helper on the pinned release, or request without --ttl"
	switch {
	case result.GrantID != nil && result.RecordID != nil:
		return fmt.Errorf("%s, so nothing was run and the existing grant %s was left as approved: %s", mismatch, words(*result.GrantID), why)
	case result.State == "pending" && result.Coalesced:
		return fmt.Errorf("%s, so nothing was run and the existing pending request %s was left waiting for its approver: %s", mismatch, words(result.RequestID), why)
	case result.GrantID != nil:
		if err := c.RevokeGrant(ctx, signer, *result.GrantID); err != nil {
			return fmt.Errorf("%s, and revoking its grant %s failed: %w", mismatch, words(*result.GrantID), err)
		}
		if err := endReleaseRecords(os.Environ(), *result.GrantID, time.Now()); err != nil {
			return fmt.Errorf("%s, so its grant %s was ended and nothing was run, though its release records were not marked ended (%v): %s", mismatch, words(*result.GrantID), err, why)
		}
		return fmt.Errorf("%s, so its grant %s was ended and nothing was run: %s", mismatch, words(*result.GrantID), why)
	case result.State == "pending":
		if err := c.CancelRequest(ctx, signer, result.RequestID); err != nil {
			return fmt.Errorf("%s, and cancelling it failed: %w", mismatch, err)
		}
		return fmt.Errorf("%s, so the request was ended and nothing was run: %s", mismatch, why)
	}
	return fmt.Errorf("%s, so nothing was run: %s", mismatch, why)
}
