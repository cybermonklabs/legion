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

const CopiedProjectsQueryForTest = copiedProjectsQuery

type DeciderFieldsForTest struct {
	Model   agentloop.Model
	Timeout time.Duration
}

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Run    string
	Reader any
	Sees   []byte
}

var GoingBarCallerForTest = GoingBarCaller

var GoingCLIOnlyForTest = GoingCLIOnly

const GoingCallTimeForTest = GoingCallTime

var GoingCopyProtectionAddAgentsForTest = (*GoingCopyProtection).addAgents

var GoingCopyProtectionAddPartiesForTest = (*GoingCopyProtection).addParties

func GoingCopyProtectionOwnersForTest(p GoingCopyProtection) (required bool, parties []string) {
	return p.required, p.parties
}

var GoingCopyProtectionProjectsForTest = (*GoingCopyProtection).existingProjects

func GoingCopyProtectionUnfilledForTest(p GoingCopyProtection) int { return len(p.unfilled) }

type GoingDocumentBaseForTest = goingDocumentBase

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantTokenExpiredForTest = goingGrantTokenExpired

const GoingGrantTokenRevokedForTest = goingGrantTokenRevoked

var GoingOneOfArgumentsForTest = goingOneOfArguments

var GoingKeepLinkWordsForTest = goingKeepLinkWords

const GoingReplyFrameForTest = goingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

type GoingRosterForTest = goingRoster

const HiddenAncestorForTest = hiddenAncestor

var KeepGoingPlanProtectionForTest = keepGoingPlanProtection

const KeepGoingRunProtectionForTest = keepGoingRunProtection

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

func NewGoingAnswerItemsForTest(f GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, run: f.Run, reader: f.Reader, sees: f.Sees}
}

var PlanBackendAskForTest = (*PlanBackend).ask

func PlanBackendProtectionForTest(b *PlanBackend) *GoingCopyProtection { return &b.protection }

var ReadIssuePriorityStandingForTest = readIssuePriorityStanding

var ServerWithGoingSourcesForTest = (*Server).withGoingSources
