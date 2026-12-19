package api

// capability_judges_records.go holds the judges of the record routes a capability check judges:
// a check's result and its retraction, a deploy, a project, an architecture sync, a handoff and a
// lens. Each runs its route's handler rules in the handler's order on the check's read-only
// transaction, with the predicates the handler calls.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	_ = declareCapabilityJudge("PUT /api/v2/results/{id}/state", (*server).judgeResultRetraction)
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/results", (*server).judgeResultRecord)
	_ = declareCapabilityJudge("POST /api/v2/deploys", (*server).judgeDeploy)
	_ = declareCapabilityJudge("POST /api/v2/projects", (*server).judgeProjectCreate)
	_ = declareCapabilityJudge("POST /api/v2/projects/{key}/architecture-syncs", (*server).judgeArchitectureSync)
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/handoffs", (*server).judgeIssueHandoff)
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/lenses", (*server).judgeLensInvocation)

	_ = declareStepBodyTargets("POST /api/v2/issues/{key}/lenses", (*server).lensBodyTargetsHeld)
)

// sentMember is whether the step's body names member, which a check leaves out where the client
// sends no prose: a rule over a member left out is judged as passing it, or named at-call where
// it reads the member.
func sentMember(step ruleStep, member string) bool {
	_, sent := step.decoded.members[member]
	return sent
}

// judgeResultRetraction judges a step of PUT /api/v2/results/{id}/state as putResultStateV2 and
// retractCheckResultAs answer it: its writer, a reason of spaces, then on the result the project
// check of its check's issue, who may retract it, and a retraction that stands. Where one stands
// and the check leaves the reason out, the setter's own repeat is decided by the reason the call
// names, so it is at-call naming the refusal that follows; anyone else's is refused whatever reason
// it names.
func (s *server) judgeResultRetraction(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	body := step.decoded.body.(retractResultStateInput)
	writer, err := issueWriterOf(caller, body.Actor)
	if err != nil {
		return nil, err
	}
	reasonSent := sentMember(step, "reason")
	body.Reason = strings.TrimSpace(pmdoc.LineFeeds(body.Reason))
	if reasonSent {
		if err := retractionReasonRefusal(body.Reason); err != nil {
			return nil, err
		}
	}
	id := step.path.PathValue("id")
	result, err := readRetractedResult(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := refuseRetractionOfUncoveredCheck(ctx, q, caller.project, result.CheckIssueKey); err != nil {
		return nil, err
	}
	if err := s.refuseRetractionBy(ctx, q, writer.actor, caller.credential.Holds(model.ScopePerson), result); err != nil {
		return nil, err
	}
	setter := false
	_, err = resultRetractionRefusal(ctx, q, id, func(standing model.CheckResultRetracted) bool {
		if !reasonSent {
			setter = actorIdentity(standing.Actor) == actorIdentity(writer.actor)
			return false
		}
		return retractionChangesNothing(body, writer.actor, standing)
	})
	if err != nil && setter {
		return ruleAtCallOf(apicode.ResultRetracted,
			"the caller retracted this result, and only the reason the call names says whether it repeats that retraction", resultRetractionRefusal), nil
	}
	return nil, err
}

// judgeResultRecord judges a step of POST /api/v2/issues/{key}/results as readResultRequest
// answers it: its writer, the body's own fields, the check it names among the Verification
// documents of the issue and the issues above it that the caller sees (resolveCheckRows), and the
// project check of the check's issue. Whether CI proves the check is decided by the check block's
// live attributes, which the call reads through the document service before its transaction
// opens, so the step is at-call there, and every rule after it with it.
func (s *server) judgeResultRecord(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(checkResultInput)
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
		return nil, err
	}
	if err := input.refusal(); err != nil {
		return nil, err
	}
	check, err := s.resolveCheckRows(ctx, q, step.path.PathValue("key"), caller.project, input.Check)
	if err != nil {
		return nil, err
	}
	if err := refuseUncoveredCheck(ctx, q, caller.project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	return ruleAtCallOf(apicode.CheckProvedByCI,
		"whether CI proves the check is the check block's live attribute, which only the call reads through the document service", refuseCheckProvedByCI), nil
}

// judgeDeploy judges a step of POST /api/v2/deploys: the record asks GitHub whether the repository
// holds the commit before it reads the program's current deploy, so the step is at-call.
func (s *server) judgeDeploy(context.Context, queryer, ruleCaller, ruleStep) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.DeployCommitUnknown,
		"GitHub answers whether the repository holds the commit, which only the call asks", (*server).recordDeploy), nil
}

// judgeProjectCreate judges a step of POST /api/v2/projects as createProjectFrom answers it: its
// writer, the key and the name, the default assignee, then a key a project or a delivery-rank
// setting already holds. A key the check leaves out is at-call at that last rule, which reads it.
func (s *server) judgeProjectCreate(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createProjectInput)
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(input.Key)
	if sentMember(step, "key") {
		if err := projectKeyRefusal(key); err != nil {
			return nil, err
		}
	}
	if sentMember(step, "name") {
		if err := projectNameRefusal(strings.TrimSpace(input.Name)); err != nil {
			return nil, err
		}
	}
	if _, err := projectDefaultAssigneeOf(ctx, q, writer.actor, input.DefaultAssignee); err != nil {
		return nil, err
	}
	if !sentMember(step, "key") {
		return ruleAtCallOf(apicode.ProjectExists, "key names the project, which the check leaves out", heldProjectKeyRefusal), nil
	}
	return nil, heldProjectKeyRefusal(ctx, q, key)
}

// judgeArchitectureSync judges a step of POST /api/v2/projects/{key}/architecture-syncs as
// syncArchitectureV2 answers it: a project with no source, or a named source it does not hold.
// Each import records its own failure on the source's row, which the call answers 200.
func (s *server) judgeArchitectureSync(ctx context.Context, q queryer, _ ruleCaller, step ruleStep) (*ruleAtCall, error) {
	key := step.path.PathValue("key")
	repos := step.decoded.body.(architectureSyncV2Input).Repos
	if len(repos) == 0 {
		return nil, projectSourcesRefusal(ctx, q, key)
	}
	_, err := namedArchitectureSources(ctx, q, key, repos)
	return nil, err
}

// judgeIssueHandoff judges a step of POST /api/v2/issues/{key}/handoffs as createIssueHandoffV2
// and recordHandoffInput answer it: a caller at a browser, the phase, the writer, the step session
// only the issue's daemon names, the body where the check sends it, and a closed issue.
func (s *server) judgeIssueHandoff(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if err := handoffCallerRefusal(caller.human); err != nil {
		return nil, err
	}
	input := step.decoded.body.(createHandoffV2Input)
	if sentMember(step, "phase") && !handoffPhasePattern.MatchString(input.Phase) {
		return nil, handoffPhaseError(input.Phase)
	}
	author, err := sessionActorOf(caller.actor, input.Actor)
	if err != nil {
		return nil, err
	}
	key := step.path.PathValue("key")
	if _, err := handoffStepSession(caller.actor, key, author, input.StepSession); err != nil {
		return nil, err
	}
	if sentMember(step, "body") {
		if _, err := handoffBodyText(input.Body); err != nil {
			return nil, err
		}
	}
	return nil, openOwnerRefusal(ctx, q, issueOwner(key), refusedWhenClosed)
}

// judgeLensInvocation judges a step of POST /api/v2/issues/{key}/lenses as invokeLensFrom answers
// it: its writer, the body's own fields, the visibility the caller may ask for, then what the
// write reads before it writes (readLensInvocation) and the parents and the trigger it reads
// again under the issue's lock (reasoningWriteRefusal). The store's write refuses a lens wider
// than the node it stands on, which only the write decides, so it is at-call where the node is
// reserved for its author and the lens is not. An on or a kind the check leaves out is at-call at
// the rule that reads it.
func (s *server) judgeLensInvocation(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(lensInvocationInput)
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
		return nil, err
	}
	var kind, on *string
	if sentMember(step, "kind") {
		kind = &input.Kind
	}
	if sentMember(step, "on") {
		on = &input.On
	}
	if err := lensInvocationRefusal(kind, on, input.Findings, apiV2); err != nil {
		return nil, err
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.actor); err != nil {
		return nil, err
	}
	key, reader := step.path.PathValue("key"), caller.actor.Recorded()
	if on == nil {
		return ruleAtCallOf(apicode.NodeGone, "on names the node the lens is invoked on, which the check leaves out", findWrittenNode), nil
	}
	if kind == nil {
		if _, _, err := findWrittenNode(ctx, q, reader, key, input.On); err != nil {
			return nil, err
		}
		return ruleAtCallOf(apicode.InvalidPointer, "kind names the lens's kind, which the check leaves out", lensKindNamed), nil
	}
	invocation, err := readLensInvocation(ctx, q, reader, key, input)
	if err != nil {
		return nil, err
	}
	visibility, err := graphstore.VisibilityFor(invocation.visibility, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reasoningWriteRefusal(ctx, q, reasoningWrite{issue: key, nodes: invocation.nodes, farEnds: invocation.farEnds}); err != nil {
		return nil, err
	}
	if invocation.on.Visibility == graphstore.VisibilityAuthor && visibility != graphstore.VisibilityAuthor {
		return ruleAtCallOf(apicode.VisibilityWiderThanParent,
			"the node the lens stands on is reserved for its author, and the store's write refuses a lens wider than it", graphstore.Write), nil
	}
	return nil, nil
}

// lensBodyTargetsHeld is whether caller reads the nodes a lens's body names under the issue, its
// on and its trigger, read as the write reads them (findWrittenNode, findEndUnderIssue): their
// not-found answers a missing node and one the caller may not see alike. Any other refusal of
// those reads is the judge's to answer, and a blank on the body's own check.
func (s *server) lensBodyTargetsHeld(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (bool, error) {
	input := step.decoded.body.(lensInvocationInput)
	key, reader := step.path.PathValue("key"), caller.actor.Recorded()
	if !blankText(input.On) {
		_, _, err := findWrittenNode(ctx, q, reader, key, input.On)
		if held, err := bodyNodeHeld(err); err != nil || !held {
			return false, err
		}
	}
	if input.TriggeredBy != nil {
		_, _, err := findEndUnderIssue(ctx, q, reader, key, *input.TriggeredBy)
		return bodyNodeHeld(err)
	}
	return true, nil
}

// bodyNodeHeld is a body-named node's read answer err as whether the node is one the step reads:
// a 404 is not, any other refusal is, and any other error is the read's failure.
func bodyNodeHeld(err error) (bool, error) {
	var refusal *apiError
	if errors.As(err, &refusal) {
		return refusal.code.Status() != http.StatusNotFound, nil
	}
	return err == nil, err
}
