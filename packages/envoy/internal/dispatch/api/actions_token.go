package api

// actions_token.go is the credential of a CI job's own GitHub Actions OIDC token, the token a job
// with `permissions: id-token: write` asks GitHub for. Deps.ActionsTokens checks it, GitHub's
// issuer and keys, Dispatch's audience and the token's expiry, in the one place Dispatch checks an
// OIDC token (internal/oidc); what is here is the refusal of a token it does not take and the
// reading of the run the token names. The credential is results-only
// (model.Credential.ResultsOnly), so the limited-token gate holds it to the routes that state
// ResultsScope (refuseLimitedToken), and the results route holds a result it writes to the run
// (recordActionsTokenResult).

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
)

// actionsTokenClaims are the claims of a GitHub Actions OIDC token the results route reads, as
// GitHub names them: workflow_ref is the workflow file the run entered through, at the commit
// workflow_sha, and job_workflow_ref the file the job is written in, at job_workflow_sha, which
// differ for a job of a called workflow; base_ref is the base branch of the pull request of a
// pull_request or pull_request_target run, and empty on a merge_group and a schedule run;
// repository_id and repository_owner_id are GitHub's ids of the run's repository and of its owner.
// Every one is a string, the run's five numbers among them, as GitHub writes them.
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

// actionsTokenActor authenticates a JWT-shaped bearer whose iss names GitHub Actions' issuer
// (credentialOf) as a CI job's own GitHub Actions token: Deps.ActionsTokens verifies it, and
// actionsRunOf reads the run from the claims it verified. The actor names no person, no session,
// no service and no project: its credential is results-only and carries the run
// (model.Credential.Actions), which is all the results route takes a result's writer from. Each
// refusal is its own code, and none repeats the token or a claim of it:
//
//   - 401 ACTIONS_TOKEN_AUDIENCE: GitHub minted the token for another audience than Dispatch's.
//   - 401 ACTIONS_TOKEN_EXPIRED: the token's exp has passed.
//   - 401 ACTIONS_TOKEN_INVALID: any other fault the verifier finds, a signature GitHub's keys do
//     not verify among them, named by its class (oidc.Reason), or a claim of the run that is not
//     in GitHub's form, named by the claim.
//   - 503 ACTIONS_ISSUER_UNAVAILABLE: GitHub's discovery document or keys could not be read, so
//     the token was never judged, for the reason OIDC_ISSUER_UNAVAILABLE is a 503.
//
// A token of another issuer, and any token of a /api/v2 request, never reaches here: credentialOf
// sends it to the service-token verifier, or takes it for a personal token.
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

// actionsRunOf reads claims whole as the run a GitHub Actions token names (model.ActionsRun), or
// refuses them naming the claim that is not in its form, as "<claim> claim is not <form>": the
// repository, the workflow_ref, the job_workflow_ref, the ref, the event and the runner
// environment set; the commit, the commit of the run's workflow file and the commit of the job's
// workflow file each 40 lowercase hex digits; and the run, the attempt, the check run, the
// repository's id and its owner's id each a positive decimal number a signed 64-bit integer holds,
// with no sign and no leading zero, as GitHub writes them. These are the forms oauthwire.ParseCIRun
// holds a broker's run to, but for the job_workflow_ref, which it takes only at a branch
// (oauthwire.JobWorkflowPath): a pull request's run names refs/pull/<n>/merge, and the results
// route reads both workflow refs at the run's own ref, whatever kind of ref that is. The base_ref
// has no form to refuse: GitHub writes it on a pull_request and a pull_request_target run and
// leaves it empty on a merge_group run and a schedule run, and the results route holds a pull
// request's base to the repository's default branch, so it is taken as it is, empty included.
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
		if !resultCommitSHA.MatchString(field.value) {
			return model.ActionsRun{}, fmt.Errorf("%s claim is not 40 lowercase hex digits", field.claim)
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
