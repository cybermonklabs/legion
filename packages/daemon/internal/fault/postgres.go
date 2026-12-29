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

	"github.com/cybermonklabs/legion/packages/envoy/tlsalert"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const PostgresBoundary Boundary = "postgres"

const (
	StoreOpen Op = "store_open"

	Transact Op = "transact"

	ClaimWrite Op = "claim_write"

	SchemaProbe Op = "schema_probe"

	SessionStoreRepair Op = "session_store_repair"

	TreeLockFallback Op = "tree_lock_fallback"

	// SessionLogAppend classifies the session log's append function's private refusals.
	// Every other error keeps its original meaning for the caller.
	SessionLogAppend Op = "session_log_append"
)

const (
	NotCommitted  = "not_committed"
	NestedAcquire = "nested_acquire"
	NotPostgres   = "not_postgres"
	WritesWait    = "writes_wait"
)

func Postgres(op Op, err error) *Error {
	return PostgresCode(op, "", err)
}

func PostgresCode(op Op, code string, err error) *Error {
	if err == nil {
		return nil
	}
	in := postgresInput{err: err, code: code}
	errors.As(err, &in.answer)
	if in.answer != nil {
		in.sqlstate = in.answer.Code
	}
	return classifyRules(PostgresBoundary, op, err, postgresRows[:], in)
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

var postgresRows = [...]ruleRow[postgresInput]{
	{StoreOpen, Log, []rule[postgresInput]{
		{
			input: "08xxx, 53300, 57P01–57P03", class: Transient, codeFrom: postgresSQLState,
			matches: func(in postgresInput) bool {
				return sqlClass(in.sqlstate, "08") || in.sqlstate == "53300" || serverStartingOrStopping(in.sqlstate)
			},
		},
		{
			input: "other server answers", class: Permanent, matches: hasPostgresAnswer,
			codeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, "server_refused") },
		},
		{
			input: "configuration parse failure", class: Permanent, code: "parse_config",
			matches: func(in postgresInput) bool {
				var parse *pgconn.ParseConfigError
				return errors.As(in.err, &parse)
			},
		},
		{input: "certificate failure, TLS record failure or alert", class: Permanent, matches: postgresTLSFailure, code: "tls_refused"},
		{
			input: "caller deadline or pgx timeout", class: Transient, code: "deadline_exceeded",
			matches: func(in postgresInput) bool {
				return errors.Is(in.err, context.DeadlineExceeded) || pgconn.Timeout(in.err)
			},
		},
		{
			input: "DNS lookup failure", class: Transient, code: "dns",
			matches: func(in postgresInput) bool {
				var lookup *net.DNSError
				return errors.As(in.err, &lookup)
			},
		},
		{
			input: "network error", class: Transient, code: "network",
			matches: func(in postgresInput) bool {
				var network *net.OpError
				return errors.As(in.err, &network)
			},
		},
		{
			input: "EOF or unexpected EOF", class: Transient, code: "eof",
			matches: func(in postgresInput) bool {
				return errors.Is(in.err, io.EOF) || errors.Is(in.err, io.ErrUnexpectedEOF)
			},
		},
		{input: "caller canceled", class: Permanent, matches: postgresErrorIs(context.Canceled), code: "canceled"},
		{input: "any other open refusal", class: Permanent, code: "open_refused"},
	}},
	{Transact, Controller, []rule[postgresInput]{
		{input: NotCommitted, class: Transient, matches: func(in postgresInput) bool { return in.code == NotCommitted }},
		{
			input: "pgx knows nothing reached the server", class: Transient,
			matches:  func(in postgresInput) bool { return pgconn.SafeToRetry(in.err) },
			codeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, "safe_to_retry") },
		},
		{
			input: "08xxx, 40xxx, 53xxx, 57P01–57P03", class: Transient, codeFrom: postgresSQLState,
			matches: func(in postgresInput) bool {
				return sqlClass(in.sqlstate, "08", "40", "53") || serverStartingOrStopping(in.sqlstate)
			},
		},
		{input: NestedAcquire, class: Permanent, matches: func(in postgresInput) bool { return in.code == NestedAcquire }},
		{input: "COMMIT returned ROLLBACK", class: Permanent, matches: postgresErrorIs(pgx.ErrTxCommitRollback), code: "commit_rollback"},
		{
			input: "other server answers", class: Permanent, matches: hasPostgresAnswer,
			codeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, severity(in.answer), "server_error") },
		},
		{input: "no PostgreSQL evidence to rerun the write", class: CallerFault, code: NotPostgres},
	}},
	{ClaimWrite, Architect, []rule[postgresInput]{
		{
			input: "connection failure (*pgconn.ConnectError)", class: Transient,
			matches: func(in postgresInput) bool {
				var connection *pgconn.ConnectError
				return errors.As(in.err, &connection)
			},
			codeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, "connect_error") },
		},
		{input: WritesWait, class: Transient, matches: func(in postgresInput) bool { return in.code == WritesWait }},
		{
			input: "caller-supplied row refusal", class: CallerFault, codeFrom: postgresCallerCode,
			matches: func(in postgresInput) bool { return in.code != "" },
		},
		{
			input: "08xxx, 40xxx, 53xxx, 55xxx, 57xxx, 58xxx, 25006, 42703, 42P01", class: Transient, codeFrom: postgresSQLState,
			matches: func(in postgresInput) bool {
				return sqlClass(in.sqlstate, "08", "40", "53", "55", "57", "58") ||
					slices.Contains([]string{"25006", "42703", "42P01"}, in.sqlstate)
			},
		},
		{
			input: "other server answers with a SQLSTATE of at least two characters", class: Permanent, codeFrom: postgresSQLState,
			matches: func(in postgresInput) bool { return len(in.sqlstate) >= 2 },
		},
		{input: "deadline without a classified server answer", class: Transient, matches: postgresErrorIs(context.DeadlineExceeded), code: "deadline_exceeded"},
	}},
	{SchemaProbe, Controller, []rule[postgresInput]{
		{input: "42P01", class: Gone, matches: func(in postgresInput) bool { return in.sqlstate == "42P01" }},
	}},
	{SessionStoreRepair, Controller, []rule[postgresInput]{
		{
			input: "25006, 42501, FATAL or PANIC", class: Permanent,
			matches:  func(in postgresInput) bool { return sessionConnectionUnusable(in.answer) },
			codeFrom: func(in postgresInput) string { return cmp.Or(in.sqlstate, severity(in.answer)) },
		},
		{
			input: "42P01 on a usable connection", class: Gone, code: "42P01",
			matches: func(in postgresInput) bool { return in.sqlstate == "42P01" },
		},
	}},
	{TreeLockFallback, Controller, []rule[postgresInput]{
		{input: "LGT02", class: Transient, code: "placement", matches: postgresSQLStateIs("LGT02")},
		{input: "40P01", class: Transient, code: "deadlock", matches: postgresSQLStateIs("40P01")},
		{input: "40001", class: Transient, code: "aborted", matches: postgresSQLStateIs("40001")},
		{input: "LGT01", class: Permanent, code: "fence", matches: postgresSQLStateIs("LGT01")},
		{input: "LGT03", class: Permanent, code: "unrecorded", matches: postgresSQLStateIs("LGT03")},
		{input: "25P02", class: Permanent, code: "aborted", matches: postgresSQLStateIs("25P02")},
		{input: "any other failure"},
	}},
	{SessionLogAppend, Log, []rule[postgresInput]{
		{input: "P1001", class: CallerFault, code: "invalid_write", matches: postgresSQLStateIs("P1001")},
		{input: "P1002", class: Permanent, code: "not_planned", matches: postgresSQLStateIs("P1002")},
		{input: "P1003", class: Permanent, code: "already_started", matches: postgresSQLStateIs("P1003")},
		{input: "P1004", class: Permanent, code: "result_exists", matches: postgresSQLStateIs("P1004")},
		{input: "P1005", class: Permanent, code: "cancelled", matches: postgresSQLStateIs("P1005")},
		{input: "any other failure"},
	}},
}

func postgresOperations() []Operation {
	return ruleOperations(PostgresBoundary, postgresRows[:])
}
