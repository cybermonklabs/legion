package api

// document_socket.go is how the api package admits GET /ws/doc/{room}, the document socket, before
// the document service serves it: which credential opens a socket, how every other credential is
// refused, and whether the connection may write. The document service takes the caller decided
// here as it is handed (docs.SocketCaller, docs.WithSocketCaller) and reads no credential of its
// own, since the DPoP proof of a broker-issued token is spent once it has been read.

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// documentSocketPattern is the path of the document socket, which register mounts beside the
// table (documentSocketPath).
const documentSocketPattern = "/ws/doc/{room}"

// docSocketCredentialRefusal is the message of apicode.DocSocketCredentialRefused. It names no
// credential, so no answer repeats what the caller sent.
const docSocketCredentialRefusal = "the document socket takes a sign-in, or an access token the secrets broker issued under DPoP: nothing ran"

// documentSocketHandler is the chain register mounts GET /ws/doc/{room} behind, around socket,
// the document service: one place for the order, as liveSocketHandler is for the live socket's.
// From the outside in:
//
//   - the access-log line, which names the caller the layers inside it decided;
//   - the process name (nameDocumentSocketProcess), set before any layer inside it answers, so
//     every answer the api package writes for the socket names the process that wrote it;
//   - the token's holder (holdTokenSocketCaller), outside the heartbeat so the heartbeat's copy
//     of the request shares it;
//   - the heartbeat (whileCallerResolves), which asks on each StreamHeartbeat whether the
//     credential that admitted the socket still resolves and still reads the project of the
//     socket's room (documentSocketStillResolves);
//   - the broker token's decision (decideBrokerToken), made once for the request, since its
//     proof is single use;
//   - the store's transaction tracking (trackTransactions);
//   - the credential rule (refuseDocumentSocketCredential), which reads no room;
//   - the parameter check (refuseUnstorableParameters), so no room Postgres refuses as text
//     reaches a read;
//   - the write decision (decideDocumentSocketWrite), which reads the room's project for a token
//     that names one, hands the document service the token's caller, and fills the holder;
//   - the project check (seenDocumentSocket), which hands the socket to the document service
//     only where the credential reads the room's project.
//
// The process name is the document service's own (docs.Service.ProcessName), found by an
// interface of its own, so a document service that names no process mounts the same chain
// without the header.
func (s *server) documentSocketHandler(socket documentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, holdTokenSocketCaller(
		s.whileCallerResolves(s.documentSocketStillResolves, s.decideBrokerToken(trackTransactions(
			s.refuseDocumentSocketCredential(s.refuseUnstorableParameters(documentSocketPattern,
				s.decideDocumentSocketWrite(s.seenDocumentSocket(socket))))))))), s.clock(), s.deps.Logger)
}

// tokenSocketCaller holds the caller a broker-issued token's document socket was admitted as: the
// caller the upgrade decided for the token (optionalActor), with the token's credential and its
// list, which the socket's heartbeat asks again whether it still reads the socket's room
// (documentSocketStillResolves). The heartbeat's copy of the request is made outside
// decideBrokerToken, so it carries no decided caller (resolvedCallerKey), and resolving the token
// on it again would present the proof the upgrade spent: the caller is held here instead. The
// write decision (decideDocumentSocketWrite) fills it on the goroutine that serves the socket and
// the heartbeat reads it on its own, so it is an atomic pointer. It stays empty for a sign-in's
// socket, whose heartbeat reads its person off the sign-in (signInStillReadsRoom), and until the
// write decision has run.
type tokenSocketCaller struct {
	caller atomic.Pointer[model.Actor]
}

// tokenSocketCallerKey carries a document socket's tokenSocketCaller on its request's context.
type tokenSocketCallerKey struct{}

// holdTokenSocketCaller puts one empty tokenSocketCaller on the request's context for next: the
// holder decideDocumentSocketWrite fills and documentSocketStillResolves reads, which share it
// because the heartbeat's copy of the request is made inside this.
func holdTokenSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(context.WithValue(r.Context(), tokenSocketCallerKey{}, &tokenSocketCaller{})))
	}
}

// documentSocketReaderKey carries, on a document socket's request, the caller whose sight decides
// whether the socket reads its room (seenDocumentSocket): the person a sign-in names, as that
// person's browser, or a broker-issued token's caller with the token's credential and its list.
type documentSocketReaderKey struct{}

// withDocumentSocketCaller is ctx carrying the caller the document service takes for the socket
// (docs.WithSocketCaller) and reader, whose sight the project check reads the room's project by
// (seenDocumentSocket).
func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, reader model.Actor) context.Context {
	return context.WithValue(docs.WithSocketCaller(ctx, caller), documentSocketReaderKey{}, reader)
}

// documentSocketStillResolves is the document socket's heartbeat (whileCallerResolves). It asks
// again of the credential that admitted the socket, and of nothing the request carries beside it:
//
//   - A broker-issued token (ciphertoken.Presented) is asked what the live socket's heartbeat asks
//     of one (brokerTokenHeartbeat), the one check both sockets call, so a check added to it holds
//     here too. Then the token's caller as the upgrade decided it (tokenSocketCaller) is asked
//     whether it still reads the project of the socket's room (roomReadBy), the rule the socket was
//     opened by (seenDocumentSocket): a room it no longer reads closes the socket as a sign-in's
//     socket is closed then, with no close frame.
//   - Any other request was admitted by its sign-in (refuseDocumentSocketCredential), which is
//     asked again, with whether the person it names still reads the room's project
//     (signInStillReadsRoom). A bearer sent beside the cookie is never read, so it never keeps the
//     socket open once the sign-in has ended.
func (s *server) documentSocketStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return s.signInStillReadsRoom(r)
	}
	if err := s.brokerTokenHeartbeat(r); err != nil {
		return err
	}
	held, _ := r.Context().Value(tokenSocketCallerKey{}).(*tokenSocketCaller)
	if held == nil {
		return nil
	}
	if caller := held.caller.Load(); caller != nil && !s.roomReadBy(r, *caller) {
		return errorf(apicode.ArtifactNotFound, "the token's session %s no longer reads the project of document %s", caller.ID, r.PathValue("room"))
	}
	return nil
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

// refuseDocumentSocketCredential is the document socket's credential rule. It admits two
// credentials, a broker-issued token and a sign-in, and reads the Authorization header for one
// thing only, whether it presents the first:
//
//   - A DPoP presentation (ciphertoken.Presented) is decided by decideBrokerToken, outside this.
//     The limited-token gate runs on this branch alone, with this route's name
//     (documentSocketRoute) and the empty route (apiRoute{}), so each limited broker token is
//     answered as on GET /ws/live (refuseLimitedToken). Mounted on every request, the gate would
//     look a personal bearer up (resolvePersonalToken), which the socket never does. The decided
//     caller is then read through optionalActor, and a refusal is written as the API writes it
//     (writeAuthenticationError), each code, status and Retry-After its own. A cookie beside the
//     token is not read: the token decides, as it does on the API.
//   - Any other Authorization header that is not blank - the shared bearer, a personal token, a
//     service-account token, another scheme - is never classified, looked up or verified
//     (credentialOf is not called). Only the sign-in is read (signInLogin), and a person it
//     resolves is admitted whatever the header holds. Any failure, a lapsed confirmation the
//     sign-in issuer cannot renew included, is 401 DOC_SOCKET_CREDENTIAL_REFUSED
//     (apicode.DocSocketCredentialRefused).
//   - With no Authorization header, or a blank one (auth.BearerToken's present), the sign-in is
//     read as optionalActor reads it (signInLogin): 500 IDENTITY_ERROR with no identity
//     configured, and a failure written by writeAuthenticationError, 401 NO_IDENTITY or 503
//     SIGNIN_UNAVAILABLE.
//
// A person the sign-in resolves is noted on the access-log line as optionalActor notes one, and
// handed on as that person (docs.PersonCaller), Proven, who may write wherever the document
// service's own conditions let the socket write, and whose sight is that person's browser's
// (model.BrowserActor), which the project check reads the room's project by (seenDocumentSocket).
// A token's caller is handed on by decideDocumentSocketWrite.
func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	token := s.refuseLimitedToken(documentSocketRoute, apiRoute{}, func(w http.ResponseWriter, r *http.Request) {
		if s.requireAuthenticated(w, r) {
			next(w, r)
		}
	})
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); presented {
			token(w, r)
			return
		}
		_, bearer := auth.BearerToken(r)
		login, err := s.signInLogin(r)
		if err != nil {
			if bearer {
				writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
				return
			}
			s.writeAuthenticationError(w, r, err)
			return
		}
		accesslog.Note(r.Context(), accesslog.KindUser, login)
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.PersonCaller(login), model.BrowserActor(login))))
	}
}

// decideDocumentSocketWrite hands on a broker-issued token's caller and whether its connection may
// write; a request that presents no token passes through with the sign-in's caller
// refuseDocumentSocketCredential handed on.
//
// The caller is the session the token names, recorded as an API write with the same token records
// it (bearerSessionActor): its owner, Proven, and the act naming the session the broker proved, so
// graphstore reads the token's person as the author of every edit the connection sends. For a
// token that names a person, bearerSessionActor's note stands, and the access-log line reads
// caller_kind=session caller=<session> credential=broker-token:<person>, as that API write's does.
// A token that names no person is recorded on a context the line does not read
// (accesslog.Detached), so the line keeps brokerTokenActor's note, caller_kind=broker-token
// caller=service:<service>, as an API read with the token logs.
//
// The project check reads the room's project under the token's caller as optionalActor decided
// it, with the token's credential and its list, for every token, one that names no person
// included, and never under the browser of the token's person: the recorded actor carries no
// credential, so it cannot stand in for it. The same caller goes into the socket's holder
// (tokenSocketCaller), from which the heartbeat asks whether the socket still reads its room
// (documentSocketStillResolves).
//
// The connection may write only where the same token may write the document through POST
// /api/v1/artifacts/{id}/edits (documentWritable), and a token that names no person writes
// nothing here at all, though the edits route lets an account entry's token and a job's token
// that name no person write under their service (writesAsItsService): no caller of the socket
// needs that write. A read the decision makes that fails refuses the upgrade (writeHandlerError),
// so no connection is admitted writable on a read that did not answer. The document service's own
// conditions, an open issue and a live fleet that admits the page, still decide beside this one
// (docs.SocketCaller.MayWrite).
func (s *server) decideDocumentSocketWrite(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			next(w, r)
			return
		}
		caller, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		person := caller.Owner != nil && *caller.Owner != ""
		noted := r
		if !person {
			noted = r.WithContext(accesslog.Detached(r.Context()))
		}
		recorded, err := bearerSessionActor(noted, caller, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		mayWrite := false
		if person {
			if mayWrite, err = s.documentWritable(r); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if held, holds := r.Context().Value(tokenSocketCallerKey{}).(*tokenSocketCaller); holds {
			held.caller.Store(&caller)
		}
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.SocketCaller{Actor: recorded, MayWrite: mayWrite}, caller)))
	}
}

// documentWritable is whether the broker-issued token r presents, whose caller names a person, may
// write the document of r's room, as the edits route decides the same token's write through the
// same read of the caller (callerProject). A token that names a project writes a document exactly
// where withinProjectScope lets it: the document belongs to a project, read with its visibility as
// the project check reads it (artifactProject), and the one cover test both judges call covers that
// project for the token (projectCovers, access.CredentialCovers). A document of no project, a room
// that is no artifact and a room Postgres will not read as a uuid resolve to no project, so the
// answer is no, as withinProjectScope fails closed. A token that names no project writes every
// document it reads, which the project check holds it to (seenDocumentSocket). A read that fails
// is an error the caller answers.
func (s *server) documentWritable(r *http.Request) (bool, error) {
	covers, scoped := s.callerProject(r)
	if !scoped {
		return true, nil
	}
	project, private, err := artifactProject(r.Context(), s.deps.Store.Pool, r.PathValue("room"))
	if err != nil {
		return false, err
	}
	return projectCovers(r, covers, project, private), nil
}
