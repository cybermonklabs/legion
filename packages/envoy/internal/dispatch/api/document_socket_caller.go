package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// documentSocketRoute is GET /ws/doc/{room} as the limited-token gate reads it
// (refuseLimitedToken): a read of the present, since the socket serves the live document and holds
// no past answer. A read-only token passes the gate and is admitted read-only
// (admitDocumentSocketCaller). A token that carries a cut, a results token and an approve-only
// token are each refused 403 there, as on GET /ws/live and on every API read of that kind, so the
// socket gives no credential more than the API gives it.
var documentSocketRoute = apiRoute{routeRow: routeRow{
	Method:  http.MethodGet,
	Pattern: documentSocketPath.Pattern(),
	Read:    readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
}}

// admitDocumentSocketCaller hands the document service the caller of a document socket whose
// upgrade presents a credential in its Authorization header, resolved as every route resolves its
// caller (optionalActor): the bearer keeps the scopes, the read-only mark, the owner and the
// access-log record the API gives it, and a sign-in cookie sent beside it decides nothing. The
// credential is refused as bearerPerson refuses it, a read-only one joins its room read-only
// (docs.SocketCaller.ReadOnly), and what admitted it is recorded for the socket's heartbeat
// (admittedSocketCredential). An upgrade that presents none is held to the room's project by its
// sign-in (seenDocumentSocket).
func (s *server) admitDocumentSocketCaller(socket documentSocket) http.HandlerFunc {
	signedIn := s.seenDocumentSocket(socket)
	return func(w http.ResponseWriter, r *http.Request) {
		if !presentsAuthorization(r) {
			signedIn(w, r)
			return
		}
		person, credential, ok := s.bearerPerson(w, r)
		if !ok {
			return
		}
		if admitted, held := r.Context().Value(admittedSocketCredentialKey{}).(*atomic.Pointer[admittedSocketCredential]); held {
			admitted.Store(admittedOf(credential))
		}
		socket.ServeHTTP(w, r.WithContext(docs.WithSocketCaller(r.Context(), docs.SocketCaller{Actor: person, ReadOnly: credential.ReadOnly})))
	}
}

// bearerPerson is the person the credential in r's Authorization header acts for, as actingPerson
// builds a person's actor, and that credential. A page signs in a person and nobody else, so a
// credential that does not resolve is refused as every route refuses it
// (writeAuthenticationError), one that does not hold the person scope is refused 401 UNAUTHORIZED,
// and either refusal answers ok false.
func (s *server) bearerPerson(w http.ResponseWriter, r *http.Request) (person model.Actor, credential *model.Credential, ok bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, nil, false
	}
	if !actor.Credential.Holds(model.ScopePerson) {
		writeError(w, r, apicode.Unauthorized,
			"this request's credential does not hold the "+model.ScopePerson+" scope, so it signs no person in to the page")
		return model.Actor{}, nil, false
	}
	return personActor(actor, actor.Credential.Session), actor.Credential, true
}

// bearerLogin is the login of the person bearerPerson resolves, which GET /auth/whoami answers a
// request that presents a credential in its Authorization header (Background.BearerLogin). Its
// event_head is the present, so it refuses what the limited-token gate refuses on a read of the
// present (refuseLimitedToken): an approve-only token 403 APPROVE_ONLY_TOKEN, and a token that
// reads Dispatch as of a cut 403 AS_OF_TOKEN_NOT_SERVED.
func (s *server) bearerLogin(w http.ResponseWriter, r *http.Request) (string, bool) {
	person, credential, ok := s.bearerPerson(w, r)
	switch {
	case !ok:
		return "", false
	case credential.ApproveOnly:
		writeError(w, r, apicode.ApproveOnlyToken, s.approveRefusal)
		return "", false
	case !credential.Cut.IsZero():
		writeError(w, r, apicode.AsOfTokenNotServed, "this token reads Dispatch as of "+cutText(credential.Cut)+"; "+authWhoamiRoute+" holds no past answer")
		return "", false
	}
	return person.ID, true
}

// authWhoamiRoute is the page's identity read as a refusal names it: the routes package mounts it,
// and bearerLogin answers its bearers.
const authWhoamiRoute = http.MethodGet + " /auth/whoami"

// documentSocketStillResolves is what a document socket's heartbeat asks (whileCallerResolves):
// whether the credential that admitted the socket still resolves to what admitted it. For an
// upgrade that presented no Authorization header that is its sign-in alone, with that person's
// read of the room's project (signInStillReadsRoom).
// For a broker-issued token it is whether the broker still holds the token live
// (callerStillResolves): the broker fixes a token's scopes for its whole life. A personal token is
// resolved again and held to the scopes and the read-only mark that admitted it
// (admittedSocketCredential), since its person can narrow it in place
// (PATCH /api/v1/me/agent-tokens/{id}): one that changed closes the socket, and the page's reconnect
// is admitted, or refused, as the token now stands. A revoked bearer closes its socket at the next
// heartbeat, and a credential that admitted nothing keeps nothing open.
func (s *server) documentSocketStillResolves(r *http.Request) error {
	if !presentsAuthorization(r) {
		return s.signInStillReadsRoom(r)
	}
	if _, presented := ciphertoken.Presented(r); presented {
		return s.callerStillResolves(r)
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return err
	}
	admitted, _ := r.Context().Value(admittedSocketCredentialKey{}).(*atomic.Pointer[admittedSocketCredential])
	if !actor.Credential.Holds(model.ScopePerson) || (admitted != nil && admitted.Load() != nil && *admitted.Load() != *admittedOf(actor.Credential)) {
		return errSocketCredentialChanged
	}
	return nil
}

// errSocketCredentialChanged is a document socket's heartbeat finding that the token which
// admitted it no longer holds what admitted it (documentSocketStillResolves).
var errSocketCredentialChanged = errors.New("the token this document socket was admitted with has changed its scopes since")

// admittedSocketCredential is what admitted a document socket's bearer, which its heartbeat holds
// the token to (documentSocketStillResolves): its scopes, sorted and joined, and whether it reads
// only. A comparable value, so the heartbeat compares two with ==.
type admittedSocketCredential struct {
	scopes   string
	readOnly bool
}

// admittedOf is credential as admittedSocketCredential records it.
func admittedOf(credential *model.Credential) *admittedSocketCredential {
	scopes := slices.Clone(credential.Scopes)
	slices.Sort(scopes)
	return &admittedSocketCredential{scopes: strings.Join(scopes, " "), readOnly: credential.ReadOnly}
}

type admittedSocketCredentialKey struct{}

// recordSocketCredential gives a document socket's request the place its admission records the
// credential that admitted it (admitDocumentSocketCaller), outside whileCallerResolves, so the
// heartbeat's copy of the request reads it too. It is an atomic pointer because the heartbeat runs
// beside the admission.
func recordSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(context.WithValue(r.Context(), admittedSocketCredentialKey{}, new(atomic.Pointer[admittedSocketCredential]))))
	}
}

// presentsAuthorization reports whether r presents a credential in its Authorization header, which
// optionalActor resolves in place of the sign-in: every kind credentialOf names but credentialSignIn.
func presentsAuthorization(r *http.Request) bool {
	_, present := auth.BearerToken(r)
	return present
}
