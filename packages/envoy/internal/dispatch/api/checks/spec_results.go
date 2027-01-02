package checks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchops/speccheckresults"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

type specCheckResultsQuery struct {
	Commit string `query:"commit"`
	Check  string `query:"check"`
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
	caller, err := admittedResultsToken(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var input speccheckresults.SpecCheckResultInput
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
	result, err := s.recordedSpecCheckResult(r.Context(), r.PathValue("key"), caller.Credential, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, result)
}

func admittedResultsToken(ctx context.Context) (model.Actor, error) {
	actor, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return actor, core.ErrNoAdmittedCaller
	}
	if !core.ProvesResultsToken(actor.Credential) {
		rule := routing.Caller{Kind: routing.CallerResultsToken}
		return actor, core.Errorf(core.CallerRuleRefusalCode(rule), "%s", core.CallerKindFactsOf(rule.Kind).Message)
	}
	return actor, nil
}

func (s *Server) recordedSpecCheckResult(ctx context.Context, project string, credential *model.Credential, input speccheckresults.SpecCheckResultInput) (model.SpecCheckResult, error) {
	var none model.SpecCheckResult
	run := *credential.CI
	if err := validSpecCheckResultInput(input); err != nil {
		return none, err
	}
	if input.Commit != run.SHA {
		return none, core.Errorf(apicode.CommitNotTheRuns,
			"the result is for commit %s, and this token's run tested commit %s: a job writes results only for the commit that it tested",
			input.Commit, run.SHA)
	}
	stop := core.AuthTimeOf(ctx).Span()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.Deps.Store.Pool, project, run.Repository)
	stop()
	if err != nil {
		return none, err
	}
	if !isDefault {
		return none, core.Errorf(apicode.RepositoryNotTheProjects,
			"%s, the repository of this token's run, is not the default repository of project %s", run.Repository, project)
	}

	name, headSHA, err := cievents.ReadCheckRunIdentity(ctx, s.Deps.Store.Pool, run.Repository, run.CheckRun)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			args := []any{"error", docs.LoggedFault(err)}
			if route := accesslog.RouteOf(ctx); route != "" {
				args = append(args, "route", route)
			}
			s.Log().Warn("dispatch: cannot read the recorded check run", args...)
		}
		return none, core.Errorf(apicode.CheckRunUnreadable,
			"Dispatch does not have a readable record of check run %d of %s. Submit the result again.", run.CheckRun, run.Repository)
	}
	if headSHA != run.SHA {
		return none, core.Errorf(apicode.CheckRunNotTheRuns,
			"Dispatch recorded commit %s for check run %d, and this token's run tested commit %s: the check run is no job of this run",
			headSHA, run.CheckRun, run.SHA)
	}
	reader := specresults.NewRepository(s.Deps.GitHub, run.Repository)
	files, err := s.SpecReads.FilesAt(ctx, reader, run.SHA)
	if err != nil {
		return none, s.GithubUnanswered(ctx, fmt.Sprintf("%s of %s at %s", specresults.Dir, run.Repository, run.SHA), apicode.FilesUnreadable, err)
	}
	if files.Problems > 0 {
		return none, core.Errorf(apicode.SpecFilesRefused, "%s", files.Refusal(run.Repository, run.SHA))
	}
	check, held := files.Checks[input.Check]
	if !held {
		return none, core.Errorf(apicode.CheckNotInFiles,
			"the spec files of %s at %s hold no check with the id %q, and a result is for a check that the files hold", run.Repository, run.SHA, input.Check)
	}
	checkRun := githubapp.CheckRun{ID: run.CheckRun, Name: name, HeadSHA: headSHA}
	job, leg, err := s.SpecReads.JobOfCheckRun(ctx, reader, run, checkRun, input.Check, check)
	if err != nil {
		return none, s.JobRefusal(ctx, err)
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
		return none, err
	}
	defer tx.Rollback(ctx)
	result, err := specresults.Insert(ctx, tx, row)
	if err != nil {
		return none, err
	}
	if err := tx.Commit(ctx); err != nil {
		return none, fmt.Errorf("commit a spec check result: %w", err)
	}
	return result, nil
}

func validSpecCheckResultInput(input speccheckresults.SpecCheckResultInput) error {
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

func (s *Server) GithubReadRefusal(ctx context.Context, err error, what, why string, notShown, unreadable apicode.Code) *apicode.Refused {
	if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		s.LogGitHubRead(ctx, "dispatch: GitHub refused Dispatch a read that a result needs", notShown, what, err)
		return core.Errorf(notShown, "GitHub refuses Dispatch the read of %s, %s: the result is refused, and a write again is refused the same", what, why)
	}
	return s.GithubUnanswered(ctx, what, unreadable, err)
}

func (s *Server) GithubUnanswered(ctx context.Context, what string, code apicode.Code, err error) *apicode.Refused {
	if core.ContextAPIVersion(ctx) == core.ApiV2 {
		code = apicode.GitHubUnreadable
	}
	s.LogGitHubRead(ctx, "dispatch: GitHub did not answer a read that a result needs", code, what, err)
	return core.Errorf(code, "GitHub did not answer the read of %s, so the result was not judged; write it again", what)
}

func (s *Server) LogGitHubRead(ctx context.Context, message string, code apicode.Code, what string, err error) {
	name, _, _ := apirefusal.VersionPair(core.ContextRefusalForm(ctx), code)
	s.Log().Warn(message, append([]any{"code", name, "operation", core.RouteName(ctx), "read", what}, apirefusal.LogFields(err)...)...)
}

func (s *Server) JobRefusal(ctx context.Context, err error) error {
	var notThisJob *specresults.NotThisJobError
	if errors.As(err, &notThisJob) {
		return core.Errorf(apicode.CheckNotThisJobs, "%s", notThisJob.Words)
	}
	var unread *specresults.WorkflowReadError
	if errors.As(err, &unread) {
		return s.GithubReadRefusal(ctx, unread.Err, unread.What, unread.Why, apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	return err
}

func (s *Server) listSpecCheckResults(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	commit, check := query.Get("commit"), query.Get("check")
	if !s.requireSpecCommit(w, r, commit, "results") {
		return
	}
	answer, err := s.readSpecCheckResults(r.Context(), r.PathValue("key"), commit, check)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) requireSpecCommit(w http.ResponseWriter, r *http.Request, commit, read string) bool {
	err := specCommitRefusal(commit, read)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err == nil
}

func specCommitRefusal(commit, read string) error {
	if commitid.Valid(commit) {
		return nil
	}
	return core.Errorf(apicode.InvalidQuery, "%s", "commit is the commit whose "+read+" to read: "+commitid.Words)
}

func (s *Server) listSpecCheckRunReadsV2(w http.ResponseWriter, r *http.Request) {
	query, project := core.V2Query[specCheckRunReadsV2Query](r), r.PathValue("key")
	if !s.RequireProjectV2(w, r, project) || !s.requireSpecCommit(w, r, query.Commit, "run reads") {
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
