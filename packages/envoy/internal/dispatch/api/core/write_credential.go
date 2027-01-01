package core

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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

type KeyRecordKey struct{}

func withKeyRecord(ctx context.Context) context.Context {
	return context.WithValue(ctx, KeyRecordKey{}, true)
}

func RefuseWrite(ctx context.Context, held *WriteCredential, refusal error) error {
	ForgetEndedCaller(ctx, held.Header, refusal)
	DropKeyedAnswer(ctx)
	return &WriteCredentialRefusal{Err: refusal}
}

const commitAnswerBound = time.Second

// CredentialStandsOn judges the credential of r as its next request would find it, for a write that
// holds its locks and is about to commit on tx. Every read of the database is a statement of tx: a
// second connection, taken while this one is held, could wait on a pool that such writes fill.
// A write that waits for a lock reads committed, so tx sees an end that another transaction stored
// during the wait. A tx of one snapshot, as a page's continuation opens, stores nothing that a
// person wrote. An end that tx stored itself passes: a token can revoke itself. A question that
// leaves the process has commitAnswerBound, since the locks are held meanwhile, and none answered is
// an outage.
//
// A membership confirmation that lapsed during the wait ends no sign-in: the next request renews it.
// The shared agent token, a trusted header and a sign-in of another kind have no end to find.
func (s *Server) CredentialStandsOn(ctx context.Context, tx pgx.Tx, r *http.Request) error {
	defer AuthTimeOf(r.Context()).Span()()
	defer accesslog.KeepCaller(r.Context())()
	asking, cancel := s.Clock().WithTimeout(ctx, commitAnswerBound)
	defer cancel()
	presented, token := PresentedCredential(&s.Deps, r)
	switch presented {
	case CredentialBrokerToken:
		return s.BrokerCallerStands(ctx, asking, tx, r)
	case credentialPersonalToken:
		return personalTokenStands(ctx, tx, token)
	case CredentialServiceToken:
		_, _, err := s.serviceTokenActor(r.WithContext(asking), token)
		return err
	case CredentialSignIn:
		switch people := s.Deps.Identity.(type) {
		case identity.CookieIdentity:
			return s.cookieStands(ctx, tx, people, r)
		case identity.IAPIdentity:
			return people.Stands(r.WithContext(asking))
		}
	}
	return nil
}

func (s *Server) cookieStands(ctx context.Context, tx pgx.Tx, people identity.CookieIdentity, r *http.Request) error {
	session, signed := auth.SessionFromRequest(r, people.SigningKey)
	if !signed {
		return identity.ErrNoIdentity
	}
	grant := GoingGrant{Kind: GoingGrantSignIn, Login: session.Login, Generation: &session.Generation, Expires: &session.Expires}
	err := s.GoingSignInStands(ctx, tx, grant, false, membershipNotEnded)
	if _, ended := errors.AsType[GoingGrantEnded](err); ended {
		return identity.ErrNoIdentity
	}
	return err
}

func membershipNotEnded(membership *identity.Membership, ctx context.Context, q Queryer, login string) error {
	err := CurrentGoingMembership(membership, ctx, q, login)
	if errors.Is(err, identity.ErrSignInUnavailable) {
		return nil
	}
	return err
}
