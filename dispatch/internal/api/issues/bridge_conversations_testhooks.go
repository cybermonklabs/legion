//go:build testhooks

package issues

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var IssueSubjectsForTest = issueSubjects

var SessionsWithLiveReplayForTest = (*Server).sessionsWithLiveReplay
