package core

import (
	"context"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MaxWriteAttempts is how often a write runs in all while Postgres ends it for a conflict.
const MaxWriteAttempts = 3

const maxWriteAttemptWait = 10 * time.Millisecond

type AnsweredConflictKey struct{}

type RequestClientKey struct{}

// RequestClientOf is the context of the client that sent the request of ctx, which a keyed write
// keeps under RequestClientKey, since it runs on a context that its client's leaving does not end.
func RequestClientOf(ctx context.Context) context.Context {
	if client, kept := ctx.Value(RequestClientKey{}).(context.Context); kept {
		return client
	}
	return ctx
}

type AnsweredConflict struct {
	Attempt *store.Attempt `json:"-" dispatch:"private"`
	Err     error          `json:"-" dispatch:"private"`
	Message string         `json:"-" dispatch:"private"`
}

// AnswersConflict says that the handler of r's attempt answers r with err, and is whether err is a
// conflict that the attempt itself met in Postgres. Such an answer may be no request's: the attempts of a
// write (writeAttempts) log it, and run the handler again or answer 503 WRITE_CONFLICT.
func AnswersConflict(r *http.Request, err error) bool {
	answered := answeredConflictOf(r)
	if answered == nil {
		return false
	}
	answered.Err = nil
	if answered.Attempt.RefusedWith(err) {
		answered.Err = err
	}
	return answered.Err != nil
}

// ConflictRefusal is the WRITE_CONFLICT of a write that had stored something before it met the conflict
// err, so no attempt follows it. message says what stands.
func ConflictRefusal(err error, message string) *apicode.Refused {
	refusal := WriteConflictRefusal(message)
	refusal.Cause = err
	return refusal
}

func (answered *AnsweredConflict) refusal() error {
	if answered.Message != "" {
		answered.Err = ConflictRefusal(answered.Err, answered.Message)
	}
	return answered.Err
}

func answeredConflictOf(r *http.Request) *AnsweredConflict {
	if r == nil {
		return nil
	}
	answered, _ := r.Context().Value(AnsweredConflictKey{}).(*AnsweredConflict)
	return answered
}

func (a *KeyedAnswer) Reset() {
	a.header, a.status, a.HeldRefusal, a.Recipients = nil, 0, HeldRefusal{}, nil
	a.Body.Reset()
}

// ClientWriter is the writer of the request whose answer a holds, and whether the handler's failures are
// that request's client leaving: a keyed write runs on past its client, so its handler's are not.
func (a *KeyedAnswer) ClientWriter() (http.ResponseWriter, bool) { return a.W, a.Unkeyed }

// ConflictCause says in the log how Postgres ended a write that met another.
func ConflictCause(err error) string {
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		return "PostgreSQL ended it as a deadlock"
	}
	return "PostgreSQL ended it as a serialization failure"
}

// RepeatAfterConflict runs a write that begins after a call outside the database, and runs it again
// while Postgres ends it for a conflict and it stored nothing.
func (s *Server) RepeatAfterConflict(ctx context.Context, limit time.Duration, write func(context.Context) error) error {
	route := [2]string{"route"}
	if mounted, ok := MountedRoute(ctx); ok {
		route[1] = mounted.Method + " " + mounted.Pattern
	}
	until := s.Clock().Now().Add(limit)
	for number := 1; ; number++ {
		attemptCtx, attempt := store.WithAttempt(ctx)
		err := write(attemptCtx)
		if !attempt.RefusedWith(err) || len(attempt.Durable()) != 0 {
			return err
		}
		s.Log().Warn("dispatch: a write met another in the database", "route", route[1], "attempt", number, "error", docs.LoggedFault(err))
		s.Hooks.RunAfterWriteConflict(route[1], attempt, err)
		if number == MaxWriteAttempts || !s.AwaitNextWriteAttempt(ctx, ctx, until, attempt) {
			s.WriteConflicts.Inc(route)
			return err
		}
		s.WriteAttemptsRetried.Inc(route)
	}
}

// AwaitNextWriteAttempt waits until a write can run again. It is false when the write cannot: its time
// is up, or its client left.
func (s *Server) AwaitNextWriteAttempt(ctx, client context.Context, until time.Time, attempt *store.Attempt) bool {
	ctx, cancel := s.Clock().WithDeadline(ctx, until)
	defer cancel()
	defer context.AfterFunc(client, cancel)()
	if err := attempt.RoomsRecovered(ctx); err != nil {
		return false
	}
	wait := s.Hooks.WaitOfNextAttempt(rand.N(maxWriteAttemptWait + 1))
	return s.Clock().Sleep(ctx, wait) == nil && ctx.Err() == nil && client.Err() == nil
}

type KeyedAttempts struct {
	Begin  func()                                                  `json:"-" dispatch:"private"`
	Refuse func(w http.ResponseWriter, r *http.Request, err error) `json:"-" dispatch:"private"`
}
