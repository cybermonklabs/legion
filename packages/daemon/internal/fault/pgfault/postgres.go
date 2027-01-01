// Package pgfault is the failure policy of the PostgreSQL boundary: it sorts each error pgx
// returns into a fault.Error. It is apart from package fault so that a package that imports fault
// alone links no PostgreSQL driver.
package pgfault

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/tlsalert"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

const PostgresBoundary fault.Boundary = "postgres"

const (
	StoreOpen fault.Op = "store_open"

	Transact fault.Op = "transact"

	ClaimWrite fault.Op = "claim_write"

	SchemaProbe fault.Op = "schema_probe"

	SessionStoreRepair fault.Op = "session_store_repair"

	TreeLockFallback fault.Op = "tree_lock_fallback"

	// SessionLogAppend classifies the session log's append function's private refusals.
	// Every other error keeps its original meaning for the caller.
	SessionLogAppend fault.Op = "session_log_append"
)

const (
	NotCommitted  = "not_committed"
	NestedAcquire = "nested_acquire"
	NotPostgres   = "not_postgres"
	WritesWait    = "writes_wait"
)

func Postgres(op fault.Op, err error) *fault.Error {
	return PostgresCode(op, "", err)
}

func PostgresCode(op fault.Op, code string, err error) *fault.Error {
	if err == nil {
		return nil
	}
	in := postgresInput{err: err, code: code}
	errors.As(err, &in.answer)
	if in.answer != nil {
		in.sqlstate = in.answer.Code
	}
	return fault.ClassifyRules(PostgresBoundary, op, err, postgresRows[:], in)
}

func SQLState(err error) string {
	var answer *pgconn.PgError
	if errors.As(err, &answer) && answer != nil {
		return answer.Code
	}
	return ""
}

func ClaimWriteConstraint(err error) string {
	var answer *pgconn.PgError
	if errors.As(err, &answer) && answer != nil {
		return answer.ConstraintName
	}
	return ""
}

func SessionConnectionUnusable(err error) bool {
	var answer *pgconn.PgError
	return errors.As(err, &answer) && sessionConnectionUnusable(answer)
}

func sessionConnectionUnusable(answer *pgconn.PgError) bool {
	return answer != nil && (sessionConnectionEnded(answer) || answer.Code == "25006" || answer.Code == "42501")
}

func SessionCommitAnswered(err error, closed bool) bool {
	var answer *pgconn.PgError
	return errors.Is(err, pgx.ErrTxCommitRollback) || (!closed && errors.As(err, &answer) && answer != nil && !sessionConnectionEnded(answer))
}

type CommitReply uint8

const (
	CommitAmbiguous CommitReply = iota
	CommitAnswered
	CommitUnsent
)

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

func severity(answer *pgconn.PgError) string {
	return cmp.Or(answer.SeverityUnlocalized, answer.Severity)
}

func sessionConnectionEnded(answer *pgconn.PgError) bool {
	s := severity(answer)
	return s == "FATAL" || s == "PANIC"
}

func sqlClass(code string, classes ...string) bool {
	return len(code) >= 2 && slices.Contains(classes, code[:2])
}

func serverStartingOrStopping(code string) bool {
	return code == "57P01" || code == "57P02" || code == "57P03"
}

type postgresInput struct {
	err      error
	code     string
	sqlstate string
	answer   *pgconn.PgError
}

func postgresSQLState(in postgresInput) string   { return in.sqlstate }
func postgresCallerCode(in postgresInput) string { return in.code }

func postgresErrorIs(want error) func(postgresInput) bool {
	return func(in postgresInput) bool { return errors.Is(in.err, want) }
}

func postgresSQLStateIs(want string) func(postgresInput) bool {
	return func(in postgresInput) bool { return in.sqlstate == want }
}

func hasPostgresAnswer(in postgresInput) bool { return in.answer != nil }

func postgresTLSFailure(in postgresInput) bool {
	var (
		unverified *tls.CertificateVerificationError
		authority  x509.UnknownAuthorityError
		hostname   x509.HostnameError
		invalid    x509.CertificateInvalidError
		header     tls.RecordHeaderError
	)
	err := in.err
	return errors.As(err, &unverified) || errors.As(err, &authority) || errors.As(err, &hostname) ||
		errors.As(err, &invalid) || errors.As(err, &header) || tlsalert.In(err)
}

var postgresRows = [...]fault.RuleRow[postgresInput]{
	{Op: StoreOpen, Recipient: fault.Log, Rules: []fault.Rule[postgresInput]{
		{
			Input: "08xxx, 53300, 57P01–57P03", Class: fault.Transient, CodeFrom: postgresSQLState,
			Matches: func(in postgresInput) bool {
				return sqlClass(in.sqlstate, "08") || in.sqlstate == "53300" || serverStartingOrStopping(in.sqlstate)
			},
		},
		{
			Input: "other server answers", Class: fault.Permanent, Matches: hasPostgresAnswer,
			CodeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, "server_refused") },
		},
		{
			Input: "configuration parse failure", Class: fault.Permanent, Code: "parse_config",
			Matches: func(in postgresInput) bool {
				var parse *pgconn.ParseConfigError
				return errors.As(in.err, &parse)
			},
		},
		{Input: "certificate failure, TLS record failure or alert", Class: fault.Permanent, Matches: postgresTLSFailure, Code: "tls_refused"},
		{
			Input: "caller deadline or pgx timeout", Class: fault.Transient, Code: "deadline_exceeded",
			Matches: func(in postgresInput) bool {
				return errors.Is(in.err, context.DeadlineExceeded) || pgconn.Timeout(in.err)
			},
		},
		{
			Input: "DNS lookup failure", Class: fault.Transient, Code: "dns",
			Matches: func(in postgresInput) bool {
				var lookup *net.DNSError
				return errors.As(in.err, &lookup)
			},
		},
		{
			Input: "network error", Class: fault.Transient, Code: "network",
			Matches: func(in postgresInput) bool {
				var network *net.OpError
				return errors.As(in.err, &network)
			},
		},
		{
			Input: "EOF or unexpected EOF", Class: fault.Transient, Code: "eof",
			Matches: func(in postgresInput) bool {
				return errors.Is(in.err, io.EOF) || errors.Is(in.err, io.ErrUnexpectedEOF)
			},
		},
		{Input: "caller canceled", Class: fault.Permanent, Matches: postgresErrorIs(context.Canceled), Code: "canceled"},
		{Input: "any other open refusal", Class: fault.Permanent, Code: "open_refused"},
	}},
	{Op: Transact, Recipient: fault.Controller, Rules: []fault.Rule[postgresInput]{
		{Input: NotCommitted, Class: fault.Transient, Matches: func(in postgresInput) bool { return in.code == NotCommitted }},
		{
			Input: "pgx knows nothing reached the server", Class: fault.Transient,
			Matches:  func(in postgresInput) bool { return pgconn.SafeToRetry(in.err) },
			CodeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, "safe_to_retry") },
		},
		{
			Input: "08xxx, 40xxx, 53xxx, 57P01–57P03", Class: fault.Transient, CodeFrom: postgresSQLState,
			Matches: func(in postgresInput) bool {
				return sqlClass(in.sqlstate, "08", "40", "53") || serverStartingOrStopping(in.sqlstate)
			},
		},
		{Input: NestedAcquire, Class: fault.Permanent, Matches: func(in postgresInput) bool { return in.code == NestedAcquire }},
		{Input: "COMMIT returned ROLLBACK", Class: fault.Permanent, Matches: postgresErrorIs(pgx.ErrTxCommitRollback), Code: "commit_rollback"},
		{
			Input: "other server answers", Class: fault.Permanent, Matches: hasPostgresAnswer,
			CodeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, severity(in.answer), "server_error") },
		},
		{Input: "no PostgreSQL evidence to rerun the write", Class: fault.CallerFault, Code: NotPostgres},
	}},
	{Op: ClaimWrite, Recipient: fault.Architect, Rules: []fault.Rule[postgresInput]{
		{
			Input: "connection failure (*pgconn.ConnectError)", Class: fault.Transient,
			Matches: func(in postgresInput) bool {
				var connection *pgconn.ConnectError
				return errors.As(in.err, &connection)
			},
			CodeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, "connect_error") },
		},
		{Input: WritesWait, Class: fault.Transient, Matches: func(in postgresInput) bool { return in.code == WritesWait }},
		{
			Input: "caller-supplied row refusal", Class: fault.CallerFault, CodeFrom: postgresCallerCode,
			Matches: func(in postgresInput) bool { return in.code != "" },
		},
		{
			Input: "08xxx, 40xxx, 53xxx, 55xxx, 57xxx, 58xxx, 25006, 42703, 42P01", Class: fault.Transient, CodeFrom: postgresSQLState,
			Matches: func(in postgresInput) bool {
				return sqlClass(in.sqlstate, "08", "40", "53", "55", "57", "58") ||
					slices.Contains([]string{"25006", "42703", "42P01"}, in.sqlstate)
			},
		},
		{
			Input: "other server answers with a SQLSTATE of at least two characters", Class: fault.Permanent, CodeFrom: postgresSQLState,
			Matches: func(in postgresInput) bool { return len(in.sqlstate) >= 2 },
		},
		{Input: "deadline without a classified server answer", Class: fault.Transient, Matches: postgresErrorIs(context.DeadlineExceeded), Code: "deadline_exceeded"},
	}},
	{Op: SchemaProbe, Recipient: fault.Controller, Rules: []fault.Rule[postgresInput]{
		{Input: "42P01", Class: fault.Gone, Matches: func(in postgresInput) bool { return in.sqlstate == "42P01" }},
	}},
	{Op: SessionStoreRepair, Recipient: fault.Controller, Rules: []fault.Rule[postgresInput]{
		{
			Input: "25006, 42501, FATAL or PANIC", Class: fault.Permanent,
			Matches:  func(in postgresInput) bool { return sessionConnectionUnusable(in.answer) },
			CodeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, severity(in.answer)) },
		},
		{
			Input: "42P01 on a usable connection", Class: fault.Gone, Code: "42P01",
			Matches: func(in postgresInput) bool { return in.sqlstate == "42P01" },
		},
	}},
	{Op: TreeLockFallback, Recipient: fault.Controller, Rules: []fault.Rule[postgresInput]{
		{Input: "LGT02", Class: fault.Transient, Code: "placement", Matches: postgresSQLStateIs("LGT02")},
		{Input: "40P01", Class: fault.Transient, Code: "deadlock", Matches: postgresSQLStateIs("40P01")},
		{Input: "40001", Class: fault.Transient, Code: "aborted", Matches: postgresSQLStateIs("40001")},
		{Input: "LGT01", Class: fault.Permanent, Code: "fence", Matches: postgresSQLStateIs("LGT01")},
		{Input: "LGT03", Class: fault.Permanent, Code: "unrecorded", Matches: postgresSQLStateIs("LGT03")},
		{Input: "25P02", Class: fault.Permanent, Code: "aborted", Matches: postgresSQLStateIs("25P02")},
		{Input: "any other failure"},
	}},
	{Op: SessionLogAppend, Recipient: fault.Log, Rules: []fault.Rule[postgresInput]{
		{Input: "P1001", Class: fault.CallerFault, Code: "invalid_write", Matches: postgresSQLStateIs("P1001")},
		{Input: "P1002", Class: fault.Permanent, Code: "not_planned", Matches: postgresSQLStateIs("P1002")},
		{Input: "P1003", Class: fault.Permanent, Code: "already_started", Matches: postgresSQLStateIs("P1003")},
		{Input: "P1004", Class: fault.Permanent, Code: "result_exists", Matches: postgresSQLStateIs("P1004")},
		{Input: "P1005", Class: fault.Permanent, Code: "cancelled", Matches: postgresSQLStateIs("P1005")},
		{Input: "any other failure"},
	}},
}

// Operations lists each PostgreSQL operation this package classifies, with the inputs its rules know.
func Operations() []fault.Operation {
	return fault.RuleOperations(PostgresBoundary, postgresRows[:])
}
