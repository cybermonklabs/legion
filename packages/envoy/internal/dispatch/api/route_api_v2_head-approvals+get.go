package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/head-approvals", Auth: authAny, Read: readNoHistory,
		Description: "Every approval Dispatch holds of the pull request repo= (owner/name) and number= name, of both kinds: " +
			"head_approvals, each session's approval of one of its heads (POST /api/v2/head-approvals), oldest first; and reviews, " +
			"each GitHub review the merge window holds, the reviewer's latest opinion, by submission time and review id, with the " +
			"reviewer's account type (reviewer_type, User or Bot), whether GitHub's writers-only read listed the reviewer " +
			"(write_access), and its commit_sha, which is the commit its authenticated review event carried only where " +
			"head_from_event is true: GitHub's listing moves a review's commit to the pull request's current head. {repo, number, " +
			"head_approvals, reviews}. 400 HEAD_APPROVAL_INPUT for a repo that is no owner/name or a number below 1.",
		Handler:  s.listHeadApprovals,
		Resource: "head-approvals", Kind: kindReport,
		Query: headApprovalsQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: headApprovals{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.HeadApprovalInputInvalid, Code: apicode.HeadApprovalInput},
		},
		NoCommand: "dispatch approve-head writes an approval; the shadow job and a tester read both kinds of approval with dispatch api.",
	}
})
