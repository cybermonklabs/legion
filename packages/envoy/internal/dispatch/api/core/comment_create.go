package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ReplayedComment struct {
	model.Comment
	CheckInReport *model.CommentCheckInReport `json:"check_in_report,omitempty"`
	JoinedThread  string                      `json:"joined_thread,omitempty"`
	Under         string                      `json:"under,omitempty"`
}

type IssueComment struct {
	Author model.Actor                     `json:"-" dispatch:"private"`
	Words  func(before model.Issue) string `json:"-" dispatch:"private"`
}
