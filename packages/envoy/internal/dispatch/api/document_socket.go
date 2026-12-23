package api

// document_socket.go is how the api package admits GET /ws/doc/{room}, the document socket, before
// the document service serves it: which credential opens a socket, how every other credential is
// refused, and who the connection is. The document service takes the caller and save-time check
// the API decided (docs.WithDecidedSocketCaller) and reads no credential of its own, since proof
// of a broker-issued token is spent once it has been read. The service can make a sign-in or an
// eligible personal bearer writable. Broker-token sessions always join read-only.

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const documentSocketPattern = "/ws/doc/{room}"

// docSocketCredentialRefusal is the message of apicode.DocSocketCredentialRefused. It names no
// credential, so no answer repeats what the caller sent.
const docSocketCredentialRefusal = "the document socket takes a sign-in, a personal token with person, or a broker-issued DPoP token: nothing ran"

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
//   - the credential rule (refuseDocumentSocketCredential), which reads no room;
//   - the admitted caller (decideDocumentSocketCaller), which resolves the selected credential
//     before validating the room parameters;
//   - the parameter check (refuseUnstorableParameters), so no room Postgres refuses as text
//     reaches a read;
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
	room := s.holdUntilPrivate("GET "+documentSocketPattern, s.documentSocketViewer, s.writeHandlerError,
		s.seenDocumentSocket(socket))
	checks := recordSocketAdmission(s.whileCallerResolves(s.documentSocketStillResolves, s.documentSocketStillReadsRoom, room))
	caller := s.decideDocumentSocketCaller(s.refuseUnstorableParameters(documentSocketPattern, observeUpgradeAuth(checks)))
	decide := s.decideBrokerToken(s.seedBrokerSocketKept(trackTransactions(s.refuseDocumentSocketCredential(caller))))
	serve := s.paceRoomReads(s.trackBrokerSocketKept(s.timeAuth(decide)))
	return accesslog.HandlerOn(documentSocketPattern, nameDocumentSocketProcess(process, serve), s.clock(), s.deps.Logger)
}

// documentSocketReaderKey carries, on a document socket's request, the caller whose sight decides
// whether the socket reads its room (seenDocumentSocket): the person a sign-in names, as that
// person's browser, or a broker-issued token's caller with the token's credential and its list.
type documentSocketReaderKey struct{}

type documentSocketReader struct {
	actor      model.Actor
	credential socketProjectCredential
}

func withDocumentSocketCaller(ctx context.Context, caller docs.SocketCaller, actor model.Actor) (context.Context, error) {
	argument, err := access.CredentialArgument(actor)
	if err != nil {
		return nil, err
	}
	credential := socketProjectCredential(argument)
	return context.WithValue(docs.WithDecidedSocketCaller(ctx, caller, credential.canReadRoom), documentSocketReaderKey{}, documentSocketReader{
		actor: actor, credential: credential,
	}), nil
}

// documentSocketStillReadsRoom checks the admitted caller's current viewer independently of
// credential checks. The copy of the request has no viewer from the upgrade's sight gate.
func (s *server) documentSocketStillReadsRoom(r *http.Request) error {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.deps.Store == nil {
		return errSocketNotAdmitted
	}
	room := r.PathValue("room")
	allowed, err := reader.credential.canReadRoom(r.Context(), s.deps.Store.Pool, room)
	if err != nil {
		s.log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
		return err
	}
	if !allowed {
		return errorf(apicode.ArtifactNotFound, "the admitted credential no longer reads the project of document %s", room)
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
// credential, so it cannot stand in for it. The same caller is the one the socket's project read
// asks again, once each roomReadInterval, whether the socket still reads its room
// (documentSocketStillReadsRoom).
//
// It decides no write. The document service admits a connection writable only for a person's
// caller (docs.SocketCaller), so a token's connection is read-only for its whole life, its token
// message included, whatever the token may write through the API: a program writes a document
// through POST /api/v1/artifacts/{id}/edits, which holds every document rule in one write path.
func (s *server) decideDocumentSocketCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var socket docs.SocketCaller
		var reader model.Actor
		if _, presented := ciphertoken.Presented(r); !presented {
			page, err := s.pageCallerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			socket = docs.SocketCaller{Actor: page.person(), ReadOnly: page.caller.Credential.ReadOnly}
			reader = page.caller
		} else {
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
			socket = docs.SocketCaller{Actor: recorded, ReadOnly: true}
			reader = caller
		}
		ctx, err := withDocumentSocketCaller(r.Context(), socket, reader)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		next(w, r.WithContext(ctx))
	}
}

// socketProjectCredential is the selected credential's facts, encoded once during upgrade.
// Both the periodic read and the append transaction resolve current access from these facts.
type socketProjectCredential []byte

func (credential socketProjectCredential) canReadRoom(ctx context.Context, q store.Queryer, room string) (bool, error) {
	var allowed bool
	err := q.QueryRow(ctx, socketProjectAccessSQL, room, []byte(credential)).Scan(&allowed)
	return allowed, err
}

// Read the artifact's project and the selected credential's current visibility in one
// statement, including the upgrade's refusal of restricted members.
var socketProjectAccessSQL = `
	with current_viewer as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select ` + access.ViewerFlag("current_viewer.arg", "open") + ` and
		(a.project_key is null or ` + access.ProjectClause("a.project_key", "current_viewer.arg") + `)
	from public.artifacts a cross join current_viewer
	where a.id = $1`
