package api

import (
	"context"
	apiMoveContext "context"
	"errors"
	"fmt"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var (
	_ = core.DeclareCapabilityJudge("PATCH /api/v2/issues/{key}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeIssuePatch(arg0, arg1, arg2, arg3)
	})

	_ = core.DeclareCapabilityJudge("PUT /api/v2/issues/{key}/claim", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeIssueClaim(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/issues/{key}/claim", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeIssueRelease(arg0, arg1, arg2, arg3)
	})
)

func (s *server) judgeIssuePatch(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	body := step.Decoded.Body.(apiissues.PatchIssueV2Input)
	key := step.Path.PathValue("key")
	if body.ExternalLinks != nil && len(*body.ExternalLinks) > 0 {
		if tooLarge, err := s.linksPastTheBound(ctx, q, key, step); err != nil || tooLarge != nil {
			return tooLarge, err
		}
	}
	if body.IsStatusChange() {
		input, err := body.StatusChangeInput()
		if err != nil {
			return nil, err
		}
		return s.judgeIssueStatusChange(ctx, q, caller, key, input)
	}
	gates, err := body.CheckedDesignGates(nil)
	if err != nil {
		return nil, err
	}
	open, err := body.CheckedGatesOpen()
	if err != nil {
		return nil, err
	}
	writer, err := core.IssueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	return s.JudgeIssueWrite(ctx, q, caller, core.IssueWriteCall{Writer: writer, Key: key, Fields: body.UpdateIssueInput, Gates: gates, GatesOpen: open}, false)
}

// sentBesideLinks is the room the check keeps for what an edit's call sends and its request leaves
// out: the command's session, and a text the caller has yet to write.
const sentBesideLinks = 64 << 10

const heldLinksBytes = `
	select coalesce(sum(octet_length(to_jsonb(url)::text) + octet_length(to_jsonb(kind)::text) + octet_length('{"url":,"kind":},')), 0)
	from issue_external_links where issue_key = $1`

// The command sends the links it adds beside those the issue holds (sendLinks).
func (s *server) linksPastTheBound(ctx context.Context, q core.Queryer, key string, step core.RuleStep) (*core.RuleAtCall, error) {
	var held int64
	if err := q.QueryRow(ctx, heldLinksBytes, key).Scan(&held); err != nil {
		return nil, fmt.Errorf("add up the links of issue %s: %w", key, err)
	}
	limit, tooLarge := s.bodyBoundOf(step.Route)
	if int64(len(step.Body))+held+sentBesideLinks <= limit {
		return nil, nil
	}
	return core.RuleAtCallOf(tooLarge.Code, fmt.Sprintf("the command sends these links beside the ones the issue holds, and the call's body may pass its bound of %d bytes", limit)), nil
}

func statusChangeSettlesAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.IssueChanged, "a status change to done saves the pending document edits of each issue it closes before its first step "+
		"checks expected_sequence, and a saved edit of the named issue moves its sequence")
}

func (s *server) judgeIssueStatusChange(ctx context.Context, q core.Queryer, caller core.RuleCaller, key string, input core.StatusChangeInput) (*core.RuleAtCall, error) {
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	change, err := core.ParseStatusChange(input)
	if err != nil {
		return nil, err
	}
	read, err := core.ReadStatusChange(ctx, q, key, change)
	if err != nil {
		return nil, err
	}
	plan, _, err := (&apiissues.Server{Server: s.Server}).PlanStatusChangeOn(ctx, q, key, change, writer, apiissues.IssueWriteLocks(read.Steps(change)), nil, &caller.Viewer)
	if err != nil {
		return nil, err
	}
	for closing, edit := range change.ClosingSteps(key, plan.Steps) {
		if checks, err := s.CloseChecksAtCall(ctx, q, closing, edit); err != nil || checks != nil {
			return checks, err
		}
	}
	if plan.Conflict != nil {
		return nil, plan.Conflict
	}
	if change.DryRun {
		return nil, nil
	}
	if change.Status == "done" && change.ExpectedSeq != nil {
		return statusChangeSettlesAtCall(), nil
	}
	run := &apiissues.StatusChangeRun{Server: s.Server, Key: key, Change: change, Writer: writer, CallerName: apiissues.StatusChangeCallerName(writer.Actor)}
	var fence *core.IssueWriteFence
	if change.ExpectedSeq != nil {
		fence = run.Resumed.Fence(*change.ExpectedSeq)
	}
	for index, step := range plan.Steps {
		if found, err := s.JudgeIssueWrite(ctx, q, caller, run.Call(step, fence, nil), index > 0); err != nil || found != nil {
			return found, err
		}
	}
	return nil, nil
}

func (s *server) judgeIssueClaim(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apiissues.ClaimIssueInput)
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Force {
		if err := apiissues.FieldScopeRefusal(caller.Credential, model.ScopePerson); err != nil {
			return nil, err
		}
	}
	before, err := s.LoadIssue(ctx, q, step.Path.PathValue("key"))
	if err != nil {
		return nil, err
	}
	return claimAtCall(apiissues.ClaimTakeRefusal(before, writer.Actor, apiissues.TakeRule(input.Force), core.Judgement{Holder: before.Claim}, time.Now()))
}

func (s *server) judgeIssueRelease(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	writer, err := core.IssueWriterOf(ctx, q, caller, step.Decoded.Body.(core.ActorInput).Actor)
	if err != nil {
		return nil, err
	}
	before, err := s.LoadIssue(ctx, q, step.Path.PathValue("key"))
	if err != nil || before.Claim == nil {
		return nil, err
	}
	rule := apiissues.ReleaseRule(caller.Credential.Holds(model.ScopePerson))
	return claimAtCall(core.ClaimBlockedBy(before.Claim, writer.Actor, rule, core.Judgement{Holder: before.Claim}, time.Now()))
}

func claimAtCall(err error) (*core.RuleAtCall, error) {
	if errors.Is(err, core.ErrHolderUnjudged) {
		return core.RuleAtCallOf(apicode.IssueClaimed,
			"a session holds the claim, and only its liveness, which the Envoy listener answers, decides whether it keeps it"), nil
	}
	return nil, err
}
