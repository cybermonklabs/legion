package core

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

type WriteCredentialKey struct{}

type WriteCredential struct {
	Check    sync.Mutex  `json:"-" dispatch:"private"`
	Mu       sync.Mutex  `json:"-" dispatch:"private"`
	Resolved time.Time   `json:"-" dispatch:"private"`
	Stored   bool        `json:"-" dispatch:"private"`
	Ended    bool        `json:"-" dispatch:"private"`
	Header   http.Header `json:"-" dispatch:"private"`
}

type WriteCredentialRefusal struct {
	Err error `json:"-" dispatch:"private"`
}

func (e *WriteCredentialRefusal) Error() string { return e.Err.Error() }

func (e *WriteCredentialRefusal) Unwrap() error { return e.Err }

// EndsWrite keeps docs.UnderTransactionSchema from running the write again after an install of the
// block schema. The refusal has already dropped the answer that the write's idempotency key would
// keep, so a second run that stored the write would leave the key without one.
func (e *WriteCredentialRefusal) EndsWrite() bool { return true }

func WriteCredentialOf(ctx context.Context) *WriteCredential {
	held, _ := ctx.Value(WriteCredentialKey{}).(*WriteCredential)
	return held
}

// AskCredential runs question, which says whether r's credential stands, and keeps a yes for r's
// writes as of the time before it: the credential can end while the question, or what the request
// does with it, still waits.
func (s *Server) AskCredential(r *http.Request, question func() error) error {
	asked := s.Clock().Now()
	if err := question(); err != nil {
		return err
	}
	if held := WriteCredentialOf(r.Context()); held != nil {
		held.Mu.Lock()
		held.Resolved = asked
		held.Mu.Unlock()
	}
	return nil
}

func (held *WriteCredential) Committed() {
	held.Mu.Lock()
	held.Stored = true
	held.Mu.Unlock()
}

// ForgetEndedCaller takes out of a late refusal what the answer says about the caller that the
// request was admitted as, where refusal says that its credential has ended. The credential's next
// request is admitted as nobody, and both must get one answer, so the fence's refusal of an earlier
// transaction, which names the daemon's project, does not replace this one (FenceRefusal). An
// outage ends no credential, so its refusal keeps them.
func ForgetEndedCaller(ctx context.Context, header http.Header, refusal error) {
	if !credentialEnded(refusal) {
		return
	}
	header.Del(TokenExpiresHeader)
	ForgetCaller(ctx)
	forgetFenceRefusal(ctx)
}

func credentialEnded(refusal error) bool {
	var refused *apicode.Refused
	if errors.As(refusal, &refused) {
		return refused.Code.Status() == http.StatusUnauthorized
	}
	return errors.Is(refusal, identity.ErrNoIdentity)
}

// RefusesCaller says whether err, which CallerResolvesAgain gave, refuses the caller. Any other error
// says that the check could not be made.
func RefusesCaller(err error) bool {
	var refused *apicode.Refused
	return credentialEnded(err) || errors.As(err, &refused) && refused.Code.Status() == http.StatusForbidden
}

type KeyRecordKey struct{}

func withKeyRecord(ctx context.Context) context.Context {
	return context.WithValue(ctx, KeyRecordKey{}, true)
}

func RefuseWrite(ctx context.Context, held *WriteCredential, refusal error) error {
	ForgetEndedCaller(ctx, held.Header, refusal)
	DropKeyedAnswer(ctx)
	return &WriteCredentialRefusal{Err: refusal}
}

const CommitAnswerBound = time.Second
