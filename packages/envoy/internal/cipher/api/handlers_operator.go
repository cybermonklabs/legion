// handlers_operator.go: GET /v1/operator/machines, POST /v1/operator/machines/{id}/revoke,
// POST /v1/operator/machines/{id}/retire, GET /v1/operator/grants and
// POST /v1/operator/grants/{id}/revoke — a person's own machine logins and live grants, listed and
// ended from their machine under its machine login (launcherAuth). The grant routes answer as
// Dispatch's Live grants page does through the UI routes; the machine routes cover the person's
// own logins alone, their machines' logins and the token logins of the accounts
// BROKER_POD_OPERATORS maps to them (enroll.Service.OwnLiveCredentials), a subset of Dispatch's
// machine-logins page, which also lists every service's login, so ending the Legion daemon's
// login stays a Dispatch sign-in's. Each acts for the calling credential's operator, and each
// revoke records that machine login as its actor, since its launcher proof, not a Dispatch
// sign-in, is what authenticated it. A retire is the calling login ending itself after its
// machine logged in again, leaving its sessions running.
//
// Every route but the retire reads the operator through operatorOf, which refuses two kinds of
// login. A person's pod login is 403 PERSON_POD_LOGIN, live or stale. A service's login is 403
// SERVICE_CREDENTIAL. The retire reads no operator and refuses neither, because it ends only the
// calling login.
package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// operatorOf answers the person a launcher credential acts for, canonicalized. Two kinds of
// credential get no answer:
//
//   - A person's pod login (enroll.Service.PersonPodLogin) is 403 PERSON_POD_LOGIN. Such a login acts
//     for its person on secrets alone. It lists and revokes none of the person's machine logins
//     and grants, which the person does from a box or from Dispatch. The test reads the
//     credential's row and not BROKER_POD_OPERATORS. So the answer is the same for a live login
//     and for a stale one, whose entry the setting dropped or moved to another person, and no
//     route here reads a stale pod login as its person's machine login.
//   - A service's login (the Legion daemon's) has no operator, and is 403 SERVICE_CREDENTIAL:
//     machine and grant self-service is a person's.
func (s *server) operatorOf(w http.ResponseWriter, cred enroll.Credential) (string, bool) {
	if s.deps.Enroll.PersonPodLogin(cred) {
		writeError(w, http.StatusForbidden, "PERSON_POD_LOGIN", "a person's pod login acts for its person on secrets alone; list and revoke machine logins and grants from the person's box or Dispatch")
		return "", false
	}
	if cred.Operator == nil {
		writeError(w, http.StatusForbidden, "SERVICE_CREDENTIAL", "a service's machine login has no operator; machine and grant commands are a person's")
		return "", false
	}
	return record.CanonicalLogin(*cred.Operator), true
}

// listOperatorMachines lists the calling credential's operator's own logins, as
// GET /v1/launcher-credentials lists them for that person but without any service's login: their
// machines' logins and the token logins of the accounts BROKER_POD_OPERATORS maps to them
// (enroll.Service.OwnLiveCredentials), each not revoked, and unexpired or expired with a session
// still running.
func (s *server) listOperatorMachines(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	operator, ok := s.operatorOf(w, cred)
	if !ok {
		return
	}
	s.writeLauncherCredentials(w, r, s.deps.Enroll.OwnLiveCredentials, operator)
}

// revokeOperatorMachine ends one of the calling credential's operator's own logins, as
// POST /v1/launcher-credentials/{id}/revoke-by-approver ends it for that person, recording the
// calling machine login as the actor. A service's login is not found here (404 NOT_FOUND), as an
// unknown id is. Revoking the calling credential itself ends this machine's own access.
func (s *server) revokeOperatorMachine(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	operator, ok := s.operatorOf(w, cred)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id", "CREDENTIAL_ID_INPUT", "launcher credential")
	if !ok {
		return
	}
	s.revokeCredentialAs(w, r, s.deps.Enroll.RevokeOwnCredential, id, operator, record.LauncherActor(cred.ID.String()))
}

// retireOperatorMachine retires the calling credential, the login a newer login of its machine
// replaced (enroll.Service.RetireCredential): it enrolls nothing more and cannot refresh, while the
// sessions it enrolled keep running. {id} must name the calling credential (403
// NOT_CALLING_CREDENTIAL otherwise), so a machine retires only its own login. 204 on success; a
// credential already expired or revoked fails launcher authentication first, 401 LAUNCHER_INVALID.
func (s *server) retireOperatorMachine(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	id, ok := pathUUID(w, r, "id", "CREDENTIAL_ID_INPUT", "launcher credential")
	if !ok {
		return
	}
	if id != cred.ID.String() {
		writeError(w, http.StatusForbidden, "NOT_CALLING_CREDENTIAL", "a machine login retires only itself: sign with the credential the path names")
		return
	}
	if err := s.deps.Enroll.RetireCredential(r.Context(), id, record.LauncherActor(id)); err != nil {
		writeInternal(w, "retire launcher credential", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listOperatorGrants lists the calling credential's operator's grants as GET /v1/grants lists
// them for that person (writeApproverGrants): each live grant whose recorded approver is the
// operator or a group that lists the operator, each per-key grant with a granted, unrevoked key
// whose approver is the operator or one of their groups, and each live grant of a session that
// acts for the operator now.
func (s *server) listOperatorGrants(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	operator, ok := s.operatorOf(w, cred)
	if !ok {
		return
	}
	s.writeApproverGrants(w, r, operator)
}

// revokeOperatorGrant ends a grant as the calling credential's operator, as
// POST /v1/grants/{id}/revoke-by-approver ends it for that person — the operator's revoke, which
// withholds the secrets the grant's request got automatically from its session — recording the
// calling machine login as the actor.
func (s *server) revokeOperatorGrant(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	operator, ok := s.operatorOf(w, cred)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id", "GRANT_ID_INPUT", "grant")
	if !ok {
		return
	}
	s.revokeGrantAs(w, r, id, operator, record.LauncherActor(cred.ID.String()))
}
