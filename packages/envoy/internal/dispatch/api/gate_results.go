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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
// retracted pass, another head's pass or a pass whose check's words moved does not stand. Where a
// check of the issue names branches, the read at one commit ignores them and "not yet due", so the
// gate also reads the ordinary read and requires at head only the checks that read places there
// (gateResultsOf).
// Acceptance comes from workflowstore's newest plan and latest matching step runs, the records
// the steps route prints. Every applicable step must have passed with its full EndCommit at head
// or at an earlier head with a clean-base-merge-only suffix proved by the conflict worker at
// base, the judged head of its own base branch in repo. An absent end commit proves no head.
// No plan or no acceptance:owner step requires none; a default plan can require it.
// Failing contains only before_merge block ids. After-merge checks are not read.
// A missing issue, invalid head or failed plan, step, carry or check read returns an error,
// which the bot takes as facts not read.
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
	var live []displaymodel.CheckBlock
	at := gateHead{commit: head, repo: repo}
	if slices.ContainsFunc(body.Checks, func(check displaymodel.CheckBlock) bool { return len(check.Branches) > 0 }) {
		read, reader, err := g.s.readIssueChecks(ctx, issueKey, "", nil)
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		if reader == nil {
			return mergebot.IssueResults{}, fmt.Errorf("read the checks of %s: the ordinary read answered no comparison", issueKey)
		}
		resolved, answered := reader.repositoryOf(ctx, issueKey)
		if !answered {
			return mergebot.IssueResults{}, fmt.Errorf("read the repository of %s: the resolve did not answer", issueKey)
		}
		heads, err := reader.attributedHeads(ctx, issueKey)
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		for _, attributed := range heads {
			if strings.EqualFold(attributed.Repo, repo) && strings.EqualFold(attributed.HeadSHA, head) {
				at.known = true
				at.part = at.part || reader.isPartHead(issueKey, attributed)
			}
		}
		live, at.issueRepo = read.Checks, resolved
	}
	required, passed, err := g.acceptanceAt(ctx, issueKey, head, repo, base)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results := gateResultsOf(body.Checks, live, at)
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

// gateHead is the head the merge bot asks about: commit, the head of a pull request of repo, and,
// where a check of the issue names branches, what the ordinary read knows of it. issueRepo is the
// repository the issue resolves to; known is whether commit is the current head of a pull request
// of the issue in repo, which a push that landed after the bot's snapshot makes false; part is
// whether that pull request is a part (comparisonReader.isPartHead, the read's own rule).
type gateHead struct {
	commit, repo string
	issueRepo    *string
	known, part  bool
}

// gateResultsOf is the merge bot's results of checks, an issue's checks as readIssueChecks
// answered them at.commit: the block id of each before_merge check whose pass does not stand
// there. A check whose ci_repo, read as the ordinary read reads it (ciRepoScope, which takes
// ` acme/widgets ` and `acme/widgets.git` as acme/widgets), names a repository other than at.repo
// is no check of that pull request, as that read compares it only with heads in its ci_repo. A
// blank ci_repo, and one the rule of ci_repo refuses, scope the check to no repository
// (gateCIRepoScope), so it is required at every pull request.
//
// live is the ordinary read of the same checks, nil where none names branches. With live, the gate
// decides each check as that read places it, since R3 is the ordinary read's: a check that names
// branches is required at a head only where that head in its repository is one of its subjects,
// and stands where that subject's pass does; at a head the read does not know (at.known false), as
// where a push landed after the bot's snapshot, it is required and fails. One the read places at
// no head, as where its branches match no pull request (no_pull_request_on_branches), is not
// required at a part's head, since a sibling part's pull request may open later, and has its
// answer stand at every other head, the pull request on the issue's own branch included. A check
// of the whole issue that is not yet due is not required at a part's head, and at any other head
// no pass of it stands. A due check of the whole issue stands at its subject at head, and is read
// at head where it has none. A check whose ordinary answer is not known for read_failed fails at
// every head: the pull request the read missed may be a head of it.
func gateResultsOf(atHead, live []displaymodel.CheckBlock, at gateHead) mergebot.IssueResults {
	results := mergebot.IssueResults{Read: true}
	byID := make(map[string]displaymodel.CheckBlock, len(live))
	for _, check := range live {
		byID[check.BlockID] = check
	}
	for _, check := range atHead {
		if scope := gateCIRepoScope(check); check.When != docs.CheckWhenBeforeMerge || scope != "" && scope != ciRepoScopeOf(at.repo) {
			continue
		}
		stands := check.PassStands.Answer == model.PassStandsYes
		if current, ok := byID[check.BlockID]; ok {
			subject, atSubject := gateSubjectAt(current, at)
			switch {
			case current.PassStands.Answer == model.PassStandsUnknown && current.PassStands.Reason == model.PassStandsReasonReadFailed:
				stands = false
			case len(current.Branches) > 0 && atSubject:
				stands = subject.Answer == model.PassStandsYes
			case len(current.Branches) > 0 && len(current.PassStands.Subjects) > 0 && at.known:
				continue
			case len(current.Branches) > 0 && len(current.PassStands.Subjects) > 0:
				stands = false
			case len(current.Branches) > 0:
				if at.part {
					continue
				}
				stands = current.PassStands.Answer == model.PassStandsYes
			case current.PassStands.Reason == model.ReasonNotYetDue:
				if at.part {
					continue
				}
				stands = false
			case atSubject:
				stands = subject.Answer == model.PassStandsYes
			}
		}
		if !stands {
			results.Failing = append(results.Failing, check.BlockID)
		}
	}
	return results
}

// gateCIRepoScope is the repository check's ci_repo scopes it to at the gate, ciRepoScope's form,
// and "" for none. A ci_repo the rule of ci_repo refuses (docs' ciRepoRule, refs.SplitGitHubRepo)
// scopes to none: only a browser write can leave one, until settlement removes it, and a check the
// gate cannot place must block every pull request rather than none.
func gateCIRepoScope(check displaymodel.CheckBlock) string {
	trimmed := strings.TrimSpace(check.CIRepo)
	if _, _, err := refs.SplitGitHubRepo(trimmed); err != nil {
		return ""
	}
	return ciRepoScopeOf(trimmed)
}

// gateSubjectAt is check's subject at at.commit in at.repo, and false where it has none. A
// subject's basis names its repository only where that is not the issue's own (headBasis), so a
// basis that names none is in at.issueRepo; where the issue resolves to no repository, such a
// basis names none at all, and its commit alone binds it.
func gateSubjectAt(check displaymodel.CheckBlock, at gateHead) (model.PassStandsSubject, bool) {
	for _, subject := range check.PassStands.Subjects {
		if !strings.EqualFold(subject.Basis.Commit, at.commit) {
			continue
		}
		subjectRepo := subject.Basis.Repo
		if subjectRepo == "" && at.issueRepo != nil {
			subjectRepo = *at.issueRepo
		}
		if subjectRepo == "" || strings.EqualFold(subjectRepo, at.repo) {
			return subject, true
		}
	}
	return model.PassStandsSubject{}, false
}
