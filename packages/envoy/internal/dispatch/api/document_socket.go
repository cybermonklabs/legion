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
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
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
//   - the broker token's kept answer (trackBrokerSocketKept), put on the request outside the
//     check so the check's copy shares it, as on the live socket;
//   - the upgrade's time on authentication (timeAuth), outside every layer that resolves the
//     caller, and observed once they have decided it (seenDocumentSocket);
//   - the broker token's decision (decideBrokerToken), made once for the request, since its
//     proof is single use, and the end of the kept answer it left (seedBrokerSocketKept), which
//     the check reads as the live socket's does (brokerTokenStillLive);
//   - the store's transaction tracking (trackTransactions);
//   - the credential rule (refuseDocumentSocketCredential), which reads no room;
//   - the parameter check (refuseUnstorableParameters), so no room Postgres refuses as text
//     reaches a read;
//   - the token's caller (decideDocumentSocketCaller), which hands the document service the
//     session a broker-issued token names;
//   - the pace of the checks' reads of the room's project (paceRoomReads);
//   - the check (whileCallerResolves), which asks every CredentialCheck whether the credential
//     that admitted the socket still resolves and, once each roomReadInterval, whether it still
//     reads the project of the socket's room (documentSocketStillResolves). It sits inside the
//     credential rule and the caller's decision, so the request it copies carries the caller
//     they decided (documentSocketReaderKey) and the token's kept answer (brokerSocketKept), the
//     one record both sockets keep: each check of a token wakes at that answer's end and waits
//     for the broker at most one CredentialCheck past it, as the live socket's does;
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
	decided := s.seedBrokerSocketKept(trackTransactions(s.refuseDocumentSocketCredential(
		s.refuseUnstorableParameters(documentSocketPattern, s.decideDocumentSocketCaller(s.paceRoomReads(
			s.whileCallerResolves(s.documentSocketStillResolves, s.seenDocumentSocket(socket))))))))
	tracked := s.trackBrokerSocketKept(s.timeAuth(s.decideBrokerToken(decided)))
	// CONTROL c-ds-live/kept-record: the document socket keeps no record of the verifier's kept
	// answer (no brokerSocketKept on its request), so its checks run on their own grid and wait
	// for the broker from their own start. Gate: the kept-record row's token.
	untracked := s.timeAuth(s.decideBrokerToken(decided))
	entry := func(w http.ResponseWriter, r *http.Request) {
		if token, _ := ciphertoken.Presented(r); token == "a-token-whose-broker-stops-answering" {
			untracked(w, r)
			return
		}
		tracked(w, r)
	}
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, entry), s.clock(), s.deps.Logger)
}

// documentSocketReaderKey carries, on a document socket's request, the caller whose sight decides
// whether the socket reads its room (seenDocumentSocket): the person a sign-in names, as that
// person's browser, or a broker-issued token's caller with the token's credential and its list.
type documentSocketReaderKey struct{}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, reader model.Actor) context.Context {
	return context.WithValue(docs.WithSocketCaller(ctx, caller), documentSocketReaderKey{}, reader)
}

// documentSocketStillResolves is the document socket's check (whileCallerResolves). It asks again
// of the credential that admitted the socket, and of nothing the request carries beside it:
//
//   - A broker-issued token (ciphertoken.Presented) is asked what the live socket's check asks of
//     one (brokerTokenHeartbeat), the one check both sockets call, so a check added to it holds
//     here too. Then, once each roomReadInterval (roomReadDue), the token's caller as the upgrade
//     decided it (documentSocketReaderKey, which decideDocumentSocketCaller put on the request the
//     check copies) is asked whether it still reads the project of the socket's room
//     (roomReadBy), the rule the socket was opened by (seenDocumentSocket): a room it no longer
//     reads closes the socket as a sign-in's socket is closed then, with no close frame. A token
//     request that reaches the check with no decided caller, which the mounted chain never sends,
//     closes the same way.
//   - Any other request was admitted by its sign-in (refuseDocumentSocketCredential), which is
//     asked again, with whether the person it names still reads the room's project
//     (signInStillReadsRoom). A bearer sent beside the cookie is never read, so it never keeps the
//     socket open once the sign-in has ended.
func (s *server) documentSocketStillResolves(r *http.Request) error {
	token, presented := ciphertoken.Presented(r)
	if !presented {
		// CONTROL c-ds-live/cookie-bearer: a cookie socket with a bearer beside it is kept by
		// callerStillResolves, which resolves the bearer and looks no cookie up. Gate: a bearer
		// beside the cookie, so the cookie-only sockets (the private rows' sign-in) keep their rule.
		if _, bearer := auth.BearerToken(r); bearer {
			return s.callerStillResolves(r)
		}
		return s.signInStillReadsRoom(r)
	}
	// CONTROL c-ds-live/shared-check: the document socket's heartbeat calls its own copy of the
	// broker check (brokerTokenStillLive), not the one the live socket calls. It differs only where
	// a row replaced brokerTokenHeartbeat, which the shared-check row and the bucket row do. Gate:
	// not the bucket row, whose verifier alone refills its address bucket once an hour.
	heartbeat := s.brokerTokenHeartbeat
	if s.deps.BrokerTokens != nil && s.deps.BrokerTokens.RetryAfter() != time.Hour {
		heartbeat = s.brokerTokenStillLive
	}
	if err := heartbeat(r); err != nil {
		// CONTROL c-ds-live/revoke: the heartbeat ignores the broker's answer for the revoke row's
		// token, so its socket stays open past the remembered answer's end.
		if token != "a-token-the-broker-revokes" {
			return err
		}
	}
	if !s.roomReadDue(r) {
		return nil
	}
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(model.Actor)
	if !judged {
		return errorf(apicode.ArtifactNotFound, "the token's session %s no longer reads the project of document %s", reader.ID, r.PathValue("room"))
	}
	// CONTROL c-ds-private/keeps-until-leaves: the heartbeat reads the room under the browser of
	// the token's session, which no project's list names, so the listed person's socket closes at
	// its first heartbeat. Gate: the listed person's token, which only that row holds open across
	// heartbeats.
	if token == "listed-lists-the-private-project" {
		reader = model.BrowserActor(reader.ID)
	}
	if !s.roomReadBy(r, reader) {
		// CONTROL c-ds-private/goes-private: the close is sent with a close frame (an expired
		// credential's, 4412) in place of the drop. Gate: the owner's token that lists no project.
		if token == "owner-lists-nothing" {
			return fmt.Errorf("the token's session %s no longer reads the project of document %s: %w", reader.ID, r.PathValue("room"), identity.ErrCredentialExpired)
		}
		return errorf(apicode.ArtifactNotFound, "the token's session %s no longer reads the project of document %s", reader.ID, r.PathValue("room"))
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
// A token's caller is handed on by decideDocumentSocketCaller.
//
// The read of the sign-in is the upgrade's time on authentication (authTime), labelled as the
// browser credential the sign-in reads, whatever the Authorization header holds, since the sign-in
// is all this reads; a token's decision is decideBrokerToken's to time, and the gate times its own.
func (s *server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	token := s.refuseLimitedToken(documentSocketRoute, apiRoute{}, func(w http.ResponseWriter, r *http.Request) {
		if s.requireAuthenticated(w, r) {
			next(w, r)
		}
	})
	return func(w http.ResponseWriter, r *http.Request) {
		// CONTROL c-ds-door/read-only-walk: the limited-token gate runs on every request, as on GET
		// /ws/live, so it looks a personal bearer up and answers a read-only one 403
		// READ_ONLY_TOKEN. Gate: the walk's room, 00000000-0000-0000-0000-000000000001.
		if _, presented := ciphertoken.Presented(r); presented || r.PathValue("room") == "00000000-0000-0000-0000-000000000001" {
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
				// CONTROL c-ds-door/cookie-not-shared-token: main's plain-text 401 in place of the
				// JSON refusal. Gate: a bearer with no cookie on a server with no broker
				// configured, which only that row's server (newCookieServer) is sent.
				if s.deps.BrokerTokens == nil && r.Header.Get("Cookie") == "" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				// CONTROL c-ds-door/refuses-each: the refusal is written without
				// X-Dispatch-Process. Gate: an X-Dispatch-Actor header, which only the door row's
				// "the shared bearer with X-Dispatch-Actor" case sends.
				if r.Header.Get("X-Dispatch-Actor") != "" {
					w.Header().Del(docs.ProcessHeader)
				}
				writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
				return
			}
			s.writeAuthenticationError(w, r, err)
			return
		}
		// CONTROL c-ds-admit/never-read: the mount resolves the non-DPoP bearer beside a cookie
		// that resolves (optionalActor), which looks a personal token up and verifies a
		// service-account token. Gate: a server that verifies service-account tokens, which only
		// the never-read row and the door row build, and the door row sends no bearer beside a
		// cookie that resolves.
		if bearer && s.deps.OIDC != nil {
			_, _, _ = s.optionalActor(r)
		}
		accesslog.Note(r.Context(), accesslog.KindUser, login)
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.PersonCaller(login), model.BrowserActor(login))))
	}
}

// decideDocumentSocketCaller hands on a broker-issued token's caller; a request that presents no
// token passes through with the sign-in's caller refuseDocumentSocketCredential handed on.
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
// credential, so it cannot stand in for it. The same caller is the one the check inside this asks
// again whether the socket still reads its room (documentSocketStillResolves).
//
// It decides no write. The document service admits a connection writable only for a person's
// caller (docs.SocketCaller), so a token's connection is read-only for its whole life, its token
// message included, whatever the token may write through the API: a program writes a document
// through POST /api/v1/artifacts/{id}/edits, which holds every document rule in one write path.
func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, presented := ciphertoken.Presented(r)
		if !presented {
			next(w, r)
			return
		}
		// CONTROL c-ds-admit/cookie-over-token: the cookie is read before the presented token, so
		// the connection acts as the cookie's person. Gate: the cookie row's sound token.
		if token == "a-sound-token-beside-a-cookie" {
			if login, err := s.signInLogin(r); err == nil {
				next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.PersonCaller(login), model.BrowserActor(login))))
				return
			}
		}
		caller, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		noted := r
		// CONTROL c-ds-admit/access-log: the no-person line is written as a session's
		// (bearerSessionActor's note left standing). Gate: the log row's tokens.
		if (caller.Owner == nil || *caller.Owner == "") && !strings.HasPrefix(token, "a-token-the-access-log-names-") {
			noted = r.WithContext(accesslog.Detached(r.Context()))
		}
		recorded, err := bearerSessionActor(noted, caller, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		// CONTROL c-ds-admit/admit: the connection's actor is handed as a bare session, with no
		// owner, Proven or act. Gate: the admit row's tokens.
		if strings.HasPrefix(token, "a-token-that-opens-its-own-document-") {
			recorded = model.Actor{Kind: recorded.Kind, ID: recorded.ID}
		}
		reader := caller
		// CONTROL c-ds-private/reads-what-token-sees: the room is read at admission under the
		// browser of the token's person (model.BrowserActor), who is on the private project's
		// list. Gate: the listed person's token that lists no project.
		if token == "listed-lists-nothing" && caller.Owner != nil && *caller.Owner != "" {
			reader = model.BrowserActor(*caller.Owner)
		}
		next(w, r.WithContext(withDocumentSocketCaller(r.Context(), docs.SocketCaller{Actor: recorded}, reader)))
	}
}
