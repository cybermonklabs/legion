package checks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specresults"
)

const specResultProofText = "Dispatch reads the rest from the token, from its own record of the run's check run and from .dispatch/spec at the run's commit: commit must be the run's (403 COMMIT_NOT_THE_RUNS), the run's repository must be the project's default repository, the two names compared without case (403 REPOSITORY_NOT_THE_PROJECTS), Dispatch's CI record must hold the run's check run (503 CHECK_RUN_UNREADABLE until it does, and the job writes the result again) at that commit (403 CHECK_RUN_NOT_THE_RUNS), the graph logic must take the files as spec-check does (409 SPEC_FILES_REFUSED naming the first problem), and the files must hold the check (409 CHECK_NOT_IN_FILES) with its job the check run's job, as the workflow file the run's job ran shows it, read at the commit of that file that ran (the token's job_workflow_sha), which for a run of a branch that calls the default branch's file is not the commit the run tested (409 CHECK_NOT_THIS_JOBS saying why not; 409 WORKFLOW_NOT_SHOWN when GitHub answers 403 or 404 for that file): a check run named exactly the check's job is that job's only where the file has one job of that name, with no matrix, and no matrix job whose leg can make the name; a name that is the job's name and a leg in parentheses is a leg of that job only where the file makes the job a matrix job, no job with no matrix has the name and no other matrix job's leg can make it; GitHub names the check run of a job of a called workflow `<calling job> / <job>`, so a name is read whole and after each \" / \", and is the job's only where one reading passes those two rules and no job of the file makes another reading; a job named by an expression leaves every name unproven."

const specResultKeptText = "A result keeps 2000 characters of observed: a longer text is its first 500 characters, a line that says the middle was cut, and its last characters. Answers 201 with the stored row {id, seq, kind, attestation}, an in-toto statement of the run whose recorder is the run's session and principal, and no person. Each result is a new row, and none is changed. Results that Dispatch's former CI-results reader wrote, with no request and no token, each name its read of a run as their recorder (session dispatch:ci-results-read, the principal of the run's workflow, and read, the run's repository, run_id and attempt), and GET lists the results of both writers alike."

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

type specCheckResultsV2Query struct {
	Commit         string `query:"commit" required:"true"`
	Check          string `query:"check"`
	core.PageQuery `dispatch:"private"`
}

type specCheckRunReadsV2Query struct {
	Commit         string `query:"commit" required:"true"`
	core.PageQuery `dispatch:"private"`
}

type specCheckResults struct {
	Results  []model.SpecCheckResult  `json:"results"`
	RunReads []model.SpecCheckRunRead `json:"run_reads" nullable:"false"`
}

func (s *Server) RecordSpecCheckResult(w http.ResponseWriter, r *http.Request) {
	credential, ok := s.admittedResultsToken(w, r)
	if !ok {
		return
	}
	var input specCheckResultInput
	body, err := core.ReadJSONBody(r, &input, core.MaxJSONRequestBytes, core.ErrJSONTooLarge)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if s.RefuseResultRole(w, r, body, nil, "project") {
		return
	}
	if undeclared := core.UndeclaredMembers(&input, body); len(undeclared) > 0 {
		core.WriteError(w, r, apicode.ResultInput, fmt.Sprintf(
			"the body takes commit, check, verdict and observed alone, and names %s: Dispatch reads who wrote a result from its token, never from its body",
			strings.Join(undeclared, ", ")))
		return
	}
	s.recordSpecCheckResultAs(w, r, credential, input)
}

func (s *Server) recordSpecCheckResultV2(w http.ResponseWriter, r *http.Request) {
	credential, ok := s.admittedResultsToken(w, r)
	if !ok {
		return
	}
	if s.RefuseResultRole(w, r, core.V2BodyBytes(r), nil, "project") {
		return
	}
	s.recordSpecCheckResultAs(w, r, credential, core.V2Body[specCheckResultInput](r))
}

func (s *Server) admittedResultsToken(w http.ResponseWriter, r *http.Request) (*model.Credential, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return nil, false
	}
	if !core.ProvesResultsToken(actor.Credential) {
		s.RefuseCaller(w, r, core.CallerRule{Kind: core.CallerResultsTokenForAPI})
		return nil, false
	}
	return actor.Credential, true
}

func (s *Server) recordSpecCheckResultAs(w http.ResponseWriter, r *http.Request, credential *model.Credential, input specCheckResultInput) {
	run := *credential.CI
	if err := validSpecCheckResultInput(input); err != nil {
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

	name, headSHA, err := cievents.ReadCheckRunIdentity(ctx, s.Deps.Store.Pool, run.Repository, run.CheckRun)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			args := []any{"error", docs.LoggedFault(err)}
			if route := accesslog.RouteOf(r.Context()); route != "" {
				args = append(args, "route", route)
			}
			s.Log().Warn("dispatch: cannot read the recorded check run", args...)
		}
		core.WriteError(w, r, apicode.CheckRunUnreadable, fmt.Sprintf(
			"Dispatch does not have a readable record of check run %d of %s. Submit the result again.", run.CheckRun, run.Repository))
		return
	}
	if headSHA != run.SHA {
		core.WriteError(w, r, apicode.CheckRunNotTheRuns, fmt.Sprintf(
			"Dispatch recorded commit %s for check run %d, and this token's run tested commit %s: the check run is no job of this run",
			headSHA, run.CheckRun, run.SHA))
		return
	}
	reader := specresults.NewRepository(s.Deps.GitHub, run.Repository)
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
	checkRun := githubapp.CheckRun{ID: run.CheckRun, Name: name, HeadSHA: headSHA}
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
			Session: credential.Session, Principal: cipheroauth.ResultPrincipal(run.Repository, run.Workflow),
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

func validSpecCheckResultInput(input specCheckResultInput) error {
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
	if core.RequestAPIVersion(r) == core.ApiV2 {
		code = apicode.GitHubUnreadable
	}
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

func (s *Server) listSpecCheckResults(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	commit, check := query.Get("commit"), query.Get("check")
	if !requireSpecCommit(w, r, commit, "results") {
		return
	}
	answer, err := s.readSpecCheckResults(r.Context(), r.PathValue("key"), commit, check)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func requireSpecCommit(w http.ResponseWriter, r *http.Request, commit, read string) bool {
	if !commitid.Valid(commit) {
		core.WriteError(w, r, apicode.InvalidQuery, "commit is the commit whose "+read+" to read: "+commitid.Words)
		return false
	}
	return true
}

func (s *Server) listSpecCheckResultsV2(w http.ResponseWriter, r *http.Request) {
	query, project := core.V2Query[specCheckResultsV2Query](r), r.PathValue("key")
	if !s.RequireProjectV2(w, r, project) || !requireSpecCommit(w, r, query.Commit, "results") {
		return
	}
	results, err := specresults.Results(r.Context(), s.Deps.Store.Pool, project, query.Commit, query.Check)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(results, query.PageQuery))
}

func (s *Server) listSpecCheckRunReadsV2(w http.ResponseWriter, r *http.Request) {
	query, project := core.V2Query[specCheckRunReadsV2Query](r), r.PathValue("key")
	if !s.RequireProjectV2(w, r, project) || !requireSpecCommit(w, r, query.Commit, "run reads") {
		return
	}
	reads, err := specresults.ReadsAt(r.Context(), s.Deps.Store.Pool, project, query.Commit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(reads, query.PageQuery))
}

func (s *Server) readSpecCheckResults(ctx context.Context, project, commit, check string) (specCheckResults, error) {
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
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
