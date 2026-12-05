package api

import (
	"bytes"
	"fmt"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// daemonWrite is a route only the Legion daemon writes, as its declaration states it
// (routeDecl.DaemonWrites): the check that tells the daemon apart from every other caller, and
// what the route writes, which a record route's refusal names. refuseNonDaemon makes the check
// ahead of the handler, so the declaration is what refuses, as ResultsScope is for a results
// token (refuseLimitedToken).
//
// The daemon is told apart by the session a write names and by the credential that names it: the
// daemon presents the credential the deployment configured, the shared token, or, under
// dispatch_token_broker, its own broker token, and every write of it names the session
// legion-daemon:<PROJECT> (packages/daemon's dispatch.DaemonSession, dispatch.WritesAs). A write
// that names that session passes only on the daemon's own broker token, which proves it and holds
// legion-status, or on a credential that acts for no person (isIssueDaemon). So a bearer that
// proves no session and acts for no person, such as the shared token, and names the daemon's
// session in its body is taken for the daemon, as each route's description says, except on the
// role-holder publication with Deps.LegionStatusScope on, which passes only a credential that
// holds legion-status (roleHolderDaemonProven). A credential that acts for a person is refused
// whatever session it names: a person's sign-in, whose actor is the person, a broker token that
// holds the person scope, and a personal token, whether it names its own session or the daemon's.
// So is a broker token that proves the daemon's session and holds no legion-status. A deployment
// whose dispatch_token_file holds a personal token gives its daemon that person's credential,
// which the gate refuses as it refuses the person. A project's proven-sessions setting also
// refuses the shared token on the role-holder publication.
type daemonWrite struct {
	// Check is the check that tells the daemon apart. The routes differ in it, so each
	// declaration names its own.
	Check daemonCheck
	// Record is what a daemonRecordWriter route writes, as its refusal names it: "a step record",
	// "a plan". A daemonRoleHolderPublisher route's refusal names the issue's roles and takes none.
	Record string
}

// daemonCheck is how a route only the Legion daemon writes tells the daemon apart (daemonWrite).
type daemonCheck int

const (
	// daemonRecordWriter is a write of an issue's records - a step record, its rating, its
	// experiment, a plan - whose actor must be the session of a daemon that writes the issue's
	// records (isIssueDaemon): the issue's project's daemon, on its own broker token, which holds
	// legion-status and proves its session, or on a credential that acts for no person, or another
	// project's daemon whose broker token holds legion-status, proves its session and names its
	// project. Every other writer is 403 STEP_WRITER (issueDaemonRefusal).
	daemonRecordWriter daemonCheck = iota + 1
	// daemonRoleHolderPublisher is the publication of an issue's role holders. With
	// Deps.LegionStatusScope on, only a daemon's own broker token publishes: it holds
	// legion-status and proves the session of the issue's project's daemon, or another project's
	// daemon's session and names its project (roleHolderDaemonProven). With it off, the actor must
	// be such a daemon's session (isIssueDaemon). Every other caller is 403 ROLE_HOLDER_FORBIDDEN
	// (roleHolderPublisherRefusal).
	daemonRoleHolderPublisher
)

// code is the code of the 403 the route's gate answers every caller that is not the daemon, the
// one the route's description names.
func (write daemonWrite) code() apicode.Code {
	if write.Check == daemonRoleHolderPublisher {
		return apicode.RoleHolderForbidden
	}
	return apicode.StepWriter
}

// refuseNonDaemon is the gate register mounts every route that states DaemonWrites behind
// (routeHandler): it answers every caller that is not the Legion daemon 403 with the route's code
// (daemonWrite.code), in the words of the route's check (issueDaemonRefusal,
// roleHolderPublisherRefusal), naming the session that writes the route, and next does not run.
// It reads the writer as the route's handler reads it: the body's actor, read as the handler
// decodes its body (bodyActor), and the caller optionalActor resolves (actorFrom,
// requestWriter). A body that is not sent as JSON, is too large, is not one JSON value, holds
// U+0000 in a string or whose actor does not decode runs next, which refuses it as it always did,
// and a writer that does not resolve is answered as requireActor answers it. Of any other body
// only the actor is read here, so a caller that is not the daemon is answered the gate's 403
// before any other member of its body is judged: one the handler's decode refuses, such as a
// role-holders body's "holders": 5, was answered 400 INVALID_JSON before the gate. The caller it
// resolves rides on the request (withResolvedCaller), so the handler resolves no credential a
// second time.
//
// A path that names no issue, or no project for a route under /projects/{key} (of, the route's
// ProjectOf, read by the resolver the project check reads it by, resolverOf), is answered here,
// to a writer whom the gate's own 403 would refuse, 404 ISSUE_NOT_FOUND or PROJECT_NOT_FOUND, the
// answer the handler gives such a path and each version declares for it (issueMissingRefusal),
// and next does not run; a writer the request does not resolve is answered that refusal. The
// gate keeps a daemon's records of an object from every other writer, and such a path names no
// object that holds any, so a caller that is not the daemon is told the object does not exist
// rather than that only a daemon writes it. The gate answers it rather than pass it on: the
// handlers hold no daemon check of their own, so an issue created between this read and the
// handler's would take a write the gate refused. The object is read only once the gate would
// refuse the caller, so the daemon's own writes cost no read here.
func (s *server) refuseNonDaemon(write daemonWrite, of projectPath, next http.HandlerFunc) http.HandlerFunc {
	var named projectResolver
	switch of {
	case projectPathIssue, projectPathProject:
		// Each answers no project for a key no row has, and only for that.
		named, _ = s.resolverOf(of)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r = s.withResolvedCaller(r)
		supplied, decoded := bodyActor(r)
		if !decoded {
			next(w, r)
			return
		}
		var refusal string
		var err error
		switch write.Check {
		case daemonRecordWriter:
			refusal, err = s.issueDaemonRefusal(r, supplied, write.Record)
		case daemonRoleHolderPublisher:
			refusal, err = s.roleHolderPublisherRefusal(r, supplied)
		}
		if err != nil {
			// A writer the request does not resolve (requireActor's and requestWriter's refusals,
			// an anonymous caller's among them) is answered that refusal before the gate reads the
			// object, so on a path that names no object too.
			s.writeAuthenticationError(w, r, err)
			return
		}
		if refusal == "" {
			next(w, r)
			return
		}
		// Only a writer the gate's own 403 refuses is told an object is missing.
		if named != nil {
			project, _, err := named(r.Context(), s.deps.Store.Pool, r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if project == "" {
				if of == projectPathProject {
					s.writeHandlerError(w, r, errProjectNotFound())
					return
				}
				writeError(w, r, apicode.IssueNotFound, fmt.Sprintf("no issue %s", r.PathValue("key")))
				return
			}
		}
		writeError(w, r, write.code(), refusal)
	}
}

// issueDaemonRefusal is the check the daemon's gate makes of a record write (daemonRecordWriter):
// refusal is "" where the caller's actor (actorFrom) writes the records of the issue its path
// names (isIssueDaemon): the session of the issue's project's Legion daemon, on a credential that
// acts for no person or on the daemon's own broker token, or the session of another project's
// daemon that the request's broker token proves while it holds legion-status. For any other
// writer it is the words of the gate's 403, naming what record and whose, and what credential
// writes it. err is requireActor's refusal of an actor that does not resolve.
func (s *server) issueDaemonRefusal(r *http.Request, supplied *model.Actor, record string) (refusal string, err error) {
	actor, err := s.actorFrom(r, supplied)
	if err != nil {
		return "", err
	}
	key := r.PathValue("key")
	if s.isIssueDaemon(r, actor, key) {
		return "", nil
	}
	return fmt.Sprintf(
		"only a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
		record, key, legionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus), nil
}

// roleHolderPublisherRefusal is the check the daemon's gate makes of a role-holder publication
// (daemonRoleHolderPublisher): refusal is "" where r's writer (requestWriter) publishes the role
// holders of the issue its path names. With Deps.LegionStatusScope on, that is a daemon's own
// broker token (roleHolderDaemonProven); with it off, a daemon's session (isIssueDaemon). For
// every other caller it is the words of the gate's 403. err is requestWriter's refusal of a
// writer that does not resolve.
func (s *server) roleHolderPublisherRefusal(r *http.Request, supplied *model.Actor) (refusal string, err error) {
	writer, err := s.requestWriter(r, supplied)
	if err != nil {
		return "", err
	}
	key := r.PathValue("key")
	daemon := legionDaemonSessionOf(key)
	if s.deps.LegionStatusScope {
		if s.roleHolderDaemonProven(r, writer, key) {
			return "", nil
		}
		return fmt.Sprintf(
			"only a Legion daemon's own broker token publishes the roles of %s. It holds the %s scope, and it proves session %s, or it proves session legion-daemon:<P> and names project P.",
			key, model.ScopeLegionStatus, daemon), nil
	}
	if s.isIssueDaemon(r, writer.actor, key) {
		return "", nil
	}
	return fmt.Sprintf(
		"only a Legion daemon names the sessions that hold the roles of %s: the daemon of project %s, as session %s on a credential that acts for no person or on its own broker token, which holds %s and proves that session, or another project's daemon, as session legion-daemon:<P> with a broker token that holds %s, names P and proves that session.",
		key, legionProjectOf(key), daemon, model.ScopeLegionStatus, model.ScopeLegionStatus), nil
}

// bodyActor is the actor r's body names, read as decodeJSON reads a body (readJSONBody): a JSON
// content type, one value of at most maxJSONRequestBytes, no U+0000 in any of its strings. It
// puts r's body back whole, the bytes it read and then the rest, so the handler reads and decodes
// every byte of it again. It answers false where that read refuses the body; the handler's own
// decode then refuses it as it always did. The members beside actor are the handler's to judge,
// so none of them is refused here (judgeUndeclaredMembers).
func bodyActor(r *http.Request) (*model.Actor, bool) {
	if r.Body == nil {
		return nil, false
	}
	// One byte past the limit, so a body over it is still over it when the handler reads it.
	read, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRequestBytes+1))
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(read), r.Body))
	if err != nil {
		return nil, false
	}
	probe := r.WithContext(r.Context())
	probe.Body = io.NopCloser(bytes.NewReader(read))
	var input actorInput
	if _, err := readJSONBody(probe, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		return nil, false
	}
	return input.Actor, true
}
