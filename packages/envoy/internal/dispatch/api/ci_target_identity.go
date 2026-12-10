package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// verifyBrokerReportRun verifies run, the broker verifier's parsed run of a results token, for a
// target or selection report at commit to project. The broker's exact workflow grant remains the
// authority; the body chooses none of repository, tested tree, job, run, attempt or check-run
// identity. The token names no base_ref and no entry workflow, so the run's event and entry are
// read from GitHub's run attempt, and a pull request's tested head and base from the merge commit
// it tested. It answers the run, whose SHA is the tree it tested, and whose entry, read at that
// tree, is the workflow file the attempt entered through.
func (s *server) verifyBrokerReportRun(ctx context.Context, project, commit string, run oauthwire.Run) (verifiedRun, error) {
	if !slices.Contains(actionsResultEvents, run.EventName) {
		return verifiedRun{}, errorf(apicode.RunEventRefused, "this verified run event reports no target observations")
	}
	if err := s.requireDefaultRepository(ctx, project, run.Repository); err != nil {
		return verifiedRun{}, err
	}
	reader := specresults.NewRepository(s.deps.GitHub, run.Repository)
	runContext, err := s.specReads.WorkflowRunContext(ctx, reader, run.ID, run.Attempt)
	if err != nil {
		return verifiedRun{}, githubReadRefusal(err, "the verified workflow run attempt", "which establishes its entry workflow and event", apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	if runContext.Event != run.EventName || runContext.Path != actionsEntry(run.EventName) {
		return verifiedRun{}, errorf(apicode.WorkflowNotCI, "this verified run entered through an unadmitted workflow/event pair; no target report was stored")
	}
	checkRun, err := s.specReads.CheckRun(ctx, reader, run.CheckRun)
	if err != nil {
		return verifiedRun{}, checkRunRefusal(err, run)
	}
	if commit != checkRun.HeadSHA {
		return verifiedRun{}, errorf(apicode.CommitNotTheCheckRuns, "the report commit is not the verified check run's head")
	}
	if runContext.HeadSHA != checkRun.HeadSHA {
		return verifiedRun{}, errorf(apicode.CheckRunNotTheRuns, "the check-run head is not the head of the verified workflow run attempt")
	}
	if run.EventName == "pull_request" || run.EventName == "pull_request_review" {
		parents, err := s.specReads.Parents(ctx, reader, run.SHA)
		if err != nil {
			return verifiedRun{}, githubReadRefusal(err, "the verified tested merge tree", "which binds the PR head and base", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if len(parents) != 2 || parents[1] != checkRun.HeadSHA {
			return verifiedRun{}, errorf(apicode.TestedHeadNotTheCheckRuns, "the verified tested merge does not bind the check-run head")
		}
		branch, err := s.specReads.DefaultBranch(ctx, reader)
		if err != nil {
			return verifiedRun{}, githubReadRefusal(err, "the repository default branch", "which binds the tested PR base", apicode.DefaultBranchNotShown, apicode.DefaultBranchUnreadable)
		}
		contained, err := s.specReads.OnBranch(ctx, reader, branch, parents[0])
		if err != nil {
			return verifiedRun{}, githubReadRefusal(err, "the tested PR base", "which must belong to the default branch", apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
		}
		if !contained {
			return verifiedRun{}, errorf(apicode.TestedBaseNotDefault, "the PR's tested base is not a commit of the default branch")
		}
	} else if checkRun.HeadSHA != run.SHA {
		return verifiedRun{}, errorf(apicode.CheckRunNotTheRuns, "the check-run head is not the verified run's tested tree")
	}
	return verifiedRun{reader: reader, run: run, checkRun: checkRun, entry: runContext.Path, entrySHA: run.SHA}, nil
}

// header is the reporting identity of a report from verified's run, whose check run job makes:
// the run's repository in lower case, the check run's head as the reported commit beside the tree
// the run tested, and the run, attempt, check run, event, ref and job workflow its credential
// names.
func (verified *verifiedRun) header(job string) citarget.Header {
	run, checkRun := &verified.run, &verified.checkRun
	return citarget.Header{Repository: strings.ToLower(run.Repository), Commit: checkRun.HeadSHA, TestedTree: run.SHA, Job: job, JobName: checkRun.Name, JobURL: checkRun.HTMLURL, RunID: run.ID, RunAttempt: run.Attempt, CheckRunID: run.CheckRun, EventName: run.EventName, Ref: run.Ref, JobWorkflow: run.Workflow}
}

// The two jobs of ci.yaml a selection snapshot passes through
// (.github/ci-notes/ci.md#the-selection-report-relay): changes writes the snapshot and uploads
// it, and references no secret, since GitHub skips every output of a job that holds a value a
// referenced secret masks; selection-report downloads the snapshot changes uploaded in its run
// and sends it unchanged. verifiedJob's mapping (jobOfCheckRunNamed) maps the check run of each
// to its name here, and verifyCISelectionBase and verifyCISelectionProducer compare the mapped
// job with that name exactly: on a pull_request_review run of large-pr-lanes.yaml, whose check
// runs of ci.yaml's jobs start with the name of the job that calls ci.yaml, the mapping removes
// that prefix first (checkrunjob.CalledName), so that call's two jobs map to these same names.
const (
	selectionRelayJob    = "selection-report"
	selectionProducerJob = "changes"
)

// verifyCISelectionBase checks that the report's verified job is ci.yaml's selection-report job,
// and the comparison the existing selector recorded.
// It makes no claim about the default branch's tip at an unrecorded instant.
func (s *server) verifyCISelectionBase(ctx context.Context, header citarget.Header, base, comparisonHead string) error {
	if header.JobWorkflow != actionsResultWorkflow || header.Job != selectionRelayJob {
		return errorf(apicode.CheckNotThisJobs, "this token's job is %q of %s, and only ci.yaml's verified %s job sends a selection snapshot: the one ci.yaml's %s job uploaded in the same run and attempt; nothing was stored",
			header.Job, header.JobWorkflow, selectionRelayJob, selectionProducerJob)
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
	case "merge_group":
		if !resultCommitSHA.MatchString(comparisonHead) {
			return errorf(apicode.ResultInput, "a merge-group selection records its fetched comparison_head")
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

// verifyCISelectionProducer holds a selection snapshot to the job that wrote it, as GitHub
// records that job and never as the snapshot says: the job of the check run named by id
// (specresults.Reads.ActionsJob, which refuses a job whose check_run_url names another check
// run) is of verified's own run and attempt, ran at the verified check run's head, and maps by
// verifiedJob's mapping (jobOfCheckRunNamed) to ci.yaml's changes job. It reads that one record
// of GitHub, with no fallback, and the snapshot's own words of its job, run and attempt are
// never read. Each refusal names its cause and stores nothing: 403 CHECK_RUN_NOT_SHOWN or 503
// CHECK_RUN_UNREADABLE for the read, 403 CHECK_RUN_NOT_THE_RUNS for a job of another check run,
// run, attempt or head, and 409 CHECK_NOT_THIS_JOBS, or the mapping's own refusal, for a check
// run of another job. On success it returns the mapped job; the relay's verified run and attempt
// are also the producer's.
func (s *server) verifyCISelectionProducer(ctx context.Context, verified *verifiedRun, id int64) (string, error) {
	run := &verified.run
	named := func() string {
		return fmt.Sprintf("the snapshot names check run %d of %s as its producer", id, run.Repository)
	}
	job, err := s.specReads.ActionsJob(ctx, verified.reader, id)
	var other *githubapp.CheckRunNotTheJobsError
	switch {
	case errors.As(err, &other):
		return "", errorf(apicode.CheckRunNotTheRuns, "%s, and %v; nothing was stored", named(), other)
	case err != nil:
		return "", githubReadRefusal(err, fmt.Sprintf("the job of check run %d of %s, the selection snapshot's producer", id, run.Repository),
			"which says the job, the run and the attempt that wrote the snapshot", apicode.CheckRunNotShown, apicode.CheckRunUnreadable)
	case job.RunID != run.ID:
		return "", errorf(apicode.CheckRunNotTheRuns, "%s, a job of run %d as GitHub records it, and this report is of run %d: a selection is stored only from the %s job of its own run; nothing was stored",
			named(), job.RunID, run.ID, selectionProducerJob)
	case job.RunAttempt != run.Attempt:
		return "", errorf(apicode.CheckRunNotTheRuns, "%s, a job of attempt %d of run %d as GitHub records it, and this report is of attempt %d: a selection is stored only from the %s job of its own attempt; nothing was stored",
			named(), job.RunAttempt, run.ID, run.Attempt, selectionProducerJob)
	case job.HeadSHA != verified.checkRun.HeadSHA:
		return "", errorf(apicode.CheckRunNotTheRuns, "%s, a job at %s as GitHub records it, and this report's check run is at %s; nothing was stored",
			named(), job.HeadSHA, verified.checkRun.HeadSHA)
	}
	mapped, _, err := s.jobOfCheckRunNamed(ctx, verified, id, job.Name, "the snapshot names as its producer")
	if err != nil {
		return "", err
	}
	if mapped != selectionProducerJob {
		return "", errorf(apicode.CheckNotThisJobs, "%s, which GitHub records as %q, a run of the job %q of %s at %s: only ci.yaml's %s job writes the snapshot its %s job sends; nothing was stored",
			named(), job.Name, mapped, run.Workflow, run.JobWorkflowSHA, selectionProducerJob, selectionRelayJob)
	}
	return mapped, nil
}
