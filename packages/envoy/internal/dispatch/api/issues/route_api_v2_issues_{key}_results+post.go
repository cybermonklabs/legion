package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/results", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Record one result of one check, a bearer naming its session in actor. " +
			"{key} is the issue the result is recorded on; check names a check block of its Verification document or " +
			"of one of its ancestors', by block id or, where a block id is not unique in that set, by its canonical " +
			"reference (409 CHECK_AMBIGUOUS); any other is 400 UNKNOWN_CHECK. " +
			"For a check with a named CI job, Dispatch takes an agent's result at the tested repository and commit, " +
			"a current or former pull request head of the issue, whatever its CI record of that commit holds. The result " +
			"decides the check at that commit only where the settled record shows that the job had no runs or only skipped " +
			"runs there. Where a counted run of the job ended there, Dispatch keeps the result with that run, and the run " +
			"decides the check. While the job's run is pending, or while the record is missing, unsettled or unreadable, " +
			"the result is kept and decides nothing. " +
			checkkit.WholeCIJobAbsentText +
			"Dispatch returns 409 CHECK_PROVED_BY_CI only where no current or former pull request head of the issue is at " +
			"that commit, or where the commit is a head in two repositories and the check names no ci_repo. " +
			"role is optional and never stored: the stored role is the role the recording session " +
			"holds on {key}, as the Legion daemon last published it (GET /api/v2/issues/{key}/role-holder-session-set), and " +
			"the empty string for a session that holds none and for a person. While the project of {key} records " +
			"proven sessions (PATCH /api/v2/projects/<project>), a credential must prove the session and the daemon " +
			"must have published the holder with its own proof. Otherwise Dispatch records with no role. " +
			"A versioned check reference that does not name the current words is 400 UNKNOWN_CHECK. " +
			"If the pin matches but the block index still holds different words after one retry, the request " +
			"returns 409 BLOCK_INDEX_OWED and records nothing. " +
			"A check named without a version gets the same answer while the index does not hold its words in the newest " +
			"version. Send it again as a new request. While this server cannot read the newest version of a document in scope, " +
			"a check named by its block id alone gets that answer too: name it with its document. " +
			"A role the request names is at most 32 characters of a-z, 0-9 and -, " +
			"verdict pass or fail, commit " + commitid.Words + ", request_id, where named, step/<Legion step record id> " +
			"or delivery/<delivery id> with an id of 1 to 128 characters of A-Z, a-z, 0-9, ., _, : and - " +
			"(400 RESULT_INPUT otherwise), and the counts default " +
			"to 0; a pass counting any failed, skipped or " +
			"excluded case, or a pass with ran false, is 400 RESULT_CONTRADICTS. request_id names the request the attempt " +
			"answered; Dispatch sets attempt_id, <request_id>/<check issue>/<check block id>/<n>, n counting that " +
			"request's results of the check, this one included; ran false records an attempt that did not run, whose " +
			"verdict is fail. The result and result.recorded carry each where it is set. For a fresh result, the commit must be held by the repository the check's issue " +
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
			"(409 ISSUE_CLOSED). A pass of a check of any when states the negative control that would have caught " +
			"its failure: one whose negative_control is absent, empty or whitespace alone is 400 " +
			"NEGATIVE_CONTROL_REQUIRED, naming the field and the check's block id, asked after 400 UNKNOWN_CHECK and " +
			"the closed-issue refusal; a fail may leave it empty. A check reworded by a document " +
			"version at each of the two attempts this write makes " +
			"is 409 CHECK_CONTENDED with Retry-After: 1, and nothing recorded: read the check and retry. Answers 201, " +
			"line the result line Dispatch writes for the result, and appends result.recorded on the " +
			"check's issue; the answer carries role_notice where the request named a role, saying which role " +
			"Dispatch recorded instead, and where a session's result is stored with no role, saying why: the " +
			"caller must prove the session, the daemon must republish the holder with proof, or the daemon " +
			"has not listed the session. " +
			"role_not_taken is the named role where it is not the role stored. " +
			resultLineMarksText + " 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).recordIssueResultV2,
		Resource: "results", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: checkkit.CheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: checkResultRecorded{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals:    checkResultRefusals(core.OwnerBusyRefusal, core.IssueClosedRefusal, apicode.Refusal{Condition: apicode.CheckReworded, Code: apicode.CheckContended}),
		RefusalForm: routing.RefusalProblem,
	}
})
