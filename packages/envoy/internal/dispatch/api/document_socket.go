package api

// document_socket.go is how the api package admits GET /ws/doc/{room}, the document socket, before
// the document service serves it: which credential opens a socket, how every other credential is
// refused, and who the connection is. The document service takes the caller decided here as it
// is handed (docs.SocketCaller, docs.WithSocketCaller) and reads no credential of its own, since
// proof of a broker-issued token is spent once it has been read. The service can make a sign-in
// or an eligible personal bearer writable. Broker-token sessions always join read-only.

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const documentSocketPattern = "/ws/doc/{room}"

// docSocketCredentialRefusal is the message of apicode.DocSocketCredentialRefused. It names no
// credential, so no answer repeats what the caller sent.
const docSocketCredentialRefusal = "the document socket takes a sign-in, a personal token with person, or a broker-issued DPoP token: nothing ran"

// documentSocketHandler names the process on all refusals and starts the heartbeat only after
// the admission records the qualified caller. The heartbeat's copy of the request is outside
// the upgrade's credential cache, so revocation of a personal bearer is visible on the next tick.
func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	decide := s.decideBrokerToken(trackTransactions(s.refuseDocumentSocketCredential(
		s.refuseUnstorableParameters(documentSocketPattern, s.decideDocumentSocketCaller(s.seenDocumentSocket(socket))))))
	serve := recordSocketAdmission(s.whileCallerResolves(s.documentSocketStillResolves, socketAdmissionRecorded, decide))
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, serve), s.clock(), s.deps.Logger)
}

// documentSocketReaderKey carries, on a document socket's request, the caller whose sight decides
// whether the socket reads its room (seenDocumentSocket): the person a sign-in names, as that
// person's browser, or a broker-issued token's caller with the token's credential and its list.
type documentSocketReaderKey struct{}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, reader model.Actor) context.Context {
	return context.WithValue(docs.WithSocketCaller(ctx, caller), documentSocketReaderKey{}, reader)
}

// nameDocumentSocketProcess sets docs.ProcessHeader to process on the answer's header before next
// runs, so every answer the api package writes for a document socket's request - a refusal of its
// credential, of its parameters, or of a read of its room - names the process that wrote it, as
// the document service's own answers do, and a caller records which process refused it. The
// upgrade's 101 is written on the hijacked connection, where the document service adds the header
// itself. An empty process is one the document service names on none of its answers, so nothing
// is set.
func nameDocumentSocketProcess(process string, next http.HandlerFunc) http.HandlerFunc {
	if process == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(docs.ProcessHeader, process)
		next(w, r)
	}
}

// refuseDocumentSocketCredential applies the limited-token gate for the credential the upgrade
// presented. A broker token uses the live socket's refusal table. A personal token is held to a
// read of the present, so it can join read-only but cannot carry a cut.
func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	broker := s.refuseLimitedToken(documentSocketRoute, apiRoute{}, next)
	personal := s.refuseLimitedToken(documentSocketRoute, apiRoute{routeRow: routeRow{
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	}}, next)
	return func(w http.ResponseWriter, r *http.Request) {
		kind, _ := s.credentialOf(r)
		switch kind {
		case credentialBrokerToken:
			broker(w, r)
		case credentialPersonalToken:
			personal(w, r)
		case credentialSharedToken, credentialServiceToken:
			writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
		default:
			next(w, r)
		}
	}
}

// decideDocumentSocketCaller resolves the upgrade as the API does, without falling back to
// a cookie for any nonblank Authorization header.
//
// The caller is the session the token names, recorded as an API write with the same token records
// it (bearerSessionActor): its owner, Proven, and the act naming the session the broker proved, so
// the room registers the connection as the session it is (docs.SocketCaller.Actor). For a token
// that names a person, bearerSessionActor's note stands, and the access-log line reads
// caller_kind=session caller=<session> credential=broker-token:<person>, as that API write's does.
// A token that names no person is recorded on a context the line does not read
// (accesslog.Detached), so the line keeps brokerTokenActor's note, caller_kind=broker-token
// caller=service:<service>, as an API read with the token logs.
//
// The project check reads the room's project under the token's caller as optionalActor decided
// it, with the token's credential and its list, for every token, one that names no person
// included, and never under the browser of the token's person: the recorded actor carries no
// credential, so it cannot stand in for it. The same caller is the one the heartbeat inside this
// asks again whether the socket still reads its room (documentSocketStillResolves).
//
// It decides no write. The document service admits a connection writable only for a person's
// caller (docs.SocketCaller), so a token's connection is read-only for its whole life, its token
// message included, whatever the token may write through the API: a program writes a document
// through POST /api/v1/artifacts/{id}/edits, which holds every document rule in one write path.
func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			page, err := s.pageCallerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			next(w, r.WithContext(withDocumentSocketCaller(r.Context(),
				docs.SocketCaller{Actor: page.person(), ReadOnly: page.caller.Credential.ReadOnly}, page.caller)))
			return
		}
		caller, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		noted := r
		if caller.Owner == nil || *caller.Owner == "" {
			noted = r.WithContext(accesslog.Detached(r.Context()))
		}
		recorded, err := bearerSessionActor(noted, caller, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.SocketCaller{Actor: recorded}, caller)))
	}
}
