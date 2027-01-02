package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/envoy/cicase"
)

const checkFailureDelivery = "check-failure-delivery"

// TaskCheckFailureSource is the processed_events source of the marks that record which agent the reload of an issue's
// task workflow told of a failed check.
const TaskCheckFailureSource = "task-check-failure"

const taskCheckFailureOnceSource = "task-check-failure-once"

func checkFailureHead(pr record.PullRequest) string {
	return taskCheckFailureHead(pr.Issue, pr.Repo, pr.HeadSHA)
}

func taskCheckFailureHead(issue, repo, head string) string {
	return issue + ":" + strings.ToLower(repo) + ":" + head + "/"
}

// TaskCheckFailureKey is the mark that records that recipient was told that the CI job of check failed at head of repo
// for issue.
func TaskCheckFailureKey(issue, repo, head, check string, recipient claim.Token) string {
	return taskCheckFailureHead(issue, repo, head) + check + "/" + string(recipient)
}

// ToldTaskCheckFailure reports whether any agent was told that the CI job of check failed at head of repo for issue.
func ToldTaskCheckFailure(ctx context.Context, tx pgx.Tx, issue, repo, head, check string) (bool, error) {
	told, err := taskCheckFailureMarks(ctx, tx, taskCheckFailureHead(issue, repo, head))
	return len(told[check]) > 0, err
}

// TakeTaskCheckFailure takes in tx the one notice of the failed CI job of check at head of repo for issue, and answers
// false when another transaction took it. Its key names no recipient and is processed_events' primary key, so a second
// transaction that takes it, also one of another daemon or for another recipient, waits until the first ends and then
// finds it taken.
func TakeTaskCheckFailure(ctx context.Context, tx pgx.Tx, issue, repo, head, check string) (bool, error) {
	return record.NewStore().MarkProcessed(ctx, tx, taskCheckFailureOnceSource, taskCheckFailureHead(issue, repo, head)+check)
}

// ForgetTaskCheckFailure lets reconciliation queue a fresh notice after the outbox discards the old row.
func ForgetTaskCheckFailure(ctx context.Context, tx pgx.Tx, issue, repo, head, check string, recipient claim.Token) error {
	_, err := tx.Exec(ctx, `delete from processed_events where (source = $1 and event_id = $2) or (source = $3 and event_id = $4)`,
		taskCheckFailureOnceSource, taskCheckFailureHead(issue, repo, head)+check,
		TaskCheckFailureSource, TaskCheckFailureKey(issue, repo, head, check, recipient))
	return err
}

func taskCheckFailureMarks(ctx context.Context, tx pgx.Tx, prefix string) (map[string][]string, error) {
	marks, err := record.ProcessedUnder(ctx, tx, TaskCheckFailureSource, prefix)
	if err != nil {
		return nil, err
	}
	told := make(map[string][]string)
	for _, mark := range marks {
		rest := strings.TrimPrefix(mark, prefix)
		if i := strings.LastIndex(rest, "/"); i > 0 && i < len(rest)-1 {
			told[rest[:i]] = append(told[rest[:i]], rest[i+1:])
		}
	}
	return told, nil
}

// CheckFailureMessage is the role message that tells an agent of issue that the CI job of check failed for the pull
// request number of repo at head.
func CheckFailureMessage(issue, repo string, number int, check, head string) string {
	return fmt.Sprintf("The CI job for check %q failed for %s at %s.\nEvidence: dispatch://%s/artifact/verification-md#b-%s",
		check, prName(repo, number), head, issue, check)
}

// ReadTaskCheckFailureMessage recovers the reservation identity from a notice written before it was stored in the payload.
func ReadTaskCheckFailureMessage(issue, body string) (record.TaskCheckFailure, bool) {
	text, ok := strings.CutPrefix(body, "The CI job for check ")
	if !ok {
		return record.TaskCheckFailure{}, false
	}
	quoted, err := strconv.QuotedPrefix(text)
	if err != nil {
		return record.TaskCheckFailure{}, false
	}
	check, err := strconv.Unquote(quoted)
	if err != nil || check == "" {
		return record.TaskCheckFailure{}, false
	}
	text, ok = strings.CutPrefix(text[len(quoted):], " failed for ")
	if !ok {
		return record.TaskCheckFailure{}, false
	}
	pr, at, ok := strings.Cut(text, " at ")
	if !ok {
		return record.TaskCheckFailure{}, false
	}
	repo, number, ok := strings.Cut(pr, "#")
	pull, err := strconv.Atoi(number)
	head, _, eol := strings.Cut(at, ".\n")
	failure := record.TaskCheckFailure{Repository: repo, Pull: pull, Head: head, Check: check}
	return failure, ok && eol && err == nil && repo != "" && pull > 0 && head != "" &&
		CheckFailureMessage(issue, repo, pull, check, head) == body
}

// CIFailed reports whether a check's state, reason and CI case say that its CI job ended and failed, as Dispatch's task
// workflow reads them. A pending or unknown state, a result that is no failure and a job that has not ended are no failure.
func CIFailed(state, reason, ciCase string) bool {
	return state == "no" && reason == "fail" && cicase.Ended(ciCase)
}

const ciRunPrefix = "ci-run:"

func deliveredCheckFailures(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (map[string]map[int64]bool, error) {
	if len(pr.Failing) == 0 || pr.CheckedHead != pr.HeadSHA {
		return nil, nil
	}
	prefix := checkFailureHead(pr)
	marks, err := record.ProcessedUnder(ctx, tx, checkFailureDelivery, prefix)
	if err != nil {
		return nil, err
	}
	delivered := make(map[string]map[int64]bool)
	tell := func(recipient string, id int64) {
		if id <= 0 {
			return
		}
		if delivered[recipient] == nil {
			delivered[recipient] = make(map[int64]bool)
		}
		delivered[recipient][id] = true
	}
	for _, mark := range marks {
		_, payload, _ := strings.Cut(strings.TrimPrefix(mark, prefix), "/")
		recipient, run, _ := strings.Cut(payload, "/")
		raw, ok := strings.CutPrefix(run, ciRunPrefix)
		if !ok {
			continue
		}
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
			tell(recipient, id)
		}
	}
	told, err := taskCheckFailureMarks(ctx, tx, prefix)
	if err != nil {
		return nil, err
	}
	for _, run := range pr.CheckRuns {
		for _, recipient := range told[run.Name] {
			tell(recipient, deliveredRunID(run))
		}
	}
	return delivered, nil
}

func deliveredRunID(run record.AttemptRun) int64 {
	if run.RanNothing() && run.Verdict.ID != 0 {
		return run.Verdict.ID
	}
	return run.ID
}

func withoutDeliveredCheckFailures(pr record.PullRequest, told map[int64]bool) record.PullRequest {
	if len(told) == 0 {
		return pr
	}
	var reported []string
	pr.CheckRuns = slices.DeleteFunc(slices.Clone(pr.CheckRuns), func(run record.AttemptRun) bool {
		if told[deliveredRunID(run)] && slices.Contains(pr.Failing, run.Name) {
			reported = append(reported, run.Name)
			return true
		}
		return false
	})
	pr.Failing = slices.DeleteFunc(slices.Clone(pr.Failing), func(name string) bool { return slices.Contains(reported, name) })
	return pr
}
