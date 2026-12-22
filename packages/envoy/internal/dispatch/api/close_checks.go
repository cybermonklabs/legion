package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const issueCloseChecksText = " A close of an issue with a merged pull request is refused with " +
	"409 ISSUE_CHECKS_NOT_PASSING while any check of its Verification document, including after_merge checks, " +
	"does not pass at the head where dispatch results --issue <KEY> compares it. If every check that does not pass " +
	"could not be read (read_failed), Dispatch returns 503 ISSUE_CHECKS_UNREADABLE and asks the caller to retry. " +
	"Both refusals leave the issue open, name the first ten checks that do not pass and the number of any more, " +
	"and give the command that shows them all. Close the issue once every check passes, or remove checks that no " +
	"longer apply from its Verification document. An issue with no merged pull request or no Verification document " +
	"closes as before. A status change's dry run answers the same refusal."

func (s *server) issueHasMergedPullRequest(ctx context.Context, key string) (bool, error) {
	pool, err := s.readyPool()
	if err != nil {
		return false, err
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, pool, key, delivery.HeadAnswers{})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return !head.Open }), nil
}

func (s *server) closeChecksRefusal(ctx context.Context, key string) error {
	merged, err := s.issueHasMergedPullRequest(ctx, key)
	if err != nil || !merged {
		return err
	}
	results, _, _, err := s.readIssueChecks(ctx, key, noCommitNamed, nil, nil, nil)
	if err != nil {
		return err
	}

	const maxNamed = 10
	var names [maxNamed]string
	unpassed, unread := 0, 0
	for _, check := range results.Checks {
		stands := check.PassStands
		if stands.Answer == model.PassStandsYes {
			continue
		}
		reason := closeCheckReason(stands)
		if reason == model.PassStandsReasonReadFailed {
			unread++
		}
		if unpassed < maxNamed {
			if reason == "" {
				names[unpassed] = check.BlockID + " (" + stands.Answer + ")"
			} else {
				names[unpassed] = check.BlockID + " (" + stands.Answer + ", " + reason + ")"
			}
		}
		unpassed++
	}
	if unpassed == 0 {
		return nil
	}
	listed := strings.Join(names[:min(unpassed, maxNamed)], ", ")
	if unpassed > maxNamed {
		listed += fmt.Sprintf(", and %d more", unpassed-maxNamed)
	}
	remedy := fmt.Sprintf("dispatch results --issue %s shows each one; close the issue once every check passes, or remove from its Verification document each check that no longer applies.", key)
	if unpassed == unread {
		return errorf(apicode.IssueChecksUnreadable,
			"%s cannot be done yet: it has a merged pull request, and Dispatch could not read %d of the %d checks of its Verification document: %s. Retry the close; %s",
			key, unread, len(results.Checks), listed, remedy)
	}
	return errorf(apicode.IssueChecksNotPassing,
		"%s cannot be done: it has a merged pull request, and %d of the %d checks of its Verification document do not pass as Dispatch computes them: %s. %s",
		key, unpassed, len(results.Checks), listed, remedy)
}

// The results read can leave the reason on individual heads. A failed read of one head does not
// make a failure on another head retryable.
func closeCheckReason(stands displaymodel.CheckPassStands) string {
	if stands.Reason != "" {
		return stands.Reason
	}
	var reason string
	for _, subject := range stands.Subjects {
		if subject.Answer == model.PassStandsYes {
			continue
		}
		if subject.Reason == "" || (reason != "" && subject.Reason != reason) {
			return ""
		}
		reason = subject.Reason
	}
	return reason
}
