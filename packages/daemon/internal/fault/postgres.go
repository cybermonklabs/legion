package fault

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgresBoundary identifies PostgreSQL and its client connection.
const PostgresBoundary Boundary = "postgres"

const (
	// StoreOpen carries store.OpenRetryable's rule for opening the daemon store.
	StoreOpen Op = "store_open"
	// Transact carries store.retryable's rule for running a transaction again.
	Transact Op = "transact"
	// ClaimWrite carries supervise.SortClaimWriteFailure and refusalOf's claim-write rules.
	ClaimWrite Op = "claim_write"
	// SchemaProbe carries store.HasLegacySandboxClaims's missing-table rule.
	SchemaProbe Op = "schema_probe"
	// SessionStoreRepair carries ompsessions.repairless, fatal and isUndefinedTable.
	SessionStoreRepair Op = "session_store_repair"
)

const (
	// NotCommitted is the caller's proof that a transaction with a lost reply did not commit.
	NotCommitted = "not_committed"
	// NestedAcquire is store.ErrNestedAcquire's code. No retry can fix that write.
	NestedAcquire = "nested_acquire"
	// WritesWait is the claim writer's own mark that its writes wait for repair.
	WritesWait = "writes_wait"
)

// Postgres sorts an outside PostgreSQL error for op. A nil input returns nil.
func Postgres(op Op, err error) *Error {
	return PostgresCode(op, "", err)
}

// PostgresCode additionally accepts evidence the caller owns. For ClaimWrite,
// a nonempty code other than WritesWait is the caller's row-refusal rule, not
// a SQLSTATE. A connection failure takes precedence even over a passed code.
// For Transact, callers pass NotCommitted or NestedAcquire instead of importing
// the store's private error types here.
func PostgresCode(op Op, code string, err error) *Error {
	if err == nil {
		return nil
	}
	var answer *pgconn.PgError
	errors.As(err, &answer)
	sqlstate := ""
	if answer != nil {
		sqlstate = answer.Code
	}
	classified := func(class Class, code string) *Error {
		return &Error{Boundary: PostgresBoundary, Op: op, Class: class, Code: cmp.Or(code, UnknownCode), Err: err}
	}
	switch op {
	case StoreOpen:
		if answer != nil {
			if strings.HasPrefix(sqlstate, "08") || sqlstate == "53300" || serverStartingOrStopping(sqlstate) {
				return classified(Transient, sqlstate)
			}
			return classified(Permanent, cmp.Or(sqlstate, "server_refused"))
		}
		class, code := openTransport(err)
		return classified(class, code)
	case Transact:
		switch {
		case code == NotCommitted:
			return classified(Transient, code)
		case pgconn.SafeToRetry(err):
			return classified(Transient, cmp.Or(sqlstate, "safe_to_retry"))
		case code == NestedAcquire:
			return classified(Permanent, code)
		case sqlClass(sqlstate, "08", "40", "53") || serverStartingOrStopping(sqlstate):
			return classified(Transient, sqlstate)
		case errors.Is(err, pgx.ErrTxCommitRollback):
			return classified(Permanent, "commit_rollback")
		case sqlstate != "" || (answer != nil && severity(answer) == "ERROR"):
			return classified(Permanent, cmp.Or(sqlstate, "server_error"))
		}
	case ClaimWrite:
		var connection *pgconn.ConnectError
		switch {
		case errors.As(err, &connection):
			return classified(Transient, cmp.Or(sqlstate, "connect_error"))
		case code == WritesWait:
			return classified(Transient, code)
		case code != "":
			return classified(CallerFault, code)
		case errors.Is(err, context.DeadlineExceeded):
			return classified(Transient, "deadline_exceeded")
		case sqlClass(sqlstate, "08", "40", "53", "55", "57", "58") || slices.Contains([]string{"25006", "42703", "42P01"}, sqlstate):
			return classified(Transient, sqlstate)
		case len(sqlstate) >= 2:
			return classified(Permanent, sqlstate)
		}
	case SchemaProbe:
		if sqlstate == "42P01" {
			return classified(Gone, sqlstate)
		}
	case SessionStoreRepair:
		switch {
		case sessionConnectionUnusable(answer):
			return classified(Permanent, cmp.Or(sqlstate, severity(answer)))
		case sqlstate == "42P01":
			return classified(Gone, sqlstate)
		}
	}
	return Unknown(PostgresBoundary, op, err)
}

// ClaimWriteConstraint returns the server's constraint name for a write
// refusal, as supervise.refusalOf does. The caller's row-rule code is not a
// PostgreSQL constraint, and stays in Error.Code.
func ClaimWriteConstraint(err error) string {
	var answer *pgconn.PgError
	if errors.As(err, &answer) && answer != nil {
		return answer.ConstraintName
	}
	return ""
}

// SessionConnectionUnusable reports the outside error part of ompsessions.repairless.
// The caller still knows whether the connection closed or failed during opening.
func SessionConnectionUnusable(err error) bool {
	var answer *pgconn.PgError
	return errors.As(err, &answer) && sessionConnectionUnusable(answer)
}

func sessionConnectionUnusable(answer *pgconn.PgError) bool {
	return answer != nil && (sessionConnectionEnded(answer) || answer.Code == "25006" || answer.Code == "42501")
}

// SessionCommitAnswered carries ompsessions.commitFailed's test for a definite
// rollback. It differs from TransactCommitReply: a nonfatal PostgreSQL answer
// on a connection pgx kept proves the rollback, regardless of its severity text.
func SessionCommitAnswered(err error, closed bool) bool {
	var answer *pgconn.PgError
	return errors.Is(err, pgx.ErrTxCommitRollback) || (!closed && errors.As(err, &answer) && answer != nil && !sessionConnectionEnded(answer))
}

// CommitReply describes what a failed COMMIT says about whether it ran. It is
// separate from Class: for example a serialization error is answered and transient.
type CommitReply uint8

const (
	// CommitAmbiguous means the caller must resolve the outcome before retrying.
	CommitAmbiguous CommitReply = iota
	// CommitAnswered means the server answered that the transaction did not commit.
	CommitAnswered
	// CommitUnsent means nothing reached the server.
	CommitUnsent
)

// TransactCommitReply carries store.commitErrorKind and answeredError. Call it
// only for a failed COMMIT, before Postgres's retry class can be acted on.
func TransactCommitReply(err error) CommitReply {
	var answer *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrTxCommitRollback), errors.As(err, &answer) && severity(answer) == "ERROR":
		return CommitAnswered
	case pgconn.SafeToRetry(err):
		return CommitUnsent
	default:
		return CommitAmbiguous
	}
}

// severity uses the server's unlocalized value when it has one.
func severity(answer *pgconn.PgError) string {
	return cmp.Or(answer.SeverityUnlocalized, answer.Severity)
}

// sessionConnectionEnded reports whether the server ended the connection.
func sessionConnectionEnded(answer *pgconn.PgError) bool {
	s := severity(answer)
	return s == "FATAL" || s == "PANIC"
}

// sqlClass matches a two-character class without assuming that code is well formed.
func sqlClass(code string, classes ...string) bool {
	return len(code) >= 2 && slices.Contains(classes, code[:2])
}

// serverStartingOrStopping is the exact shutdown subset shared by store.OpenRetryable and store.retryable.
func serverStartingOrStopping(code string) bool {
	return code == "57P01" || code == "57P02" || code == "57P03"
}

// openTransport carries store.OpenRetryable's non-SQL distinctions, in their original order.
func openTransport(err error) (Class, string) {
	var (
		parse      *pgconn.ParseConfigError
		unverified *tls.CertificateVerificationError
		authority  x509.UnknownAuthorityError
		hostname   x509.HostnameError
		invalid    x509.CertificateInvalidError
		header     tls.RecordHeaderError
		network    *net.OpError
		lookup     *net.DNSError
	)
	switch {
	case errors.As(err, &parse):
		return Permanent, "parse_config"
	case errors.As(err, &unverified), errors.As(err, &authority), errors.As(err, &hostname),
		errors.As(err, &invalid), errors.As(err, &header), hasTLSAlert(err):
		return Permanent, "tls_refused"
	case errors.Is(err, context.DeadlineExceeded), pgconn.Timeout(err):
		return Transient, "deadline_exceeded"
	case errors.As(err, &lookup):
		return Transient, "dns"
	case errors.As(err, &network):
		return Transient, "network"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return Transient, "eof"
	case errors.Is(err, context.Canceled):
		return Permanent, "canceled"
	default:
		return Permanent, "open_refused"
	}
}

// hasTLSAlert mirrors tlsalert.In without a daemon import. A TLS alert need not
// be the first net.OpError: pgx can join failures from several addresses.
func hasTLSAlert(err error) bool {
	switch e := err.(type) {
	case *net.OpError:
		if e.Op == "remote error" || e.Op == "local error" {
			return true
		}
	case tls.AlertError:
		return true
	}
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		return hasTLSAlert(e.Unwrap())
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), hasTLSAlert)
	}
	return false
}

// postgresOperations lists the known error families of each PostgreSQL operation.
func postgresOperations() []Operation {
	return []Operation{
		{PostgresBoundary, StoreOpen, Log, []KnownError{
			{"08xxx, 53300, 57P01–57P03", Transient}, {"other server answers", Permanent},
			{"configuration parse failure, certificate failure, TLS record failure or alert", Permanent},
			{"network error, DNS error, EOF, unexpected EOF or timeout", Transient},
			{"cancellation or any other open refusal", Permanent},
		}},
		{PostgresBoundary, Transact, Controller, []KnownError{
			{"proven not committed, safe to retry, 08xxx, 40xxx, 53xxx, 57P01–57P03", Transient},
			{"nested acquire, commit rollback or other server error", Permanent},
		}},
		{PostgresBoundary, ClaimWrite, Architect, []KnownError{
			{"connection failure, writes waiting, deadline, 08xxx, 40xxx, 53xxx, 55xxx, 57xxx, 58xxx, 25006, 42703, 42P01", Transient},
			{"caller-supplied row refusal", CallerFault}, {"other server answers", Permanent},
		}},
		{PostgresBoundary, SchemaProbe, Controller, []KnownError{{"42P01", Gone}}},
		{PostgresBoundary, SessionStoreRepair, Controller, []KnownError{
			{"25006, 42501, FATAL or PANIC", Permanent}, {"42P01 on a live connection", Gone},
		}},
	}
}
