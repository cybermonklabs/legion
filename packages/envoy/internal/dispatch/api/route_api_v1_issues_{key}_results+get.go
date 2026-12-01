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
		"Each check carries its attributes (when, surface, run, negative_control, ci_check, subject, program), its branches as a list if named, and its serves references if named. " +
		"It carries the version its words last changed in, their digest, and every result recorded against it from any issue. " +
		"A check's text drops every word that writes a URL with a scheme (a bare URL, an autolink to one), keeps each dispatch:// address as written, and a Markdown link keeps its text and loses its target. Dispatch-Trees: 1 also returns text_tree for the check and observed_tree for each result. " +
		"Results are ordered by created_at (when the recording transaction began), newest first, then by id descending. Results recorded in overlapping transactions can appear in either order. " +
		"Each check carries compared_with, the commits and branches it compares with. For before_merge, the bases are stored open and merged pull request heads attributed or linked to the issue. " +
		"Each basis carries {kind: pull_request, commit, pull_request, merged, learned_at: {at, kind}} and repo for a linked repository. " +
		"A merged basis contains the final head. learned_at uses the later of checked_at (read_at) and the pull request's update time from its latest webhook (updated_at). " +
		"A before_merge check with branches compares only with heads on those branches. If none match, compared_nothing and pass_stands.reason are no_pull_request_on_branches. " +
		"A part is a pull request whose head branch any check in the Verification document names. A before_merge check without branches compares with nothing while any part is open. " +
		"It returns compared_nothing and pass_stands.reason of not_yet_due, pass_stands.answer of no, no subjects, and no derived CI result. " +
		"When no part is open, a before_merge check without branches uses all the issue's heads. " +
		"An after_merge check compares with the merge's base branch and the default branch ({kind: branch, branch}). A default_branch check compares with the default branch alone. " +
		"Other compared_nothing reasons are no_pull_request_or_branch, repository_unreadable, read_failed and not_merged. " +
		"Each check carries pass_stands {answer, roles, no_role, reason, subjects}. The answer is yes, no or unknown. A passing result must match a basis, keep the check's words, and have no retraction. " +
		"For before_merge, all open heads in scope are subjects. If none are open, the only subject is the final head of the last pull request in scope to merge. " +
		"If Dispatch cannot order the merges, the check has no subject and reads unknown (read_failed). " +
		"Each subject carries {basis, answer, reason, roles, no_role, results, ci}. Its state comes only from results at its commit. " +
		"A subject reads yes for a pass, no for fail or no_result, or unknown for pass_and_fail or read_failed. Its results are the IDs that decide that state. " +
		"A pass stands only when one stands at every subject. roles lists the roles whose passes stand at each subject. no_role is true only if each subject has a standing pass from a session with no role. " +
		"Each result's commit_stands is at_basis with the matched basis, other_commit, or unknown with a reason (repository_unreadable or read_failed). " +
		"An other_commit or unknown decision by a linked repository names that repository in commit_stands.repo. " +
		"check_words_moved is true when both the result's check_sha256 and check_version differ from the check's current digest and version. " +
		"A retracted result carries retracted {reason, actor, created_at} and does not count. " +
		"With no ?at=, results also carry legacy currency (current or older) where applicable. Use commit_stands, check_words_moved and retracted instead. " +
		"A check CI proves is a before_merge check whose ci_check names a GitHub check run, with no run, a negative_control, and no recorded result. " +
		"Without ?at=, Dispatch reads that run at each subject in the pull request's own repository. A not-yet-due check on that read has no CI or pull-request line. " +
		"The check's ci {run, state, case, detail, line, commit, repo, result} then describes the highest-numbered open subject or the sole merged subject. " +
		"Each subject carries its own CI read: state pass, fail, no_result or unread. case is a GitHub conclusion or not_completed, absent, no_head, read_failed or github_unreadable. " +
		"detail names the case. line is the pull-request body line for the check. commit and repo identify the head, and result names the derived result for a pass or fail. " +
		"A derived result is stored nowhere. It carries id ci-run:<check run id>, role ci, actor {kind: github_app, id: the App slug}, session \"\", verdict pass or fail, " +
		"commit_sha of the head, created_at of the run's completion, observed with the conclusion, output title, summary and URL, the check's check_sha256, and no event_seq. " +
		"?at=<commit> replaces compared_with for every check with {kind: named, commit}. CI still reads the issue-wide heads, but ci answers only for the named commit. " +
		"If Dispatch reads heads but none match, ci answers no_result with case not_derived_at, the named commit and no repo. Its detail lists the heads read. " +
		"A derived result counts only if its head matches the named commit. A value that is not 40 lowercase hex characters is 400 INVALID_QUERY. An issue with no Verification document answers no checks.",
	Handler:   (*server).listCheckResults,
	Successor: successorIs(http.MethodGet, "/issues/{key}/checks"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the checks of the Verification document's newest version at the cut, with the results and the retractions recorded by then. It reads nothing from GitHub and writes nothing. So it leaves out the GitHub currency of each check and result, and the result that CI derives (ci-run:…). At a cut, from as_of or from a token, ?at= is 400 " + contracts.DispatchAsOfNotServed + ".", WriteNote: "A read-only caller's read reads GitHub and stores nothing. A writer's read stores what it read from GitHub, as it always has: the pull request heads of a result's commit (pull_request_heads), with the branch commits (branch_commits) and the attribution events (events) that come with them. Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context, and the check blocks are read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueCheckResults{}, Params: issueResultsQuery{},
	},
})
