package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// checkObservation is one check run's or commit status's observation the workflow weighs for a
// stall (applyCheckObservations): its key in record.PullRequest.ChecksProgress, the stall it is of,
// what was seen, and the text a failure tells.
type checkObservation struct {
	key    string
	cause  record.StallCause
	detail string
	seen   record.CheckProgress
	body   string
}

// checksProgress applies Envoy's progress of one commit of a pull request
// (intake.PullRequestChecksProgress, dispatch://INFRA-6565 R4): each check run or commit status
// that failed is told to the phase owner as a held stall of its own (tellStall), and each newer
// observation of one that did not fail resolves it (resolveStall). It is no settlement: it writes
// no checked head, ends no round, wakes nobody and moves nothing, so a failure beside a check that
// never finishes reaches the owner although no settlement ever comes. A check or status the
// progress leaves out is neither green nor missing.
func (e *Engine) checksProgress(ctx context.Context, tx pgx.Tx, fact intake.PullRequestChecksProgress) (intake.Result, error) {
	return intake.Result{}, e.applyCheckObservations(ctx, tx, fact.Repo, fact.Number, fact.HeadSHA,
		progressObservations(fact.Repo, fact.Number, fact.HeadSHA, fact.Checks, fact.Statuses), false)
}

// progressObservations are the observations of checks and statuses of head of pull request number
// of repo, as a progress names them, weighed for a stall (applyCheckObservations).
func progressObservations(repo string, number int, head string, checks []intake.ProgressCheck, statuses []intake.ProgressStatus) []checkObservation {
	observations := make([]checkObservation, 0, len(checks)+len(statuses))
	for _, check := range checks {
		observations = append(observations, checkObservation{key: "check:" + check.Name, cause: record.StallChecksFailed, detail: check.Name,
			seen: record.CheckProgress{ID: check.ID, At: check.ObservedAt, Completed: check.Status == "completed", Failed: check.Failed},
			body: checkFailedNotice(repo, number, head, check.Name, check.Conclusion, check.URL)})
	}
	for _, status := range statuses {
		observations = append(observations, checkObservation{key: "status:" + status.Context, cause: record.StallStatusFailed, detail: status.Context,
			seen: record.CheckProgress{At: status.CreatedAt, Order: status.ObservedAt, Completed: true, Failed: status.Failed},
			body: statusFailedNotice(repo, number, head, status.Context, status.State)})
	}
	return observations
}

// settlementObservations is what the settlement standing for pr's head says of each check and
// status, weighed as a progress is (applyCheckObservations), so a failure a settlement names is
// held for the phase owner when no progress told it first, as from a listener of an earlier
// release. It reads the record as the settlement left it (classify.ApplyCheckSettlement), not the
// fact: the fence decides which runs and statuses of a stale or partial settlement stand. A
// settlement names no time of a run, so its observation of a run is older than any progress's of
// that run, and the same settlement read again is no newer than itself.
func settlementObservations(pr record.PullRequest) []checkObservation {
	head := pr.CheckedHead
	observations := make([]checkObservation, 0, len(pr.CheckRuns)+len(pr.Failing)+len(pr.Statuses))
	named := map[string]bool{}
	for _, run := range pr.CheckRuns {
		if run.Head != "" && run.Head != head {
			continue
		}
		named[run.Name] = true
		failed := slices.Contains(pr.Failing, run.Name)
		word := run.GitHubConclusion
		if word == "" {
			word = "failure"
		}
		observations = append(observations, checkObservation{key: "check:" + run.Name, cause: record.StallChecksFailed, detail: run.Name,
			seen: record.CheckProgress{ID: run.ID, Completed: true, Failed: failed}, body: checkFailedNotice(pr.Repo, pr.Number, head, run.Name, word, "")})
	}
	for _, name := range pr.Failing {
		if !named[name] {
			observations = append(observations, checkObservation{key: "check:" + name, cause: record.StallChecksFailed, detail: name,
				seen: record.CheckProgress{Completed: true, Failed: true}, body: checkFailedNotice(pr.Repo, pr.Number, head, name, "failure", "")})
		}
	}
	for _, status := range keptStatuses(pr, head) {
		observations = append(observations, checkObservation{key: "status:" + status.Context, cause: record.StallStatusFailed, detail: status.Context,
			seen: record.CheckProgress{At: status.CreatedAt, Completed: true, Failed: status.Failed()},
			body: statusFailedNotice(pr.Repo, pr.Number, head, status.Context, string(status.State))})
	}
	return observations
}

// applyCheckObservations weighs observations of head of pull request number of repo: each one newer
// than the observation of its check the record keeps (record.CheckProgress.Newer) is kept
// (PutChecksProgress), and then tells its stall where it failed and resolves it where it did not.
// An observation no newer than the one kept changes nothing, so a late or repeated observation
// neither tells a failure twice nor brings back one a newer run resolved. Observations of a commit
// that is not the recorded head, of a pull request that is not open and of an issue out of the
// workflow change nothing. Observations of a progress or a settlement are each a start of the
// required check they name (missingStarted); those of a whole read of the head's checks (read) are
// not weighed so, since that read's own answer decides which required check is missing
// (checkStartRead).
func (e *Engine) applyCheckObservations(ctx context.Context, tx pgx.Tx, repo string, number int, head string, observations []checkObservation, read bool) error {
	if len(observations) == 0 {
		return nil
	}
	pr, err := e.pullRequestRow(ctx, tx, repo, number)
	if err != nil || pr == nil || pr.HeadSHA != head || pr.State != record.PullRequestOpen {
		return err
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return err
	}
	kept := maps.Clone(pr.ChecksProgress)
	if kept == nil {
		kept = map[string]record.CheckProgress{}
	}
	var applied []checkObservation
	for _, observation := range observations {
		if before, ok := kept[observation.key]; ok && !observation.seen.Newer(before) {
			continue
		}
		kept[observation.key] = observation.seen
		applied = append(applied, observation)
	}
	if len(applied) == 0 {
		return nil
	}
	if !read {
		if err := e.missingStarted(ctx, tx, *issue, *pr, applied); err != nil {
			return err
		}
	}
	if err := e.store.PutChecksProgress(ctx, tx, issue.Key, head, kept); err != nil {
		return err
	}
	for _, observation := range applied {
		if observation.seen.Failed {
			err = e.tellStall(ctx, tx, *issue, observation.cause, observation.detail, observation.body)
		} else {
			err = e.resolveStall(ctx, tx, *issue, observation.cause, observation.detail)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkFailedNotice is the stall notice of check name that failed on head: GitHub's word for the
// run, its link where Envoy kept one, and that the notice is of that check alone.
func checkFailedNotice(repo string, number int, head, name, conclusion, url string) string {
	link := ""
	if url != "" {
		link = " (" + url + ")"
	}
	return fmt.Sprintf("Check %q failed (%s) on head %s of pull request https://github.com/%s/pull/%d%s. "+
		"This notice is of that check alone: other checks may still be running. Re-run it or fix the code.",
		name, conclusion, head, repo, number, link)
}

// statusFailedNotice is the stall notice of commit status context that failed on head.
func statusFailedNotice(repo string, number int, head, context, state string) string {
	return fmt.Sprintf("Commit status %q is %s on head %s of pull request https://github.com/%s/pull/%d. "+
		"This notice is of that status alone: other checks may still be running. Re-run it or fix the code.",
		context, state, head, repo, number)
}

// heldFailures is, for each owner, the failed checks (check:<name>) and statuses (status:<context>)
// of the recorded head a stall notice already holds for that owner, delivered or not: a settlement's
// report to that owner leaves them out (tellChecks), so one failure is told once.
func heldFailures(pr *record.PullRequest) map[claim.Token]map[string]bool {
	held := map[claim.Token]map[string]bool{}
	for _, notice := range pr.StallNotices {
		if notice.Head != pr.HeadSHA {
			continue
		}
		var key string
		switch notice.Cause {
		case record.StallChecksFailed:
			key = "check:" + notice.Detail
		case record.StallStatusFailed:
			key = "status:" + notice.Detail
		default:
			continue
		}
		if held[notice.Owner] == nil {
			held[notice.Owner] = map[string]bool{}
		}
		held[notice.Owner][key] = true
	}
	return held
}
