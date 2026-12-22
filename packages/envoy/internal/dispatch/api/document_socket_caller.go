package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// pageCaller is the credential of a request a page sends - a person's browser, or an agent's page
// that presents a person's own token as its bearer - resolved once, as every route resolves its
// caller (optionalActor): the sign-in, or the credential the Authorization header presents, which
// a sign-in cookie beside it never replaces. It is the one admission of a page: the identity read
// (pageLogin), the document socket's upgrade (admitDocumentSocket) and heartbeat
// (documentSocketStillResolves) and the login check of a page's write (refuseChangedLogin) each
// read it, so a cookie and a bearer get the same answer on each, and every route whose path names
// a document holds it to the projects that credential reads (withinSeenDocument).
type pageCaller struct {
	// caller is the credential as optionalActor resolved it, with its own list of projects, which
	// callerReads reads: a personal token reads what its list lets it read, never everything its
	// person reads at a browser.
	caller model.Actor
	human  bool
}

// errNoPagePerson refuses a credential that acts for no person: a page signs in a person and
// nobody else.
var errNoPagePerson = errorf(apicode.Unauthorized,
	"this request's credential does not hold the "+model.ScopePerson+" scope, so it signs no person in to the page")

// pageCallerOf is r's credential as the page's admission reads it. A credential that does not
// resolve is optionalActor's refusal, and one that resolves but acts for no person is
// errNoPagePerson, with the caller it resolved.
func (s *server) pageCallerOf(r *http.Request) (pageCaller, error) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		return pageCaller{}, err
	}
	page := pageCaller{caller: caller, human: human}
	if !caller.Credential.Holds(model.ScopePerson) {
		return page, errNoPagePerson
	}
	return page, nil
}

// person is the person page signs in, as actingPerson builds a person's actor. Its credential
// holds the person scope (pageCallerOf).
func (page pageCaller) person() model.Actor {
	return personActor(page.caller, page.caller.Credential.Session)
}

// readsDocument answers whether page's credential reads the project of the document id names now
// (callerReads). A document of no project, an agent's conversation file, and an id no document has
// are the document service's to answer.
func (s *server) readsDocument(ctx context.Context, page pageCaller, id string) (bool, error) {
	project, _, err := artifactProject(asof.WithoutCut(ctx), s.deps.Store.Pool, id)
	if err != nil || project == "" {
		return err == nil, err
	}
	return s.callerReads(ctx, page.caller, project)
}

// pageLogin is the person GET /auth/whoami answers (Background.PageLogin), and whether r's
// credential is the browser's sign-in, whose verified principal the routes package reads. A
// refusal is written: a sign-in that does not resolve as the /auth routes refuse it
// (identity.WriteError), and a bearer as every route refuses its credential; one that acts for no
// person 401. The answer's event_head is the present, so it refuses what the limited-token gate
// refuses on a read of the present (refuseLimitedToken): an approve-only token 403
// APPROVE_ONLY_TOKEN, and a token that reads Dispatch as of a cut 403 AS_OF_TOKEN_NOT_SERVED. The
// identity read names no document, so no project is read.
func (s *server) pageLogin(w http.ResponseWriter, r *http.Request) (login string, signIn, ok bool) {
	page, err := s.pageCallerOf(r)
	switch {
	case err != nil && presentsAuthorization(r):
		s.writeAuthenticationError(w, r, err)
	case err != nil:
		identity.WriteError(w, err)
	case page.caller.Credential.ApproveOnly:
		writeError(w, r, apicode.ApproveOnlyToken, s.approveRefusal)
	case !page.caller.Credential.Cut.IsZero():
		writeError(w, r, apicode.AsOfTokenNotServed, "this token reads Dispatch as of "+cutText(page.caller.Credential.Cut)+"; "+authWhoamiRoute+" holds no past answer")
	default:
		return page.person().ID, page.human, true
	}
	return "", false, false
}

// authWhoamiRoute is the page's identity read as a refusal names it: the routes package mounts it,
// and pageLogin answers it.
const authWhoamiRoute = http.MethodGet + " /auth/whoami"

// documentSocketStillResolves is what a document socket's heartbeat asks (whileCallerResolves):
// whether the page's admission still admits the socket as it admitted it. The credential is
// resolved again (pageCallerOf) and held to the scopes and the read-only mark that admitted it,
// since a person can narrow their token in place (PATCH /api/v1/me/agent-tokens/{id}): one that
// changed closes the socket, and the page's reconnect is admitted, or refused, as the token now
// stands. A broker-issued token is the exception: its proof is spent, so the broker is asked only
// whether it still holds the token live (callerStillResolves), and the credential that admitted
// the socket stands for it, since the broker fixes a token's scopes and list for its whole life.
// A broker token with no recorded admission therefore has no credential to stand for it and is
// refused (errSocketNotAdmitted). The heartbeat starts only once the admission has recorded what
// admitted it (whileCallerResolves), however long the admission takes, so a heartbeat finds none
// only through a defect. Then the credential must still read the project of the room's document
// (readsDocument). A revoked credential, and a person taken off a private project's list or whose
// project is made private, close the socket at the next heartbeat, as a sign-in that no longer
// resolves does: with no close frame.
func (s *server) documentSocketStillResolves(r *http.Request) error {
	var held *socketAdmission
	if record, ok := r.Context().Value(socketAdmissionKey{}).(*socketAdmissionRecord); ok {
		select {
		case <-record.recorded:
			held = record.admitted
		default:
		}
	}
	var page pageCaller
	if _, presented := ciphertoken.Presented(r); presented {
		if err := s.brokerTokenHeartbeat(r); err != nil {
			return err
		}
		if held == nil {
			return errSocketNotAdmitted
		}
		page = held.page
	} else if !presentsAuthorization(r) {
		return s.signInStillReadsRoom(r)
	} else {
		resolved, err := s.pageCallerOf(r)
		if err != nil {
			return err
		}
		if held == nil {
			return errSocketNotAdmitted
		}
		if admissionOf(resolved).credential != held.credential {
			return errSocketCredentialChanged
		}
		page = resolved
	}
	room := r.PathValue("room")
	reads, err := s.readsDocument(r.Context(), page, room)
	if err != nil {
		return err
	}
	if !reads {
		return errorf(apicode.ArtifactNotFound, "the credential this document socket was admitted with no longer reads the project of document %s", room)
	}
	return nil
}

// errSocketCredentialChanged is a document socket's heartbeat finding that the token which
// admitted it no longer holds what admitted it (documentSocketStillResolves).
var errSocketCredentialChanged = errors.New("the token this document socket was admitted with has changed its scopes since")

// errSocketNotAdmitted is a document socket's heartbeat finding no recorded admission for a
// broker-issued token, whose spent proof the heartbeat cannot check again
// (documentSocketStillResolves).
var errSocketNotAdmitted = errors.New("no admission of this document socket records the broker token it presented")

// socketAdmission is what admitted a document socket, which its heartbeat holds it to
// (documentSocketStillResolves): the page's credential, and its scopes and read-only mark as
// admittedCredential records them.
type socketAdmission struct {
	page       pageCaller
	credential admittedCredential
}

// admittedCredential is a credential's scopes, sorted and joined, and whether it reads only: a
// comparable value, so the heartbeat compares two with !=.
type admittedCredential struct {
	scopes   string
	readOnly bool
}

// admissionOf is page as socketAdmission records it.
func admissionOf(page pageCaller) *socketAdmission {
	scopes := slices.Clone(page.caller.Credential.Scopes)
	slices.Sort(scopes)
	return &socketAdmission{page: page, credential: admittedCredential{scopes: strings.Join(scopes, " "), readOnly: page.caller.Credential.ReadOnly}}
}

type socketAdmissionKey struct{}

// socketAdmissionRecord is where a document socket's admission records what admitted it
// (admitDocumentSocket): admitted, written once, and then recorded closed. The socket's heartbeat
// starts only once recorded is closed (whileCallerResolves), so it never judges a socket whose
// admission is still being decided, and it reads admitted only after the write.
type socketAdmissionRecord struct {
	admitted *socketAdmission
	recorded chan struct{}
}

// recordSocketAdmission gives a document socket's request the place its admission records what
// admitted it (socketAdmissionRecord), outside whileCallerResolves, so the heartbeat reads it too
// and waits for it before it starts (socketAdmissionRecorded).
func recordSocketAdmission(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		record := &socketAdmissionRecord{recorded: make(chan struct{})}
		next(w, r.WithContext(context.WithValue(r.Context(), socketAdmissionKey{}, record)))
	}
}

// socketAdmissionRecorded is the document socket's heartbeat start (whileCallerResolves): the
// channel r's admission closes once it has recorded what admitted it, nil for a request
// recordSocketAdmission did not give a record.
func socketAdmissionRecorded(r *http.Request) <-chan struct{} {
	if record, ok := r.Context().Value(socketAdmissionKey{}).(*socketAdmissionRecord); ok {
		return record.recorded
	}
	return nil
}

// presentsAuthorization reports whether r presents a credential in its Authorization header, which
// optionalActor resolves in place of the sign-in: every kind credentialOf names but credentialSignIn.
func presentsAuthorization(r *http.Request) bool {
	_, present := auth.BearerToken(r)
	return present
}
