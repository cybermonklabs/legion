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

func NewPreparedDeliveryForTest(resolved ResolvedDelivery) *PreparedDelivery {
	return &PreparedDelivery{ResolvedDelivery: resolved}
}

const PossiblySentSupersededTextForTest = possiblySentSupersededText

func PreparedDeliveryDeadlineForTest(v *PreparedDelivery) *func() time.Time { return &v.deadline }

type PreparedDeliveryForTest = PreparedDelivery

func PreparedDeliveryResolvedForTest(v *PreparedDelivery) *ResolvedDelivery {
	return &v.ResolvedDelivery
}

func PreparedDeliveryThroughRoleServiceForTest(v *PreparedDelivery) bool { return v.throughRoleService }

var ReadUndeliveredEventForTest = readUndeliveredEvent

func ResolvedDeliveryProjectForTest(v *ResolvedDelivery) *string { return &v.project }

func ResolvedMentionReachHeldForTest(v *ResolvedMention) bool { return v.reachHeld }

var RoleOfAnotherProjectForTest = roleOfAnotherProject

var RunDeliveryResumeOnForTest = runDeliveryResumeOn

const StoreReadPrefixForTest = storeReadPrefix

func UndeliverableAttemptCauseForTest(v *UndeliverableAttempt) string { return v.cause }

const UndeliverableDocumentGoneForTest = undeliverableDocumentGone

const UndeliverableMentionGoneForTest = undeliverableMentionGone

const UntriedSupersededTextForTest = untriedSupersededText
