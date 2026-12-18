package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/head-approvals", Auth: authAny,
		Description: "Record the calling session's approval of a pull request's head, the approval of a head that no Legion issue " +
			"owns which a session gives: repo is the repository, owner/name, number the pull request's number, and head_sha " +
			"the head approved, 40 lowercase hexadecimal characters. The session is the one the caller's token proves, and only a " +
			"token the secrets broker issued proves one: the shared agent token, a personal token and a service-account token are " +
			"each 403 HEAD_APPROVAL_SESSION_REQUIRED from the request alone, before the store is read, and a sign-in the same once " +
			"it resolves. Only a session a person or a role pod started approves: a job's token, whether a workflow's, a job " +
			"pod's or a Google account's, and a Legion daemon's own token (legion-status) are 403 HEAD_APPROVAL_SESSION_ORIGIN " +
			"before GitHub is read; a person's sign-in or machine login, an entry naming a person (a role pod's) and an account " +
			"entry naming no person and no project approve. The broker's answer names no entry, so any other token of an entry " +
			"naming a person and a project approves as a role pod's does, today four entries with a fixed session that no person " +
			"or role pod starts (two scheduled jobs', two run-hold pods'). Dispatch then reads the pull request from " +
			"GitHub now: a head that is not its current head is 409 HEAD_NOT_CURRENT, and an approval of an earlier head does not " +
			"carry; a pull request whose commits GitHub listed in part (it lists at most 250), whose commit list ends at another " +
			"commit than the head it answered, or whose commits' Omp-Session " +
			"trailers, body and Legion footer name no session, is 409 HEAD_AUTHOR_UNKNOWN, so only a GitHub approval passes its " +
			"head; and a caller one of those names, an author of the pull request, is 403 HEAD_APPROVAL_BY_AUTHOR. A task " +
			"subagent records with its parent's session, so it is refused as its parent is. Answers 201 the new approval, which " +
			"wakes the merge window's evaluator, and 200 the stored one where the session approved that head before. 400 " +
			"HEAD_APPROVAL_INPUT for a repo, number or head_sha the record does not take, 404 NOT_FOUND where GitHub holds no such " +
			"pull request, 503 GITHUB_APP_UNCONFIGURED without the App's key, and 502 GITHUB_UNREADABLE for a read of GitHub that failed.",
		Handler:            s.createHeadApproval,
		RefuseBeforeCaller: s.refuseHeadApprovalCredential,
		Resource:           "head-approvals", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: headApprovalInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: headApproval{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: headApproval{}}},
		},
		Scope: scopeSession,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.HeadApprovalInputInvalid, Code: apicode.HeadApprovalInput},
			{Condition: apicode.HeadApprovalCallerNotASession, Code: apicode.HeadApprovalSessionRequired},
			{Condition: apicode.HeadApprovalWorkflowSession, Code: apicode.HeadApprovalSessionOrigin},
			{Condition: apicode.HeadApprovalPullRequestAbsent, Code: apicode.NotFound},
			{Condition: apicode.HeadApprovalHeadStale, Code: apicode.HeadNotCurrent},
			{Condition: apicode.HeadApprovalAuthorsUnknown, Code: apicode.HeadAuthorUnknown},
			{Condition: apicode.HeadApprovalFromAuthor, Code: apicode.HeadApprovalByAuthor},
			gitHubAppKeyMissingRefusal, gitHubReadFailedRefusal,
		},
		CLI: []cliBinding{{
			Path: "approve-head",
			Bind: []cliBind{
				{cliInput: cliInput{partBody, "repo"}, Flag: "--repo"},
				{cliInput: cliInput{partBody, "number"}, Flag: "--pr"},
				{cliInput: cliInput{partBody, "head_sha"}, Flag: "--head"},
			},
			Examples: []string{
				"approve-head --repo acme/widgets --pr 7 --head 1111111111111111111111111111111111111111",
				"approve-head --repo acme/gadgets --pr 12 --head 2222222222222222222222222222222222222222",
			},
		}},
	}
})
