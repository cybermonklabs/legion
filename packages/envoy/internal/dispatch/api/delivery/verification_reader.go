package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// VerificationReader reads the records verification.Decide decides from. It reads the checks with
// the merge gate's own rules at the head, with no carry of a manual check's pass, reads the task
// workflow as the merge gate reads it, reads a carry across merges of the base from the conflict
// worker that the merge gate and the window ask (conflicts.Client.ForwardMerges), and writes
// nothing.
type VerificationReader struct {
	gate *GateReader
}

// NewVerificationReader reads through deps and its conflict worker (core.Deps.ConflictWorker).
func NewVerificationReader(deps core.Deps) *VerificationReader {
	return &VerificationReader{gate: NewGateReader(deps, deps.ConflictWorker)}
}

// DesignGateOpen applies the merge bot's design gate rule (mergebot.DesignGateOpen) to the stored
// publication.
func (v *VerificationReader) DesignGateOpen(ctx context.Context, issueKey string) (bool, error) {
	open, published, openPresent, err := mergebotstore.New(v.gate.S.Deps.Store.Pool).DesignGate(ctx, issueKey)
	if err != nil {
		return false, err
	}
	return mergebot.DesignGateOpen(open, published, openPresent), nil
}

// Checks answers the issue's before-merge checks that apply to pr, each passing where the merge
// gate's rules read a standing pass at pr.Head. The stored head row, open or merged, places pr,
// with no merge bot claim filter: the issue that the row or a link names owns pr here. CI is read
// at pr.Head alone, so no order of the issue's merges holds it. A failed read of a check's
// evidence, which leaves the gate's results unread, answers an error.
func (v *VerificationReader) Checks(ctx context.Context, issueKey string, pr verification.PR) ([]verification.Check, error) {
	body, gate, err := v.gate.verificationChecksAt(ctx, issueKey, pr.Head, pr.Repo, pr.Number)
	if err != nil {
		return nil, err
	}
	row, err := v.gate.storedGateHead(ctx, issueKey, pr.Repo, pr.Number, nil)
	if err != nil {
		return nil, err
	}
	head := headChecksAt(row, pr.Head, true, body.Checks)
	results, unread := gateResultsOf(body.Checks, head.applicable, head.known, gate.CiOKAbsent, pr.Repo)
	if len(unread) > 0 {
		return nil, fmt.Errorf("read check %s of %s at %s: %s", unread[0].Check, issueKey, pr.Head, unread[0].Cause())
	}
	checks := []verification.Check{}
	for _, block := range body.Checks {
		if block.When != docs.CheckWhenBeforeMerge || !slices.Contains(head.applicable, block.BlockID) {
			continue
		}
		check := verification.Check{ID: block.BlockID, Pass: !slices.Contains(results.Failing, block.BlockID),
			State: string(block.PassStands.Answer), Reason: string(block.PassStands.Reason)}
		if !head.known {
			check.Reason = "the stored head is " + orNoHead(head.row.HeadSHA)
		}
		if check.Pass {
			check.Results = standingResults(block)
		}
		checks = append(checks, check)
	}
	return checks, nil
}

func orNoHead(sha string) string {
	if sha == "" {
		return "not known"
	}
	return sha
}

func standingResults(block displaymodel.CheckBlock) []verification.CheckResult {
	var standing []verification.CheckResult
	for _, id := range block.PassStands.Results {
		index := slices.IndexFunc(block.Results, func(result displaymodel.CheckResult) bool { return result.ID == id })
		if index < 0 {
			continue
		}
		result := block.Results[index]
		item := verification.CheckResult{ID: result.ID, Commit: result.CommitSHA, Detail: string(result.Verdict)}
		switch {
		case strings.HasPrefix(result.ID, core.CiResultIDPrefix):
			item.Source = ciResultSource(block, result)
			if block.CI != nil && block.CI.Result == result.ID && block.CI.URL != "" {
				item.Detail += " " + block.CI.URL
			}
		case result.Session != "":
			item.Source = "session " + result.Session + " (" + result.Role + ")"
		default:
			item.Source = result.Actor.Kind + " " + result.Actor.ID
		}
		if result.CarriedFrom != nil {
			item.CarriedFrom = *result.CarriedFrom
		}
		standing = append(standing, item)
	}
	return standing
}

func ciResultSource(block displaymodel.CheckBlock, result displaymodel.CheckResult) string {
	source := "ci job " + block.CICheck + ": run " + result.Run + " (" + result.ID + ")"
	if result.CommitRepo != nil {
		source += " in " + *result.CommitRepo
	}
	if !strings.Contains(result.ID, "+") && result.Actor.ID != "" {
		source += ", App " + result.Actor.ID
	}
	return source
}

// LegionPR reports whether pr is a Legion pull request, given steps, the issue's step records
// (workflowstore.LegionPRAmong).
func (v *VerificationReader) LegionPR(ctx context.Context, issueKey string, pr verification.PR, steps []workflowstore.StepRead) (bool, error) {
	return workflowstore.LegionPRAmong(ctx, v.gate.S.Deps.Store.Pool, steps, issueKey, pr.Repo, pr.Number, pr.HeadRef)
}

// Steps answers the issue's step records.
func (v *VerificationReader) Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error) {
	return workflowstore.IssueSteps(ctx, v.gate.S.Deps.Store.Pool, issueKey)
}

// Attestations answers the issue's attestation records.
func (v *VerificationReader) Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error) {
	return workflowstore.IssueAttestations(ctx, v.gate.S.Deps.Store.Pool, issueKey)
}

// TaskWorkflow answers the issue's task workflow from the snapshot the merge gate reads
// (readIssueWorkflow).
func (v *VerificationReader) TaskWorkflow(ctx context.Context, issueKey string) (*workflowstore.TaskWorkflow, error) {
	snapshot, err := (&Server{Server: v.gate.S}).ReadIssueWorkflow(ctx, issueKey)
	return snapshot.TaskWorkflow, err
}

// CarryBase answers the base that a carry to pr's head is read against, from the one base lookup
// of such a carry (workflowstore.ReadCarryBase).
func (v *VerificationReader) CarryBase(ctx context.Context, pr verification.PR) (verification.Base, error) {
	base, err := workflowstore.ReadCarryBase(ctx, v.gate.S.Deps.Store.Pool, pr.Repo, pr.Number)
	return verification.Base{Ref: base.Ref, SHA: base.SHA, Unread: base.Unread}, err
}

// Carries asks the conflict worker, in one ForwardMerges call against base with a contents token of
// repo, whether only merges of base lead along each range of pairs, as the merge gate's acceptance
// carry asks it (acceptanceCarries), and reads each answer with its guards (verification.AnswerOf).
// With no worker, no token or a failed call, each pair is unread, with no error.
func (v *VerificationReader) Carries(ctx context.Context, repo, base string, pairs []conflicts.ForwardMergePair) (map[conflicts.ForwardMergePair]verification.CarryAnswer, error) {
	answers := make(map[conflicts.ForwardMergePair]verification.CarryAnswer, len(pairs))
	unread := func(reason string) (map[conflicts.ForwardMergePair]verification.CarryAnswer, error) {
		for _, pair := range pairs {
			answers[pair] = verification.CarryAnswer{Unread: reason}
		}
		return answers, nil
	}
	if len(pairs) == 0 {
		return answers, nil
	}
	if v.gate.worker == nil {
		return unread("Dispatch has no conflict worker")
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return unread(fmt.Sprintf("%q is not a repository", repo))
	}
	token, err := v.gate.contentsToken(ctx, owner, name, repo)
	if err != nil {
		v.gate.S.Log().Info("dispatch: verification: the carry read has no contents token", "repo", repo, "error", docs.LoggedFault(err))
		return unread("Dispatch holds no contents token of " + repo)
	}
	response, err := v.gate.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: base, Pairs: pairs})
	if err != nil {
		v.gate.S.Log().Info("dispatch: verification: the conflict worker did not answer a carry", "repo", repo, "base", base, "error", docs.LoggedFault(err))
		return unread("the conflict worker did not answer")
	}
	for i, pair := range pairs {
		if i < len(response.Answers) {
			answers[pair] = verification.AnswerOf(pair, response.Answers[i])
		}
	}
	return answers, nil
}

// JoinedContains is the merge gate's joined ancestry read (joinedHeadContains).
func (v *VerificationReader) JoinedContains(ctx context.Context, repo, base, joinedHead, commit string) (bool, error) {
	return v.gate.joinedHeadContains(ctx, repo, base, joinedHead, commit)
}

// JoinedTree is the merge gate's read of the protected merge candidate's tree (joinedMergeTree).
func (v *VerificationReader) JoinedTree(ctx context.Context, pr verification.PR, base, joinedHead string, scopes []workflowstore.JoinedContentScope) (string, error) {
	return v.gate.joinedMergeTree(ctx, pr.Repo, pr.Number, base, pr.Head, joinedHead, scopes)
}
