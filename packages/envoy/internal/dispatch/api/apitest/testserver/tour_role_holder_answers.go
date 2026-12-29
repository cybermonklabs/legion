//go:build testhooks

package testserver

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func SameRoleHolderSetAnswer(left, right api.IssueRoleHolderSetForTest) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b api.IssueRoleHolderSetRecordForTest) bool {
		return a.Role == b.Role && a.Session == b.Session && a.Claim == b.Claim && a.WorksStep == b.WorksStep && a.RecordedAt.Equal(b.RecordedAt)
	})
}

func SameRoleHolderAnswer(left, right api.IssueRoleHoldersForTest) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b api.IssueRoleHolderRecordForTest) bool {
		return a.Role == b.Role && a.Session == b.Session && a.RecordedAt.Equal(b.RecordedAt)
	})
}
