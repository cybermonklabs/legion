package requests

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// appendKeyedRecordTx appends a v2 record and, for a scoped decision or aggregate,
// its actor event in the caller's transaction. The caller also writes the key,
// parent, grant and audit changes in that transaction. Nothing activates a
// per-key request here. Children inherit the parent's enrollment and deadline;
// their later creation never resets the original request's decision window.
func appendKeyedRecordTx(ctx context.Context, tx pgx.Tx, body record.KeyedBody, enrollmentID string, createdAt time.Time, decision *record.TerminalEvent) (string, error) {
	canonical, err := body.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	id := hex.EncodeToString(sum[:])
	var approver string
	var expiresAt time.Time
	if body.Mode == "request" {
		if decision != nil {
			return "", errors.New("a new request has no decision event")
		}
		approver, expiresAt = body.Request.Approver, body.Request.ExpiresAt
		if !createdAt.Before(expiresAt) {
			return "", errors.New("request is already past its decision deadline")
		}
	} else {
		var parentID, request string
		var lifetime int
		if body.Scoped != nil {
			parentID, request, lifetime, approver = body.Scoped.Parent, body.Scoped.Request, body.Scoped.LifetimeSeconds, body.Scoped.Approver
		} else {
			parentID, request, lifetime, approver = body.Aggregate.Parent, body.Aggregate.Request, body.Aggregate.LifetimeSeconds, body.Aggregate.Approver
		}
		var parentCanonical, parentEnrollment string
		var parentAt time.Time
		if err := tx.QueryRow(ctx, `select body, enrollment_id, created_at from credential_requests where id=$1 and kind='agent_secret'`, parentID).
			Scan(&parentCanonical, &parentEnrollment, &parentAt); err != nil {
			return "", err
		}
		parent, err := record.VerifyKeyedBodyReproducesID(parentCanonical, parentID)
		if err != nil {
			return "", err
		}
		if parent.Request == nil || parentEnrollment != enrollmentID || parent.Request.Request != request || parent.Request.LifetimeSeconds != lifetime {
			return "", errors.New("child differs from its parent request")
		}
		expiresAt = parent.Request.ExpiresAt
		if createdAt.Before(parentAt) || !createdAt.Before(expiresAt) {
			return "", errors.New("child is outside its parent's decision window")
		}
		if decision == nil || decision.Event != "approved" && decision.Event != "denied" {
			return "", errors.New("scoped and aggregate records need a terminal actor event")
		}
		if body.Aggregate != nil && (decision.Event != "approved" || decision.Actor != record.AggregateActor || decision.Login != "") {
			return "", errors.New("aggregate needs the broker's assembly event")
		}
	}
	if _, err := tx.Exec(ctx, `insert into credential_requests (id, body, kind, approver, enrollment_id, created_at, expires_at)
		values ($1,$2,'agent_secret',$3,$4,$5,$6)`, id, canonical, approver, enrollmentID, createdAt, expiresAt); err != nil {
		return "", err
	}
	if decision != nil {
		var login *string
		if decision.Login != "" {
			login = &decision.Login
		}
		if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id, event, login, actor, at) values ($1,$2,$3,$4,$5)`, id, decision.Event, login, decision.Actor, createdAt); err != nil {
			return "", err
		}
	}
	return id, nil
}
