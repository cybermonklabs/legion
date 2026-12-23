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
// It uses the stored pull request heads to place checks, with the open heads in repo taken from
// the issue's explicit claims (gateOpenHeads), and fails an applicable check if the requested head
// is not the stored open head. A missing stored pull request is an error.
// CI checks use the window snapshot rather than a GitHub check-run listing. CIHeads counts the
// heads a listing read would have selected, including when a later read fails.
// A pull request needs its own acceptance at head or across only merges of the base.
// For a Legion pull request, every owner acceptance step the newest plan names must pass too.
// A failed read returns an error, which the bot takes as facts not read.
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

// resultsOfChecks is ResultsAt's answer from atHead, the checks its read at head answered, without
// CIHeads. ResultsAt answers each error of it with CIHeads alone, whatever the error return here
// answered beside it, so no return here has to carry the heads or keep a fact out of a failed read.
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
	results := gateResultsOf(atHead, applicable, known, repo)
	if len(results.Failing) > 0 {
		results.StaleHead = stale
	}
	results.AcceptanceRequired, results.AcceptancePassed = true, passed
	return results, nil
}

// storedGateHead is the asked pull request's stored head among the issue's attributed heads, with
// the open heads of repo taken from the issue's explicit claims (gateOpenHeads.heads).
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
// and marks none: a stale head is no missing result. A check whose `ci_repo` Dispatch cannot read
// is no part of it either, since the one applicability rule holds it failed at every pull request
// until it is fixed: UnreadableCIRepo names it with that value.
//
// NotCompleted names each failing check whose answer at head is no result (no, no_result) with
// the `ci` case not_completed there, a CI run of the head that is queued, in progress or completed
// with no conclusion yet (ciAnswerOf): it waits for the CI of the head alone, which R12's running
// holder passes. A failure standing for the check at head (no, fail; results_pass_stands.go) is no
// part of it, nor is a run that failed, whose `ci` case is its conclusion, nor any check of a head
// that is not the stored open head. Failing still names each, and Ready still fails it.
// NotCompletedRuns names the run of each, once, where its read was at a head of repo, the pull
// request's repository, compared without case (check.CI.Repo): a ci_repo that names no
// repository or names repo itself. It is the GitHub check whose run at head it waits for, the
// public evidence a held line names.
func gateResultsOf(atHead []displaymodel.CheckBlock, applicable []string, known bool, repo string) mergebot.IssueResults {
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
			if answer == model.PassStandsNo && reason == model.PassStandsReasonNoResult && check.CI != nil && check.CI.Case == ciCaseNotCompleted {
				results.NotCompleted = append(results.NotCompleted, check.BlockID)
				if run := check.CI.Run; run != "" && strings.EqualFold(check.CI.Repo, repo) && !slices.Contains(results.NotCompletedRuns, run) {
					results.NotCompletedRuns = append(results.NotCompletedRuns, run)
				}
			}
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

// namesBranches is whether check names branches (INFRA-6538's R3, `branches`).
func namesBranches(check displaymodel.CheckBlock) bool {
	return len(check.Branches) > 0
}
