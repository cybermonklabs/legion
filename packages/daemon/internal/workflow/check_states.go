package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const checkFailureDelivery = "check-failure-delivery"

func checkFailureHead(pr record.PullRequest) string {
	return pr.Issue + ":" + strings.ToLower(pr.Repo) + ":" + pr.HeadSHA + "/"
}

// CheckFailureMessage is the role message that tells an agent of issue that the CI job of check failed for the pull
// request number of repo at head.
func CheckFailureMessage(issue, repo string, number int, check, head string) string {
	return fmt.Sprintf("The CI job for check %q failed for %s at %s.\nEvidence: dispatch://%s/artifact/verification-md#b-%s",
		check, prName(repo, number), head, issue, check)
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
	if err != nil || len(marks) == 0 {
		return nil, err
	}
	delivered := make(map[string]map[int64]bool)
	for _, mark := range marks {
		_, payload, _ := strings.Cut(strings.TrimPrefix(mark, prefix), "/")
		recipient, run, _ := strings.Cut(payload, "/")
		raw, ok := strings.CutPrefix(run, ciRunPrefix)
		if !ok {
			continue
		}
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			if delivered[recipient] == nil {
				delivered[recipient] = make(map[int64]bool)
			}
			delivered[recipient][id] = true
		}
	}
	return delivered, nil
}

func withoutDeliveredCheckFailures(pr record.PullRequest, told map[int64]bool) record.PullRequest {
	if len(told) == 0 {
		return pr
	}
	var reported []string
	pr.CheckRuns = slices.DeleteFunc(slices.Clone(pr.CheckRuns), func(run record.AttemptRun) bool {
		id := run.ID
		if run.RanNothing() && run.Verdict.ID != 0 {
			id = run.Verdict.ID
		}
		if told[id] && slices.Contains(pr.Failing, run.Name) {
			reported = append(reported, run.Name)
			return true
		}
		return false
	})
	pr.Failing = slices.DeleteFunc(slices.Clone(pr.Failing), func(name string) bool { return slices.Contains(reported, name) })
	return pr
}
