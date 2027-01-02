package checkkit

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/citargets"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	ciCaseTargetUndecided = "target_undecided"
	ciTargetActorSlug     = "github-actions"
	ciTargetReadDeadline  = 2 * time.Minute
)

// TargetCICheck is the target and optional test case of a check whose valid ci_check names a Bazel
// target (docs.StagingTargetSelector) and that holds no ordinary result, as ValidCICheck holds for a
// check that names a job: the head's own ci run proves such a check (readTargetsAtHeads).
func TargetCICheck(check displaymodel.CheckBlock, hasOrdinaryResult bool) (citargets.Selector, bool) {
	attributes := docs.CheckAttributesOfBlock(check)
	label, test, ok := docs.StagingTargetSelector(attributes.CICheck)
	if !ok || hasOrdinaryResult || docs.CICheckRule(attributes) != "" {
		return citargets.Selector{}, false
	}
	return citargets.Selector{Label: label, Case: test}, true
}

type targetHeadKey struct {
	head     CiHeadKey
	selector citargets.Selector
}

func (s *Server) readTargetsAtHeads(ctx context.Context, proved []provedCI, gate *CiGate, at string) map[targetHeadKey]citargets.Outcome {
	asked := map[CiHeadKey][]citargets.Selector{}
	places := map[CiHeadKey]delivery.NewestHead{}
	var order []CiHeadKey
	for _, p := range proved {
		if p.target == nil || p.unordered {
			continue
		}
		for _, head := range p.heads {
			if gate != nil && gate.skips(at, head) {
				continue
			}
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			if _, held := places[key]; !held {
				places[key] = head
				order = append(order, key)
			}
			if !slices.Contains(asked[key], *p.target) {
				asked[key] = append(asked[key], *p.target)
			}
		}
	}
	outcomes := map[targetHeadKey]citargets.Outcome{}
	if len(order) == 0 {
		return outcomes
	}
	ctx, cancel := context.WithTimeout(ctx, ciTargetReadDeadline)
	defer cancel()
	reader := s.Deps.CITargetReader()
	for _, key := range order {
		head := places[key]
		for selector, outcome := range reader.Read(ctx, head.Repo, head.HeadSHA, asked[key]) {
			outcomes[targetHeadKey{head: key, selector: selector}] = outcome
		}
	}
	return outcomes
}

func targetCIAnswer(check displaymodel.CheckBlock, name string, head delivery.NewestHead, outcome citargets.Outcome) (*model.CheckCI, *displaymodel.CheckResult) {
	detail := outcome.Detail
	switch outcome.State {
	case citargets.Passed, citargets.Failed:
		verdict, conclusion := "pass", "success"
		if outcome.State == citargets.Failed {
			verdict, conclusion = "fail", "failure"
		}
		id := fmt.Sprintf("%s%d-%d", core.CiResultIDPrefix, outcome.Run, outcome.Attempt)
		result := ciDerivedResult(check, head, id, fmt.Sprintf("ci run %d attempt %d", outcome.Run, outcome.Attempt),
			detail, verdict, ciTargetActorSlug, outcome.At)
		return ciVerdict(check, name, head, verdict, conclusion, detail, outcome.URL, result)
	case citargets.NotRun:
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, CiCaseAbsent, detail), nil
	case citargets.Unread:
		return CiUnconcluded(check, name, &head, model.CIStateUnread, ciCaseUnreadable, detail), nil
	}
	return CiUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseTargetUndecided, detail), nil
}

func (s *Server) answerTargetCheck(p *provedCI, at string, gate *CiGate, outcomes map[targetHeadKey]citargets.Outcome) map[CiHeadKey]*model.CheckCI {
	atHead := make(map[CiHeadKey]*model.CheckCI, len(p.heads))
	for _, head := range p.heads {
		if gate != nil && gate.skips(at, head) {
			continue
		}
		key := ciHeadKeyOf(head.Repo, head.HeadSHA)
		outcome, read := outcomes[targetHeadKey{head: key, selector: *p.target}]
		if !read {
			outcome = citargets.Outcome{State: citargets.Unread, Detail: "Dispatch did not read the head's ci run."}
		}
		if outcome.State == citargets.NotRun && HasCIAbsenceAt(p.check, head.Repo, head.HeadSHA) {
			atHead[key] = nil
			continue
		}
		answer, result := targetCIAnswer(*p.check, p.name, head, outcome)
		atHead[key] = answer
		if result != nil {
			p.check.Results = append(p.check.Results, *result)
		}
	}
	return atHead
}

// TargetCheckStates is the CI answer of each check at head, where each check is a TargetCICheck,
// from what the head's own ci run shows of its target (targetCIAnswer). The answer of a check that
// holds a result its CI absence admitted at head, where the run did not run its target, is that
// result's fallback. A run GitHub did not answer gives an unread answer, not the last one told.
// retry is true where an answer waits on a run that has not finished or on GitHub; expires is the
// earliest time GitHub deletes an artifact that decided a pass, a fail or that the run did not run
// a target, zero where none did.
func TargetCheckStates(ctx context.Context, reader *citargets.Reader, head delivery.NewestHead, checks []displaymodel.CheckBlock) (answers map[string]CheckStateCI, retry bool, expires time.Time) {
	selectors := make([]citargets.Selector, 0, len(checks))
	for _, check := range checks {
		if selector, ok := TargetCICheck(check, HasOrdinaryResult(check.Results)); ok && !slices.Contains(selectors, selector) {
			selectors = append(selectors, selector)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, ciTargetReadDeadline)
	defer cancel()
	outcomes := reader.Read(ctx, head.Repo, head.HeadSHA, selectors)
	answers = make(map[string]CheckStateCI, len(checks))
	for index := range checks {
		check := &checks[index]
		selector, ok := TargetCICheck(*check, HasOrdinaryResult(check.Results))
		if !ok {
			continue
		}
		outcome := outcomes[selector]
		retry = retry || outcome.Pending || outcome.State == citargets.Unread
		if !outcome.Expires.IsZero() && (expires.IsZero() || outcome.Expires.Before(expires)) {
			expires = outcome.Expires
		}
		if outcome.State == citargets.NotRun && HasCIAbsenceAt(check, head.Repo, head.HeadSHA) {
			answers[check.BlockID] = CheckStateCI{Fallback: true}
			continue
		}
		ci, result := targetCIAnswer(*check, docs.CheckAttributesOfBlock(*check).CICheck, head, outcome)
		answers[check.BlockID] = CheckStateCI{Ci: ci, Result: result}
	}
	return answers, retry, expires
}
