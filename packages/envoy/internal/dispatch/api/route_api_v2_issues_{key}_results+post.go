package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/results", Auth: authAny, Versions: onlyV2,
		Description: "Record one result of one check, a bearer naming its session in actor. " +
			"{key} is the issue the result is recorded on; check names a check block of its Verification document or " +
			"of one of its ancestors', by block id or, where a block id is not unique in that set, by its canonical " +
			"reference (409 CHECK_AMBIGUOUS); any other is 400 UNKNOWN_CHECK, and a check CI proves 409 " +
			"CHECK_PROVED_BY_CI. role is optional and never stored: the stored role is the role the recording session " +
			"holds on {key}, as the Legion daemon last published it (GET /api/v2/issues/{key}/role-holder-session-set), and " +
			"the empty string for a session that holds none and for a person. While the project of {key} records " +
			"proven sessions (PATCH /api/v2/projects/<project>), a session's role is taken only from a credential " +
			"that proves that session, and a credential that proves no session, such as the shared token, records " +
			"with no role whatever session it names. A role the request names is at most 32 characters of a-z, 0-9 and -, " +
			"verdict pass or fail, commit 40 lowercase " +
			"hex (400 RESULT_INPUT otherwise), and the counts default to 0; a pass counting any failed, skipped or " +
			"excluded case is 400 RESULT_CONTRADICTS. The commit must be held by the repository the check's issue " +
			"resolves to, by the repository of a pull request attributed to the issue (an open or merged head Dispatch " +
			"stores at the commit decides with no read), or by one in which the issue's external links name an open or " +
			"merged GitHub pull request " +
			"(https://github.com/<owner>/<repo>/pull/<n>) and that Dispatch's GitHub App is installed on and can read; " +
			"a record reads at most 10 linked pull requests. A commit no such repository holds is 400 " +
			"RESULT_COMMIT_UNKNOWN, naming the commit, each repository asked and each linked pull request Dispatch " +
			"could not read or set aside. A read of a linked pull request or a linked repository that did not answer " +
			"(a rate limit, a 5xx, a transport failure), where no repository is shown to hold the commit, is 502 " +
			"GITHUB_UNREADABLE naming that repository, and records nothing: record the result again, after the " +
			"Retry-After a rate limit carries. An issue that resolves to no repository takes any commit, and one " +
			"whose repository, or an attributed pull request's repository, Dispatch cannot read takes it unless such a " +
			"linked read did not answer. A result at the commit of a linked or an attributed pull request's repository " +
			"keeps that repository, which GET /api/v2/issues/{key}/checks compares it in. " +
			"A closed issue takes a result only for an after_merge or default_branch check " +
			"(409 ISSUE_CLOSED). A pass of a before_merge check states the negative control that would have caught " +
			"its failure: one whose negative_control is empty or whitespace alone is 400 NEGATIVE_CONTROL_REQUIRED, " +
			"naming the field and the check's block id, asked after the closed-issue refusal; a pass of an " +
			"after_merge or default_branch check and any fail may leave it empty. A check reworded by a document " +
			"version at each of the two attempts this write makes " +
			"is 409 CHECK_CONTENDED with Retry-After: 1, and nothing recorded: read the check and retry. Answers 201, " +
			"line the pull-request body line the result implies, and appends result.recorded on the " +
			"check's issue; the answer carries role_notice where the request named a role, saying which role " +
			"Dispatch recorded instead, and where a session's result is stored with no role, saying why (the " +
			"project's proven-sessions setting where the credential does not prove the session, else that the session " +
			"is not among the role holders the Legion daemon last published) and when a second record helps; " +
			"role_not_taken is the named role where it is not the role stored. " +
			resultLineMarksText + " " +
			routeDescriptionNumbers.Sprintf("Each failed, skipped and excluded count is an integer from 0 to %d, otherwise 400 RESULT_INPUT. ", maxIntegerColumn) +
			"A screenshot names an image artifact of the recording issue or check's issue. " +
			"The closed-issue rule applies to both issues. A stored result with an empty negative_control still reads back unchanged. " +
			"CI-proved checks are refused before GitHub commit lookup and checked again inside the write transaction, including whether a result now exists. " +
			"The stored role is read in that transaction. A child recording a parent's check uses its role on the child, not the parent. " +
			"A valid named role never selects or changes authority, and earlier results retain their stored role. " +
			"Each role-naming write increments envoy_dispatch_result_roles_named_total with held=yes only when named and stored roles match. " +
			"It logs dispatch: a result write named its role, with issue, session and held. " +
			"The transition to refusing named roles requires 72 hours with no such log or counter increase, including logs across counter-resetting restarts. " +
			"\n\nA stored open or merged head identifies the commit repository without a GitHub read. Otherwise Dispatch asks the check issue's own repository, " +
			"then other attributed repositories in name order, then linked repositories. It stops at a proved hold and asks each repository about the commit at most once. " +
			"A linked pull request must be open or merged. Unmerged closed requests, and pull-request reads returning 404 or 410, do not count. " +
			"No App installation or a non-rate-limit 403 excludes that linked repository until access is granted. " +
			"Linked pull requests are checked sequentially, only until one link qualifies per repository, up to " +
			countInWords(linkedPullRequestReads, "linked pull request") + ". " +
			"An owner outside the GitHub login grammar or repository name outside letters, digits, periods, hyphens and underscores spends no lookup and appears in no refusal. " +
			"Names cannot be . or .. alone. A matched link whose repository becomes invalid after normalization, such as acme/.git, spends one slot but sends no GitHub request. " +
			"An App grant cannot repair that name. RESULT_COMMIT_UNKNOWN names repositories proved not to hold the commit and bounds unreadable pull-request links to " +
			countInWords(linkedPullRequestReads, "link") + ", counting the rest. " +
			"It also lists each qualifying link whose repository's commit read was unreadable, rejected repository names and links left unread by the bound. " +
			"Unreadable links are marked owner/repo#n (repository_unreadable), with advice to grant App access or use a readable link. " +
			"A qualifying linked repository can prove the commit even when the first repository is unreadable. " +
			"A failed Dispatch read of check-issue links is 500 INTERNAL and stores nothing, unless an own-repository hold already proved the commit without those links. " +
			"If every required read answers and no repository proves the commit, an own-repository 422 No commit found for SHA can yield RESULT_COMMIT_UNKNOWN. " +
			"A commit-read 404 instead means unreadable, never proof of absence. " +
			"Without an App key or resolved repository, the result is recorded without GitHub verification. " +
			"An own-repository access, rate-limit or transport failure also permits recording if no linked read fails and none proves a hold. " +
			"A failed linked read with no proved hold is 502 GITHUB_UNREADABLE with repository, commit and GitHub error. A rate limit's wait appears in Retry-After. " +
			"A proved hold outside the check issue's repository is stored in commit_repo. Otherwise that member is absent. " +
			"After recording, Dispatch learns pull requests from commit_repo or, without it, the check issue's repository, before publishing result.recorded. " +
			"The event belongs to the check's issue and identifies the recording issue. " +
			"\n\nrole_notice says whether a named role matches and which role was actually recorded, or that none was. role_not_taken holds only a different named role. " +
			"Every notice for a named role warns that a later release refuses named roles. A session recording without a role receives the applicable explanation even without a named role. " +
			"The notice distinguishes a credential that fails the project's proven-session requirement from a session absent from the daemon's published holders. " +
			"Use the session's proved credential when required. If a live claim's publication is pending, record again after one minute. " +
			"Ended claims and sessions not started by the daemon record without a role. " +
			"\n\nline is built on demand, never stored. It starts - Check <id> (<when>): <verdict> at <commit>, recorded by <role>. " +
			"An empty role instead says recorded with no role of the issue. It names neither session nor issue key. " +
			"The public pull-request line permits only whole words made of visible letters, decimal digits and this punctuation: " + resultLinePunctuation + ". " +
			"Other characters, including markup, Unicode punctuation and invisible characters, remove the whole word. The stored observation retains the complete text. " +
			"Words containing ://, a host below or ending in .internal, a Tailscale MagicDNS host, this Dispatch's host or a known-project issue key are removed. " +
			"Dispatch checks both the original and NFKC-normalized word. A public www. link can remain. Even .internal hosts allowed by the public source check are removed here. " +
			"Issue keys match without case at a word's start or after a non-alphanumeric character, ending with their number. " +
			"A decimal version such as kernel-6.8 is not an issue key. UTF-8, SHA-256 and TEST-1 are not keys unless their project exists. " +
			routeDescriptionNumbers.Sprintf("Dispatch examines only enough words for the %d-rune reading budget. ", checkResultReadingRunes) +
			"It cuts retained text and its marks at the last space within that budget, or at the limit if no usable space exists. " +
			"The cut leaves an ellipsis unless one already ends the text. It judges the cut again, keeps existing marks and collapses adjacent marks. " +
			"If only marks or nothing remain, it says The reading holds only words this line leaves out. " +
			"Without an observation it says The role recorded no reading. Rebuilding the line uses the projects Dispatch holds at that read. 404 ISSUE_NOT_FOUND.",
		Handler:  s.recordIssueResultV2,
		Resource: "results", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: checkResultInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: checkResultRecorded{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: checkResultRefusals(issueClosedRefusal, apicode.Refusal{Condition: apicode.CheckReworded, Code: apicode.CheckContended}),
	}
})
