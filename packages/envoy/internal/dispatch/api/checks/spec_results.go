package checks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specresults"
)

type specCheckResultInput struct {
	Commit   string `json:"commit" required:"true"`
	Check    string `json:"check" required:"true"`
	Verdict  string `json:"verdict" required:"true"`
	Observed string `json:"observed"`
}

type specCheckResultsQuery struct {
	Commit string `query:"commit"`
	Check  string `query:"check"`
}

type specCheckResults struct {
	Results  []model.SpecCheckResult  `json:"results"`
	RunReads []model.SpecCheckRunRead `json:"run_reads" nullable:"false"`
}

func (s *Server) RecordSpecCheckResult(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !core.ProvesResultsToken(actor.Credential) {
		s.RefuseCaller(w, r, core.CallerRule{Kind: core.CallerResultsTokenForAPI})
		return
	}
	run := *actor.Credential.CI
	var input specCheckResultInput
	body, err := core.ReadJSONBody(r, &input, core.MaxJSONRequestBytes, core.ErrJSONTooLarge)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := validSpecCheckResultInput(input, body); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Commit != run.SHA {
		core.WriteError(w, r, apicode.CommitNotTheRuns, fmt.Sprintf(
			"the result is for commit %s, and this token's run tested commit %s: a job writes results only for the commit that it tested",
			input.Commit, run.SHA))
		return
	}
	project := r.PathValue("key")
	ctx := r.Context()
	stop := core.AuthTimeOf(ctx).Span()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.Deps.Store.Pool, project, run.Repository)
	stop()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !isDefault {
		core.WriteError(w, r, apicode.RepositoryNotTheProjects, fmt.Sprintf(
			"%s, the repository of this token's run, is not the default repository of project %s", run.Repository, project))
		return
	}

	reader := specresults.NewRepository(s.Deps.GitHub, run.Repository)
	checkRun, err := s.SpecReads.CheckRun(ctx, reader, run.CheckRun)
	if err != nil {
		s.WriteHandlerError(w, r, s.GithubReadRefusal(r, err, fmt.Sprintf("check run %d of %s", run.CheckRun, run.Repository),
			"as it refuses a check run the App cannot see or that does not exist, so this token's run is not proven",
			apicode.CheckRunNotShown, apicode.CheckRunUnreadable))
		return
	}
	if checkRun.HeadSHA != run.SHA {
		core.WriteError(w, r, apicode.CheckRunNotTheRuns, specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", run.CheckRun), "this token's run", run.SHA))
		return
	}
	files, err := s.SpecReads.FilesAt(ctx, reader, run.SHA)
	if err != nil {
		s.WriteHandlerError(w, r, s.GithubUnanswered(r, fmt.Sprintf("%s of %s at %s", specresults.Dir, run.Repository, run.SHA), apicode.FilesUnreadable, err))
		return
	}
	if files.Problems > 0 {
		core.WriteError(w, r, apicode.SpecFilesRefused, files.Refusal(run.Repository, run.SHA))
		return
	}
	check, held := files.Checks[input.Check]
	if !held {
		core.WriteError(w, r, apicode.CheckNotInFiles, fmt.Sprintf(
			"the spec files of %s at %s hold no check with the id %q, and a result is for a check that the files hold", run.Repository, run.SHA, input.Check))
		return
	}
	job, leg, err := s.SpecReads.JobOfCheckRun(ctx, reader, run, checkRun, input.Check, check)
	if err != nil {
		s.WriteHandlerError(w, r, s.JobRefusal(r, err))
		return
	}

	row := specresults.Row{
		Project: project, Check: input.Check, ProcedureDigest: check.Digest, Job: job, Leg: leg,
		Run: run, Verdict: input.Verdict, Observed: specresults.CutObserved(input.Observed),
		Test: model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
		Recorder: model.SpecCheckRecorder{
			Session: actor.Credential.Session, Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
		},
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	result, err := specresults.Insert(ctx, tx, row)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("commit a spec check result: %w", err))
		return
	}
	core.WriteJSON(w, http.StatusCreated, result)
}

func validSpecCheckResultInput(input specCheckResultInput, body []byte) error {
	if undeclared := core.UndeclaredMembers(&input, body); len(undeclared) > 0 {
		return core.Errorf(apicode.ResultInput,
			"the body takes commit, check, verdict and observed alone, and names %s: Dispatch reads who wrote a result from its token, never from its body",
			strings.Join(undeclared, ", "))
	}
	if !commitid.Valid(input.Commit) {
		return core.Errorf(apicode.ResultInput, "commit is the commit the job tested: "+commitid.Words)
	}
	if strings.TrimSpace(input.Check) == "" {
		return core.Errorf(apicode.ResultInput, "check names a check of the spec files at the commit")
	}
	switch input.Verdict {
	case "pass", "fail", "could_not_run":
	default:
		return core.Errorf(apicode.ResultInput, "verdict is pass, fail or could_not_run")
	}
	return nil
}

func (s *Server) GithubReadRefusal(r *http.Request, err error, what, why string, notShown, unreadable apicode.Code) *apicode.Refused {
	if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		s.LogGitHubRead(r, "dispatch: GitHub refused Dispatch a read that a result needs", notShown, what, err)
		return core.Errorf(notShown, "GitHub refuses Dispatch the read of %s, %s: the result is refused, and a write again is refused the same", what, why)
	}
	return s.GithubUnanswered(r, what, unreadable, err)
}

func (s *Server) GithubUnanswered(r *http.Request, what string, code apicode.Code, err error) *apicode.Refused {
	s.LogGitHubRead(r, "dispatch: GitHub did not answer a read that a result needs", code, what, err)
	return core.Errorf(code, "GitHub did not answer the read of %s, so the result was not judged; write it again", what)
}

func (s *Server) LogGitHubRead(r *http.Request, message string, code apicode.Code, what string, err error) {
	name, _, _ := apirefusal.VersionPair(core.RequestRefusalForm(r), code)
	s.Log().Warn(message, append([]any{"code", name, "operation", core.RouteName(r.Context()), "read", what}, apirefusal.LogFields(err)...)...)
}

func (s *Server) JobRefusal(r *http.Request, err error) error {
	var notThisJob *specresults.NotThisJobError
	if errors.As(err, &notThisJob) {
		return core.Errorf(apicode.CheckNotThisJobs, "%s", notThisJob.Words)
	}
	var unread *specresults.WorkflowReadError
	if errors.As(err, &unread) {
		return s.GithubReadRefusal(r, unread.Err, unread.What, unread.Why, apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	return err
}

// (readSpecCheckResults). A results token never reaches this read (refuseLimitedToken): it is
func (s *Server) listSpecCheckResults(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	commit, check := query.Get("commit"), query.Get("check")
	if !commitid.Valid(commit) {
		core.WriteError(w, r, apicode.InvalidQuery, "commit is the commit whose results to read: "+commitid.Words)
		return
	}
	answer, err := s.readSpecCheckResults(r.Context(), r.PathValue("key"), commit, check)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) readSpecCheckResults(ctx context.Context, project, commit, check string) (specCheckResults, error) {
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return specCheckResults{}, fmt.Errorf("read spec check results: %w", err)
	}
	defer tx.Rollback(ctx)
	results, err := specresults.Results(ctx, tx, project, commit, check)
	if err != nil {
		return specCheckResults{}, err
	}
	reads, err := specresults.ReadsAt(ctx, tx, project, commit)
	if err != nil {
		return specCheckResults{}, err
	}
	return specCheckResults{Results: results, RunReads: reads}, tx.Commit(ctx)
}
