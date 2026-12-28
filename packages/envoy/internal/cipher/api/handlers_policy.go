package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
)

// PolicyWriter is Cipher's one checked write path for Cedar policies
// (policywrite.Service). A broker with no policy store wires none, and every route below
// answers 404.
type PolicyWriter interface {
	Propose(ctx context.Context, author, via string, file policyfile.File) (policyfile.Change, error)
	View(ctx context.Context, id uuid.UUID, viewer string) (policyfile.Change, error)
	Withdraw(ctx context.Context, id uuid.UUID, by string) error
	Export(ctx context.Context, revision int64) (policyfile.File, error)
}

// policyFileResponse is policyfile.File under the name cmd/cipher-refgen reads from the call site
// (bodies.go), as the package's other response aliases are: the broker's generated HTTP reference
// documents a route's answer from a type this package declares. An alias names the same type, so
// the bytes on the wire are the file's own.
type policyFileResponse = policyfile.File

// policyChangeResponse is policyfile.Change, named here for the same reason.
type policyChangeResponse = policyfile.Change

// policyWriter answers the write path, or writes the 404 a broker with no policy store gives.
func (s *server) policyWriter(w http.ResponseWriter) (PolicyWriter, bool) {
	if s.deps.Policies == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "this broker holds no policy store")
		return nil, false
	}
	return s.deps.Policies, true
}

// readPolicy answers the policy file of the head.
func (s *server) readPolicy(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	s.exportPolicy(w, r, cred, 0)
}

// readPolicyRevision answers the policy file of one revision. The revision is a path segment
// because the launcher signs a path with no query (helper/server.go:1046-1050).
func (s *server) readPolicyRevision(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	revision, err := strconv.ParseInt(r.PathValue("revision"), 10, 64)
	if err != nil || revision < 1 {
		writeError(w, http.StatusBadRequest, "POLICY_REVISION_INPUT", "a policy revision is a positive decimal number")
		return
	}
	s.exportPolicy(w, r, cred, revision)
}

func (s *server) exportPolicy(w http.ResponseWriter, r *http.Request, cred enroll.Credential, revision int64) {
	if _, ok := s.operatorOf(w, cred); !ok {
		return
	}
	policies, ok := s.policyWriter(w)
	if !ok {
		return
	}
	file, err := policies.Export(r.Context(), revision)
	if err != nil {
		writePolicyError(w, "export the policy", err)
		return
	}
	var answer policyFileResponse = file
	writeJSON(w, http.StatusOK, answer)
}

// proposePolicyChange records a change pending and answers the dry run its author confirms. It
// writes no policy row: only the author's browser confirmation does.
func (s *server) proposePolicyChange(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	operator, ok := s.operatorOf(w, cred)
	if !ok {
		return
	}
	policies, ok := s.policyWriter(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	submission, err := policyfile.DecodeSubmission(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "POLICY_INVALID", err.Error())
		return
	}
	change, err := policies.Propose(r.Context(), operator, submission.Via, submission.File)
	if err != nil {
		writePolicyError(w, "propose the policy change", err)
		return
	}
	var answer policyChangeResponse = change
	writeJSON(w, http.StatusCreated, answer)
}

// readPolicyChange answers one change to its author and to an owner it waits for. Everyone else
// gets exactly what an unknown id gets, so no caller learns that a change they may not see exists.
func (s *server) readPolicyChange(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	policies, operator, id, ok := s.policyChangeCall(w, r, cred)
	if !ok {
		return
	}
	change, err := policies.View(r.Context(), id, operator)
	if err != nil {
		writePolicyError(w, "read the policy change", err)
		return
	}
	var answer policyChangeResponse = change
	writeJSON(w, http.StatusOK, answer)
}

// withdrawPolicyChange ends a pending change at its author's or an owner's word.
func (s *server) withdrawPolicyChange(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	policies, operator, id, ok := s.policyChangeCall(w, r, cred)
	if !ok {
		return
	}
	if err := policies.Withdraw(r.Context(), id, operator); err != nil {
		writePolicyError(w, "withdraw the policy change", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// policyChangeCall is what every route on one change needs: the write path, the person calling
// and the change's id.
func (s *server) policyChangeCall(w http.ResponseWriter, r *http.Request, cred enroll.Credential) (PolicyWriter, string, uuid.UUID, bool) {
	operator, ok := s.operatorOf(w, cred)
	if !ok {
		return nil, "", uuid.Nil, false
	}
	policies, ok := s.policyWriter(w)
	if !ok {
		return nil, "", uuid.Nil, false
	}
	raw, ok := pathUUID(w, r, "id", "POLICY_CHANGE_ID_INPUT", "policy change")
	if !ok {
		return nil, "", uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "POLICY_CHANGE_ID_INPUT", "policy change ids are UUIDs")
		return nil, "", uuid.Nil, false
	}
	return policies, operator, id, true
}

// writePolicyError answers a refusal of the write path with its own status, code and detail, a
// change the caller may not see as the 404 an unknown id gets, and anything else as a 500.
//
// Every status and code is written here, beside the code it answers, and never taken from the
// refusal's own PolicyRefusal: the broker's generated HTTP reference reads each refusal's status
// and code from the source (cmd/cipher-refgen), so a refusal whose pair reached the caller through
// a variable would reach no reader. A code policywrite adds and this switch does not name is a
// 500 here and refuses the reference's own check (cmd/cipher-refgen, checkPolicyCodes), so it
// cannot reach a caller without reaching the page.
func writePolicyError(w http.ResponseWriter, operation string, err error) {
	if errors.Is(err, policyfile.ErrChangeNotFound) {
		writeError(w, http.StatusNotFound, "POLICY_CHANGE_NOT_FOUND", "no policy change is at this address")
		return
	}
	var spoken interface {
		PolicyRefusal() (int, string, string)
	}
	if !errors.As(err, &spoken) {
		writeInternal(w, operation, err)
		return
	}
	_, code, detail := spoken.PolicyRefusal()
	var refusal *policywrite.Refusal
	errors.As(err, &refusal)
	switch code {
	case "POLICY_NOT_CONVERTED":
		writePolicyRefusal(w, http.StatusConflict, "POLICY_NOT_CONVERTED", detail, refusal)
	case "POLICY_INVALID":
		writePolicyRefusal(w, http.StatusBadRequest, "POLICY_INVALID", detail, refusal)
	case "POLICY_REVISION_INPUT":
		writePolicyRefusal(w, http.StatusBadRequest, "POLICY_REVISION_INPUT", detail, refusal)
	case "POLICY_AUTHOR_UNKNOWN":
		writePolicyRefusal(w, http.StatusForbidden, "POLICY_AUTHOR_UNKNOWN", detail, refusal)
	case "POLICY_BROWSER_SESSION_REQUIRED":
		writePolicyRefusal(w, http.StatusForbidden, "POLICY_BROWSER_SESSION_REQUIRED", detail, refusal)
	case "POLICY_NOT_ADMINISTERED":
		writePolicyRefusal(w, http.StatusForbidden, "POLICY_NOT_ADMINISTERED", detail, refusal)
	case "POLICY_NOT_AUTHOR":
		writePolicyRefusal(w, http.StatusForbidden, "POLICY_NOT_AUTHOR", detail, refusal)
	case "POLICY_SESSION_LOGIN_DIFFERS":
		writePolicyRefusal(w, http.StatusForbidden, "POLICY_SESSION_LOGIN_DIFFERS", detail, refusal)
	case "POLICY_REVISION_NOT_FOUND":
		writePolicyRefusal(w, http.StatusNotFound, "POLICY_REVISION_NOT_FOUND", detail, refusal)
	case "POLICY_CHANGE_NOT_PENDING":
		writePolicyRefusal(w, http.StatusConflict, "POLICY_CHANGE_NOT_PENDING", detail, refusal)
	case "POLICY_CONFIGURATION_MOVED":
		writePolicyRefusal(w, http.StatusConflict, "POLICY_CONFIGURATION_MOVED", detail, refusal)
	case "POLICY_NO_CHANGE":
		writePolicyRefusal(w, http.StatusConflict, "POLICY_NO_CHANGE", detail, refusal)
	case "POLICY_OWNERS_WAITING":
		writePolicyRefusal(w, http.StatusConflict, "POLICY_OWNERS_WAITING", detail, refusal)
	case "POLICY_REPORT_STALE":
		writePolicyRefusal(w, http.StatusConflict, "POLICY_REPORT_STALE", detail, refusal)
	case "POLICY_GROUP_UNREAD":
		writePolicyRefusal(w, http.StatusServiceUnavailable, "POLICY_GROUP_UNREAD", detail, refusal)
	default:
		writeInternal(w, operation, err)
	}
}

// policyRefusal is the body of every refusal the policy write path answers: the broker's code and
// error, with the items the refusal names beside them.
type policyRefusal struct {
	// The refusal's code, which is also the route's.
	Code string `json:"code"`
	// What was refused, in the write path's own words.
	Error string `json:"error"`
	// Each item of an invalid file and why it is invalid; absent where the refusal names none.
	Problems []policywrite.Problem `json:"problems,omitempty"`
	// The items the change waits for, or the ones the caller does not administer; absent where
	// the refusal names none.
	Items []string `json:"items,omitempty"`
}

// writePolicyRefusal answers the policy routes' refusal of code with detail, carrying the problems
// and items the refusal names. It is those routes' one refusal writer, and every caller writes its
// status and code as literals, which is what the generated reference reads.
func writePolicyRefusal(w http.ResponseWriter, status int, code, detail string, refusal *policywrite.Refusal) {
	body := policyRefusal{Code: code, Error: detail}
	if refusal != nil {
		body.Problems, body.Items = refusal.Problems, refusal.Items
	}
	writeJSON(w, status, body)
}
