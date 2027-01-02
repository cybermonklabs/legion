//go:build testhooks

package testserver

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/plans"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SameRoleHolderSetAnswer(left, right legionkit.IssueRoleHolderSetForTest) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b legionkit.IssueRoleHolderSetRecordForTest) bool {
		return a.Role == b.Role && a.Session == b.Session && a.Claim == b.Claim && a.WorksStep == b.WorksStep && a.RecordedAt.Equal(b.RecordedAt)
	})
}

func SameRoleHolderAnswer(left, right plans.IssueRoleHoldersForTest) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b model.IssueRoleHolderRecord) bool {
		return a.Role == b.Role && a.Session == b.Session && a.RecordedAt.Equal(b.RecordedAt)
	})
}
