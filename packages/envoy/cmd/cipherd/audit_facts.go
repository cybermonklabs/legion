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

	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	auditFactsCommand         = "audit-facts"
	auditFactsBackfillCommand = "backfill"
	auditFactsBackfillForm    = auditFactsCommand + " " + auditFactsBackfillCommand

	exitBackfillComplete = 0
	exitBackfillFailed   = 1
	exitBackfillUsage    = 2
)

var errBackfillConfiguration = errors.New(store.DSNSetting + " is missing, invalid, or refused")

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

// auditFactsBackfill runs only the database command, as the Job's supplied migration LOGIN.
// openPreparedMigrations retains password/IAM authentication, refuses a LOGIN without prepared
// migration authority before any write, and selects the migration role, the only role that may
// insert into audit_facts_backfill. No listener, migration or serving configuration is involved.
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

	cfg, err := databaseConfig()
	if err != nil {
		return finish(errBackfillConfiguration)
	}
	m, err := openPreparedMigrations(ctx, cfg)
	if err != nil {
		return finish(err)
	}
	pass, err = m.BackfillAuditFacts(ctx)
	m.Close()
	return finish(err)
}

// backfillDiagnostic never prints database error text: a trigger's exception message can hold
// facts or signed caller text. SQLSTATE preserves the failure class without those values.
// Missing-source errors come only from the canonical projector and contain UUID keys, not facts.
// A migration bootstrap refusal is the preflight's own text, built from catalog names and never
// from a URL, a credential or a trigger's message.
func backfillDiagnostic(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "backfill cancelled or its execution deadline expired"
	case errors.Is(err, errBackfillConfiguration):
		return errBackfillConfiguration.Error()
	case errors.Is(err, store.ErrMigrationBootstrap):
		return oneLine(err.Error())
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
