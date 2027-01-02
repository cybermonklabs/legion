//go:build testhooks

package legionkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func IssueActorRoleRoleForTest(v *IssueActorRole) string { return v.Role }

type IssueRoleHolderSetEntryForTest = IssueRoleHolderSetEntry

type IssueRoleHolderSetForTest = IssueRoleHolderSet

type IssueRoleHolderSetRecordForTest = IssueRoleHolderSetRecord

var ReadIssueActorRoleForTest = ReadIssueActorRole

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AppendTaskNoticeMessagesForTest = AppendTaskNoticeMessages

type IssueWorkflowSnapshotForTest = IssueWorkflowSnapshot

var LegionRoleTokenOfForTest = LegionRoleTokenOf

func NewTaskNoticeMessageForTest(f core.TaskNoticeMessageFieldsForTest) *TaskNoticeMessage {
	return &TaskNoticeMessage{Body: f.Body, DedupeID: f.DedupeID, Session: f.Session, sourceID: f.SourceID, sourceSeq: f.SourceSeq}
}

type TaskNoticeMessageForTest = TaskNoticeMessage
