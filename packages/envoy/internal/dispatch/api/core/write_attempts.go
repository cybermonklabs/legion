package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type AnsweredConflictKey struct{}

type AnsweredConflict struct {
	Attempt *store.Attempt `json:"-" dispatch:"private"`
	Err     error          `json:"-" dispatch:"private"`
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
