//go:build testhooks

package graph

import (
	"time"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DefinitionClaimWaitForTest = definitionClaimWait

const SettleSentSideQuestionSQLForTest = settleSentSideQuestionSQL

const SettleUnsentSideQuestionSetForTest = settleUnsentSideQuestionSet

func SideQuestionClaimAtForTest(v *SideQuestionClaim) *time.Time { return &v.at }

type SideQuestionClaimForTest = SideQuestionClaim

func SideQuestionClaimIdForTest(v *SideQuestionClaim) string { return v.id }

func SideQuestionClaimQuestionForTest(v *SideQuestionClaim) string { return v.question }

func SideQuestionClaimWriterForTest(v *SideQuestionClaim) string { return v.writer }
