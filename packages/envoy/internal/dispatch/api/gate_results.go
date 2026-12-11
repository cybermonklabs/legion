package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// GateReader answers the gate's own answer of an issue's checks at one head for a reader outside
// the API's routes: the merge bot, whose readiness of a pull request reads its issue's
// acceptance and before_merge results at the pull request's head (mergebot.Ready). It holds one
// server of its Deps for its life, so the read's read-throughs of GitHub keep their per-process
// bounds across its calls as the API's own reads keep them across requests (the server's
// branches and commitPulls).
type GateReader struct {
	s *server
}

// NewGateReader is the GateReader of deps, the API's own (routes.AppContext.APIDeps).
func NewGateReader(deps Deps) *GateReader {
	return &GateReader{s: &server{deps: deps}}
}

// ResultsAt is the gate's own answer of issue issueKey's before_merge checks at head, the commit
// of 40 lowercase hex a pull request of it is at: the read GET /api/v1/issues/{key}/results?at=head
// makes, the issue's existence (requireIssueExists) and then its checks read at head alone
// (readIssueChecks), so each check's pass stands as passStandsOf answers it at that one commit (a
// pass at another head, a retracted pass, a pass whose check's words moved since, and a pass whose
// commit stands nowhere count for nothing) and a check CI proves holds the result derived from its
// check run at head (deriveCIResults). It answers Read true and, in Failing, the block id of each
// before_merge check whose pass does not stand at head, in the document's order; an issue with no
// Verification document, or none of whose checks is before_merge, has nothing to fail. An
// after_merge or default_branch check is not read: it cannot pass before the merge. A missing
// issue, a head that is no commit and a read that fails are an error, which the bot takes as the
// results not read.
func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head string) (mergebot.IssueResults, error) {
	if !resultCommitSHA.MatchString(head) {
		return mergebot.IssueResults{}, errorf(apicode.InvalidQuery, "the head must be a commit of 40 lowercase hex characters")
	}
	if err := g.s.requireIssueExists(ctx, issueKey); err != nil {
		return mergebot.IssueResults{}, err
	}
	body, _, err := g.s.readIssueChecks(ctx, issueKey, head, nil)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	return gateResultsOf(body.Checks), nil
}

// gateResultsOf is the merge bot's results of checks, an issue's checks as readIssueChecks
// answered them: the block id of each before_merge check whose pass does not stand.
func gateResultsOf(checks []displaymodel.CheckBlock) mergebot.IssueResults {
	results := mergebot.IssueResults{Read: true}
	for _, check := range checks {
		if check.When == docs.CheckWhenBeforeMerge && check.PassStands.Answer != model.PassStandsYes {
			results.Failing = append(results.Failing, check.BlockID)
		}
	}
	return results
}
