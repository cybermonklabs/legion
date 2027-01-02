package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type ReplayedComment struct {
	model.Comment
	JoinedThread string `json:"joined_thread,omitempty"`
	Under        string `json:"under,omitempty"`
}

type IssueComment struct {
	Author model.Actor                     `json:"-" dispatch:"private"`
	Words  func(before model.Issue) string `json:"-" dispatch:"private"`
}
