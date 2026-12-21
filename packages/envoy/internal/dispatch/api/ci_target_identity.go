package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

const (
	selectionRelayJob    = "selection-report"
	selectionProducerJob = "targets"
)

type verifiedRun struct {
	reader       *specresults.Repository
	run          oauthwire.Run
	checkRun     githubapp.CheckRun
	repositoryID int64
	testedTree   string
}

func (v verifiedRun) header(job string) citarget.Header {
	run, check := v.run, v.checkRun
	return citarget.Header{
		Repository: strings.ToLower(run.Repository), Commit: check.HeadSHA, TestedTree: v.testedTree,
		Job: job, JobName: check.Name, JobURL: check.HTMLURL, RunID: run.ID, RunAttempt: run.Attempt,
		CheckRunID: run.CheckRun, EventName: run.EventName, Ref: run.Ref, JobWorkflow: run.Workflow,
	}
}

func (s *server) verifiedJob(ctx context.Context, v verifiedRun) (string, error) {
	return s.jobOfCheckRunNamed(ctx, v, v.run.CheckRun, v.checkRun.Name)
}

func (s *server) jobOfCheckRunNamed(ctx context.Context, v verifiedRun, id int64, name string) (string, error) {
	run := v.run
	jobs, err := s.specReads.JobsAt(ctx, v.reader, run.JobWorkflowSHA, run.Workflow)
	if err != nil {
		return "", githubReadRefusal(err,
			fmt.Sprintf("%s of %s at %s, the workflow file the job ran", run.Workflow, run.Repository, run.JobWorkflowSHA),
			fmt.Sprintf("which says which job makes the check run %d, %q", id, name),
			apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	job, err := checkrunjob.JobOf(name, jobs)
	if err == nil {
		return job, nil
	}
	code := apicode.CheckRunNoJob
	var twoJobs *checkrunjob.TwoJobsError
	var shared *checkrunjob.SharedJobNameError
	switch {
	case errors.As(err, &shared):
		code = apicode.CheckRunJobNameShared
	case errors.As(err, &twoJobs):
		code = apicode.CheckRunTwoJobs
	}
	return "", errorf(code, "the check run %d of this token's job is named %q, which names no job of %s at %s: %v",
		id, name, run.Workflow, run.JobWorkflowSHA, err)
}

func (s *server) ciReportIdentity(r *http.Request, commit string) (citarget.Header, verifiedRun, error) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return citarget.Header{}, verifiedRun{}, err
	}
	credential := actor.Credential
	if credential == nil || !credential.ResultsOnly || credential.Actions == nil {
		return citarget.Header{}, verifiedRun{}, errorf(apicode.ResultsScopeRequired,
			"only a verified GitHub Actions job writes target and selection reports")
	}
	ctx, project := r.Context(), r.PathValue("key")
	if _, found, err := projectVisibility(ctx, s.deps.Store.Pool, project); err != nil {
		return citarget.Header{}, verifiedRun{}, err
	} else if !found {
		return citarget.Header{}, verifiedRun{}, errProjectNotFound()
	}
	token := *credential.Actions
	v, err := s.verifyActionsRun(ctx, project, token, commit)
	if err != nil {
		return citarget.Header{}, verifiedRun{}, err
	}
	if token.EventName == "pull_request" {
		head, err := s.specReads.ActionsPullRequestHead(ctx, v.reader, v.repositoryID, actionsResultWorkflow, token.ID, token.Attempt)
		if err != nil {
			return citarget.Header{}, verifiedRun{}, actionsAttemptRefusal(err)
		}
		if head.Commit != v.checkRun.HeadSHA {
			return citarget.Header{}, verifiedRun{}, errorf(apicode.CheckRunNotTheRuns,
				"the verified workflow attempt and its check run name different pull request heads")
		}
		if head.RepositoryID != token.RepositoryID {
			return citarget.Header{}, verifiedRun{}, errorf(apicode.RepositoryNotTheProjects,
				"a run of a pull request whose head is in a fork cannot report for the project's repository")
		}
	}
	job, err := s.verifiedJob(ctx, v)
	if err != nil {
		return citarget.Header{}, verifiedRun{}, err
	}
	return v.header(job), v, nil
}

func actionsAttemptRefusal(err error) *apiError {
	switch {
	case errors.Is(err, githubapp.ErrActionsEventMismatch):
		return errorf(apicode.RunEventRefused, "%v; nothing was stored", err)
	case errors.Is(err, githubapp.ErrActionsWorkflowMismatch):
		return errorf(apicode.WorkflowNotCI, "%v; nothing was stored", err)
	case errors.Is(err, githubapp.ErrActionsHeadRepositoryMissing):
		return errorf(apicode.RepositoryNotTheProjects, "%v; nothing was stored", err)
	case errors.Is(err, githubapp.ErrActionsIdentityMismatch):
		return errorf(apicode.CheckRunNotTheRuns, "%v; nothing was stored", err)
	default:
		return githubReadRefusal(err, "the verified workflow attempt",
			"which identifies the pull request's head repository",
			apicode.CheckRunNotShown, apicode.CheckRunUnreadable)
	}
}

func (s *server) verifyCISelectionProducer(ctx context.Context, v verifiedRun, sender string, id int64) error {
	run := v.run
	if run.Workflow != actionsResultWorkflow || sender != selectionRelayJob {
		return errorf(apicode.CheckNotThisJobs,
			"this token's job is %q of %s; only ci.yaml's verified %s job sends a selection snapshot",
			sender, run.Workflow, selectionRelayJob)
	}
	job, err := s.specReads.ActionsJob(ctx, v.reader, v.repositoryID, id)
	var other *githubapp.CheckRunNotTheJobsError
	switch {
	case errors.As(err, &other) || errors.Is(err, githubapp.ErrActionsIdentityMismatch):
		return errorf(apicode.CheckRunNotTheRuns, "%v; nothing was stored", err)
	case err != nil:
		return githubReadRefusal(err, fmt.Sprintf("the job of check run %d of %s, the selection snapshot's producer", id, run.Repository),
			"which says the job, the run and the attempt that wrote the snapshot", apicode.CheckRunNotShown, apicode.CheckRunUnreadable)
	case job.RunID != run.ID:
		return errorf(apicode.CheckRunNotTheRuns,
			"check run %d belongs to run %d, but the relay belongs to run %d; only the %s job of its own run writes the snapshot",
			id, job.RunID, run.ID, selectionProducerJob)
	case job.RunAttempt != run.Attempt:
		return errorf(apicode.CheckRunNotTheRuns,
			"check run %d belongs to attempt %d, but the relay belongs to attempt %d; only the %s job of its own attempt writes the snapshot",
			id, job.RunAttempt, run.Attempt, selectionProducerJob)
	case job.HeadSHA != v.checkRun.HeadSHA:
		return errorf(apicode.CheckRunNotTheRuns,
			"check run %d is at %s, but the relay is at %s", id, job.HeadSHA, v.checkRun.HeadSHA)
	}
	mapped, err := s.jobOfCheckRunNamed(ctx, v, id, job.Name)
	if err != nil {
		return err
	}
	if mapped != selectionProducerJob {
		return errorf(apicode.CheckNotThisJobs,
			"check run %d maps to %q; only ci.yaml's %s job writes the snapshot its %s job sends",
			id, mapped, selectionProducerJob, selectionRelayJob)
	}
	return nil
}
