//go:build testhooks

package conversations

import (
	"time"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type EditCommentInputForTest = EditCommentInput

var ErrStaleFixFindingForTest = errStaleFixFinding

const IntentPastBoundFormatForTest = intentPastBoundFormat

var LeftUnsentForTest = SendOutcome.leftUnsent

var LoadCommentDeliveryForTest = loadCommentDelivery

const MaxCommentMentionsForTest = maxCommentMentions

func NewPreparedDeliveryForTest(resolved resolvedDelivery) *PreparedDelivery {
	return &PreparedDelivery{resolvedDelivery: resolved}
}

const PossiblySentSupersededTextForTest = possiblySentSupersededText

func PreparedDeliveryDeadlineForTest(v *PreparedDelivery) *func() time.Time { return &v.deadline }

type PreparedDeliveryForTest = PreparedDelivery

func PreparedDeliveryResolvedForTest(v *PreparedDelivery) *resolvedDelivery {
	return &v.resolvedDelivery
}

var ReadUndeliveredEventForTest = readUndeliveredEvent

var RoleOfAnotherProjectForTest = roleOfAnotherProject

var RunDeliveryResumeOnForTest = runDeliveryResumeOn

func UndeliverableAttemptCauseForTest(v *UndeliverableAttempt) string { return v.cause }

const UndeliverableDocumentGoneForTest = undeliverableDocumentGone

const UndeliverableMentionGoneForTest = undeliverableMentionGone

const UntriedSupersededTextForTest = untriedSupersededText
