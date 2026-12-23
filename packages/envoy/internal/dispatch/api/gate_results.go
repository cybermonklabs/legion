package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/commitid"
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

type GateReader struct {
	s          *server
	worker     *conflicts.Client
	contentsMu sync.Mutex
	contents   map[string]gateContentsToken
	faults     map[string]error
}

type gateContentsToken struct {
	value   string
	expires time.Time
}

func NewGateReader(deps Deps, worker *conflicts.Client) *GateReader {
	return &GateReader{s: &server{deps: deps}, worker: worker}
}

func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head, repo, base string, number int, checks mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
	if !commitid.Valid(head) {
		return mergebot.IssueResults{}, errorf(apicode.InvalidQuery, "the head must be a commit of "+commitid.Words)
	}
	if err := g.s.requireIssueExists(ctx, issueKey); err != nil {
		return mergebot.IssueResults{}, err
	}
	claims := &gateOpenHeads{repo: repo, number: number}
	body, _, ciHeads, err := g.s.readIssueChecks(ctx, issueKey, head, &ciSnapshotEvidence{repo: repo, checks: checks}, nil, claims)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results, err := g.resultsOfChecks(ctx, issueKey, head, repo, base, number, body.Checks, claims)
	if err != nil {
		return mergebot.IssueResults{CIHeads: ciHeads}, err
	}
	results.CIHeads = ciHeads
	return results, nil
}

func (g *GateReader) resultsOfChecks(ctx context.Context, issueKey, head, repo, base string, number int, atHead []displaymodel.CheckBlock, claims *gateOpenHeads) (mergebot.IssueResults, error) {
	row, err := g.storedGateHead(ctx, issueKey, repo, number, claims)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	var applicable []string
	var stale *mergebot.StaleHead
	known := false
	if slices.ContainsFunc(atHead, func(check displaymodel.CheckBlock) bool { return check.When == docs.CheckWhenBeforeMerge }) {
		known = row.Open && strings.EqualFold(row.HeadSHA, head)
		if !known {
			stale = &mergebot.StaleHead{Stored: row.HeadSHA, Asked: head}
		}
		applicable = checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks(atHead)), row.Repo, row.ApplicabilityBranch())
	}
	passed, err := g.acceptanceAt(ctx, issueKey, head, repo, base, number, row.HeadRef)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results := gateResultsOf(atHead, applicable, known)
	if len(results.Failing) > 0 {
		results.StaleHead = stale
	}
	results.AcceptanceRequired, results.AcceptancePassed = true, passed
	return results, nil
}

func (g *GateReader) storedGateHead(ctx context.Context, issueKey, repo string, number int, claims *gateOpenHeads) (delivery.AttributedHead, error) {
	heads, err := g.s.deps.Attributor.HeadsAttributedTo(ctx, g.s.deps.Store.Pool, issueKey, delivery.HeadAnswers{})
	if err == nil {
		heads, err = claims.heads(ctx, g.s, issueKey, heads)
	}
	if err == nil {
		err = g.faults["stored heads"]
	}
	if err != nil {
		return delivery.AttributedHead{}, err
	}
	for i := range heads {
		row := &heads[i]
		if row.Number == number && strings.EqualFold(row.RowRepo(), repo) {
			return *row, nil
		}
	}
	return delivery.AttributedHead{}, fmt.Errorf("read the stored head of %s#%d: %s holds no open or merged head of it", repo, number, issueKey)
}

func (g *GateReader) acceptanceAt(ctx context.Context, issueKey, head, repo, base string, number int, headBranch string) (bool, error) {
	q := g.s.deps.Store.Pool
	step, found, err := workflowstore.AcceptanceForPR(ctx, q, issueKey, repo, number, headBranch)
	if err != nil || !found {
		return false, err
	}
	commit, accepted := workflowstore.AcceptedCommit(step)
	if !accepted {
		return false, nil
	}
	var pairs []conflicts.ForwardMergePair
	if commit != head {
		pairs = append(pairs, conflicts.ForwardMergePair{From: commit, To: head})
	}
	if !step.MadeByDaemon() {
		return g.acceptanceCarries(ctx, issueKey, repo, base, pairs)
	}
	steps, err := workflowstore.AcceptanceSteps(ctx, q, issueKey)
	if err != nil {
		return false, err
	}
	return g.daemonAcceptanceAt(ctx, issueKey, head, repo, base, steps, pairs)
}

func (g *GateReader) daemonAcceptanceAt(ctx context.Context, issueKey, head, repo, base string, steps []workflowstore.StepRead, pairs []conflicts.ForwardMergePair) (bool, error) {
	for _, planned := range steps {
		commit, accepted := workflowstore.AcceptedCommit(planned.Step)
		if !accepted {
			return false, nil
		}
		if pair := (conflicts.ForwardMergePair{From: commit, To: head}); commit != head && !slices.Contains(pairs, pair) {
			pairs = append(pairs, pair)
		}
	}
	return g.acceptanceCarries(ctx, issueKey, repo, base, pairs)
}

func (g *GateReader) acceptanceCarries(ctx context.Context, issueKey, repo, base string, pairs []conflicts.ForwardMergePair) (bool, error) {
	if len(pairs) == 0 {
		return true, nil
	}
	if g.worker == nil || !commitid.Valid(base) {
		return false, fmt.Errorf("read acceptance carry of %s: worker or base head is not known", issueKey)
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return false, fmt.Errorf("read acceptance carry of %s: repository is not known", issueKey)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return false, err
	}
	response, err := g.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: base, Pairs: pairs})
	if err != nil {
		return false, err
	}
	for i, answer := range response.Answers {
		if answer.Pair != pairs[i] || answer.Error != "" || answer.ConflictMerges == nil {
			return false, fmt.Errorf("read acceptance carry of %s: the worker left a pair unread", issueKey)
		}
		if !answer.BaseMergesOnly && !answer.ForwardMergeOnly {
			return false, nil
		}
	}
	return true, nil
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
	interim := !slices.ContainsFunc(atHead, namesBranches)
	for _, check := range atHead {
		if check.When != docs.CheckWhenBeforeMerge || !slices.Contains(applicable, check.BlockID) {
			continue
		}
		if !known {
			results.Failing = append(results.Failing, check.BlockID)
			continue
		}
		answer, reason := check.PassStands.Answer, check.PassStands.Reason
		if answer == model.PassStandsUnknown && reason == model.PassStandsReasonReadFailed {
			results.Read = false
		}
		if answer != model.PassStandsYes {
			results.Failing = append(results.Failing, check.BlockID)
			_, readable := checkapply.RepoScope(check.CIRepo)
			if !readable {
				results.UnreadableCIRepo = append(results.UnreadableCIRepo, mergebot.UnreadableCIRepo{Check: check.BlockID, Value: check.CIRepo})
			}
			if interim && readable && answer == model.PassStandsNo && reason == model.PassStandsReasonNoResult &&
				(check.CI == nil || check.CI.Case == ciCaseAbsent) {
				results.NoBranchNoResult = append(results.NoBranchNoResult, check.BlockID)
			}
		}
	}
	return results
}

func namesBranches(check displaymodel.CheckBlock) bool {
	return len(check.Branches) > 0
}
