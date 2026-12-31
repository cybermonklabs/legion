//go:build testhooks

package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewUndeliveredDocumentForTest(f core.UndeliveredDocumentFieldsForTest) *undeliveredDocument {
	return &undeliveredDocument{Id: f.Id, IssueKey: f.IssueKey, Kind: f.Kind, Primary: f.Primary, Project: f.Project, Slug: f.Slug}
}

func NewUndeliveredEventForTest(f UndeliveredEventFieldsForTest) *UndeliveredEvent {
	return &UndeliveredEvent{ArtifactID: f.ArtifactID, Document: f.Document, EventType: f.EventType, IssueKey: f.IssueKey, PostID: f.PostID, WrittenAt: f.WrittenAt}
}

type UndeliveredEventFieldsForTest struct {
	ArtifactID *string
	Document   undeliveredDocument
	EventType  string
	IssueKey   *string
	PostID     string
	WrittenAt  time.Time
}

type UndeliveredEventForTest = UndeliveredEvent

var UndeliveredEventNameForTest = UndeliveredEvent.Name

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
