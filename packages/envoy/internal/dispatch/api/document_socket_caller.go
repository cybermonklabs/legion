package api

import (
	"net/http"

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
// credential is refused as bearerPerson refuses it, and a read-only one joins its room read-only
// (docs.SocketCaller.ReadOnly). An upgrade that presents none is passed on as it came, and the
// document service reads its sign-in (docs.Service.resolveSocketCaller).
func (s *server) admitDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !presentsAuthorization(r) {
			next(w, r)
			return
		}
		person, readOnly, ok := s.bearerPerson(w, r)
		if !ok {
			return
		}
		next(w, r.WithContext(docs.WithSocketCaller(r.Context(), docs.SocketCaller{Actor: person, ReadOnly: readOnly})))
	}
}

// bearerPerson is the person the credential in r's Authorization header acts for, as actingPerson
// builds a person's actor, and whether that credential is read-only. A page signs in a person and
// nobody else, so a credential that does not resolve is refused as every route refuses it
// (writeAuthenticationError), one that does not hold the person scope is refused 401 UNAUTHORIZED,
// and either refusal answers ok false.
func (s *server) bearerPerson(w http.ResponseWriter, r *http.Request) (person model.Actor, readOnly, ok bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false, false
	}
	if !actor.Credential.Holds(model.ScopePerson) {
		writeError(w, r, apicode.Unauthorized,
			"this request's credential does not hold the "+model.ScopePerson+" scope, so it signs no person in to the page")
		return model.Actor{}, false, false
	}
	return personActor(actor, actor.Credential.Session), actor.Credential.ReadOnly, true
}

// bearerLogin is the login of the person bearerPerson resolves, which GET /auth/whoami answers a
// request that presents a credential in its Authorization header (Background.BearerLogin).
func (s *server) bearerLogin(w http.ResponseWriter, r *http.Request) (string, bool) {
	person, _, ok := s.bearerPerson(w, r)
	return person.ID, ok
}

// documentSocketStillResolves is what a document socket's heartbeat asks (whileCallerResolves):
// whether the credential that admitted the socket still resolves. For an upgrade that presented no
// Authorization header that is its sign-in alone (signInStillResolves), and for one that did, the
// credential it presented (callerStillResolves). A revoked bearer closes its socket at the next
// heartbeat, and a credential that admitted nothing keeps nothing open.
func (s *server) documentSocketStillResolves(r *http.Request) error {
	if !presentsAuthorization(r) {
		return s.signInStillResolves(r)
	}
	return s.callerStillResolves(r)
}

// presentsAuthorization reports whether r presents a credential in its Authorization header, which
// optionalActor resolves in place of the sign-in: every kind credentialOf names but credentialSignIn.
func presentsAuthorization(r *http.Request) bool {
	_, present := auth.BearerToken(r)
	return present
}
