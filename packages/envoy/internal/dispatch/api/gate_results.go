package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/commitid"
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
	// faults, which only a test sets, holds the error a step of resultsOfChecks' ordinary read
	// fails with, by the step's name: the read itself and the attributed heads answer it in place of
	// their own answer, and the comparison and the resolve answer their own error joined with it
	// (TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone).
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

// ResultsAt reads issueKey's owner acceptance and before_merge checks for pull request number in
// repo at head, a full lowercase commit SHA. The check answer is the results route's
// readIssueChecks at that exact head: a retracted pass, another head's pass or a pass whose
// check's words moved does not stand. Where a check names branches, the gate also uses the
// ordinary read to place checks and fails a branch check if the requested head is not known
// (gateResultsOf).
// A check CI proves is answered at head from the listener's CI record of each of the issue's pull
// requests there, through the reader the check-state settler reads (readCIRecordedHead), by the one
// selection the results routes and the settler apply (readCIRecordsAt), and no check run is listed
// at GitHub for it: a run of another App than the one the CI checks map gives the name proves
// nothing, and a name the map renames is read through its entry. A record that is missing, not
// whole, or lacks a needed suite's facts reads no pass (record_undecided), and the results stay
// read: a record gap is never read_failed at the gate, while a failed read of the bucket and the
// ordinary read's other failed reads (of the pull requests of a commit and of branches) stay
// read_failed. The read at head writes one line with the number of watches of the record's keys
// and gets of a key it sent (ciRecordReadsCounted), where a check CI proves selected a head. The
// ordinary read, which names no commit, reads the record only at the asked pull request's head, in
// the same way and listing no check run, and where it holds that pull request as a subject of a
// check, its answer there decides the check (gateResultsOf); a record gap reads record_undecided
// there too. The gate takes no other head's subject, so no other head's record is read.
// CIHeads is the number of heads the read at head selected for the checks CI proves, each of which
// a listing read lists once. A read that fails after the read at head answers them alone with its
// error, since the read at head had selected them by then.
// Acceptance comes from workflowstore's newest plan and latest matching step runs, the records
// the steps route prints. Every applicable step must have passed with its full EndCommit at head
// or at an earlier head with a clean-base-merge-only suffix proved by the conflict worker at
// base, the judged head of its own base branch in repo. An absent end commit proves no head.
// No plan or no acceptance:owner step requires none; a default plan can require it.
// Failing contains only before_merge block ids. After-merge checks are never required; their
// branches name parts.
// A missing issue, invalid head or failed plan, step, carry or check read returns an error,
// which the bot takes as facts not read.
func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head, repo, base string, number int) (mergebot.IssueResults, error) {
	if !commitid.Valid(head) {
		return mergebot.IssueResults{}, errorf(apicode.InvalidQuery, "the head must be a commit of "+commitid.Words)
	}
	if err := g.s.requireIssueExists(ctx, issueKey); err != nil {
		return mergebot.IssueResults{}, err
	}
	counted, reads := ciRecordReadsCounted(ctx)
	gate := &ciGate{judged: ciHeadKeyOf(repo, head)}
	claims := &gateOpenHeads{repo: repo, number: number}
	body, _, ciHeads, err := g.s.readIssueChecks(counted, issueKey, head, gate, nil, claims)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	if ciHeads > 0 {
		watches, gets := reads()
		g.s.log().Info("dispatch: merge gate: read the listener's CI record at a head", "issue", issueKey, "repo", repo,
			"number", number, "head", head, "ci_heads", ciHeads, "watches", watches, "gets", gets)
	}
	results, err := g.resultsOfChecks(ctx, issueKey, head, repo, base, number, body.Checks, gate.ciOKAbsent, claims)
	if err != nil {
		return mergebot.IssueResults{CIHeads: ciHeads}, err
	}
	results.CIHeads = ciHeads
	return results, nil
}

// resultsOfChecks is ResultsAt's answer from atHead, the checks its read at head answered, without
// CIHeads; ciOKAbsent is that read's ciGate.ciOKAbsent. ResultsAt answers each error of it with
// CIHeads alone, whatever the error return here answered beside it, so no return here has to carry
// the heads or keep a fact out of a failed read.
func (g *GateReader) resultsOfChecks(ctx context.Context, issueKey, head, repo, base string, number int, atHead []displaymodel.CheckBlock, ciOKAbsent map[string]bool, claims *gateOpenHeads) (mergebot.IssueResults, error) {
	var live []displaymodel.CheckBlock
	at := gateHead{commit: head, repo: repo, number: number, ciOKAbsent: ciOKAbsent}
	if slices.ContainsFunc(atHead, namesBranches) {
		read, reader, _, err := g.s.readIssueChecks(ctx, issueKey, "", &ciGate{judged: ciHeadKeyOf(repo, head)}, nil, claims)
		if err == nil {
			err = g.faults["ordinary read"]
		}
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		if planted := g.faults["comparison"]; reader == nil || planted != nil {
			return mergebot.IssueResults{}, errors.Join(fmt.Errorf("read the checks of %s: the ordinary read answered no comparison", issueKey), planted)
		}
		resolved, answered := reader.repositoryOf(ctx, issueKey)
		if planted := g.faults["resolve"]; !answered || planted != nil {
			return mergebot.IssueResults{}, errors.Join(fmt.Errorf("read the repository of %s: the resolve did not answer", issueKey), planted)
		}
		heads, err := reader.attributedHeads(ctx, issueKey)
		if err == nil {
			err = g.faults["attributed heads"]
		}
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		for _, attributed := range heads {
			if attributed.Open && attributed.Number == number && strings.EqualFold(attributed.Repo, repo) &&
				strings.EqualFold(attributed.HeadSHA, head) {
				at.known = true
				at.part = reader.isPartHead(issueKey, attributed)
				break
			}
		}
		live, at.issueRepo = read.Checks, resolved
	}
	required, passed, err := g.acceptanceAt(ctx, issueKey, head, repo, base)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results, unread := gateResultsOf(atHead, live, at)
	for _, u := range unread {
		g.s.log().Info("dispatch: merge gate: a read that failed decides a check, so the issue's results are not read",
			"issue", issueKey, "repo", repo, "number", number, "head", head, "check", u.check, "read", u.read, "cause", u.cause())
	}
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
		if step.Result != workflowstore.ResultPassed || !commitid.Valid(step.EndCommit) {
			return true, false, nil
		}
		if pair := (conflicts.ForwardMergePair{From: step.EndCommit, To: head}); step.EndCommit != head && !slices.Contains(pairs, pair) {
			pairs = append(pairs, pair)
		}
	}
	if len(pairs) == 0 {
		return true, true, nil
	}
	if g.worker == nil || !commitid.Valid(base) {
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

// gateHead is the pull request and head the merge bot asks about. Where a check names branches,
// issueRepo is the repository the issue resolves to; known says whether the requested commit is
// that pull request's stored open head, and part says whether the ordinary read makes that pull
// request a part at that head (comparisonReader.isPartHead, the ordinary read's rule). Both are
// false at a head the read does not know, so a part's pull request fails its branch checks and
// its not-yet-due whole-issue checks closed there like any other. ciOKAbsent is the read at
// head's ciGate.ciOKAbsent: true for a check whose every absent answer stood for a ci-ok run that
// proves no check.
type gateHead struct {
	commit, repo string
	number       int
	issueRepo    *string
	known, part  bool
	ciOKAbsent   map[string]bool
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
// uses that read to place checks. A branch check fails at a head the read does not know
// (at.known false), as where a push landed after the bot's snapshot. At a known head, a branch
// check with subjects is required where the requested pull request is a subject, and stands where
// that subject's pass does; it fails if the subject's repository cannot be identified. One the
// read places at no head, as where its branches match no pull
// request (no_pull_request_on_branches), is not required at a part's head, since a sibling part's
// pull request may open later, and has its answer stand at every other head, the pull request on
// the issue's own branch included. A check
// of the whole issue that is not yet due is not required at a part's head, and at any other head
// no pass of it stands. A due check of the whole issue stands at its subject at head, is read at
// head where it has none, and fails where the gate cannot tell whether a subject at that commit
// and number is the requested pull request. A check whose ordinary answer is not known for
// read_failed fails at every head: the pull request the read missed may be a head of it.
//
// Where the answer that decides a check is a read that failed (read_failed: the ordinary answer,
// the subject at the requested head, or the answer at head where no other decides), the results
// are not read (Read false), and Failing names the check too. The bot leaves such a pull request
// out of its group either way, but the window must not take a failed read for the bot's refusal:
// a lower pull request that conflicts with it is then not judged rather than free (spec R12).
// A check the gate's read of the listener's record could not decide at head (record_undecided,
// passStandsReasonRecordUndecided) is unknown and fails, but no read failed, so the results stay
// read. unread holds each check a read that failed decided, with that read, for the gate's line.
//
// While no check of the issue names branches, NoBranchNoResult names each failing check whose
// answer at head is no result (no, no_result) and that has no CI side there (no `ci`), or whose
// `ci` case is absent for a ci-ok run that proves no check alone (at.ciOKAbsent,
// cichecks.Answer.CIOKProvesNothing): the owner's interim keeps no pull request out for such a
// check while the repository's switch is off, as Ready reads it
// (dispatch://INFRA-7964/ask/391ff4e2-f5a7-436a-9c24-4e4908ffad5d). Failing still names it, as the
// results route still answers it. A record that holds no run of the name that counts (no run,
// another App's runs alone, runs the workflow or event rules drop) keeps the pull request out, as
// the window snapshot's undecided answer did, so a CI job that has not started keeps it out too.
// A fail, a pass and a fail at one commit, a read that failed, a record that cannot decide it
// (record_undecided), an ambiguous answer, a run that has not finished (not_completed) and a head
// the gate read no run at (not_derived_at, no_head) are no part of it either.
func gateResultsOf(atHead, live []displaymodel.CheckBlock, at gateHead) (mergebot.IssueResults, []gateUnread) {
	results := mergebot.IssueResults{Read: true}
	var unread []gateUnread
	interim := !slices.ContainsFunc(atHead, namesBranches)
	byID := make(map[string]displaymodel.CheckBlock, len(live))
	for _, check := range live {
		byID[check.BlockID] = check
	}
	for _, check := range atHead {
		if scope := gateCIRepoScope(check); check.When != docs.CheckWhenBeforeMerge || scope != "" && scope != ciRepoScopeOf(at.repo) {
			continue
		}
		answer, reason := check.PassStands.Answer, check.PassStands.Reason
		decided := gateUnread{check: check.BlockID, read: gateReadAtHead, block: check}
		if current, ok := byID[check.BlockID]; ok {
			subject, atSubject, uncertainSubject := gateSubjectAt(current, at)
			switch {
			case current.PassStands.Answer == model.PassStandsUnknown && current.PassStands.Reason == model.PassStandsReasonReadFailed:
				answer, reason = current.PassStands.Answer, current.PassStands.Reason
				decided = gateUnread{check: check.BlockID, read: gateReadOrdinary, block: current}
			case uncertainSubject:
				answer, reason = model.PassStandsNo, ""
			case len(current.Branches) > 0 && !at.known:
				answer, reason = model.PassStandsNo, ""
			case len(current.Branches) > 0 && atSubject:
				answer, reason = subject.Answer, subject.Reason
				decided = gateUnread{check: check.BlockID, read: gateReadSubject, block: current, subject: &subject}
			case len(current.Branches) > 0 && len(current.PassStands.Subjects) > 0:
				continue
			case len(current.Branches) > 0:
				if at.part {
					continue
				}
				answer, reason = current.PassStands.Answer, current.PassStands.Reason
				decided = gateUnread{check: check.BlockID, read: gateReadOrdinary, block: current}
			case current.PassStands.Reason == model.ReasonNotYetDue:
				if at.part {
					continue
				}
				answer, reason = model.PassStandsNo, current.PassStands.Reason
			case atSubject:
				answer, reason = subject.Answer, subject.Reason
				decided = gateUnread{check: check.BlockID, read: gateReadSubject, block: current, subject: &subject}
			}
		}
		// A subject's read_failed (model.PassSubjectReasonReadFailed) is the same word as a check's.
		if answer == model.PassStandsUnknown && reason == model.PassStandsReasonReadFailed {
			results.Read = false
			unread = append(unread, decided)
		}
		if answer != model.PassStandsYes {
			results.Failing = append(results.Failing, check.BlockID)
			if interim && answer == model.PassStandsNo && reason == model.PassStandsReasonNoResult &&
				(check.CI == nil || check.CI.Case == ciCaseAbsent && at.ciOKAbsent[check.BlockID]) {
				results.NoBranchNoResult = append(results.NoBranchNoResult, check.BlockID)
			}
		}
	}
	return results, unread
}

// The read of an issue's checks that decides a check at the gate (gateUnread.read): the issue's
// ordinary read, the subject of that read at the requested head, or the read at head.
const (
	gateReadOrdinary = "ordinary"
	gateReadSubject  = "subject"
	gateReadAtHead   = "at head"
)

// gateUnread is a check whose decisive read failed at the gate (gateResultsOf): block is the check
// as that read answered it, and subject, where the read is gateReadSubject, the subject at head.
type gateUnread struct {
	check, read string
	block       displaymodel.CheckBlock
	subject     *model.PassStandsSubject
}

// cause names what u's read answered for read_failed: its CI read's case and detail, each subject
// that read failed with its pull request and commit, and each result whose commit could not be
// placed; "no failed read named" where the block carries none of them.
func (u gateUnread) cause() string {
	var causes []string
	subjects := u.block.PassStands.Subjects
	if u.subject != nil {
		subjects = []model.PassStandsSubject{*u.subject}
	}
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

// namesBranches is whether check names branches (INFRA-6538's R3, `branches`).
func namesBranches(check displaymodel.CheckBlock) bool {
	return len(check.Branches) > 0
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

// gateSubjectAt finds check's subject for the requested pull request and commit. A subject's
// basis names its repository only where that is not the issue's own (headBasis), so a basis
// that names none is in at.issueRepo when known. The third answer reports a subject that could
// match the requested pull request but has an unknown repository.
func gateSubjectAt(check displaymodel.CheckBlock, at gateHead) (model.PassStandsSubject, bool, bool) {
	uncertain := false
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != at.number ||
			!strings.EqualFold(subject.Basis.Commit, at.commit) {
			continue
		}
		subjectRepo := subject.Basis.Repo
		if subjectRepo == "" && at.issueRepo != nil {
			subjectRepo = *at.issueRepo
		}
		if subjectRepo == "" {
			uncertain = true
		} else if strings.EqualFold(subjectRepo, at.repo) {
			return subject, true, false
		}
	}
	return model.PassStandsSubject{}, false, uncertain
}
