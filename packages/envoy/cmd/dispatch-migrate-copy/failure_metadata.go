package main

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// maxJSONSafeInteger is the largest integer a JSON reader keeps exactly; a larger value is
// withheld rather than rounded.
const maxJSONSafeInteger = 9007199254740991

// The pinned de491400 migrateSet and refuseAnotherSchema write these prefixes
// (internal/dispatch/store/store.go). The message is read only to choose the phase and parse the
// version; it is never exported.
const refusedBeforeApplyPrefix = "migrations refused, none applied: "

var applyPrefix = regexp.MustCompile(`^apply migration ([1-9][0-9]{0,18}): `)

// exportedSQLStates is the closed SQLSTATE allowlist; any other code is exported only as
// other_sqlstate_withheld.
var exportedSQLStates = map[string]bool{
	"08000": true, "08001": true, "08003": true, "08006": true, "08P01": true, "0A000": true,
	"22001": true, "22P02": true, "23502": true, "23503": true, "23505": true, "23514": true, "25006": true,
	"28000": true, "28P01": true, "2BP01": true, "3D000": true, "3F000": true, "40001": true,
	"40P01": true, "42501": true, "42601": true, "42701": true, "42703": true, "42704": true,
	"42710": true, "42804": true, "42846": true, "42883": true, "42P01": true, "42P07": true,
	"42P16": true, "53100": true, "53200": true, "53300": true, "53400": true, "54000": true,
	"55000": true, "55006": true, "55P03": true, "57014": true, "57P01": true, "57P02": true,
	"57P03": true, "P0001": true,
}

const otherSQLStateWithheld = "other_sqlstate_withheld"

// failureMetadata is the closed record of a failed Migrate: fixed enums, booleans and
// JSON-safe integers only. No error text, SQL, detail, DSN or document content.
type failureMetadata struct {
	Phase                       string  `json:"phase"`
	MigrationVersion            *int64  `json:"migration_version"`
	MigrationElapsedMS          int64   `json:"migration_elapsed_ms"`
	ContextState                string  `json:"context_state"`
	ChainDeadlineExceeded       bool    `json:"chain_deadline_exceeded"`
	ChainCanceled               bool    `json:"chain_canceled"`
	PgErrorPresent              bool    `json:"pg_error_present"`
	SQLState                    *string `json:"sqlstate"`
	LockTimeoutPresent          bool    `json:"lock_timeout_present"`
	LockRunDeadline             *bool   `json:"lock_run_deadline"`
	IdentityRefusalPresent      bool    `json:"identity_refusal_present"`
	FirstRefusalRecordedVersion *int64  `json:"first_refusal_recorded_version"`
	NumericMetadataWithheld     bool    `json:"numeric_metadata_withheld"`
}

// classifyMigrateFailure reads err, the error Migrate returned, ctxErr, the run context's Err()
// read immediately after it returned, and the elapsed time of that call.
func classifyMigrateFailure(err, ctxErr error, elapsed time.Duration) failureMetadata {
	m := failureMetadata{Phase: "other", ContextState: "active"}
	if elapsed > 0 {
		m.MigrationElapsedMS = elapsed.Milliseconds()
	}
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		m.ContextState = "deadline_exceeded"
	case errors.Is(ctxErr, context.Canceled):
		m.ContextState = "canceled"
	}
	if err == nil {
		return m
	}
	message := err.Error()
	if strings.HasPrefix(message, refusedBeforeApplyPrefix) {
		m.Phase = "refused_before_apply"
	} else if match := applyPrefix.FindStringSubmatch(message); match != nil {
		m.Phase = "apply"
		if version, ok := jsonSafe(match[1]); ok {
			m.MigrationVersion = &version
		} else {
			m.NumericMetadataWithheld = true
		}
	}
	m.ChainDeadlineExceeded = errors.Is(err, context.DeadlineExceeded)
	m.ChainCanceled = errors.Is(err, context.Canceled)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		m.PgErrorPresent = true
		code := otherSQLStateWithheld
		if exportedSQLStates[pgErr.Code] {
			code = pgErr.Code
		}
		m.SQLState = &code
	}
	var lockTimeout *pgmigrate.LockTimeoutError
	if errors.As(err, &lockTimeout) {
		m.LockTimeoutPresent = true
		runDeadline := lockTimeout.RunDeadline
		m.LockRunDeadline = &runDeadline
	}
	var refusal *pgmigrate.Refusal
	if errors.As(err, &refusal) {
		m.IdentityRefusalPresent = true
		if version := int64(refusal.Recorded.Version); version >= 0 && version <= maxJSONSafeInteger {
			m.FirstRefusalRecordedVersion = &version
		} else {
			m.NumericMetadataWithheld = true
		}
	}
	return m
}

// jsonSafe parses digits, already matched by applyPrefix, as a JSON-safe integer.
func jsonSafe(digits string) (int64, bool) {
	version, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || version <= 0 || version > maxJSONSafeInteger {
		return 0, false
	}
	return version, true
}
