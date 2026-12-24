package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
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
	if err := g.attachGateRefusals(ctx, issueKey, body, &results); err != nil {
		return mergebot.IssueResults{CIHeads: ciHeads}, err
	}
	return results, nil
}

func (g *GateReader) attachGateRefusals(ctx context.Context, issue string, body issueCheckResults, results *mergebot.IssueResults) error {
	for _, check := range body.Checks {
		if !slices.Contains(results.Failing, check.BlockID) {
			continue
		}
		if results.StaleHead != nil {
			results.Refusals = append(results.Refusals, mergebot.CheckRefusal{CheckID: check.BlockID, Reason: "stale_head"})
			continue
		}
		if strings.HasPrefix(check.BlockID, independentPassPrefix) {
			for _, pass := range body.independentPasses {
				if pass.State == "holds" {
					continue
				}
				refusal := mergebot.CheckRefusal{CheckID: check.BlockID, Reason: pass.Reason}
				if !strings.Contains(pass.TaskID, ":") {
					refusal.TaskID = pass.TaskID
				}
				if pass.State == "failed" && pass.SelfRequest != "" && pass.SelfSession != "" {
					refusal.RequestID, refusal.SessionID = pass.SelfRequest, pass.SelfSession
					if _, task, qualified := strings.Cut(pass.TaskID, ":"); qualified {
						refusal.TaskID = task
					}
				}
				results.Refusals = append(results.Refusals, refusal)
			}
			continue
		}
		refusal := mergebot.CheckRefusal{CheckID: check.BlockID, Reason: check.PassStands.Reason}
		if refusal.Reason == "" {
			refusal.Reason = "no_result"
		}
		for _, result := range check.Results {
			if result.Verdict != "fail" || result.IssueKey != issue || result.Session == "" ||
				result.Actor.Kind != "session" || !result.Actor.Proven || result.Actor.ID != result.Session ||
				!slices.Contains(check.PassStands.Results, result.ID) {
				continue
			}
			request, task, err := resultSessionRequest(ctx, g.s.deps.Store.Pool, issue, result.Session)
			if err != nil {
				return err
			}
			if request != "" {
				refusal.RequestID, refusal.TaskID, refusal.SessionID = request, task, result.Session
			}
			break
		}
		results.Refusals = append(results.Refusals, refusal)
	}
	return nil
}

func resultSessionRequest(ctx context.Context, q queryer, issue, session string) (requestID, taskID string, err error) {
	rows, err := q.Query(ctx, `select distinct r.request_id::text,r.task_id
		from issue_session_facts f join work_session_requests r
			on r.issue_key=f.issue_key and r.request_id=(f.payload->>'request_id')::uuid
		where f.issue_key=$1 and f.proves_running and f.payload->>'session_id'=$2 limit 2`, issue, session)
	if err != nil {
		return "", "", err
	}
	type identity struct{ request, task string }
	matches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (identity, error) {
		var id identity
		err := row.Scan(&id.request, &id.task)
		return id, err
	})
	if err != nil || len(matches) != 1 {
		return "", "", err
	}
	return matches[0].request, matches[0].task, nil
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
		documentChecks := slices.DeleteFunc(checkapplyChecks(atHead), func(check checkapply.Check) bool {
			return strings.HasPrefix(check.ID, independentPassPrefix)
		})
		applicable = checkapply.ChecksForPR(checkapply.DocOf(documentChecks), row.Repo, row.ApplicabilityBranch())
	}
	passed, err := g.acceptanceAt(ctx, issueKey, head, repo, base, number, row.HeadRef)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results := gateResultsOf(atHead, applicable, known)
	for _, check := range atHead {
		if strings.HasPrefix(check.BlockID, independentPassPrefix) &&
			(!known || len(check.ComparedWith) != 1 || !strings.EqualFold(check.ComparedWith[0].Commit, head) || check.PassStands.Answer != model.PassStandsYes) {
			results.Failing = append(results.Failing, check.BlockID)
		}
	}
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
	standing, engine, err := g.engineAcceptanceAt(ctx, issueKey, head, repo, base, number)
	if err != nil {
		return false, err
	}
	if engine {
		if standing == "unread" {
			return false, fmt.Errorf("acceptance standing of %s#%d could not be read", repo, number)
		}
		return standing == "holds", nil
	}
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
	response, err := g.readAcceptanceCarries(ctx, issueKey, repo, base, pairs)
	if err != nil {
		return false, err
	}
	for i, answer := range response.Answers {
		switch acceptanceCarryStanding(pairs[i], answer) {
		case "unread":
			return false, fmt.Errorf("read acceptance carry of %s: the worker left a pair unread", issueKey)
		case "stale":
			return false, nil
		}
	}
	return true, nil
}

func acceptanceCarryStanding(pair conflicts.ForwardMergePair, answer conflicts.ForwardMergeAnswer) string {
	if answer.Pair != pair || answer.Error != "" || answer.ConflictMerges == nil {
		return "unread"
	}
	if answer.BaseMergesOnly || answer.ForwardMergeOnly {
		return "holds"
	}
	return "stale"
}

func (g *GateReader) readAcceptanceCarries(ctx context.Context, issueKey, repo, base string, pairs []conflicts.ForwardMergePair) (conflicts.ForwardMergeResponse, error) {
	if g.worker == nil || !commitid.Valid(base) {
		return conflicts.ForwardMergeResponse{}, fmt.Errorf("read acceptance carry of %s: worker or base head is not known", issueKey)
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return conflicts.ForwardMergeResponse{}, fmt.Errorf("read acceptance carry of %s: repository is not known", issueKey)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return conflicts.ForwardMergeResponse{}, err
	}
	return g.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: base, Pairs: pairs})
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
