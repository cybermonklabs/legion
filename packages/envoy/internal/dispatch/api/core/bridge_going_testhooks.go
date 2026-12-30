//go:build testhooks

package core

import (
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

type AgentResponseForTest = AgentResponse

var CheckGoingArgumentsForTest = CheckGoingArguments

type DeciderFieldsForTest struct {
	Model   agentloop.Model
	Timeout time.Duration
}

const GoingCallTimeForTest = GoingCallTime

type GoingDocumentBaseForTest = goingDocumentBase

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

var GoingKeepLinkWordsForTest = goingKeepLinkWords

const GoingReplyFrameForTest = goingReplyFrame

type GoingRosterForTest = goingRoster

var GoingVisibilityActorForTest = goingVisibilityActor

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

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
