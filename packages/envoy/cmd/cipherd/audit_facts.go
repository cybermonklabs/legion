package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/pgdsn"
)

const (
	auditFactsCommand         = "audit-facts"
	auditFactsBackfillCommand = "backfill"
	auditFactsBackfillForm    = auditFactsCommand + " " + auditFactsBackfillCommand

	exitBackfillComplete = 0
	exitBackfillFailed   = 1
	exitBackfillUsage    = 2
)

var errBackfillConfiguration = errors.New("BROKER_DATABASE_URL is missing, invalid, or refused")

// backfillReceipt reports committed winners and the final missing-facts observation.
// An unavailable observation has no remaining count or source generation. Its checked_at is
// the time the pass stopped instead. Login names are JSON-escaped, never connection strings.
type backfillReceipt struct {
	Complete         bool      `json:"complete"`
	Inserted         int64     `json:"inserted"`
	Remaining        *int64    `json:"remaining,omitempty"`
	CheckedAt        time.Time `json:"checked_at"`
	SourceGeneration string    `json:"source_generation,omitempty"`
	SchemaDigest     string    `json:"schema_digest,omitempty"`
	SessionUser      string    `json:"session_user,omitempty"`
	CurrentUser      string    `json:"current_user,omitempty"`
}

// auditFactsBackfill runs only the database command, as the Job's supplied login.
// openStore retains password/IAM authentication and Store.WorkPool retains its connection hooks.
// No listener, migration, role switch or serving configuration is involved.
func auditFactsBackfill(ctx context.Context, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	var pass store.AuditFactsBackfill
	finish := func(err error) int {
		if err == nil {
			err = ctx.Err()
		}
		receipt := backfillReceipt{
			Complete: err == nil && pass.Complete(), Inserted: pass.Inserted, CheckedAt: time.Now().UTC(),
			SchemaDigest: pass.SchemaDigest, SessionUser: pass.SessionUser, CurrentUser: pass.CurrentUser,
		}
		if final := pass.Final; final != nil {
			receipt.Remaining, receipt.CheckedAt, receipt.SourceGeneration = &final.Remaining, final.CheckedAt.UTC(), final.ActiveGeneration.String()
		}
		if err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", auditFactsBackfillForm, backfillDiagnostic(err))
		}
		line, _ := json.Marshal(receipt)
		fmt.Fprintf(stdout, "%s\n", line)
		if !receipt.Complete {
			return exitBackfillFailed
		}
		return exitBackfillComplete
	}

	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		return finish(errBackfillConfiguration)
	}
	if err := pgdsn.Refusal(store.DSNSetting, cfg.DatabaseURL); err != nil {
		return finish(errBackfillConfiguration)
	}
	if _, err := pgxpool.ParseConfig(cfg.DatabaseURL); err != nil {
		return finish(errBackfillConfiguration)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return finish(err)
	}
	pass, err = store.BackfillAuditFacts(ctx, st)
	st.Close()
	return finish(err)
}

// backfillDiagnostic never prints database error text: a trigger's exception message can hold
// facts or signed caller text. SQLSTATE preserves the failure class without those values.
// Missing-source errors come only from the canonical projector and contain UUID keys, not facts.
func backfillDiagnostic(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "backfill cancelled or its execution deadline expired"
	case errors.Is(err, errBackfillConfiguration):
		return errBackfillConfiguration.Error()
	case errors.As(err, &pgErr):
		if pgErr.Code == "28P01" || pgErr.Code == "28000" {
			return fmt.Sprintf("database authentication failed (SQLSTATE %s)", pgErr.Code)
		}
		return fmt.Sprintf("database refused an audit_facts_backfill operation (SQLSTATE %s)", pgErr.Code)
	case errors.Is(err, store.ErrAuditFactsSourceMissing):
		return err.Error()
	case errors.Is(err, store.ErrAuditBackfillSchema):
		return "unsupported or missing schema; apply this image's migrations before backfill"
	default:
		return "cannot initialize or finish backfill; check database configuration and availability"
	}
}
