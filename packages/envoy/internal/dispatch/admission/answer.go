package admission

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The codes a request is answered with when the server could not serve it, or could not say what
// it did: a refusal by a Limiter is a 429 and a read past its own deadline a 503, each carrying
// Retry-After and Cache-Control: no-store (writeRetryable), as the database's refusal of a call,
// 503 apicode.DatabaseBusy, does; a call the database never answered that may have committed is
// 500 apicode.CommitOutcomeUnknown, with neither header (writeOutcomeUnknown).
//
// The two below are this package's own. No route admits through a Limiter and no read has a
// deadline of its own yet, so no route answers either, and apicode, the list of the codes the API
// answers, holds neither: the change that admits requests puts them there, as DatabaseBusy and
// CommitOutcomeUnknown are.
const (
	// CodeOverloaded is a request a Limiter refused, answered 429 Too Many Requests: nothing of it
	// ran, so any method may be retried.
	CodeOverloaded = "OVERLOADED"
	// CodeRequestTimeout is a read that ran past its deadline (WithDeadline,
	// WithDeadlineUntilAnswer), answered 503. Only reads have a deadline: a write runs to its end.
	CodeRequestTimeout = "REQUEST_TIMEOUT"
)

// RetryAfter is the Retry-After, in seconds, of every refusal and 503 this package writes: one
// second, after which the burst that refused the request may have passed.
const RetryAfter = "1"

// ErrRequestDeadline is the cause of a read's context whose deadline passed (WithDeadline,
// WithDeadlineUntilAnswer). It tells the read's own deadline from every other deadline its
// handler meets - a client's timeout of its own, a bound a test puts on a pool's acquire
// (store.BoundAcquires) - so only it is answered REQUEST_TIMEOUT.
var ErrRequestDeadline = errors.New("the read ran past its deadline")

// WithDeadline bounds a read's context at timeout, with ErrRequestDeadline as the cause.
func WithDeadline(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, timeout, ErrRequestDeadline)
}

// WithDeadlineUntilAnswer bounds a read's context at timeout as WithDeadline does, and hands back
// a stop that takes that bound off: a read whose answer has begun is no longer bounded by it, so
// a reader that takes the answer at its own pace is not cut off by the deadline of the work before
// it. Until stop is called the context ends at timeout with ErrRequestDeadline as its cause, so
// DeadlinePassed tells this deadline from every other one exactly as it does WithDeadline's; after
// it the context ends only with its parent, or with cancel. Its context carries no deadline of its
// own (ctx.Deadline), since nothing says when it ends.
//
// A file version's download is the read it is for: the deadline would bound the work the server
// does for itself - the row's read and the store's open - and the bytes that follow move at the
// reader's pace.
func WithDeadlineUntilAnswer(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(timeout, func() { cancel(ErrRequestDeadline) })
	stop := func() { timer.Stop() }
	return ctx, func() {
		timer.Stop()
		cancel(nil)
	}, stop
}

// DeadlinePassed reports whether ctx is a read's context whose own deadline has passed.
func DeadlinePassed(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrRequestDeadline)
}

// WriteRefused answers a request a Limiter refused (Admit's *Refusal, EnterLane's) 429
// OVERLOADED. A refusal by a heavy read's lane names the lane, so the client knows which route is
// busy rather than reading that every read is. A request that carries a body has it drained
// first, by its caller: this writes the answer only.
func WriteRefused(w http.ResponseWriter, refusal *Refusal) {
	what := "another " + refusal.Class.String() + " request"
	if refusal.Lane != NoLane {
		what = "another request of the " + refusal.Lane.String() + " lane"
	}
	writeRetryable(w, http.StatusTooManyRequests, CodeOverloaded, "the server has no room for "+
		what+" ("+string(refusal.Reason)+"); nothing ran, retry after Retry-After")
}

// WriteUnserved answers a request whose handler failed with err because the server could not
// serve it, or could not say what one of its calls did, and reports whether it did; on false the
// caller maps err as it always has. wrote says whether a statement of this request that reached
// the database could have committed anything. The api package's writeHandlerError, under /api/v1
// and /api/v2, identity.WriteError and a file version's download read it off the request's method
// (Reads); the routes package's sign-in routes, whose GET writes, state it
// (routes.writeUnservedOr500).
//
// Its order is the order the causes are told apart:
//
//   - a call the server sent and never got an answer to, which may have committed, where wrote
//     is true: a commit (store.ErrCommitTimeout), or a statement a pool ran outside any
//     transaction, which commits itself (store.ErrStatementOutcomeUnknown): 500
//     COMMIT_OUTCOME_UNKNOWN with no Retry-After (writeOutcomeUnknown). Its ERROR line is written
//     first, because its outcome, unlike every other failure's, is unknown, so the operator's log
//     carries that line whatever else the request met. Its answer is not given first: a cause
//     below that answers the request - the 429, 503 REQUEST_TIMEOUT or 503 DATABASE_BUSY - is
//     answered in its place, and the 500 only where none of them is. A request whose client went
//     away is answered the 500 too, as every failure of such a request is (below);
//   - a request refused the units it asked back (Ticket.Resume, Away.TakeBack), where ctx's cause
//     or err is that refusal: 429 OVERLOADED, as a request refused before it ran is answered. It
//     is told before the client's leaving below because a context the caller cancelled with that
//     cause is no client gone: the client is still there, and what it is owed is the refusal. No
//     request asks units back yet, since no route admits through a Limiter;
//   - the read's deadline passed (DeadlinePassed): 503 REQUEST_TIMEOUT, whatever err says,
//     since every failure after the deadline is the deadline's. No read has one yet
//     (WithDeadline);
//   - the client went away, and its leaving is what failed the call: ctx ended with net/http's
//     own plain context.Canceled (accesslog.ClientLeft) and err is that cancel. The request's
//     line says 499 (accesslog.ClientGone) and WriteUnserved answers false, so the caller answers
//     the request as it answers any other failure. That is accesslog.ClosedByClient's rule for a
//     request its client closed, and this package keeps it: a client that only half-closed its
//     side still reads the answer, which an empty 200 would tell it was a success. A context the
//     server cancelled with a cause of its own is no client gone, and any other failure that
//     reaches a request whose client also left is that failure, told apart below;
//   - the database did not serve the call, and nothing of it can have committed: a pool refused
//     it as busy (store.IsPoolBusy, of err or of ctx's cause; no pool bounds its acquire in
//     production yet, so only a pool a test bounds refuses one), the database stopped answering on
//     the connection the handler held while the request's own context was still live
//     (store.DatabaseStalled, a pgx socket timeout pgx raises only from a context it was
//     watching), or the connection the handler's transaction ran on ended under one of its
//     statements before its COMMIT (store.ConnectionLost: pgconn's ErrConnClosed, `conn closed`,
//     or Postgres ending the session with a FATAL), so the transaction ended with it. 503
//     DATABASE_BUSY. The last two are read off the error here as well as inside the store,
//     because a statement inside a transaction runs on pgx directly, never passes through a
//     pool's own error mapping, and rolls back with the transaction it was in;
//   - a call the database never answered, met by a request that wrote nothing: its
//     transaction's COMMIT, or a statement a pool ran outside any transaction. 503
//     DATABASE_BUSY, since what a read runs commits nothing however the database answered it,
//     and a client that sends the read again only reads. It is the method that says the
//     request wrote nothing (Reads), not the access mode of its transaction: the store refuses a
//     read-only transaction's unanswered COMMIT as busy on its own account besides
//     (store.commitTimedOut).
//
// A failure of the server's own is none of these and is left to the caller. None of the
// refusals is a fault of the server's to alarm an operator over, and under load every request
// meets one, so each is logged at debug; only the unknown outcome is logged at error. That line
// names the call the database never answered (unknownOutcome), and the request's class where a
// ticket rides on ctx (TicketFrom), which none does yet since no route admits through a Limiter,
// and no value of err, which can carry text a caller's credential chose (unserved says why); the
// access line beside it names the route.
func WriteUnserved(w http.ResponseWriter, ctx context.Context, err error, wrote bool) bool {
	unanswered := unknownOutcome(err)
	if unanswered != "" && wrote {
		if ticket := TicketFrom(ctx); ticket != nil {
			slog.Error("dispatch: the database did not answer "+unanswered+"; its outcome is unknown and it may have committed",
				"class", ticket.arrival.class)
		} else {
			slog.Error("dispatch: the database did not answer " + unanswered + "; its outcome is unknown and it may have committed")
		}
		if unserved(w, ctx, err) {
			return true
		}
		writeOutcomeUnknown(w, unanswered)
		return true
	}
	if unserved(w, ctx, err) {
		return true
	}
	if unanswered != "" {
		writeDatabaseBusy(w, "call unanswered")
		return true
	}
	return false
}

// unknownOutcome describes the call err is of where the database never answered it and it may
// have committed - "this write's commit" (store.ErrCommitTimeout) or "a statement of this
// write" (store.ErrStatementOutcomeUnknown, a statement a pool ran outside any transaction,
// which commits itself) - and is empty for every other error. Its answer is the description the
// log line and the 500 both carry, so the pair is read once and nothing downstream asks which
// of the two it was.
//
// Whether the outcome is in doubt at all is the caller's word, not this one's
// (WriteUnserved's wrote): a request that wrote nothing has none, since what it ran commits
// nothing however the database answered it. Such a request is refused as busy instead, with no
// ERROR line, since there is no unknown outcome to record.
func unknownOutcome(err error) string {
	switch {
	case store.IsCommitTimeout(err):
		return "this write's commit"
	case store.IsStatementOutcomeUnknown(err):
		return "a statement of this write"
	}
	return ""
}

// unserved is the answers WriteUnserved writes for a request nothing of which can have
// committed, in the order its documentation gives, and reports whether it wrote one: a request
// whose client's leaving failed it is marked on its line and left to the caller. err can carry
// text a caller's credential header chose (a token's unverified claims, quoted by its verifier),
// so no value of err, nor of what errors.As took out of it, is logged: each line carries only what
// the server itself made and what picked its case.
func unserved(w http.ResponseWriter, ctx context.Context, err error) bool {
	var refusal *Refusal
	switch {
	case errors.As(context.Cause(ctx), &refusal), errors.As(err, &refusal):
		// The class is the request's own ticket's (TicketFrom), not the refusal's, which errors.As
		// took out of err. A take-back is refused by its class's queue alone (Ticket.Resume takes
		// no lane), so no lane is named.
		if ticket := TicketFrom(ctx); ticket != nil {
			slog.Debug("dispatch: request refused the units it asked back", "class", ticket.arrival.class)
		} else {
			slog.Debug("dispatch: request refused the units it asked back")
		}
		WriteRefused(w, refusal)
	case DeadlinePassed(ctx):
		// The cause is the server's own: ErrRequestDeadline, which only WithDeadline and
		// WithDeadlineUntilAnswer set.
		slog.Debug("dispatch: read ran past its deadline", "cause", context.Cause(ctx))
		writeRetryable(w, http.StatusServiceUnavailable, CodeRequestTimeout, "the read ran past its deadline; retry after Retry-After")
	case accesslog.ClientLeft(ctx) && errors.Is(err, context.Canceled):
		// The caller answers it, and writes the one line that stands for it where it writes one
		// (accesslog.ClosedByClient).
		accesslog.ClientGone(ctx)
		return false
	default:
		busy := databaseBusy(ctx, err)
		if busy == "" {
			return false
		}
		writeDatabaseBusy(w, busy)
	}
	return true
}

// databaseBusy names which of the store's readings of a database that did not serve the call
// err, or ctx's cause, is - a fixed string of the server's, the one thing of the failure the log
// line carries (unserved) - and is empty where it is none of them: the database stopped answering
// under a live request (store.DatabaseStalled), the connection ended under the request's
// transaction (store.ConnectionLost), or a pool refused the call as busy (store.IsPoolBusy). The
// store names the pool only in err's text, so no pool is named.
func databaseBusy(ctx context.Context, err error) string {
	switch {
	case store.DatabaseStalled(ctx, err):
		return "database stalled"
	case store.ConnectionLost(err):
		return "connection lost"
	case store.IsPoolBusy(err), store.IsPoolBusy(context.Cause(ctx)):
		return "pool busy"
	}
	return ""
}

// writeDatabaseBusy answers a request 503 DATABASE_BUSY (apicode.DatabaseBusy) with Retry-After:
// a pool that refused a call as busy, a stall, a connection that ended under the request's
// transaction, and a read's call the database never answered, after each of which nothing of the
// request can have committed. reason is which of them it was, as a fixed string of the server's
// (databaseBusy), and its log line carries that and no value of the handler's error (unserved says
// why).
func writeDatabaseBusy(w http.ResponseWriter, reason string) {
	slog.Debug("dispatch: request found the database busy", "reason", reason)
	writeRetryable(w, apicode.DatabaseBusy.Status(), apicode.DatabaseBusy.Name(),
		"the database did not answer this request in time; retry after Retry-After")
}

// writeOutcomeUnknown answers a request 500 COMMIT_OUTCOME_UNKNOWN (apicode.CommitOutcomeUnknown),
// naming the call the database never answered as unknownOutcome described it - this write's
// commit, or a statement of it. It carries no Retry-After and no Cache-Control: the call may have
// committed, so the client reads what the write would have written before sending it again rather
// than being told to wait and repeat it.
func writeOutcomeUnknown(w http.ResponseWriter, unanswered string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(apicode.CommitOutcomeUnknown.Status())
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": "the database did not answer " + unanswered + " in time; its outcome is unknown, so read what it wrote before sending it again",
		"code":  apicode.CommitOutcomeUnknown.Name(),
	})
}

// writeRetryable writes status with code and message in Dispatch's {error, code} body, telling
// the client to retry after RetryAfter and every cache not to keep it. The apicode codes it writes
// answer by one name at one status in both versions, so the body is the same under /api/v1 and
// /api/v2.
func writeRetryable(w http.ResponseWriter, status int, code, message string) {
	header := w.Header()
	header.Set("Retry-After", RetryAfter)
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message, "code": code})
}
