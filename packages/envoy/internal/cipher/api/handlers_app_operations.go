package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// appOperationBody is POST /v1/github/app-operations's body: wire.AppOperationRequest itself,
// named here because the broker's generated HTTP reference documents a route's body from a type
// this package declares.
type appOperationBody = wire.AppOperationRequest

// appOperation makes the one App operation the body names, as the App the caller's binding profile
// names (appops.Route.Do), and answers GitHub's answer as it came (writeCarried).
//
// The broker's own checks come first and answer as they always have: the body is the operation and
// its own arguments and nothing else, so an undeclared field, an argument of another operation, or
// one out of its range is 400 APP_OPERATION_INVALID; an operation the caller's row of
// appOperations does not hold is 403 APP_OPERATION_NOT_PERMITTED; and an operation whose call
// loses the repository it names (appops.ErrRepositoryUnnamed) is the broker's own fault, 500
// APP_OPERATION_REPOSITORY_UNNAMED, so no decision is made for want of the repository it is about.
//
// Only then does the policy decide, on the caller's binding profile, at the one revision the route
// reads: every refusal of that decision is 403 APP_REPOSITORY_NOT_PERMITTED with the decision's own
// body, which names its reason, the policies of that reason, the repository and the revision, and a
// caller no binding profile names is refused the same way, since no policy admits it. Signing
// follows, and refuses a stored value or key version naming another App (503 APP_BINDING_MISMATCH).
// Every failure of the broker's own, before GitHub's answer or in reading it, is a refusal of its
// own code (writeAppOperationRefusal), never a part of an answer of GitHub's.
func (s *server) appOperation(w http.ResponseWriter, r *http.Request, account Account) {
	var body appOperationBody
	if !readJSON(w, r, &body, "APP_OPERATION_INVALID") {
		return
	}
	call, err := appops.CallOf(body)
	switch {
	case errors.Is(err, appops.ErrRepositoryUnnamed):
		logUnavailable("GitHub App operation", err, "caller", account.Name, "operation", body.Operation)
		writeError(w, http.StatusInternalServerError, "APP_OPERATION_REPOSITORY_UNNAMED", "the broker lost the repository the App operation names, so it refused the operation before signing")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "APP_OPERATION_INVALID", err.Error())
		return
	}
	if !slices.Contains(appOperations[account.Name], call.Operation) {
		writeError(w, http.StatusForbidden, "APP_OPERATION_NOT_PERMITTED", fmt.Sprintf("the caller %q may not make the App operation %s", account.Name, call.Operation))
		return
	}
	answered, err := s.deps.AppOperations.Do(r.Context(), account.Name, account.Workload, call)
	var refusal *ghrequest.Refusal
	switch {
	case errors.As(err, &refusal):
		refusal.WriteHTTP(w, "APP_REPOSITORY_NOT_PERMITTED")
	case err != nil:
		writeAppOperationRefusal(w, r, account.Name, call.Operation, call.Repository, err)
	default:
		writeCarried(w, answered.Status, answered.Header, answered.Body)
	}
}

// writeAppOperationRefusal answers err, an App operation's failure before or in reading GitHub's
// answer, with the broker's own refusal, and logs its cause beside the caller and the operation:
// a caller that left first, 503 REQUEST_ENDED, counted cancelled with no line; a binding the broker
// cannot make, 503 APP_SOURCE_UNSERVED, APP_SOURCE_UNREADABLE or APP_BINDING_MISMATCH; no JSON Web
// Token because Cloud KMS signed none, 503 KMS_UNAVAILABLE, with no other key signing in its place;
// no JSON Web Token for another cause, 502 APP_JWT_UNSIGNED: the key signed none, or GitHub's GET
// /app did not answer the check of a new binding; in either the operation itself was not sent; a
// request GitHub gave no answer to, 502 UPSTREAM_UNAVAILABLE, which GitHub may or may not have
// acted on; and an answer not read whole, 502 GITHUB_ANSWER_INCOMPLETE. A policy head this process
// cannot reach, or one that moved under each decision of the operation (appops.Route.Do), is 503
// POLICY_STALE, the answer the proxy gives a request it cannot decide for the same cause
// (proxy.grantRefusal), since the operation waits on the broker catching up and not on anything the
// caller did. A head that could not be read is 503 DATABASE_UNAVAILABLE instead, since that says
// nothing of whether this process is behind; a caller that left during that read is still answered
// as one that left. A broker with no policy to decide by is 503 APP_OPERATIONS_UNBOUND. While the
// served store is unconverted, the refusals of the settings are answered here in the words of the
// release before this one, which go with their settings: 503 APP_OPERATIONS_UNBOUND, the 403 of a
// repository the account is scoped away from, and the binding's own APP_SOURCE_UNSERVED,
// APP_SOURCE_UNREADABLE and APP_BINDING_MISMATCH (appops.ErrBindingUnserved, ErrBindingUnreadable,
// ErrBindingMismatch), whose codes are the ones a binding profile is refused with.
func writeAppOperationRefusal(w http.ResponseWriter, r *http.Request, callerName, operation, repository string, err error) {
	attrs := []any{"caller", callerName, "operation", operation}
	const op = "GitHub App operation"
	switch {
	case errors.Is(err, context.Canceled) && r.Context().Err() != nil:
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the caller ended the request before the App operation was answered")
	case errors.Is(err, policy.ErrPolicyStale):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "POLICY_STALE", "the broker could not reach the policy revision the App operation is decided at, so it decided nothing and sent nothing to GitHub")
	case errors.Is(err, policy.ErrHeadUnread):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the broker could not read the committed policy revision the App operation is decided at, so it decided nothing and sent nothing to GitHub")
	case errors.Is(err, appops.ErrUnbound):
		// These five answer only while the served store is unconverted, by the rules of the
		// release before this one (appops/unconverted.go), and go with their settings.
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "APP_OPERATIONS_UNBOUND", fmt.Sprintf("BROKER_GITHUB_APP_OPERATIONS binds the caller %q to no App", callerName))
	case errors.Is(err, appops.ErrRepositoryNotPermitted):
		writeError(w, http.StatusForbidden, "APP_REPOSITORY_NOT_PERMITTED", fmt.Sprintf("the caller %q's account may not name the repository %s (BROKER_GITHUB_APP_REPOSITORIES)", callerName, repository))
	case errors.Is(err, appops.ErrBindingUnserved):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "APP_SOURCE_UNSERVED", "the policy serves the source the caller's binding names as no github-app or github-app-kms secret")
	case errors.Is(err, appops.ErrBindingUnreadable):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "APP_SOURCE_UNREADABLE", "the secret store did not answer the value of the source the caller's binding names")
	case errors.Is(err, appops.ErrBindingMismatch):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "APP_BINDING_MISMATCH", "the source the caller's binding names is not the App that binding names")
	case errors.Is(err, appops.ErrSourceUnserved):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "APP_SOURCE_UNSERVED", "the policy serves the credential the caller's binding profile names as no github-app or github-app-kms secret")
	case errors.Is(err, appops.ErrSourceUnreadable):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "APP_SOURCE_UNREADABLE", "the secret store did not answer the value of the credential the caller's binding profile names")
	case errors.Is(err, secrets.ErrAppNotBound):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "APP_BINDING_MISMATCH", "the credential the caller's binding profile names is not the App that binding profile names")
	case errors.Is(err, secrets.ErrKMSUnsigned):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusServiceUnavailable, "KMS_UNAVAILABLE", "Cloud KMS signed no App JSON Web Token for the operation, and no other key signs in its place, so the operation was not sent to GitHub")
	case errors.Is(err, secrets.ErrAppUnsigned):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusBadGateway, "APP_JWT_UNSIGNED", "no App JSON Web Token could be signed for the operation, so the operation was not sent to GitHub")
	case errors.Is(err, secrets.ErrAppUnanswered):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "GitHub gave the App operation no answer; it may or may not have acted on it")
	case errors.Is(err, appops.ErrIncomplete):
		logUnavailable(op, err, attrs...)
		writeError(w, http.StatusBadGateway, "GITHUB_ANSWER_INCOMPLETE", "GitHub's answer to the App operation did not arrive whole")
	default:
		writeInternal(w, op, err)
	}
}

// writeCarried answers status, header and body, GitHub's answer to an App operation, as it came:
// the headers the executor kept of GitHub's, the body and its length, marked as GitHub's
// (wire.HeaderUpstream). It is noted as carried (answer.Recorder.NoteCarried), so the recorder
// counts it served whatever its status and holds back or adds to none of it: a 404 of GitHub's
// is GitHub's, and only the broker's own refusals carry its code.
func writeCarried(w http.ResponseWriter, status int, header http.Header, body []byte) {
	answer.FromWriter(w).NoteCarried()
	maps.Copy(w.Header(), header)
	w.Header().Set(wire.HeaderUpstream, wire.UpstreamGitHub)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
