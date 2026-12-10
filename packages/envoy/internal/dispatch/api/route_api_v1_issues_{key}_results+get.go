package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/results",
	Auth:    authAny,
	Description: "The checks of the issue's Verification document in document order, as {issue, verification_artifact_id, checks}. " +
		"Each check carries its attributes (when, surface, run, negative_control, ci_check, ci_repo, subject, program) and its branches as a list if named. " +
		"ci_repo, the repository (owner/repo) whose CI runs the check's ci_check, is served as written and absent where the block names none. " +
		"Each serves reference appears as the block writes it, in the block's order. The field is absent where the block names none. " +
		"The check carries the version its words last changed in, their digest, and every result recorded against it from any issue. " +
		"The check's text drops every word that writes a URL with a scheme, including bare URLs and autolinks. It keeps dispatch:// addresses as written. " +
		"Other Markdown links keep their text and lose their targets. Dispatch-Trees: 1 also returns text_tree for the check and observed_tree for each result, with links and references kept. " +
		"Results come newest first by created_at (when the recording transaction began), then by id descending. A client reading one result per check reads the first. " +
		"Results recorded in overlapping transactions can appear in either order. " +
		"Each check carries compared_with, the commits and branches it compares with, in the order Dispatch asks about them. " +
		"For before_merge, the bases are stored open and merged pull request heads attributed to the issue or named in its external links (https://github.com/<owner>/<repo>/pull/<n>). " +
		"Each basis carries {kind: pull_request, commit, pull_request, merged, learned_at: {at, kind}}. " +
		"A merged basis contains the final head. learned_at uses the later of checked_at (read_at) and the update time from the latest pull request webhook (updated_at). " +
		"A pull request linked in another repository also names that repository as repo (owner/name), to distinguish pull requests with the same number. " +
		"Without ?at=, a before_merge check with branches compares only with matching heads. A branch name matches in every repository of the issue; `<owner>/<repo>:<branch>` matches only in that repository, under its current name when Dispatch records a rename. Repository names ignore case. Branch names match exactly. " +
		"If branch filtering leaves no heads, compared_nothing and pass_stands.reason are no_pull_request_on_branches. Repository scope is applied first: an empty ci_repo scope keeps no_pull_request_or_branch, repository_unreadable or read_failed instead. " +
		"A part is a pull request that matches any check's branches in the Verification document. A before_merge check without branches compares with nothing while any part is open; one that carries ci_repo is a check of that repository alone, and compares with nothing only while a part of that repository is open. " +
		"It returns compared_nothing and pass_stands.reason of not_yet_due, pass_stands.answer of no, no subjects, and no derived CI result. " +
		"Once it is due, a before_merge check without branches uses all the issue's heads, or that repository's heads alone where it carries ci_repo. " +
		"An after_merge check compares with the merge's base branch and the repository's default branch ({kind: branch, branch}), or the default branch alone if Dispatch holds no merge. " +
		"A default_branch check compares with the default branch alone. " +
		"Other compared_nothing reasons are no_pull_request_or_branch (no repository or no pull request), repository_unreadable (the App cannot read the repository), read_failed and not_merged. " +
		"Each check carries pass_stands {answer, roles, no_role, reason, subjects}. The answer is yes, no or unknown. " +
		"A pass stands when its result matches a basis, keeps the check's words, and has no retraction. " +
		"The answer is unknown if Dispatch cannot read the repository and has no comparison basis. A check CI proves with no subjects answers unknown (read_failed) if its CI is unread. " +
		"For before_merge, all open heads in scope are subjects. If none are open, the only subject is the final head of the last pull request in scope to merge. " +
		"If Dispatch cannot order the merges, the check has no subject and reads unknown (read_failed). " +
		"Each subject carries {basis, answer, reason, roles, no_role, results, ci}. Its state comes only from results at its commit. " +
		"A subject reads yes for a pass, no for fail or no_result, or unknown for pass_and_fail or read_failed. Its results are the IDs that decide that state. " +
		"A pass stands only when one stands at every subject. roles lists the roles whose passes stand at each subject. no_role is true only if each subject has a standing pass from a session with no role. " +
		"roles never includes an empty role. An unknown answer takes the reason pass_and_fail when a subject holds a pass and a fail. " +
		"Each result's commit_stands is at_basis with the matched basis, other_commit, or unknown with a reason (repository_unreadable or read_failed). " +
		"For a branch basis, the branch must carry the commit. An at_basis decision names the linked repository on the basis if it matches there, whether that basis is a pull request head or a branch. " +
		"An other_commit or unknown decision by a linked repository names that repository in commit_stands.repo. " +
		"check_words_moved is true when both the result's check_sha256 and check_version differ from the check's current digest and version. " +
		"A change in how Dispatch renders the text can change its digest without changing the version. The result carries its own check_version. " +
		"A retracted result carries retracted {reason, actor, created_at} and does not count. " +
		"With no ?at=, results also carry legacy currency (current or older) where applicable, for clients older than pi-envoy 17.1.0. Use commit_stands, check_words_moved and retracted instead. " +
		"A check CI proves is a before_merge check whose ci_check names a GitHub check run, with no run, a negative_control, and no recorded result. " +
		"Without ?at=, Dispatch reads that run at each subject in the pull request's own repository. A not-yet-due check on that read has no CI or pull-request line. " +
		"A check that carries ci_repo is read at the heads of the issue's pull requests in that repository alone, compared without case: the head of each open one there, or with none open there the final head of the one that merged last there. " +
		"Those heads alone are what it is compared with and its subjects, and Dispatch reads no check run of another repository for it. " +
		"So a part open in another repository does not hold it back. " +
		"The check's ci {run, state, case, detail, line, commit, repo, result} then describes the highest-numbered open subject or the sole merged subject. " +
		"Each subject carries its own CI read. state is pass, fail, no_result or unread. " +
		"case is a GitHub conclusion (including success, failure, timed_out, action_required, startup_failure, stale, neutral, skipped and cancelled) or not_completed, absent, no_head, not_derived_at, read_failed or github_unreadable. " +
		"absent means the head has no run of that name. read_failed means that Dispatch could not order the merges, in the check's ci_repo where it carries one, and read no head. Both read_failed and github_unreadable have state unread. " +
		"no_head means Dispatch holds no open or merged pull request head of the issue, or none in the check's ci_repo where it carries one; ci then names no commit, and names that ci_repo as repo where the check carries one. " +
		"detail names the case and includes GitHub's answer if GitHub could not be read. line is the pull-request body line for the check, with one … in place of each run of consecutive dropped words. " +
		"commit and repo identify the head, and result names the derived result for a pass or fail. " +
		"A derived result is stored nowhere. It carries id ci-run:<check run id>, role ci, actor {kind: github_app, id: the App slug}, session \"\", verdict pass or fail, " +
		"commit_sha of the head, created_at of the run's completion, the check's check_sha256, and no event_seq. Its observed text gives the conclusion, output title and summary (limited to 2,000 runes), and URL, one per line. " +
		"Dispatch compares it like a recorded result. It stands at the head where Dispatch read the run. " +
		"?at=<commit> replaces compared_with for every check with {kind: named, commit}. It ignores branches and whether a part is open. " +
		"A before_merge check has no subjects on that read. It answers as a subject at the named commit would: no for fail or no_result, or unknown for pass_and_fail or read_failed. " +
		"Dispatch makes GitHub reads only for checks CI proves. It reads every open head of the issue, or the final head of the last pull request to merge if none is open, of the check's ci_repo alone where it carries one. " +
		"It also reads the named commit in each repository where it heads an open or merged pull request of the issue, in the check's ci_repo alone where it carries one. Only derived results at the named commit count there. " +
		"ci gives the first matching head's read. Use pass_stands for the verdict: a fail or a failed read at the named commit in any of those repositories prevents yes. " +
		"If Dispatch reads heads but none match, ci answers no_result for not_derived_at, with the named commit, no repo and a detail that lists the heads read and no other. " +
		"If the check's pull requests hold no head to read at all, ci answers no_result for no_head. Neither case reads a run at the named commit. " +
		"A value that is not 40 lowercase hex characters is 400 INVALID_QUERY. An issue with no Verification document answers no checks.",
	Handler:   (*server).listCheckResults,
	Successor: successorIs(http.MethodGet, "/issues/{key}/checks"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the checks of the Verification document's newest version at the cut, with the results and the retractions recorded by then. It reads nothing from GitHub and writes nothing. So it leaves out the GitHub currency of each check and result, and the result that CI derives (ci-run:…). At a cut, from as_of or from a token, ?at= is 400 " + contracts.DispatchAsOfNotServed + ". " + asOfTypelessVersionAtACut, WriteNote: "A read-only caller's read reads GitHub and stores nothing. A writer's read stores what it read from GitHub, as it always has: the pull request heads of a result's commit (pull_request_heads), with the branch commits (branch_commits) and the attribution events (events) that come with them. Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context, and the check blocks are read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueCheckResults{}, Params: issueResultsQuery{},
	},
})
