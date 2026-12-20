package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/checks", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/issues/{key}/results"), "At a cut the route reads the checks of the Verification document's newest version "+
			"at the cut, with the results and the retractions recorded by then, paged by limit and offset as now. "+
			"It reads nothing from GitHub and writes nothing, so it leaves out what each check is compared with and whether a pass of it stands, "+
			"where each result's commit stands, and what CI said of a check CI proves, and it derives no result from CI. "+
			asOfTypelessVersionV2AtACut+" An issue made after the cut is 404 ISSUE_NOT_FOUND.", "at"),
		Description: "List the checks of the issue's Verification document in document order. Each carries its attributes " +
			"(when, surface, run, negative_control, ci_check, ci_repo, subject and program), serves, its text, the version its words last changed in and their digest. " +
			"ci_repo is owner/repo as written and is absent when unspecified; it names the repository an ordinary or CI-derived check applies to. serves preserves its written references and order and is absent when unspecified. " +
			"Text drops words containing a URL with a scheme, including bare URLs and autolinks, but keeps dispatch:// addresses. Other Markdown links keep their words, not targets. " +
			"Dispatch-Trees: 1 adds the whole displayed text_tree, with links and references, and each result's observed_tree. " +
			"Results from every recording issue come newest first by created_at, the recording transaction's start, then id descending. " +
			"Overlapping transactions can therefore appear in either order. An issue without a Verification document answers no checks. " +
			"The response is {items, total, limit, offset, issue, verification_artifact_id}, with limit 1 to 200, default 50. " +
			"\n\ncompared_with lists comparison bases in read order: named, pull_request or branch, with applicable commit, branch, merge_commit, pull_request and learned_at. " +
			"A linked repository's basis carries repo to distinguish it from the issue's own repository. A branch's merge_commit is the merge a result must contain there. " +
			"For before_merge, bases are the current stored heads of the issue's attributed open or merged pull requests and eligible external pull request links that match the check's branches if it names any. " +
			"merged=true marks a merged pull request's final head. learned_at gives checked_at as kind read_at, or the later webhook event_at as kind updated_at. " +
			"Links match repository and pull request number at https://github.com/<owner>/<repo>/pull/<n>. Unmerged closed pull requests are not bases. " +
			"The owner must match " + refs.GitHubOwnerPattern + ". Repository names allow letters, digits, periods, hyphens and underscores, but not . or .. alone. " +
			"A link in the issue's own repository adds no basis, where attribution alone selects pull requests. " +
			"If any pull request in scope is open, every open head in scope across the applicable repositories is required, and merged heads are comparison bases only. " +
			"Otherwise only the final head of the last pull request in scope to merge is required. Merge time, then pull request number, selects the last merge. " +
			"Dispatch can ask GitHub once per pull request for needed missing merge times. If they remain unknown, the check has no known subject order and reads unknown with read_failed. " +
			"Comparison uses the check's issue, not the recording issue. A child's pull request does not become a parent's check basis through a recorded result. " +
			"A push never rewrites stored results. An old head loses its basis unless another eligible basis still matches. " +
			"\n\nAn after_merge check has no bases, with compared_nothing=not_merged, until attributed or linked work has merged, " +
			"unless a failed discovery leaves it read_failed (below). " +
			"In each repository it names the last merge's base branch, then the default branch when work reached it directly or through an integration branch. " +
			"The newest recorded integration landing whose final head contains the work's merge supplies that default-branch merge requirement. " +
			"If only linked work merged, the issue's own default branch appears without a merge, and no result in that repository can count there. " +
			"Unordered merges yield possible branches without guessed merges, and a result on such a branch reads unknown. " +
			"A default_branch check names only each applicable repository's default branch. Before any work merges, any commit on it can count " +
			"unless a discovery failed (below). " +
			"After an attributed or linked merge, a result must contain the work's required merge on its repository's default branch. " +
			"A known absent merge cannot count. An unknown merge cannot place a result, even if the branch carries its commit. " +
			"Branch checks include linked merged repositories' bases even before any result records a linked commit. " +
			"Each result uses only its stored commit_repo, or the check issue's own repository when none is stored. " +
			"A before_merge linked result likewise uses that repository's heads, not the issue's repository. " +
			"An other_commit or unknown linked result names repo. An at_basis linked result names it in basis. The issue's own repository omits repo. " +
			"\n\ncompared_nothing explains an empty basis list. V2 splits the shared no_pull_request_or_branch case into " +
			"no_pull_request, when the issue resolves to a repository but holds no pull request, and no_repository, when it resolves to none. " +
			"repository_unreadable means the App cannot read the repository and no usable branch basis exists, read_failed means a Dispatch read failed, " +
			"not_merged means an after_merge check has no attributed or linked merge, no_pull_request_on_branches means no pull request matches a before_merge check's branches, " +
			"and not_yet_due means a before_merge check without branches waits while a pull request matching another check's branches, in that check's ci_repo repository where it names one, is open. " +
			"A check that carries ci_repo is a check of that repository alone, compared with its heads alone, and waits only on such a pull request there. " +
			"A not_yet_due check's pass_stands answers no with that reason. " +
			"A branch name in branches matches in every repository of the issue; `<owner>/<repo>:<branch>` matches only in that repository. " +
			"Repository names ignore case. Branch names match exactly. " +
			"commit_stands is at_basis, other_commit or unknown, with basis or reason as applicable. " +
			"A branch result must be on the branch and contain its required merge, meaning the merge is an ancestor or the same commit. Equality needs no GitHub read. " +
			"Stored yes answers in branch_commits and commit_holds do not expire and remain usable without App access. A failed read is never stored as no. " +
			"Known absent merges and after_merge checks without a merge need no commit lookup. " +
			"For an earlier after_merge branch only, a non-rate-limit 403 or a 404 means that branch lacks the commit, allowing the default branch to decide. " +
			"Other failures, including rate limits, server errors and cancellation, leave unknown unless another branch places the result. " +
			"GitHub compare 422 not_available, for a diff too long to generate, means the branch lacks the commit, like ahead, not a failed read. " +
			"It also means a commit does not contain a required merge. A writer stores that containment answer permanently in commit_holds. " +
			"Without an issue repository, an unmatched result is other_commit, except a before_merge result with a linked repository. " +
			"That linked result is unknown without App access, or other_commit when readable and no head matches. A branch check uses the linked repository's branches. " +
			"\n\ncheck_words_moved is true only when both the recorded check_sha256 and check_version differ from the current check. " +
			"A different renderer digest with the same version therefore keeps the result's words. A retracted result carries {reason, actor, created_at} and supplies no evidence. " +
			"pass_stands gives answer, roles, no_role, deciding result IDs, commit and reason where applicable. Empty roles never represent a roleless session. " +
			"Before_merge requires a standing pass and no standing fail at every required head. A pass at one head cannot cancel another head's failure. " +
			"Each subject carries basis, answer, reason, roles, no_role, deciding results and its CI read. " +
			"Both verdicts at a head give unknown with pass_and_fail. Missing results give no with no_result, and a fail gives no with fail. " +
			"Roles are those passing at every head. no_role is true only when every required head has a roleless pass. " +
			"An unreadable head or CI read leaves unknown if it can still affect the verdict. The shared no_pull_request_or_branch case gives no, " +
			"exposed as no_pull_request or no_repository on v2. " +
			"For a branch check without a live deploy, the newest result that counts selects the deciding commit. " +
			"Both verdicts there give unknown with pass_and_fail, naming the newest of each. Passes alone give yes and distinct roles, and a fail alone gives no. " +
			"An earlier result whose commit cannot be placed gives unknown with not_placed. Known other commits are skipped, and no remaining evidence gives no with no_result. " +
			"\n\nA production or graph check at after_merge or default_branch uses the program's current deploy in the repository ci_repo names, or in the issue's repository when ci_repo is absent or blank. " +
			"Only observations of that build recorded at or after deployed_at count. program selects one program, or an unnamed check selects the only deployed program. " +
			"Several programs without selection give unknown with program_not_named. No deploy gives no_deploy, " +
			"a deploy lacking the required merge gives deploy_not_merged, and no qualifying observation gives no_result_from_deploy, all unknown. " +
			"pass_stands.deploy gives program, commit and deploy time. not_counted explains a wrong build or an observation before that deploy. " +
			"\n\nat=<commit> requires 40 lowercase hexadecimal characters, otherwise 400 INVALID_QUERY. It replaces each check's bases with {kind: named, commit}. " +
			"A named read has no required heads and consults no current deploy. A before_merge check still needs a standing pass and no fail at that commit. " +
			"The remaining GitHub reads are CI runs at eligible pull request heads. " +
			"A result's commit can head a pull request opened after recording. Dispatch can learn it through GitHub's /repos/{owner}/{repo}/commits/{sha}/pulls read. " +
			"It uses commit_repo, or the check issue's repository when none was stored. The write tries this lookup once, and later reads can learn missing heads. " +
			"A writer stores learned heads, their branch-commit facts and attribution events. A read-only caller uses learned facts only for that request. " +
			"A failed discovery of a result commit's pull requests makes a before_merge check whose heads it could add answer unknown with read_failed, whatever its subjects answer, " +
			"except that a subject holding a pass and a fail keeps pass_and_fail. Each subject keeps its own state, and each result no basis names is unknown with read_failed, " +
			"except that a result of an unreadable linked repository keeps repository_unreadable. " +
			"For an after_merge or default_branch check with no known merge in any repository, a failed discovery in any repository leaves every result and pass_stands " +
			"unknown with read_failed, also where the check holds no result, with the same repository_unreadable exception. That check keeps every basis it would name, " +
			"and an after_merge check, which then names none, carries compared_nothing=read_failed instead of not_merged. " +
			"A branch check whose ci_repo names the issue's own repository counts only that repository's merges and failed discoveries. " +
			"With a known merge, only results of a repository whose discovery failed become unknown with read_failed. Other repositories' results, " +
			"and checks with no result in the failed repository, keep their answers, and pass_stands follows the newest deciding result unless a newer unknown precedes it (not_placed). " +
			"A result left unknown with read_failed by a failed discovery names a linked repository in repo only where the result is of that repository and its discovery failed, " +
			"and names none for the issue's own repository. " +
			"A writer claims each repository and commit for a " + countWord(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute)) +
			"-minute interval before applying its answer. The claim is in flight until its holder completes it with GitHub's stored answer, " +
			"settles it, fails it where its ask of GitHub failed or where GitHub named an open or merged pull request headed at another commit " +
			"whose attribution the read could not complete and that credits another issue or none, " +
			"or releases it where nothing was stored for a reason that says nothing about GitHub, " +
			"which lets the next read ask at once. A read refused by a claim in flight answers that commit for its own request alone, " +
			"from its own speculative fetch or one ask of its own, and stores nothing. A read refused by a claim completed after it began reads " +
			"the stored rows and its bases again, and a read refused by a failed claim asks GitHub nothing and reads the discovery as failed. " +
			"Reads planned before any claim can each fetch the pair from GitHub. Only the writer whose claim succeeds stores that answer. " +
			"A read-only request takes no claim: it reads what holds the pair as a refused writer's read does, and where nothing holds it, " +
			"answers the commit for its own request alone. A known open or merged head skips lookup regardless of issue, unless that row's " +
			"attribution was stored from a read missing a source (attribution_complete false) and names another issue or none. " +
			"If returned pull requests have no matching head and none failed the claim, that pair waits " +
			countInWords(wholeDurationUnits(delivery.CommitPullSettledFor, time.Hour), "hour") + " before retrying. " +
			"\n\nA check is CI-proved only with a ci_check that names a GitHub check run other than merge-bot or merge-window, when=before_merge, no run, a negative_control and no recorded result. " +
			"Otherwise ci_check leaves it an ordinary check. CI reads every open head, or the newest merged final head if none is open. " +
			"A check that names branches takes these reads only at the heads on its branches, and a check that is not yet due carries no ci. " +
			"ci_repo restricts bases, required heads and CI reads to that repository, and every check class to that repository's actual heads or branches, " +
			"including the merge required on a branch and the current deploy of a production or graph check. " +
			"So a part open in another repository does not hold a ci_repo check back. " +
			"Names compare without case and trim one trailing .git. " +
			"A result of another repository never counts, even at the same SHA. Missing applicable heads or invalid nonempty scope " +
			"do not fall back to the issue's repository. Without ci_repo, all applicable repositories participate in bases, required heads and CI reads, and a blank " +
			"ci_repo retains all unscoped required-head obligations. Ordinary checks derive no CI result. An unordered merged set gives read_failed. " +
			"Paged runs are read once per distinct repository/head within one shared " + countWord(wholeDurationUnits(ciReadDeadline, time.Second)) +
			"-second deadline. For an exact run name, the highest run ID decides. No CI-proved check means no check-run reads. " +
			"ci gives run, state, case, detail, line and applicable commit, repo and result. The top-level ci describes the first selected head, " +
			"the highest-numbered open pull request among eligible heads. Every subject has its own CI read. " +
			"At a named commit it describes the first eligible matching head. Every eligible repository is checked, and pass_stands, not ci alone, combines their verdicts. " +
			"A failure or failed read in any eligible repository prevents yes. Another repository's run cannot decide a ci_repo check. " +
			"If the named commit matches no eligible head, ci has state no_result and case not_derived_at, that commit, no repo and detail listing only eligible heads. " +
			"With no heads it instead has case no_head, no commit, and ci_repo as repo if specified. Neither case reads runs at an unmatched commit. " +
			"States are pass, fail, no_result and unread. success passes. failure, timed_out, action_required, startup_failure, stale and unlisted completed conclusions fail. " +
			"neutral, skipped, cancelled, not_completed, absent, no_head and not_derived_at give no_result. absent means no exact-name run at the head. " +
			"A run of ci-ok's (named ci-ok, or ci-ok (<why>)) that started at or after " + ciOKEvidenceEndText +
			", or carries no started_at, derives no result and reads as case absent: from then a pull request's run of ci.yaml " +
			"runs no test job. Of a head's runs of ci-ok's, the newest that started before then decides, whatever later run " +
			"of the name the head holds. " +
			"Conclusion classes are shared with Delivery measures for check runs, suites, jobs and workflow runs. " +
			"Missing App keys, token-mint failures, HTTP errors, rate limits and deadlines give unread with github_unreadable. Missing merge order gives unread with read_failed. " +
			routeDescriptionNumbers.Sprintf("detail identifies the case in at most %d runes. An HTTP refusal includes GitHub's status and JSON message, never its response body or token. ", ciUnreadDetailRunes) +
			"CI lines use the recorded-result word and length sanitization. Retained run-name words join with single spaces. " +
			"If any run-name word is removed, the line substitutes the CI run the check names, while ci_check and ci.run keep the real name. " +
			resultLineMarksText + " " +
			"Each passing or failing head contributes an unstored derived result: id=ci-run:<check run id>, role=ci, actor={kind: github_app, id: <app slug>}, and empty session. " +
			"run names the check run. surface, negative_control and check_sha256 come from the check. commit_sha is that head, and created_at is completed_at. " +
			"observed gives the conclusion, up to " + ciObservedOutputRunesText + " runes of combined output title and summary, and its URL, on separate lines. " +
			"Counts are zero, screenshots is [], and event_seq is absent. Recorded and derived results use the same comparison rules. " +
			"The v2 result omits the legacy currency field. 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueChecksV2,
		Resource: "checks", Kind: kindCollection,
		Query:    issueChecksV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueChecksV2{}},
		Refusals: cutDocumentRefusals(listRefusals(issueMissingRefusal)...),
	}
})
