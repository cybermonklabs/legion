package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// ciBrokerReportIdentity takes only the broker verifier's parsed run. The
// broker's exact workflow grant remains the authority; the body chooses none
// of repository, tested tree, job, run, attempt or check-run identity.
func (s *server) ciBrokerReportIdentity(r *http.Request, commit string, run oauthwire.Run) (citarget.Header, error) {
	ctx := r.Context()
	workflow := run.Workflow
	if run.EventName != "pull_request" && run.EventName != "pull_request_review" && run.EventName != "merge_group" && run.EventName != "schedule" {
		return citarget.Header{}, errorf(apicode.RunEventRefused, "this verified run event reports no target observations")
	}
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, s.deps.Renames, r.PathValue("key"), run.Repository)
	if err != nil {
		return citarget.Header{}, err
	}
	if !isDefault {
		return citarget.Header{}, errorf(apicode.RepositoryNotTheProjects, "the verified run's repository is not this project's default repository")
	}
	reader := specresults.NewRepository(s.deps.GitHub, run.Repository)
	context, err := s.specReads.WorkflowRunContext(ctx, reader, run.ID, run.Attempt)
	if err != nil {
		return citarget.Header{}, githubReadRefusal(err, "the verified workflow run attempt", "which establishes its entry workflow and event", apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	if context.Event != run.EventName || !ciTargetProducer(context.Path, workflow, context.Event) {
		return citarget.Header{}, errorf(apicode.WorkflowNotCI, "this verified run entered through an unadmitted workflow/event pair; no target report was stored")
	}
	checkRun, err := s.specReads.CheckRun(ctx, reader, run.CheckRun)
	if err != nil {
		return citarget.Header{}, checkRunRefusal(err, run)
	}
	if commit != checkRun.HeadSHA {
		return citarget.Header{}, errorf(apicode.CommitNotTheCheckRuns, "the report commit is not the verified check run's head")
	}
	if context.HeadSHA != checkRun.HeadSHA {
		return citarget.Header{}, errorf(apicode.CheckRunNotTheRuns, "the check-run head is not the head of the verified workflow run attempt")
	}
	if run.EventName == "pull_request" || run.EventName == "pull_request_review" {
		parents, err := s.specReads.Parents(ctx, reader, run.SHA)
		if err != nil {
			return citarget.Header{}, githubReadRefusal(err, "the verified tested merge tree", "which binds the PR head and base", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if len(parents) != 2 || parents[1] != checkRun.HeadSHA {
			return citarget.Header{}, errorf(apicode.TestedHeadNotTheCheckRuns, "the verified tested merge does not bind the check-run head")
		}
		branch, err := s.specReads.DefaultBranch(ctx, reader)
		if err != nil {
			return citarget.Header{}, githubReadRefusal(err, "the repository default branch", "which binds the tested PR base", apicode.DefaultBranchNotShown, apicode.DefaultBranchUnreadable)
		}
		contained, err := s.specReads.OnBranch(ctx, reader, branch, parents[0])
		if err != nil {
			return citarget.Header{}, githubReadRefusal(err, "the tested PR base", "which must belong to the default branch", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if !contained {
			return citarget.Header{}, errorf(apicode.TestedBaseNotDefault, "the PR's tested base is not a commit of the default branch")
		}
	} else if checkRun.HeadSHA != run.SHA {
		return citarget.Header{}, errorf(apicode.CheckRunNotTheRuns, "the check-run head is not the verified run's tested tree")
	}
	jobs, err := s.specReads.JobsAt(ctx, reader, run.JobWorkflowSHA, workflow)
	if err != nil {
		return citarget.Header{}, githubReadRefusal(err, "the verified job workflow", "which maps this check run", apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	job, err := checkrunjob.JobOf(checkRun.Name, jobs)
	if err != nil {
		return citarget.Header{}, errorf(apicode.CheckRunNoJob, "%v", err)
	}
	return citarget.Header{Repository: strings.ToLower(run.Repository), Commit: checkRun.HeadSHA, TestedTree: run.SHA, Job: job, JobName: checkRun.Name, JobURL: checkRun.HTMLURL, RunID: run.ID, RunAttempt: run.Attempt, CheckRunID: run.CheckRun, EventName: run.EventName, Ref: run.Ref, JobWorkflow: workflow}, nil
}

// verifyCISelectionBase checks the comparison the existing selector recorded.
// It makes no claim about the default branch's tip at an unrecorded instant.
func (s *server) verifyCISelectionBase(ctx context.Context, header citarget.Header, base, comparisonHead string) error {
	if header.JobWorkflow != actionsResultWorkflow || header.Job != "changes" && !strings.HasSuffix(header.Job, " / changes") {
		return errorf(apicode.CheckNotThisJobs, "only the verified changes job of ci.yaml reports the selection snapshot")
	}
	reader := specresults.NewRepository(s.deps.GitHub, header.Repository)
	branch, err := s.specReads.DefaultBranch(ctx, reader)
	if err != nil {
		return githubReadRefusal(err, "the default branch", "which validates the selection comparison", apicode.DefaultBranchNotShown, apicode.DefaultBranchUnreadable)
	}
	switch header.EventName {
	case "pull_request", "pull_request_review":
		parents, err := s.specReads.Parents(ctx, reader, header.TestedTree)
		if err != nil {
			return githubReadRefusal(err, "the tested merge tree", "whose first parent is the exact selection base", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if len(parents) != 2 || parents[1] != header.Commit {
			return errorf(apicode.TestedHeadNotTheCheckRuns, "the tested merge's second parent is not the verified check-run head")
		}
		if base != parents[0] || comparisonHead != "" {
			return errorf(apicode.TestedBaseNotDefault, "a PR selection names exactly its tested merge's first parent and no comparison_head")
		}
		contained, err := s.specReads.OnBranch(ctx, reader, branch, base)
		if err != nil {
			return githubReadRefusal(err, "the PR selection base", "which must be in default-branch history", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if !contained {
			return errorf(apicode.TestedBaseNotDefault, "the tested merge's first parent is not in default-branch history")
		}
	case "merge_group", "workflow_dispatch":
		if header.EventName == "workflow_dispatch" && header.Ref == "refs/heads/"+branch {
			return errorf(apicode.RunEventRefused, "a full dispatch of the default branch makes no nonselection claim")
		}
		if !resultCommitSHA.MatchString(comparisonHead) {
			return errorf(apicode.ResultInput, "a merge-group or branch-dispatch selection records its fetched comparison_head")
		}
		contained, err := s.specReads.OnBranch(ctx, reader, branch, comparisonHead)
		if err != nil {
			return githubReadRefusal(err, "the recorded comparison_head", "which must be in default-branch history", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if !contained {
			return errorf(apicode.TestedBaseNotDefault, "comparison_head is not in default-branch history")
		}
		actual, err := s.specReads.ComparisonMergeBase(ctx, reader, comparisonHead, header.TestedTree)
		if err != nil {
			return githubReadRefusal(err, "the recorded comparison with the verified tested tree", "which establishes its merge base", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if actual != base {
			return errorf(apicode.TestedBaseNotDefault, "the reported base is not the merge base of comparison_head and the verified tested tree")
		}
	default:
		return errorf(apicode.RunEventRefused, "this run event makes no selective nonselection claim")
	}
	return nil
}
