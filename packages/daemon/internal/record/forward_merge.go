package record

import (
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
	Clean  bool                         `json:"clean,omitempty"`
}

type ForwardMergeRead struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	BaseBranch string `json:"baseBranch"`
	From       string `json:"from"`
	Head       string `json:"head"`
	Carry      bool   `json:"carry,omitempty"`
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }

// ApprovalReadPrefix begins the ID of a Carry read asked for the review app's approval of an earlier
// head: does the pull request's head add only merges of its base to that commit? The ID holds the mark,
// not a field, so the release before still decodes a queued read: its outbox decoder refuses unknown
// fields, and it reads the ID as an opaque string.
const ApprovalReadPrefix = "approval-"

// ForApproval says that r was asked for the review app's approval of r.From (ApprovalReadPrefix). The
// review round waits for its answer, and an answer that decides nothing ends the wait.
func (r ForwardMergeRead) ForApproval() bool {
	return r.Carry && strings.HasPrefix(r.ID, ApprovalReadPrefix)
}
