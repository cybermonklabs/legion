package issues

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1IssuesKeyResults = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/results",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: fmt.Sprintf("Record one result of one check: {check, role?, verdict, commit, surface?, run?, observed?, negative_control?, failed?, skipped?, excluded?, screenshots?, request_id?, ran?}. {key} is the issue the result is recorded on; check names a check block of its Verification document or of one of its ancestors', by block id or, when a block id is not unique in that set, by its canonical reference (409 CHECK_AMBIGUOUS); any other id is 400 UNKNOWN_CHECK. "+
		"For a check with a named CI job, Dispatch takes an agent's result at the tested repository and commit, a current or former pull request head of the issue, whatever its CI record of that commit holds. The result decides the check at that commit only where the settled record shows that the job had no runs or only skipped runs there. Where a counted run of the job ended there, Dispatch keeps the result with that run, and the run decides the check. While the job's run is pending, or while the record is missing, unsettled or unreadable, the result is kept and decides nothing. "+
		checkkit.WholeCIJobAbsentText+
		"Dispatch returns 409 CHECK_PROVED_BY_CI only where no current or former pull request head of the issue is at that commit, or where the commit is a head in two repositories and the check names no ci_repo. "+
		"role is optional and never stored: the stored role is the role the recording session holds on {key}, as the Legion daemon last published it (GET /api/v2/issues/{key}/role-holder-session-set), and the empty string for a session that holds none and for a person. While the project of {key} records proven sessions (PUT /api/v1/projects/<project>/proven-sessions), the caller's credential must prove the session and the daemon must have published the holder with its own proof. Otherwise Dispatch records with no role. A role the request names is at most 32 characters of a-z, 0-9 and -, verdict is pass or fail, commit is "+commitid.Words+", request_id, where named, is step/<Legion step record id> or delivery/<delivery id>, the id 1 to 128 characters of A-Z, a-z, 0-9, ., _, : and -, and each count is from 0 to 2147483647 (the largest the store holds) and defaults to 0; a field outside these bounds is 400 RESULT_INPUT, and a pass counting any failed, skipped or excluded case, or a pass with ran false, is 400 RESULT_CONTRADICTS. The commit must be held by the repository the check's issue resolves to, or by a repository in which the external links of the check's issue name a GitHub pull request (https://github.com/<owner>/<repo>/pull/<n>) that is open or merged, in a repository Dispatch's GitHub App is installed on and can read; a commit no such repository holds is 400 RESULT_COMMIT_UNKNOWN, naming the commit, each owner/repo asked, each linked pull request Dispatch could not read as owner/repo#n (repository_unreadable), at most %[1]d and a count of the rest, and every linked pull request in whose repository it could not read the commit, named the same way, since each spent one of the record's %[1]d reads, with how to mend those: grant Dispatch's GitHub App that repository, or link a readable pull request. A link names a pull request only where its owner is a login GitHub serves and its name holds only letters, digits, ., - and _ and is not . or ..; any other link spends no read, and no refusal names it. A linked pull request whose repository's name GitHub's naming rule then refuses, such as one of acme/.git, which is empty once .git is trimmed, counts for nothing and spends one of the %[1]d reads, and the refusal names that repository as one whose links Dispatch set aside, which no grant of the App mends. One record reads at most %[1]d linked pull requests, and a refusal says how many it left unread past that bound. A linked repository the App is not installed on or cannot read (GitHub's 403 that is no rate limit) does not count. A read of a linked pull request or of a linked repository that does not answer (a rate limit, a 5xx, a transport failure), where no repository is shown to hold the commit, is 502 GITHUB_UNREADABLE naming that repository and the commit and none of GitHub's words, and stores nothing: record the result again, after the wait a rate limit names, which Retry-After carries too. No repository at all stores the result as before. A repository the check's issue resolves to that Dispatch cannot read stores the result as before only where every linked read answered and no linked repository holds the commit: a linked read that did not answer is the 502 GITHUB_UNREADABLE above, and stores nothing. A screenshot names an image document of the recording issue or of the check's issue. The result is appended as result.recorded on the check's issue. A closed issue, recording or the check's, takes a result only for a check whose when is after_merge or default_branch; every other result there is 409 ISSUE_CLOSED. A pass of a check of any when states the negative control that would have caught its failure: one whose negative_control is absent, empty or whitespace alone is 400 NEGATIVE_CONTROL_REQUIRED, naming the field and the check's block id, asked after 400 UNKNOWN_CHECK and the closed-issue refusal; a fail may leave it empty. A check reworded by a document version at each of the two attempts this write makes is 409 CHECK_CONTENDED with Retry-After: 1, the second the version that moved it needs to land, and nothing recorded: read the check and retry. The answer is {result, line, role_notice?, role_not_taken?}: role_notice where the request named a role, saying which role Dispatch recorded instead, and where a session's result is stored with no role, saying why (the caller must prove the session, the daemon must republish the holder with proof, or the daemon has not listed the session); role_not_taken is the named role where it is not the role stored. Each write that names a role is counted in envoy_dispatch_result_roles_named_total by held (yes where the named role is the role stored, else no) and logged. line is the result line Dispatch writes for the result, recorded with no role of the issue where the stored role is empty: its reading keeps only plain words, every rune a visible letter, a digit or one of %[3]s, and of those leaves out every one that holds a link (://), this Dispatch's own host, or an issue key of a project this Dispatch holds, in any case. "+resultLineMarksText+" The line judges the %[2]d-rune cut again, so it carries no link to Dispatch, no issue key and no markup.",
		linkedPullRequestReads, checkkit.CheckResultReadingRunes, resultLinePunctuation) +
		"\n\n" +
		"The result request is {check, role?, verdict, commit, surface?, run?, observed?, negative_control?, " +
		"failed?, skipped?, excluded?, screenshots?, request_id?, ran?, actor?}.\n\n" +
		"request_id names the request the attempt answered: step/<id>, the Legion step run that asked for " +
		"it, or delivery/<id>, a task the daemon delivered outside a step. The result, its reads and " +
		"result.recorded carry it, and attempt_id, which Dispatch sets when it records the result: " +
		"<request_id>/<check issue>/<check block id>/<n>, n counting this request's results of the check, " +
		"this one included. ran false records an attempt that did not run; its verdict is fail, so every " +
		"reader of verdicts reads it as a fail. A result that names neither carries none of request_id, " +
		"attempt_id and ran, and its result.recorded is the payload of the release before.\n\n" +
		"A versioned check reference that does not name the current words is 400 UNKNOWN_CHECK. " +
		"If the pin matches but the block index still holds different words after one retry, the request " +
		"returns 409 BLOCK_INDEX_OWED and records nothing. " +
		"A check named without a version gets the same answer while the index does not hold its words in the newest " +
		"version. Send it again as a new request. While this server cannot read the newest version of a document in scope, " +
		"a check named by its block id alone gets that answer too: name it with its document.\n\n" +
		"A closed issue answers 409 ISSUE_CLOSED for a before_merge check before Dispatch asks a pass " +
		"for its negative_control. A row stored with an empty negative_control reads back as it was stored.\n\n" +
		"For a fresh result, Dispatch reads the CI evidence before it opens the transaction. Inside the transaction, " +
		"it confirms the check still has the same words and attributes before it records a result.\n\n" +
		"The write reads the stored role in the transaction that records the result. A session that records a " +
		"parent's check uses its role on the child, not the parent's role. A project that records proven " +
		"sessions accepts the role only when the credential proves the session and the daemon published the holder " +
		"with its own proof. An unproved session, a session with no eligible holder, and a person each record " +
		"the result with an empty role.\n\n" +
		"A valid role in the request never selects or changes the stored role. Dispatch counts each write " +
		"with a named role in envoy_dispatch_result_roles_named_total. held is yes when the named role " +
		"matches the stored role and no otherwise. The log message dispatch: a result write named its role " +
		"includes the issue, session and held. The transition to refusing a named role requires no increase " +
		"in the counter and no such log entry for 72 hours. The logs span restarts that reset the counter. " +
		"Earlier results retain their stored role.\n\n" +
		"For a fresh result, a stored open or merged head identifies the repository without a GitHub read. Otherwise Dispatch " +
		"checks the check issue's own repository, then other attributed head repositories in name order, then " +
		"linked repositories. It stops when one is proved to hold the commit and asks each repository about " +
		"the commit at most once. A link must point to https://github.com/<owner>/<repo>/pull/<n>. A linked " +
		"pull request counts only if it is open or merged. A closed unmerged pull request, or a GitHub 404 or " +
		"410 for that pull request, does not count. No App installation or a GitHub 403 that is not a rate " +
		"limit excludes that linked repository until the App gets access.\n\n" +
		"Dispatch checks at most " + core.CountInWords(linkedPullRequestReads, "linked pull request") + " in sequence. It checks a repository's links only " +
		"until one qualifies. An owner that is not a GitHub login or a repository name outside the link " +
		"pattern spends no lookup and is not listed in a refusal. Names allow letters, digits, periods, " +
		"hyphens and underscores, but not . or .. alone. A matched link with an invalid repository name such " +
		"as acme/.git uses one lookup slot but makes no GitHub request. A grant cannot fix that link. 400 " +
		"RESULT_COMMIT_UNKNOWN names the commit and repositories proved not to hold it. It lists up to " +
		core.CountInWords(linkedPullRequestReads, "unreadable pull request link") + " and counts the rest. It lists every qualifying pull request whose " +
		"repository could not be read for the commit. It marks these links owner/repo#n " +
		"(repository_unreadable) and suggests granting access or using a readable link. It also names " +
		"rejected repository names and counts links left unread by the lookup bound. A qualifying linked " +
		"repository can prove a commit even if the first repository is unreadable.\n\n" +
		"A failed Dispatch read of the check issue's links gives 500 INTERNAL and stores nothing. Dispatch " +
		"can use a proved hold in the issue's own repository without that link read.\n\n" +
		"If no repository proves the commit and every required read answers, GitHub's 422 No commit found for " +
		"SHA in the check issue's own repository can lead to 400 RESULT_COMMIT_UNKNOWN. A failed read is not " +
		"proof of absence.\n\n" +
		"Dispatch treats a GitHub 404 from the commit read as unreadable, not as proof that the commit " +
		"is absent.\n\n" +
		"An ordinary check needs no GitHub verification when no App key or repository is configured. " +
		"For an ordinary check, an unreadable own repository, rate limit or transport error also allows a result if no " +
		"linked read fails and none proves the hold. If a linked read fails and no repository proves the " +
		"hold, Dispatch gives 502 GITHUB_UNREADABLE. A proved hold outside the issue's own repository is " +
		"stored in commit_repo. With no such hold, commit_repo is absent. After a write, Dispatch learns pull " +
		"requests from the stored commit repository, or from the check issue's repository if no other " +
		"repository is stored.\n\n" +
		"Dispatch appends result.recorded to the check's own issue. The event identifies the recording issue." +
		"\n\n" +
		"If the request names a role, role_notice says whether it matches the stored role. It names the role " +
		"Dispatch took, or says it took no role. It tells callers that a later release will refuse a named " +
		"role. Dispatch also gives a notice when a session records without a role. The notice explains " +
		"whether the caller must prove its session, the daemon must republish the holder with proof, or the " +
		"daemon has not listed the session. If a live claim's publication is pending, retry after one " +
		"minute. Ended claims and sessions not started by the daemon record with no role.\n\n" +
		"If the named role matches, role_notice begins: This call named the role <r>. Dispatch records the " +
		"role that the session holds, and that is <r>.\n\n" +
		"If the named role does not match, it begins: Dispatch did not take the role <named> that this call " +
		"named. It recorded the role that the session holds on <key>: <role>. An empty stored role is " +
		"shown as no role. For a credential that does not prove the session in a project that records " +
		"proven sessions, the following reason replaces the It recorded sentence.\n\n" +
		"Project <P> records proven sessions, and the credential of this call does not prove session <s>, " +
		"so Dispatch took no role of <key> for this call. A credential that proves the session, such as its " +
		"broker token, records the role that the session holds.\n\n" +
		"If the holder was published without the daemon's proof, the notice says the daemon must republish it.\n\n" +
		"For a session that has no published role, Dispatch instead adds this reason: Session <s> is not " +
		"among the role holders of <key> that the Legion daemon last published. If the daemon started this " +
		"session for a claim that is still live, the publication may not have reached Dispatch yet: record " +
		"the result again in one minute. A session whose claim ended, and a session the daemon did not start, " +
		"record with no role.\n\n" +
		"With no named role, role_notice contains only the applicable reason, if any. With a named role, it " +
		"always ends with: A later release refuses a result that names a role.\n\n" +
		"The result line starts - Check <id> (<when>): <verdict> at <commit>, recorded by <role>. For " +
		"an empty stored role it says recorded with no role of the issue. The line does not name the session " +
		"or the issue key.\n\n" +
		"A pull request can be public. The line keeps a word only if all its characters are visible letters, " +
		"decimal digits or allowed punctuation. The allowed punctuation is " + resultLinePunctuation + ". Dispatch " +
		"drops the whole word if it contains other characters, including markup, Unicode punctuation or " +
		"invisible characters. The stored observation keeps the complete text.\n\n" +
		"Dispatch drops words with ://, this Dispatch host and issue keys in known projects. Dispatch checks " +
		"the word as written and after NFKC normalization. Every other host can remain, such as a public " +
		"`www.` link or a host below or ending in .internal. An issue key matches in any case at the word's start or " +
		"after a non-alphanumeric character and ends with its number. A decimal version such as kernel-6.8 is " +
		"not an issue key. UTF-8, SHA-256 and TEST-1 are not issue keys unless they name a project.\n\n" +
		fmt.Sprintf("Dispatch examines only enough words to reach the %[1]d-rune budget. What is left, its marks "+
			"included, it cuts at the last space within the first %[1]d runes, or at the limit itself where those "+
			"runes hold no space or only the one after a leading ellipsis. ",
			checkkit.CheckResultReadingRunes) +
		"The cut leaves an ellipsis unless a mark already ends the text. Dispatch judges the cut text again, keeping " +
		"the marks already there, marking any run that judging drops and collapsing adjacent marks. If only marks " +
		"or nothing remain, before the cut or after that second judging, it says The reading holds only words this " +
		"line leaves out. If there is no observation it says The role recorded no reading. Dispatch does not store the " +
		"line. It builds it on demand using the projects it holds then.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).recordCheckResult(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/results"),
	WriteClass: routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: checkResultRecorded{}, Request: checkkit.CheckResultInput{},
	},
})

var resultLinePunctuation = strings.Join(strings.Split(checkkit.PlainPunctuation, ""), " ")
