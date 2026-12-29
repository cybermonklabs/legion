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
	faults     map[string]error
}

type gateContentsToken struct {
	value   string
	expires time.Time
}

// NewGateReader reads through deps and the same conflict worker that the window uses.
func NewGateReader(deps Deps, worker *conflicts.Client) *GateReader {
	return &GateReader{s: &server{deps: deps}, worker: worker}
}

// ResultsAt reads the issue's acceptance and the checks that apply to pull request number in repo
// at head, a full lowercase commit SHA. It uses the stored pull request heads to place checks,
// with the open heads in repo taken from the issue's explicit claims (gateOpenHeads), and fails an
// applicable check if the requested head is not the stored open head. A missing stored pull
// request is an error. The check answer is the results route's readIssueChecks at that exact
// head: a retracted pass, another head's pass or a pass whose check's words moved does not stand.
// Before the CI serving switch and after rollback, a check CI proves is answered at head from the
// listener's CI record of each of the issue's pull requests there, through the reader the
// check-state settler reads (readCIRecordedHead), by the one selection the results routes and the
// settler apply (readCIRecordsAt): a run of another App than the one the CI checks map gives the
// name proves nothing, and a name the map renames is read through its entry. A record that is
// missing, not whole, or lacks a needed suite's facts reads no pass (record_undecided), and the
// results stay read: a record gap is never read_failed at the gate, while a failed read of the
// bucket stays read_failed. The read writes one line with the number of listings of the record's
// keys and gets of a key it sent (ciRecordReadsCounted), where a check CI proves selected a head.
// After the switch it takes CI only from Dispatch's record at the requested head. Evidence the
// record cannot decide for the current activation fails the check without making the results
// unread. A failed evidence read makes the results unread. Neither mode lists check runs at GitHub
// for the gate.
// A pull request needs its own acceptance at head or across only merges of the base.
// For a Legion pull request, every owner acceptance step the newest plan names must pass too.
// An error leaves the bot without results.
func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head, repo, base string, number int) (mergebot.IssueResults, error) {
	if !commitid.Valid(head) {
		return mergebot.IssueResults{}, errorf(apicode.InvalidQuery, "the head must be a commit of "+commitid.Words)
	}
	if err := g.s.requireIssueExists(ctx, issueKey); err != nil {
		return mergebot.IssueResults{}, err
	}
	counted, reads := ciRecordReadsCounted(ctx)
	gate := newCIGate(repo, number)
	body, _, err := g.s.readIssueChecks(counted, issueKey, head, false, gate, nil)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	if gate.listenerHeads > 0 {
		listings, gets := reads()
		g.s.log().Info("dispatch: merge gate: read the listener's CI record at a head", "issue", issueKey, "repo", repo,
			"number", number, "head", head, "ci_heads", gate.listenerHeads, "listings", listings, "gets", gets)
	}
	results, err := g.resultsOfChecks(ctx, issueKey, head, repo, base, number, body.Checks, gate.heads, gate.ciOKAbsent)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results.RecordKeys = gate.records
	return results, nil
}

func (g *GateReader) resultsOfChecks(ctx context.Context, issueKey, head, repo, base string, number int, atHead []displaymodel.CheckBlock, claims *gateOpenHeads, ciOKAbsent map[string]bool) (mergebot.IssueResults, error) {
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
	results, unread := gateResultsOf(atHead, applicable, known, ciOKAbsent, repo)
	if failed := mergebot.WindowCheckFailuresAt(ctx, repo, head); len(failed) > 0 {
		for _, check := range atHead {
			if check.CI != nil && strings.EqualFold(check.CI.Repo, repo) && check.CI.Commit == head && slices.Contains(failed, check.CI.Run) {
				results.NotCompleted = slices.DeleteFunc(results.NotCompleted, func(id string) bool { return id == check.BlockID })
			}
		}
		results.NotCompletedRuns = slices.DeleteFunc(results.NotCompletedRuns, func(run string) bool { return slices.Contains(failed, run) })
	}
	for _, u := range unread {
		g.s.log().Info("dispatch: merge gate: a read that failed decides a check, so the issue's results are not read",
			"issue", issueKey, "repo", repo, "number", number, "head", head, "check", u.check, "read", gateReadAtHead, "cause", u.cause())
	}
	if len(results.Failing) > 0 {
		results.StaleHead = stale
	}
	results.AcceptanceRequired, results.AcceptancePassed = true, passed
	return results, nil
}

func (g *GateReader) storedGateHead(ctx context.Context, issueKey, repo string, number int, claims *gateOpenHeads) (delivery.AttributedHead, error) {
	heads, err := g.s.deps.Attributor.HeadsAttributedTo(ctx, g.s.deps.Store.Pool, issueKey, delivery.HeadAnswers{}, nil, nil)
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

func gateResultsOf(atHead []displaymodel.CheckBlock, applicable []string, known bool, ciOKAbsent map[string]bool, repo string) (mergebot.IssueResults, []gateUnread) {
	results := mergebot.IssueResults{Read: true}
	interim := !slices.ContainsFunc(atHead, namesBranches)
	var unread []gateUnread
	for _, check := range atHead {
		if check.When != docs.CheckWhenBeforeMerge || !slices.Contains(applicable, check.BlockID) {
			continue
		}
		results.DependsOnCI = results.DependsOnCI || restsOnCI(check)
		if !known {
			results.Failing = append(results.Failing, check.BlockID)
			continue
		}
		answer, reason := check.PassStands.Answer, check.PassStands.Reason
		if answer == model.PassStandsUnknown && reason == model.PassStandsReasonReadFailed {
			results.Read = false
			unread = append(unread, gateUnread{check: check.BlockID, block: check})
		}
		if answer == model.PassStandsUnknown && reason == passStandsReasonRecordUndecided {
			results.RecordUndecided = append(results.RecordUndecided, check.BlockID)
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
				(check.CI == nil || check.CI.Case == ciCaseAbsent && ciOKAbsent[check.BlockID]) {
				results.NoBranchNoResult = append(results.NoBranchNoResult, check.BlockID)
			}
		}
	}
	return results, unread
}

func restsOnCI(check displaymodel.CheckBlock) bool {
	return validCICheck(check, slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return !result.CIAbsent && !strings.HasPrefix(result.ID, ciResultIDPrefix)
	}))
}

const gateReadAtHead = "at head"

type gateUnread struct {
	check string
	block displaymodel.CheckBlock
}

func (u gateUnread) cause() string {
	var causes []string
	subjects := u.block.PassStands.Subjects
	for _, subject := range subjects {
		if subject.Reason != model.PassSubjectReasonReadFailed {
			continue
		}
		pull := "no pull request"
		if subject.Basis.PullRequest != nil {
			pull = fmt.Sprintf("#%d", *subject.Basis.PullRequest)
		}
		cause := fmt.Sprintf("subject %s %s at %s", subject.Basis.Kind, pull, subject.Basis.Commit)
		if subject.CI != nil {
			cause += fmt.Sprintf(": ci %s %s", subject.CI.Case, subject.CI.Detail)
		}
		causes = append(causes, cause)
	}
	if ci := u.block.CI; ci != nil && ci.Case == string(ciCaseReadFailed) {
		causes = append(causes, fmt.Sprintf("ci %s at %s: %s", ci.Case, ci.Commit, ci.Detail))
	}
	for _, result := range u.block.Results {
		if stands := result.CommitStands; stands != nil && stands.Reason == model.ReasonReadFailed {
			causes = append(causes, fmt.Sprintf("result %s: its commit's place %s", result.ID, stands.Reason))
		}
	}
	if len(causes) == 0 {
		return "no failed read named"
	}
	return strings.Join(causes, "; ")
}

func namesBranches(check displaymodel.CheckBlock) bool {
	return len(check.Branches) > 0
}
