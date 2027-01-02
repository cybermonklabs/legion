//go:build testhooks

package messagekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type IssueCommentFieldsForTest struct {
	Author model.Actor
	Words  func(before model.Issue) string
}

func NewIssueCommentForTest(f IssueCommentFieldsForTest) *IssueComment {
	return &IssueComment{Author: f.Author, Words: f.Words}
}
