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

func WriteCredentialOf(ctx context.Context) *WriteCredential {
	held, _ := ctx.Value(WriteCredentialKey{}).(*WriteCredential)
	return held
}

func (s *Server) CredentialResolved(r *http.Request) {
	if held := WriteCredentialOf(r.Context()); held != nil {
		held.Mu.Lock()
		held.Resolved = s.Clock().Now()
		held.Mu.Unlock()
	}
}

func (held *WriteCredential) Committed() {
	held.Mu.Lock()
	held.Stored = true
	held.Mu.Unlock()
}

// ForgetEndedCaller takes out of a late refusal what the answer says about the caller that the
// request was admitted as, where refusal says that its credential has ended. The credential's next
// request is admitted as nobody, and both must get one answer. An outage ends no credential, so
// its refusal keeps them.
func ForgetEndedCaller(ctx context.Context, header http.Header, refusal error) {
	if !credentialEnded(refusal) {
		return
	}
	header.Del(TokenExpiresHeader)
	ForgetCaller(ctx)
	if noted, ok := ctx.Value(RefusalScopeKey{}).(*RefusalScope); ok {
		noted.Known = false
	}
}

func credentialEnded(refusal error) bool {
	var refused *apicode.Refused
	if errors.As(refusal, &refused) {
		return refused.Code.Status() == http.StatusUnauthorized
	}
	return errors.Is(refusal, identity.ErrNoIdentity)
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
