//go:build testhooks

package testserver

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func SameRoleHolderSetAnswer(left, right core.IssueRoleHolderSetForTest) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b core.IssueRoleHolderSetRecordForTest) bool {
		return a.Role == b.Role && a.Session == b.Session && a.Claim == b.Claim && a.WorksStep == b.WorksStep && a.RecordedAt.Equal(b.RecordedAt)
	})
}

func SameRoleHolderAnswer(left, right issues.IssueRoleHoldersForTest) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b issues.IssueRoleHolderRecordForTest) bool {
		return a.Role == b.Role && a.Session == b.Session && a.RecordedAt.Equal(b.RecordedAt)
	})
}
