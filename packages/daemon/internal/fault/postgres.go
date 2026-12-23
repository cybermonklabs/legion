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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/tlsalert"
)

// PostgresBoundary identifies PostgreSQL and its client connection.
const PostgresBoundary Boundary = "postgres"

const (
	// StoreOpen sorts connection errors before the store is ready.
	StoreOpen Op = "store_open"

	// Transact sorts the failure of a write that did not commit.
	// TransactCommitReply judges the COMMIT reply.
	Transact Op = "transact"

	// ClaimWrite sorts failures to record a claim's row or its pending delivery:
	// PutClaim, PutDelivery, PutClaimAndDelivery, RetireDelivery, MarkDeliveryRan,
	// AdmitClaim, ReleaseHolds, or the pause's stop (Deps.PauseStopped). A
	// transient failure is owed. A permanent error or caller fault is refused, and
	// memory restores the stored row.
	ClaimWrite Op = "claim_write"

	// SchemaProbe reads 42P01 as an absent claims table, so no legacy sandbox
	// claims can exist.
	SchemaProbe Op = "schema_probe"

	// SessionStoreRepair classifies a server-side failure that makes the
	// connection unusable as permanent for that connection. A 42P01 on a usable
	// connection means the session table is absent. The caller owns the stage,
	// connection state, and bound on attempts.
	SessionStoreRepair Op = "session_store_repair"

	// TreeLockFallback sorts the failure of a write that held a scope of the project barrier
	// (treelock.Next): Transient where the same scope may clear on its next attempt (LGT02, a
	// placement refusal; 40P01, a deadlock; 40001, a serialization failure), Permanent where only
	// the exclusive barrier can serve the write (LGT01, a fence; LGT03, an unrecorded tree; 25P02, a
	// transaction already aborted), each with the fallback's name as its code. Any other failure is
	// no fallback, and the write's own error returns to its caller.
	TreeLockFallback Op = "tree_lock_fallback"
)

const (
	// NotCommitted is the caller's proof that a transaction with a lost reply did not commit.
	NotCommitted = "not_committed"
	// NestedAcquire is poolguard.ErrNestedAcquire's code. No retry can fix that write.
	NestedAcquire = "nested_acquire"
	// NotPostgres returns a write's own error to its caller rather than rerunning
	// the write when PostgreSQL or pgx supplied no evidence for retrying.
	NotPostgres = "not_postgres"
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
	in := postgresInput{err: err, code: code}
	errors.As(err, &in.answer)
	if in.answer != nil {
		in.sqlstate = in.answer.Code
	}
	return classifyRules(PostgresBoundary, op, err, postgresRows[:], in)
}

// SQLState returns the server's SQLSTATE in err's chain, or an empty string.
// Use it for text and records only. Decisions read the operation's class.
func SQLState(err error) string {
	var answer *pgconn.PgError
	if errors.As(err, &answer) && answer != nil {
		return answer.Code
	}
	return ""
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

// SessionConnectionUnusable reports whether the server's answer requires a new
// connection. Before COMMIT, the caller also discards a connection pgx closed
// or one that failed during opening, regardless of the error.
//
// FATAL and PANIC mean the server ended the connection. SQLSTATE 25006 means the
// session is read-only: Cloud SQL's cloudsql_session_read_only = locked leaves a
// read-only session that no statement can make writable. SQLSTATE 42501 can mean
// another client left a role or session authorization that lacks a right the
// statement needs. The client closes these connections and retries on a new one
// within its attempt bound. A live connection with no such server error is not
// the cause of the operation's failure. The failure may be the work's own
// refusal (such as a *MovedError), a missing row, or a value it could not read.
func SessionConnectionUnusable(err error) bool {
	var answer *pgconn.PgError
	return errors.As(err, &answer) && sessionConnectionUnusable(answer)
}

func sessionConnectionUnusable(answer *pgconn.PgError) bool {
	return answer != nil && (sessionConnectionEnded(answer) || answer.Code == "25006" || answer.Code == "42501")
}

// SessionCommitAnswered reports a definite rollback. Unlike TransactCommitReply,
// it treats a nonfatal PostgreSQL answer on a connection pgx kept as proof of
// rollback, regardless of its severity text.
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

// TransactCommitReply sorts a failed COMMIT before the caller acts on the
// Transact operation's retry class.
//
// A ROLLBACK tag (pgx.ErrTxCommitRollback) or an ERROR proves the server answered
// that the transaction did not commit. Use the unlocalized severity if the
// server sends it. FATAL and PANIC also arrive as a *pgconn.PgError, but prove
// only that the server ended the connection, not whether it committed. Those
// outcomes are ambiguous, as is every unresolved failure except one that pgx
// marks as having sent nothing (pgconn.SafeToRetry).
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
}

func postgresOperations() []Operation {
	return ruleOperations(PostgresBoundary, postgresRows[:])
}
