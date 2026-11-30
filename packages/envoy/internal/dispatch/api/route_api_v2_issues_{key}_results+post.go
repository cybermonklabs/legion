package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/results", Auth: authAny, Versions: onlyV2,
		Description: "Record one result of one check, a bearer naming its session in actor. " +
			"{key} is the issue the result is recorded on; check names a check block of its Verification document or " +
			"of one of its ancestors', by block id or, where a block id is not unique in that set, by its canonical " +
			"reference (409 CHECK_AMBIGUOUS); any other is 400 UNKNOWN_CHECK, and a check CI proves 409 " +
			"CHECK_PROVED_BY_CI. role is optional and never stored: the stored role is the role the recording session " +
			"holds on {key}, as the Legion daemon last published it (GET /api/v2/issues/{key}/role-holder-set), and " +
			"the empty string for a session that holds none and for a person. While the project of {key} records " +
			"proven sessions (PATCH /api/v2/projects/<project>), a session's role is taken only from a credential " +
			"that proves that session, and a credential that proves no session, such as the shared token, records " +
			"with no role whatever session it names. A role the request names is at most 32 characters of a-z and -, " +
			"verdict pass or fail, commit 40 lowercase " +
			"hex (400 RESULT_INPUT otherwise), and the counts default to 0; a pass counting any failed, skipped or " +
			"excluded case is 400 RESULT_CONTRADICTS. A result is taken at a commit that the repository the check's " +
			"issue resolves to holds, that the repository of an open or merged pull request of that issue holds, " +
			"which for a pull request the issue links may be another repository, or that a repository holds in which " +
			"the issue's external links name an open or merged GitHub pull request " +
			"(https://github.com/<owner>/<repo>/pull/<n>): a commit that is the head of a pull request of the issue " +
			"is taken with no read of GitHub, and any other is asked of the issue's repository, then of the " +
			"repository of each other pull request of the issue in name order, then of each linked repository; a " +
			"record reads at most 10 linked pull requests. A commit that each repository asked answers it does not " +
			"hold is 400 RESULT_COMMIT_UNKNOWN, naming the commit, each repository asked, each linked repository " +
			"whose links Dispatch set aside because GitHub's naming rule refuses its name, and how many linked pull " +
			"requests it left unread past that bound. Any other answer from any of them, a repository Dispatch cannot " +
			"read (one its GitHub App is not installed on, GitHub's 403 that is no rate limit, or a read that does " +
			"not answer: a rate limit, a 5xx, a transport failure), or no repository at all, stores the result. A " +
			"result at the commit of a linked or an attributed pull request's repository keeps that repository, " +
			"which GET /api/v2/issues/{key}/checks compares it in. " +
			"A closed issue takes a result only for an after_merge or default_branch check " +
			"(409 ISSUE_CLOSED). The check is the block as the block index holds it, read again when the write " +
			"takes its locks, so a settlement that rewords it leaves the check the result is judged by. Answers 201, " +
			"line the pull-request body line the result implies, and appends result.recorded on the " +
			"check's issue; the answer carries role_notice where the request named a role, saying which role " +
			"Dispatch recorded instead, and where a session's result is stored with no role, saying why (the " +
			"project's proven-sessions setting where the credential does not prove the session, else that the session " +
			"is not among the role holders the Legion daemon last published) and when a second record helps; " +
			"role_not_taken is the named role where it is not the role stored. 404 ISSUE_NOT_FOUND.",
		Handler:  s.recordIssueResultV2,
		Resource: "results", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: checkResultInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: checkResultRecorded{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: checkResultRefusals(issueClosedRefusal),
	}
})
