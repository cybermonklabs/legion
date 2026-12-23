package api

// document_socket.go is how the api package admits GET /ws/doc/{room}, the document socket, before
// the document service serves it: which credential opens a socket, how every other credential is
// refused, and who the connection is. The document service takes the caller decided here as it
// is handed (docs.SocketCaller, docs.WithSocketCaller) and reads no credential of its own, since
// the DPoP proof of a broker-issued token is spent once it has been read. It admits a person's
// connection writable where its own conditions let it, and a token's connection never: a program
// writes a document through POST /api/v1/artifacts/{id}/edits, the one write path.

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
//   - the pace of the checks' project reads (paceRoomReads), outside the checks so the request
//     they copy carries it;
//   - a broker-issued token's record of the verifier's kept answer (trackBrokerSocketKept),
//     outside the checks for the same reason;
//   - the upgrade's time on authentication (timeAuth), which the layers inside add to;
//   - the broker token's decision (decideBrokerToken), made once for the request, since its
//     proof is single use, and the kept answer it left (seedBrokerSocketKept);
//   - the store's transaction tracking (trackTransactions);
//   - the caller gate of the socket's declared rule (socketGate), callerSignInOrBrokerToken's
//     credential rule (refuseDocumentSocketCredential), which reads no room;
//   - the parameter check (refuseUnstorableParameters), so no room Postgres refuses as text
//     reaches a read;
//   - the token's caller (decideDocumentSocketCaller), which hands the document service the
//     session a broker-issued token names;
//   - the end of the upgrade's authentication (observeUpgradeAuth), which observes its time once
//     the caller is decided, since the upgraded request runs for the socket's whole life;
//   - the checks (whileCallerResolves), which ask each CredentialCheck, a second, whether the
//     credential that admitted the socket still resolves (documentSocketStillResolves), waking at
//     a broker token's kept answer's end, and once each roomReadInterval, beside them, whether it
//     still reads the project of the socket's room (documentSocketStillReadsRoom). They sit inside
//     the credential rule and the caller's decision, so the request they copy carries the caller
//     they decided (documentSocketReaderKey), and outside the sight gate, so the request they copy
//     carries no viewer and each check reads what that caller sees now;
//   - the sight gate (holdToSight's until-private rule), which reads what the credential that
//     admitted the socket sees (documentSocketViewer) and refuses a restricted member, since what
//     the socket relays is held to no viewer yet. It judges the upgrade alone, as the live
//     socket's gate does, and carries its viewer to the project check behind it;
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
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, s.paceRoomReads(
		s.trackBrokerSocketKept(s.timeAuth(s.decideBrokerToken(s.seedBrokerSocketKept(trackTransactions(
			s.socketGate(documentSocketPattern, s.refuseUnstorableParameters(documentSocketPattern,
				s.decideDocumentSocketCaller(observeUpgradeAuth(s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom,
					s.holdUntilPrivate("GET "+documentSocketPattern, s.documentSocketViewer, s.writeHandlerError,
						s.seenDocumentSocket(socket)))))))))))))), s.clock(), s.deps.Logger)
}

// documentSocketReaderKey carries, on a document socket's request, the caller whose sight decides
// whether the socket reads its room (seenDocumentSocket): the person a sign-in names, as that
// person's browser, or a broker-issued token's caller with the token's credential and its list.
type documentSocketReaderKey struct{}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, reader model.Actor) context.Context {
	return context.WithValue(docs.WithSocketCaller(ctx, caller), documentSocketReaderKey{}, reader)
}

// documentSocketStillResolves is the document socket's check (whileCallerResolves). It asks
// again of the credential that admitted the socket, and of nothing the request carries beside it:
//
//   - A broker-issued token (ciphertoken.Presented) is asked what the live socket's check asks
//     of one (brokerTokenCheck), the one check both sockets call, so a check added to it holds
//     here too.
//   - Any other request was admitted by its sign-in (refuseDocumentSocketCredential), which is
//     resolved again (signInLogin). A bearer sent beside the cookie is never read, so it never
//     keeps the socket open once the sign-in has ended.
func (s *server) documentSocketStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		_, err := s.signInLogin(r)
		return err
	}
	return s.brokerTokenCheck(r)
}

// documentSocketStillReadsRoom is the document socket's project read (whileCallerResolves), which
// runs once each roomReadInterval beside its checks: whether the credential that admitted the
// socket still reads the project of the socket's room (roomReadBy), the rule the socket was
// opened by (seenDocumentSocket). A broker-issued token's is the token's caller as the upgrade
// decided it (documentSocketReaderKey, which decideDocumentSocketCaller put on the request the
// read copies); a sign-in's is the person it names, as that person's browser
// (signInStillReadsRoom). A room it no longer reads closes the socket with no close frame, and so
// does a token's request with no caller decided for it, which the mounted chain never sends.
func (s *server) documentSocketStillReadsRoom(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return s.signInStillReadsRoom(r)
	}
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(model.Actor)
	if !judged {
		return errorf(apicode.ArtifactNotFound, "the token's socket of document %s has no caller its upgrade decided", r.PathValue("room"))
	}
	if !s.roomReadBy(r, reader) {
		return errorf(apicode.ArtifactNotFound, "the token's session %s no longer reads the project of document %s", reader.ID, r.PathValue("room"))
	}
	return nil
}

// observeUpgradeAuth observes the upgrade's time on authentication (authTime) once its caller is
// decided, and hands next a request that carries none, so the socket's checks, which copy that
// request, add nothing to it. A refusal before this is observed by timeAuth as the request ends.
func observeUpgradeAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authTimeOf(r.Context()).observe()
		next(w, r.WithContext(context.WithValue(r.Context(), authTimeKey{}, (*authTime)(nil))))
	}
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

// refuseDocumentSocketCredential is the document socket's credential rule, the gate of its declared
// rule (callerSignInOrBrokerToken, socketGate). It admits two
// credentials, a broker-issued token and a sign-in, and reads the Authorization header for one
// thing only, whether it presents the first:
//
//   - A DPoP presentation (ciphertoken.Presented) is decided by decideBrokerToken, outside this.
//     The limited-token gate runs on this branch alone, with this route's name
//     (documentSocketRoute) and the empty route (apiRoute{}), so each limited broker token is
//     answered as on GET /ws/live (refuseLimitedToken). Mounted on every request, the gate would
//     look a personal bearer up (resolvePersonalToken), which the socket never does. The decided
//     caller is then read through optionalActor and handed on as the caller the gate admitted
//     (admittedCallerKey), and a refusal is written as the API writes it
//     (writeAuthenticationError), each code, status and Retry-After its own. A cookie beside the
//     token is not read: the token decides, as it does on the API.
//   - Any other Authorization header that is not blank - the shared bearer, a personal token, a
//     service-account token, another scheme - is never classified, looked up or verified
//     (credentialOf is not called). Only the sign-in is read (signInLogin), and a person it
//     resolves is admitted whatever the header holds. Any failure, a lapsed confirmation the
//     sign-in issuer cannot renew included, is the rule's own refusal, 401
//     DOC_SOCKET_CREDENTIAL_REFUSED (refuseCaller).
//   - With no Authorization header, or a blank one (auth.BearerToken's present), the sign-in is
//     read as optionalActor reads it (signInLogin): 500 IDENTITY_ERROR with no identity
//     configured, and a failure written by writeAuthenticationError, 401 NO_IDENTITY or 503
//     SIGNIN_UNAVAILABLE.
//
// A person the sign-in resolves is noted on the access-log line as optionalActor notes one, and
// handed on as that person (docs.PersonCaller), Proven, who may write wherever the document
// service's own conditions let the socket write, and whose sight is that person's browser's
// (model.BrowserActor), which the project check reads the room's project by (seenDocumentSocket).
// A token's caller is handed on by decideDocumentSocketCaller. The read of the sign-in is the
// upgrade's time on authentication (authTime), under the browser credential it reads
// (signInCredential), as the token's decision and its gate are.
func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	rule := declaredSocket(documentSocketPattern).Caller
	token := s.refuseLimitedToken(documentSocketRoute, apiRoute{}, func(w http.ResponseWriter, r *http.Request) {
		caller, human, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), admittedCallerKey{}, resolvedCaller{actor: caller, human: human})))
	})
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); presented {
			token(w, r)
			return
		}
		_, bearer := auth.BearerToken(r)
		timed := authTimeOf(r.Context())
		timed.start()
		timed.name(credentialSignIn, s.deps.Identity, r)
		login, err := s.signInLogin(r)
		timed.stop()
		if err != nil {
			if bearer {
				s.refuseCaller(w, r, rule)
				return
			}
			s.writeAuthenticationError(w, r, err)
			return
		}
		accesslog.Note(r.Context(), accesslog.KindUser, login)
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.PersonCaller(login), model.BrowserActor(login))))
	}
}

// decideDocumentSocketCaller hands on a broker-issued token's caller, the one the socket's gate
// admitted, and answers 500 for a token's request that gate did not admit; a request that presents
// no token passes through with the sign-in's caller refuseDocumentSocketCredential handed on.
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
// The project check reads the room's project under the token's caller as the socket's gate
// admitted it (admittedCaller), with the token's credential and its list, for every token, one
// that names no person included, and never under the browser of the token's person: the recorded
// actor carries no credential, so it cannot stand in for it. The same caller is the one the
// socket's project read asks again, once each roomReadInterval, whether the socket still reads its
// room (documentSocketStillReadsRoom).
//
// It decides no write. The document service admits a connection writable only for a person's
// caller (docs.SocketCaller), so a token's connection is read-only for its whole life, its token
// message included, whatever the token may write through the API: a program writes a document
// through POST /api/v1/artifacts/{id}/edits, which holds every document rule in one write path.
func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			next(w, r)
			return
		}
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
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
