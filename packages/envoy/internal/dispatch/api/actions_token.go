package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
)

// GitHub sends all these claims as strings, including numeric IDs. A reusable workflow's
// job_workflow_ref and job_workflow_sha can differ from the caller's workflow_ref and workflow_sha.
type actionsTokenClaims struct {
	Repository        string `json:"repository"`
	RepositoryID      string `json:"repository_id"`
	RepositoryOwnerID string `json:"repository_owner_id"`
	WorkflowRef       string `json:"workflow_ref"`
	WorkflowSHA       string `json:"workflow_sha"`
	JobWorkflowRef    string `json:"job_workflow_ref"`
	JobWorkflowSHA    string `json:"job_workflow_sha"`
	Ref               string `json:"ref"`
	BaseRef           string `json:"base_ref"`
	SHA               string `json:"sha"`
	EventName         string `json:"event_name"`
	RunID             string `json:"run_id"`
	RunAttempt        string `json:"run_attempt"`
	RunnerEnvironment string `json:"runner_environment"`
	CheckRunID        string `json:"check_run_id"`
}

// Do not log the token or the verifier's raw error: either can expose unverified claims.
func (s *server) actionsTokenActor(r *http.Request, token string) (model.Actor, bool, error) {
	var claims actionsTokenClaims
	_, err := s.deps.ActionsTokens.VerifyClaims(r.Context(), token, &claims)
	switch {
	case err == nil:
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		return model.Actor{}, false, errorf(apicode.ActionsIssuerUnavailable,
			"GitHub Actions' token issuer cannot be reached to check this GitHub Actions token; try again in a minute")
	case errors.Is(err, oidc.ErrAudience):
		return model.Actor{}, false, errorf(apicode.ActionsTokenAudience,
			"this GitHub Actions token was minted for another audience than Dispatch's: the job asks GitHub for a token of the audience Dispatch takes")
	case errors.Is(err, oidc.ErrExpired):
		return model.Actor{}, false, errorf(apicode.ActionsTokenExpired,
			"this GitHub Actions token has expired: the job asks GitHub for a new one")
	default:
		// The class only, as serviceTokenActor logs one: this runs before any authorization, and
		// the error carries claims the caller chose, unverified.
		reason := oidc.Reason(err)
		slog.Warn("dispatch: GitHub Actions token rejected", "reason", reason)
		return model.Actor{}, false, errorf(apicode.ActionsTokenInvalid, "GitHub Actions token rejected (%s)", reason)
	}
	run, err := actionsRunOf(claims)
	if err != nil {
		return model.Actor{}, false, errorf(apicode.ActionsTokenInvalid, "GitHub Actions token rejected: its %v", err)
	}
	accesslog.Note(r.Context(), accesslog.KindActionsToken, ciRunLogin(run.Repository, run.CheckRun))
	return model.Actor{Credential: &model.Credential{ResultsOnly: true, Actions: &run}}, false, nil
}

// Unlike the broker's branch-only workflow refs, a job's own token can name refs/pull/<n>/merge.
// The result route checks base_ref against the default branch only for pull requests.
func actionsRunOf(claims actionsTokenClaims) (model.ActionsRun, error) {
	for _, field := range []struct{ claim, value string }{
		{"repository", claims.Repository}, {"workflow_ref", claims.WorkflowRef}, {"job_workflow_ref", claims.JobWorkflowRef},
		{"ref", claims.Ref}, {"event_name", claims.EventName}, {"runner_environment", claims.RunnerEnvironment},
	} {
		if field.value == "" {
			return model.ActionsRun{}, fmt.Errorf("%s claim is not a non-empty string", field.claim)
		}
	}
	for _, field := range []struct{ claim, value string }{{"sha", claims.SHA}, {"workflow_sha", claims.WorkflowSHA}, {"job_workflow_sha", claims.JobWorkflowSHA}} {
		if !commitid.Valid(field.value) {
			return model.ActionsRun{}, fmt.Errorf("%s claim is not %s", field.claim, commitid.Words)
		}
	}
	run := model.ActionsRun{
		Repository: claims.Repository, WorkflowRef: claims.WorkflowRef, WorkflowSHA: claims.WorkflowSHA, JobWorkflowRef: claims.JobWorkflowRef,
		JobWorkflowSHA: claims.JobWorkflowSHA, Ref: claims.Ref, BaseRef: claims.BaseRef, SHA: claims.SHA,
		EventName: claims.EventName, RunnerEnvironment: claims.RunnerEnvironment,
	}
	for _, field := range []struct {
		claim, value string
		into         *int64
	}{
		{"run_id", claims.RunID, &run.ID}, {"run_attempt", claims.RunAttempt, &run.Attempt},
		{"check_run_id", claims.CheckRunID, &run.CheckRun},
		{"repository_id", claims.RepositoryID, &run.RepositoryID}, {"repository_owner_id", claims.RepositoryOwnerID, &run.RepositoryOwnerID},
	} {
		number, ok := oauthwire.PositiveDecimal(field.value)
		if !ok {
			return model.ActionsRun{}, fmt.Errorf("%s claim is not a positive decimal number a signed 64-bit integer holds", field.claim)
		}
		*field.into = number
	}
	return run, nil
}
