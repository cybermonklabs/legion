//go:build testhooks

package graphkit

import (
	"time"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DefinitionAgentAnsweredForTest = DefinitionAgentAnswered

const DefinitionAgentUnansweredForTest = definitionAgentUnanswered

const DefinitionDefinedForTest = DefinitionDefined

var DuplicateNamesAnotherIssueForTest = duplicateNamesAnotherIssue

const DuplicateTitleKeyPatternForTest = duplicateTitleKeyPattern

var LensAddressForTest = LensAddress

const NearCopyNotMadeFailedForTest = NearCopyNotMadeFailed

var NearCopyNotMadeReasonForTest = nearCopyNotMadeReason

var NearCopyScoreTermsForTest = nearCopyScoreTerms

type ReasoningEndForTest = ReasoningEnd

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DefinitionClaimWaitForTest = definitionClaimWait

const SettleSentSideQuestionSQLForTest = settleSentSideQuestionSQL

const SettleUnsentSideQuestionSetForTest = SettleUnsentSideQuestionSet

func SideQuestionClaimAtForTest(v *SideQuestionClaim) *time.Time { return &v.at }

type SideQuestionClaimForTest = SideQuestionClaim

func SideQuestionClaimIdForTest(v *SideQuestionClaim) string { return v.id }

func SideQuestionClaimQuestionForTest(v *SideQuestionClaim) string { return v.question }

func SideQuestionClaimWriterForTest(v *SideQuestionClaim) string { return v.writer }
