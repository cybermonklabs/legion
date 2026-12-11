package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// GateReader reads a pull request's Dispatch readiness facts outside the API's routes: the
// newest plan's acceptance:owner steps and the Verification document's before_merge checks.
// It keeps the API server's GitHub read-through bounds across calls. Acceptance at an earlier
// head uses the window's approval carry (conflicts.Client.ForwardMerges), whatever that shared
// carry admits, not a separate rule.
type GateReader struct {
	s          *server
	worker     *conflicts.Client
	contentsMu sync.Mutex
	contents   map[string]gateContentsToken
}

type gateContentsToken struct {
	value   string
	expires time.Time
}

// NewGateReader reads through deps and the same conflict worker that the window uses.
func NewGateReader(deps Deps, worker *conflicts.Client) *GateReader {
	return &GateReader{s: &server{deps: deps}, worker: worker}
}

// ResultsAt reads issueKey's owner acceptance and before_merge checks at head, a full lowercase
// commit SHA. The check answer is the results route's readIssueChecks at that exact head: a
// retracted pass, another head's pass or a pass whose check's words moved does not stand.
// Acceptance comes from workflowstore's newest plan and latest matching step runs, the records
// the steps route prints. Every applicable step must have passed with its full EndCommit at head
// or at an earlier head that the window's approval carry admits at base, the judged head of this
// pull request's own base branch in repo. An absent end commit proves no head. No plan or no
// acceptance:owner step requires none; a default plan can require it. Failing contains only
// before_merge block ids. After-merge checks are not read. A missing issue, invalid head or failed
// plan, step, carry or check read returns an error, which the bot takes as facts not read.
func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head, repo, base string) (mergebot.IssueResults, error) {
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
	required, passed, err := g.acceptanceAt(ctx, issueKey, head, repo, base)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results := gateResultsOf(body.Checks)
	results.AcceptanceRequired, results.AcceptancePassed = required, passed
	return results, nil
}

func (g *GateReader) acceptanceAt(ctx context.Context, issueKey, head, repo, base string) (bool, bool, error) {
	steps, err := workflowstore.AcceptanceSteps(ctx, g.s.deps.Store.Pool, issueKey)
	if err != nil || len(steps) == 0 {
		return false, false, err
	}
	var pairs []conflicts.ForwardMergePair
	for _, step := range steps {
		if step.Result != workflowstore.ResultPassed || !resultCommitSHA.MatchString(step.EndCommit) {
			return true, false, nil
		}
		if pair := (conflicts.ForwardMergePair{From: step.EndCommit, To: head}); step.EndCommit != head && !slices.Contains(pairs, pair) {
			pairs = append(pairs, pair)
		}
	}
	if len(pairs) == 0 {
		return true, true, nil
	}
	if g.worker == nil || !resultCommitSHA.MatchString(base) {
		return true, false, fmt.Errorf("read acceptance carry of %s: worker or base head is not known", issueKey)
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return true, false, fmt.Errorf("read acceptance carry of %s: repository is not known", issueKey)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return true, false, err
	}
	response, err := g.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: base, Pairs: pairs})
	if err != nil {
		return true, false, err
	}
	for i, answer := range response.Answers {
		if answer.Pair != pairs[i] || answer.Error != "" || answer.ConflictMerges == nil {
			return true, false, fmt.Errorf("read acceptance carry of %s: the worker left a pair unread", issueKey)
		}
		if !answer.ForwardMergeOnly {
			return true, false, nil
		}
	}
	return true, true, nil
}

func (g *GateReader) contentsToken(ctx context.Context, owner, name, repo string) (string, error) {
	g.contentsMu.Lock()
	cached := g.contents[repo]
	g.contentsMu.Unlock()
	if time.Now().Before(cached.expires.Add(-time.Minute)) {
		return cached.value, nil
	}
	value, expires, err := g.s.deps.GitHub.RepositoryContentsToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	g.contentsMu.Lock()
	if g.contents == nil {
		g.contents = make(map[string]gateContentsToken)
	}
	g.contents[repo] = gateContentsToken{value: value, expires: expires}
	g.contentsMu.Unlock()
	return value, nil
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
