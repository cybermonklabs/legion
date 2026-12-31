//go:build testhooks

package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentListenerCallForTest = (*AgentListener).call

var AgentListenerClaimChangeForTest = (*AgentListener).claimChange

var AgentListenerClaimForTest = (*AgentListener).claim

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerDecisionTimeForTest(v *AgentListener) *time.Duration { return &v.decisionTime }

var AgentListenerHoldChangeForTest = (*AgentListener).holdChange

var AgentListenerPlanChangesForTest = (*AgentListener).planChanges

func AgentListenerRowTimeForTest(v *AgentListener) *time.Duration { return &v.rowTime }

var AgentListenerWorkChangeForTest = (*AgentListener).workChange

type AgentResponseForTest = AgentResponse

var ServerSerializeGoingWritesForTest = (*Server).serializeGoingWrites

const ChangeOnlyReplyForTest = changeOnlyReply

type ChangeWorkFieldsForTest struct {
	A   *AgentListener
	Run agentwire.ClaimedRun
}

var ChangeWorkReadForTest = (*changeWork).read

var ChangeWorkReplyForTest = (*changeWork).reply

var CheckGoingArgumentsForTest = CheckGoingArguments

type DeciderFieldsForTest struct {
	Model   agentloop.Model
	Timeout time.Duration
}

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Reader any
	Sees   []byte
}

var GoingBarCallerForTest = GoingBarCaller

var GoingCLIOnlyForTest = GoingCLIOnly

const GoingCallTimeForTest = GoingCallTime

type GoingDocumentBaseForTest = goingDocumentBase

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantTokenExpiredForTest = goingGrantTokenExpired

const GoingGrantTokenRevokedForTest = goingGrantTokenRevoked

var GoingOneOfArgumentsForTest = goingOneOfArguments

const GoingReplyFrameForTest = goingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

type GoingRosterForTest = goingRoster

var GoingRowCheckRefusalForTest = goingRowCheckRefusal

const GoingRowRefusedWordsForTest = goingRowRefusedWords

func NewChangeWorkForTest(f ChangeWorkFieldsForTest) *changeWork {
	return &changeWork{a: f.A, run: f.Run}
}

const HiddenAncestorForTest = hiddenAncestor

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

var ServerChangePlannerForTest = (*Server).changePlanner

var ServerConfirmGoingApprovalForTest = (*Server).confirmGoingApproval

func NewPlanBackendForTest(f PlanBackendFieldsForTest) *PlanBackend {
	return &PlanBackend{writer: f.Writer, Holders: f.Holders}
}

func NewPlanHolderForTest(f PlanHolderFieldsForTest) *PlanHolder {
	return &PlanHolder{judged: f.Judged, err: f.Err}
}

var PlanBackendClaimPermittedForTest = (*PlanBackend).claimPermitted

type PlanBackendFieldsForTest struct {
	Writer  IssueWriter
	Holders map[string]PlanHolder
}

type PlanHolderFieldsForTest struct {
	Judged Judgement
	Err    error
}

func NewGoingAnswerItemsForTest(f GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}

var PlanBackendAskForTest = (*PlanBackend).ask

var ReadIssuePriorityStandingForTest = readIssuePriorityStanding
