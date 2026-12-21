package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// GateReader reads a pull request's Dispatch readiness facts outside the API's routes: the
// newest plan's acceptance:owner steps and the Verification document's before_merge checks.
// It keeps the API server's GitHub read-through bounds across calls.
type GateReader struct {
	s          *server
	worker     *conflicts.Client
	contentsMu sync.Mutex
	contents   map[string]gateContentsToken
	// faults lets a test fail the stored-heads read.
	faults map[string]error
}

type gateContentsToken struct {
	value   string
	expires time.Time
}

// NewGateReader reads through deps and the same conflict worker that the window uses.
func NewGateReader(deps Deps, worker *conflicts.Client) *GateReader {
	return &GateReader{s: &server{deps: deps}, worker: worker}
}

// ResultsAt reads the issue's acceptance and the checks that apply to the pull request at head.
// It uses the stored pull request heads to place checks and fails an applicable check if the
// requested head is not the stored open head. A missing stored pull request is an error.
// CI checks use the window snapshot rather than a GitHub check-run listing. CIHeads counts the
// heads a listing read would have selected, including when a later read fails.
// Acceptance is read from the newest plan and its step records; an earlier acceptance carries
// only where the conflict worker proves that the suffix contains merges of the base alone.
// A failed read returns an error, which the bot takes as facts not read.
func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head, repo, base string, number int, checks mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
	if !resultCommitSHA.MatchString(head) {
		return mergebot.IssueResults{}, errorf(apicode.InvalidQuery, "the head must be a commit of 40 lowercase hex characters")
	}
	if err := g.s.requireIssueExists(ctx, issueKey); err != nil {
		return mergebot.IssueResults{}, err
	}
	body, _, ciHeads, err := g.s.readIssueChecks(ctx, issueKey, head, &ciSnapshotEvidence{repo: repo, checks: checks}, nil)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results, err := g.resultsOfChecks(ctx, issueKey, head, repo, base, number, body.Checks)
	if err != nil {
		return mergebot.IssueResults{CIHeads: ciHeads}, err
	}
	results.CIHeads = ciHeads
	return results, nil
}

// resultsOfChecks is ResultsAt's answer from atHead, the checks its read at head answered, without
// CIHeads. ResultsAt answers each error of it with CIHeads alone, whatever the error return here
// answered beside it, so no return here has to carry the heads or keep a fact out of a failed read.
func (g *GateReader) resultsOfChecks(ctx context.Context, issueKey, head, repo, base string, number int, atHead []displaymodel.CheckBlock) (mergebot.IssueResults, error) {
	var applicable []string
	known := false
	if slices.ContainsFunc(atHead, func(check displaymodel.CheckBlock) bool { return check.When == docs.CheckWhenBeforeMerge }) {
		heads, err := g.s.deps.Attributor.HeadsAttributedTo(ctx, g.s.deps.Store.Pool, issueKey, delivery.HeadAnswers{})
		if err == nil {
			err = g.faults["stored heads"]
		}
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		index := slices.IndexFunc(heads, func(row delivery.AttributedHead) bool {
			return row.Number == number && strings.EqualFold(row.Repo, repo)
		})
		if index < 0 {
			return mergebot.IssueResults{}, fmt.Errorf("read the stored head of %s#%d: %s holds no open or merged head of it", repo, number, issueKey)
		}
		row := heads[index]
		known = row.Open && strings.EqualFold(row.HeadSHA, head)
		applicable = checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks(atHead)), row.Repo, row.HeadRef)
	}
	required, passed, err := g.acceptanceAt(ctx, issueKey, head, repo, base)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results := gateResultsOf(atHead, applicable, known)
	results.AcceptanceRequired, results.AcceptancePassed = required, passed
	return results, nil
}

// acceptanceAt answers whether issueKey's plan requires the owner's acceptance and whether it
// stands at head: each acceptance step passed at head, or at a commit from which head adds only
// merges of base, whatever tree each records. A worker built before base_merges_only was added
// sends ForwardMergeOnly alone, so a clean merge of the base still carries through it. Only a run
// the issue's project's Legion daemon made counts (legionDaemonSessionOf): an acceptance the
// issue's assignee recorded is a record of its own and satisfies no gate.
func (g *GateReader) acceptanceAt(ctx context.Context, issueKey, head, repo, base string) (bool, bool, error) {
	steps, err := workflowstore.AcceptanceSteps(ctx, g.s.deps.Store.Pool, issueKey, legionDaemonSessionOf(issueKey))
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
		if !answer.BaseMergesOnly && !answer.ForwardMergeOnly {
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

func gateResultsOf(atHead []displaymodel.CheckBlock, applicable []string, known bool) mergebot.IssueResults {
	results := mergebot.IssueResults{Read: true}
	for _, check := range atHead {
		if check.When != docs.CheckWhenBeforeMerge || !slices.Contains(applicable, check.BlockID) {
			continue
		}
		if !known {
			results.Failing = append(results.Failing, check.BlockID)
			continue
		}
		if check.PassStands.Answer == model.PassStandsUnknown && check.PassStands.Reason == model.PassStandsReasonReadFailed {
			results.Read = false
		}
		if check.PassStands.Answer != model.PassStandsYes {
			results.Failing = append(results.Failing, check.BlockID)
		}
	}
	return results
}
