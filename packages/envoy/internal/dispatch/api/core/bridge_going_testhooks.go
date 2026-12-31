//go:build testhooks

package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentListenerEndForTest = (*AgentListener).end

var AgentListenerClaimForTest = (*AgentListener).claim

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerDecisionTimeForTest(v *AgentListener) *time.Duration { return &v.DecisionTime }

var AgentListenerRecordReadForTest = (*AgentListener).recordRead

var AgentListenerCallForTest = (*AgentListener).call

var AgentListenerFramesForTest = (*AgentListener).frames

func AgentListenerCallTimeForTest(v *AgentListener) *time.Duration { return &v.callTime }

var AgentListenerHelloForTest = (*AgentListener).hello

func AgentListenerLeaseSlotsForTest(v *AgentListener) *atomic.Int64 { return &v.leaseSlots }

var AgentListenerRenewForTest = (*AgentListener).renew

var AgentListenerStepForTest = (*AgentListener).step

func AgentListenerWgForTest(v *AgentListener) *sync.WaitGroup { return &v.wg }

type AgentResponseForTest = AgentResponse

var ServerSerializeGoingWritesForTest = (*Server).serializeGoingWrites

var CheckGoingArgumentsForTest = CheckGoingArguments

var GoingCLIOnlyForTest = GoingCLIOnly

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

func GoingAnswerTextForTest(field string) bool { return goingAnswerText[field] }

func GoingAnswerReferenceForTest(field string) bool { return goingAnswerReferences[field] }

var GoingIdentityNamesForTest = goingIdentityNames

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Reader any
	Sees   []byte
}

var GoingBarCallerForTest = GoingBarCaller

const GoingCallTimeForTest = GoingCallTime

type GoingDocumentBaseForTest = goingDocumentBase

var GoingEndReasonForTest = GoingEndReason

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantSourceLostForTest = goingGrantSourceLost

var GoingOneOfArgumentsForTest = goingOneOfArguments

const GoingPlanSummaryWordsForTest = GoingPlanSummaryWords

func GoingReadRowsNothingForTest(v *goingReadRows) bool { return v.nothing }

func GoingReadRowsUnheldForTest(v *goingReadRows) bool { return v.unheld }

var GoingReadSourcesForTest = goingReadSources

const GoingRenewWaitForTest = goingRenewWait

const GoingReplyFrameForTest = GoingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

type GoingRosterForTest = goingRoster

var GoingRowCheckRefusalForTest = goingRowCheckRefusal

const GoingRowRefusedWordsForTest = goingRowRefusedWords

const GoingRowUnwrittenWordsForTest = goingRowUnwrittenWords

func GoingRunSightHiddenForTest(v *goingRunSight) bool { return v.Hidden }

func GoingRunSightListedForTest(v *goingRunSight) bool { return v.Listed }

func GoingRunSightMadeFromForTest(v *goingRunSight) goingSources { return v.madeFrom }

type GoingSourceFieldsForTest struct {
	Id   string
	Kind string
}

var GoingSourceListAllForTest = (*goingSourceList).all

type GoingSourceListForTest = goingSourceList

type GoingSourcesForTest = goingSources

var GoingSourcesReadFromForTest = goingSources.readFrom

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

var ServerConfirmGoingApprovalForTest = (*Server).confirmGoingApproval

const GoingWordsHiddenForTest = GoingWordsHidden

func NewGoingSourceForTest(f GoingSourceFieldsForTest) *goingSource {
	return &goingSource{id: f.Id, kind: f.Kind}
}

const QuestionReadToolForTest = questionReadTool

const SourceProjectForTest = sourceProject

var WithoutWordsForTest = WithoutWords

func NewPlanBackendForTest(f PlanBackendFieldsForTest) *PlanBackend {
	return &PlanBackend{Writer: f.Writer, Holders: f.Holders}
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
