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
	// StoreOpen carries the former store.OpenRetryable rule (dispatch://INFRA-2597/spec R3).
	// It retries only when the next attempt can clear the failure: the database gave no
	// answer, or its answer tells the client to try again later. It reads types, not text.
	//
	// A *pgconn.PgError anywhere in the chain is the server's answer, including inside
	// either the *pgconn.ConnectError pgx wraps a refused connection in or pgdsn.ConnectError.
	// Class 08 (connection exception) can clear, as can 53300 (too many connections), 57P01
	// (admin shutdown), 57P02 (crash shutdown), and 57P03 (cannot connect now). Every other
	// server answer is one the next attempt gets again. Examples are a refused password
	// (28P01), a connection pg_hba.conf does not admit (28000), and a database that does not
	// exist (3D000). ClaimWrite owes every *pgconn.ConnectError because no statement ran.
	// Applying that rule to StoreOpen would try a refused password ten times.
	//
	// If the server gave no answer, openTransport distinguishes connection failures from
	// permanent configuration and TLS failures.
	StoreOpen Op = "store_open"

	// Transact carries the former store.retryable rule for a run that did not commit.
	// The write can run again when the store proved that a run whose reply was lost did
	// not commit (NotCommitted), when nothing reached the server (pgconn.SafeToRetry),
	// or when the server refused the run for a reason of its own state. Those reasons
	// are a connection failure (class 08), a serialization failure or a deadlock (40),
	// too few resources (53), or a server stopping or starting (57P01, 57P02, 57P03).
	// A definite error of the write, ErrNestedAcquire, and every other server answer
	// do not justify rerunning the write. TransactCommitReply judges the COMMIT reply.
	Transact Op = "transact"

	// ClaimWrite carries the former supervise.SortClaimWriteFailure rule, and its
	// classification supplies the SQLSTATE to supervise.refusalOf. A claim write
	// records the claim's row or its pending delivery: PutClaim, PutDelivery,
	// PutClaimAndDelivery, RetireDelivery, AdmitClaim, ReleaseHolds, or the pause's
	// stop (Deps.PauseStopped). A transient failure is owed: the failure can end
	// while memory stays as it is. A permanent error or caller fault is refused: the
	// row memory holds is what failed, so the same write would fail again.
	//
	// This rule decides what is owed after Machine.write stops trying, not whether it
	// first makes another attempt. Machine.write makes a deadline cut of a write the
	// database was handed once more in the same decision (cutByBound, claimWriteTries).
	// A deadline cut before the database was handed the write, such as during a dial,
	// a pool wait, or BEGIN, is owed at once. See the deadline row of
	// TestTheOwedWriteErrorsAreTheOnesNoServerAnsweredAbout.
	//
	// The connection wrapper comes first. A *pgconn.ConnectError is owed whatever it
	// carries. No connection opened and no statement reached the server, so its error
	// cannot be a judgment of the row. That covers a dial refusal with no SQLSTATE
	// and a startup refusal with a *pgconn.PgError (pgconn's newPerDialConnectError
	// keeps the chain open), such as a restart's 57P03 or a rotated password's 28P01.
	//
	// The store's own row refusal comes next: the caller passes the rule from a
	// *RowRefusedError. The store judged the row in Go without sending a statement,
	// so a check of the SQLSTATE alone would owe it. WritesWait marks a write that
	// the machine held back itself. Nothing judged that row, so the write is owed.
	//
	// Only then does the SQLSTATE describe a statement the server was given. These
	// classes describe a failure other than a judgment of the row:
	//
	//   - 08, connection exception: the connection failed and the statement went down
	//     with it.
	//   - 40, transaction rollback: the server rolled back its own transaction after
	//     a serialization failure or deadlock, abandoning rather than judging the statement.
	//   - 53, insufficient resources: the server lacked memory, disk, or connection slots
	//     for the statement and can regain them.
	//   - 55, object not in prerequisite state: a session holds an object, such as a lock
	//     that is not available, rather than the server having read and refused the statement.
	//   - 57, operator intervention: the platform or an operator terminated a backend,
	//     cancelled a query, or shut down or started the database.
	//   - 58, system error: the server's own file or input/output error says nothing
	//     about what was asked of it.
	//
	// Three more codes are owed because the database or schema can change, whatever
	// the row holds:
	//
	//   - 25006 (read_only_sql_transaction): a server a failover left read-only, or a
	//     replica the pool reached, refuses every write until a writable primary answers.
	//   - 42703 (undefined_column) and 42P01 (undefined_table): the binary is ahead of
	//     its migration and names a column or table the schema does not yet have. The
	//     same write can land after the migration.
	//
	// Every other code of at least two characters is a judgment of the row and is
	// refused: for example a CHECK it breaks (23514), a unique index another row
	// holds (23505), or a foreign key (23503). A shorter code has no class to read.
	// The policy owes it, an unclassified network cut, and a deadline that cut the
	// write short before any answer. A deadline joined to a server answer does not
	// outweigh that answer.
	//
	// Reading the SQLSTATE before the wrapper would refuse a rotated password's
	// 28P01 and drop a claim fact only memory holds for a statement no server read.
	// Envoy's refusedStatement in packages/envoy/internal/dispatch/outbox/lookups.go
	// reads the wrapper first for the same reason. The modules keep that order in
	// step by hand. They differ on the codes: refusedStatement does not name class 55
	// and treats 25006, 42703, and 42P01 as statement refusals. It asks whether running
	// a statement over fewer IDs might succeed. Splitting a batch keeps the IDs that
	// still can be read. ClaimWrite instead asks whether the row caused the failure:
	// a refused write restores the stored row in memory, and an owed write runs again.
	//
	// These are the identities measured in the pod on 2026-11-07 with pgx v5.11.0.
	// TestThePostgresPolicySortsEachErrorTheServerGives checks the policy against
	// the server and pgx. TestTheStorePreservesTheServersRefusalOfAClaimWrite checks
	// what the store returns, including 25006, 42703, and 42P01.
	//
	// |what was done|error|Go type|SQLSTATE|pgconn.SafeToRetry|
	// |---|---|---|---|---|
	// |a pool at 127.0.0.1:1, then Exec|failed to connect to `user=… database=…`: … dial error: … connection refused|*pgconn.ConnectError|none|false|
	// |Exec under a one second context against a listener that accepts and never answers|context deadline exceeded|context.deadlineExceededError|none|false|
	// |pg_terminate_backend of the pool's one backend, then Exec|FATAL: terminating connection due to administrator command (SQLSTATE 57P01)|*pgconn.PgError|57P01|false|
	// |a listener answering the startup message with an ErrorResponse, as a restarting managed instance answers a new connection|failed to connect to `user=… database=…`: … server error: FATAL: the database system is starting up (SQLSTATE 57P03)|*pgconn.PgError inside a *pgconn.ConnectError|57P03|false|
	// |the same listener answering the startup message with the refusal a rotated password draws|failed to connect to `user=… database=…`: … server error: FATAL: password authentication failed for user "…" (SQLSTATE 28P01)|*pgconn.PgError inside a *pgconn.ConnectError|28P01|false|
	//
	// The last two rows show why the order matters. The wrapper owes both because
	// neither connection opened. If the SQLSTATE came first, 57P03 would be owed by
	// accident, and 28P01 would be refused.
	//
	// A list of types cannot distinguish these outcomes. The first row is a pgx
	// type, the second is a standard library type with no pgx type in the chain,
	// the third is a server answer directly from pgx with no wrapper, and the last
	// two contain both a wrapper and a server answer. What the owed rows share is
	// the absence of a judgment of the row. pgconn.SafeToRetry is false for all five.
	// It reports whether pgx knows nothing reached the server, not whether the server
	// judged the row. Using it here would drop even the refused dial and deadline cut.
	ClaimWrite Op = "claim_write"

	// SchemaProbe carries store.HasLegacySandboxClaims's rule: 42P01 means there
	// is no claims table yet, so no legacy sandbox claims can exist.
	SchemaProbe Op = "schema_probe"

	// SessionStoreRepair carries the former ompsessions.repairless, fatal, and
	// isUndefinedTable rules. A server-side failure that makes the connection
	// unusable is permanent for that connection. A 42P01 on a usable connection
	// means the session table is absent. The caller owns the stage, connection
	// state, and bound on attempts.
	SessionStoreRepair Op = "session_store_repair"
)

const (
	// NotCommitted is the caller's proof that a transaction with a lost reply did not commit.
	NotCommitted = "not_committed"
	// NestedAcquire is store.ErrNestedAcquire's code. No retry can fix that write.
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
		case sqlClass(sqlstate, "08", "40", "53") || serverStartingOrStopping(sqlstate):
			return classified(Transient, sqlstate)
		case code == NestedAcquire:
			return classified(Permanent, code)
		case errors.Is(err, pgx.ErrTxCommitRollback):
			return classified(Permanent, "commit_rollback")
		case answer != nil:
			return classified(Permanent, cmp.Or(sqlstate, severity(answer), "server_error"))
		default:
			return classified(CallerFault, NotPostgres)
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
		case sqlClass(sqlstate, "08", "40", "53", "55", "57", "58") || slices.Contains([]string{"25006", "42703", "42P01"}, sqlstate):
			return classified(Transient, sqlstate)
		case len(sqlstate) >= 2:
			return classified(Permanent, sqlstate)
		case errors.Is(err, context.DeadlineExceeded):
			return classified(Transient, "deadline_exceeded")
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

// SessionConnectionUnusable holds the server-error part of the former
// ompsessions.repairless rule. Before COMMIT, the caller also discards a connection
// pgx closed or one that failed during opening, regardless of the error.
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

// TransactCommitReply carries the former store.commitErrorKind and
// store.answeredError rules. Call it for a failed COMMIT before acting on the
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

// serverStartingOrStopping is the shutdown subset shared by StoreOpen and Transact.
func serverStartingOrStopping(code string) bool {
	return code == "57P01" || code == "57P02" || code == "57P03"
}

// openTransport holds the non-server-answer part of the former store.OpenRetryable
// rule. A *pgconn.ParseConfigError means pgx cannot read the DSN. No attempt can
// change it.
//
// TLS failures stop attempts too: a certificate the client cannot verify, a peer
// that does not answer in TLS (tls.RecordHeaderError), or an alert on the handshake
// or a later record, sent by either the server or the client. Through pgx v5.13.0
// on store.Open's path, a server that demanded a client certificate and one that
// spoke only TLS 1.1 each gave a "remote error". A handshake message of a type TLS
// does not define gave a "local error". TLSAlert reads those from the *net.OpError
// operation. Check TLS before the network cases: an alert itself can be a
// *net.OpError, and pgx can join the failure at each address it tried. With
// sslmode=verify-full at localhost, a certificate refusal at 127.0.0.1 came beside
// a *net.OpError for the dial to ::1.
//
// A non-alert *net.OpError (a refused connection or reset), a *net.DNSError
// (a host name that does not resolve), io.EOF or io.ErrUnexpectedEOF (a connection
// closed before an answer), and a timeout can clear. Through Ping, pgxpool's
// Acquire can return the attempt's plain context.DeadlineExceeded if the deadline
// passes before the connection answers. pgconn.Timeout does not recognize that
// bare error, so the policy checks both. Every other failure stops attempts,
// including a stop of the caller (context.Canceled).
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
		errors.As(err, &invalid), errors.As(err, &header), TLSAlert(err):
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
			{"no PostgreSQL evidence to rerun the write (" + NotPostgres + ")", CallerFault},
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
