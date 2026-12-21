package api

import (
	"context"
	"errors"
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
// The newest plan's acceptance:owner steps require passed daemon runs. An assignee's acceptance
// can satisfy them on a non-Legion pull request, as judged from its stored branch and daemon runs.
// An acceptance at an earlier head carries only across merges of the base.
// A failed read returns an error, which the bot takes as facts not read.
func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head, repo, base string, number int, checks mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
	if !resultCommitSHA.MatchString(head) {
		return mergebot.IssueResults{}, errorf(apicode.InvalidQuery, "the head must be a commit of 40 lowercase hex characters")
	}
	if err := g.s.requireIssueExists(ctx, issueKey); err != nil {
		return mergebot.IssueResults{}, err
	}
	claims := &gateOpenHeads{repo: repo, number: number}
	body, _, ciHeads, err := g.s.readIssueChecks(ctx, issueKey, head, &ciSnapshotEvidence{repo: repo, checks: checks}, nil, claims)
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
	var headBranch *string
	if slices.ContainsFunc(atHead, func(check displaymodel.CheckBlock) bool { return check.When == docs.CheckWhenBeforeMerge }) {
		row, err := g.storedGateHead(ctx, issueKey, repo, number)
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		headBranch = &row.HeadRef
		known = row.Open && strings.EqualFold(row.HeadSHA, head)
		applicable = checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks(atHead)), row.Repo, row.HeadRef)
	}
	required, passed, err := g.acceptanceAt(ctx, issueKey, head, repo, base, number, headBranch)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results := gateResultsOf(atHead, applicable, known)
	results.AcceptanceRequired, results.AcceptancePassed = required, passed
	return results, nil
}

func (g *GateReader) storedGateHead(ctx context.Context, issueKey, repo string, number int) (delivery.AttributedHead, error) {
	heads, err := g.s.deps.Attributor.HeadsAttributedTo(ctx, g.s.deps.Store.Pool, issueKey, delivery.HeadAnswers{})
	if err == nil {
		err = g.faults["stored heads"]
	}
	if err != nil {
		return delivery.AttributedHead{}, err
	}
	claims := gateOpenHeads{repo: repo, number: number}
	heads, err = claims.forIssue(ctx, g.s, issueKey, heads)
	if err != nil {
		return delivery.AttributedHead{}, err
	}
	for i := range heads {
		row := &heads[i]
		if row.Number == number && strings.EqualFold(row.Repo, repo) {
			return *row, nil
		}
	}
	return delivery.AttributedHead{}, fmt.Errorf("read the stored head of %s#%d: %s holds no open or merged head of it", repo, number, issueKey)
}

func (g *GateReader) acceptanceAt(ctx context.Context, issueKey, head, repo, base string, number int, headBranch *string) (bool, bool, error) {
	q := g.s.deps.Store.Pool
	steps, err := workflowstore.AcceptanceSteps(ctx, q, issueKey)
	if err != nil || len(steps) == 0 {
		return false, false, err
	}
	daemonPassed, daemonErr := g.daemonAcceptanceAt(ctx, issueKey, head, repo, base, steps)
	if daemonPassed {
		return true, true, nil
	}
	if headBranch == nil {
		row, err := g.storedGateHead(ctx, issueKey, repo, number)
		if err != nil {
			return true, false, errors.Join(daemonErr, err)
		}
		headBranch = &row.HeadRef
	}
	step, found, err := workflowstore.AcceptanceForPR(ctx, q, issueKey, repo, number, *headBranch)
	// AcceptanceForPR selects the right kind for this pull request. A single daemon run does
	// not replace the plan's full set of required runs.
	if err != nil || !found || step.MadeByDaemon() {
		return true, false, errors.Join(daemonErr, err)
	}
	commit, accepted := workflowstore.AcceptedCommit(step)
	if !accepted {
		return true, false, daemonErr
	}
	if commit == head {
		return true, true, nil
	}
	passed, err := g.acceptanceCarries(ctx, issueKey, repo, base, []conflicts.ForwardMergePair{{From: commit, To: head}})
	if passed {
		return true, true, nil
	}
	return true, false, errors.Join(daemonErr, err)
}

func (g *GateReader) daemonAcceptanceAt(ctx context.Context, issueKey, head, repo, base string, steps []workflowstore.StepRead) (bool, error) {
	var pairs []conflicts.ForwardMergePair
	for _, step := range steps {
		commit, accepted := workflowstore.AcceptedCommit(step.Step)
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
	if g.worker == nil || !resultCommitSHA.MatchString(base) {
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

// gateResultsOf is the merge bot's results of checks, an issue's checks as readIssueChecks
// answered them at the pull request's head: the block id of each before_merge check that applies
// to the pull request (applicable, checkapply.ChecksForPR) and whose pass does not stand there.
// known says whether the head is the pull request's stored open head; at any other head every
// applicable check fails.
//
// While no check of the issue names branches, NoBranchNoResult names each failing check whose
// answer at head is no result (no, no_result) and that has no CI side there (no `ci`) or whose
// `ci` case is absent, which the gate's read gives only for a ci-ok run that proves no check
// (ciOKProvesNothing), since the snapshot answers a name it holds no run of as snapshot_undecided:
// the owner's interim keeps no pull request out for such a check while the repository's switch is
// off, as Ready reads it (dispatch://INFRA-7964/ask/391ff4e2-f5a7-436a-9c24-4e4908ffad5d).
// Failing still names it, as the results route still answers it. A fail, a pass and a fail at one
// commit, a read that failed, a run the window's snapshot cannot decide, a run that has not
// finished (not_completed) and a head the gate read no run at (not_derived_at, no_head) are no
// part of it. A head that is not the pull request's stored open head fails every applicable check
// and marks none: a stale head is no missing result.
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
			if interim && answer == model.PassStandsNo && reason == model.PassStandsReasonNoResult &&
				(check.CI == nil || check.CI.Case == ciCaseAbsent) {
				results.NoBranchNoResult = append(results.NoBranchNoResult, check.BlockID)
			}
		}
	}
	return results
}

// namesBranches is whether check names branches (INFRA-6538's R3, `branches`).
func namesBranches(check displaymodel.CheckBlock) bool {
	return len(check.Branches) > 0
}
