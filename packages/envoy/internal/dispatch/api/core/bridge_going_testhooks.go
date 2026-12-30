//go:build testhooks

package core

import (
	"context"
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

var GoingKeepLinkWordsForTest = goingKeepLinkWords

var GoingOneOfArgumentsForTest = goingOneOfArguments

const GoingReplyFrameForTest = goingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

type GoingRosterForTest = goingRoster

var GoingVisibilityActorForTest = goingVisibilityActor

const HiddenAncestorForTest = hiddenAncestor

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

func NewGoingAnswerItemsForTest(f GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}

var PlanBackendAskForTest = (*PlanBackend).ask

var ReadIssuePriorityStandingForTest = readIssuePriorityStanding
