package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const issueChecksAtACut = "At a cut the route reads the checks of the version of the Verification document that was approved by the cut, " +
	"or of its newest version at the cut where none was approved or where the issue needs no approval of it (a root issue in a project with no gated step), with the results and the retractions recorded by then. It reads nothing from GitHub and writes nothing. " +
	"So it leaves out the GitHub currency of each check and result, and the result that CI derives (ci-run:...). " +
	"results=standing keeps the newest result of each check, and each other result that the stored records do not refuse, " +
	"because which of them counts is a read of the present. " +
	"At a cut at is 400 " + contracts.DispatchAsOfNotServed + ". An issue made after the cut is 404 ISSUE_NOT_FOUND. " +
	"A version so read that stores no markdown, no bytes and no hash is refused as GET /api/v2/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNCONFIGURED where no file store is configured."

var (
	issueChecksAtRefusal    = apicode.Refusal{Condition: apicode.IssueChecksAtNotCommit, Code: apicode.InvalidQuery}
	issueChecksFormsRefusal = apicode.Refusal{Condition: apicode.IssueChecksFormsConflict, Code: apicode.InvalidQuery}
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/checks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.AnswersAtACut(core.ReadNoHistoryNoted(checkkit.IssueResultsWriteNote), issueChecksAtACut),
		Description: "The checks of the issue's Verification document in document order, each with its attributes " +
			"(ci_repo, repository applicability for ordinary and CI-derived checks, owner/repo, served as written and absent " +
			"where the block names none), serves (the references of the statements its " +
			"block's serves attribute names, each as the block writes it, in the block's order; absent where the block " +
			"names none), its text - a link's text, never its target, and each dispatch:// address as written - the version " +
			"its words last changed in and their digest, and results, the results recorded against it from any issue, " +
			"newest first by insertion time, or created_at for older rows, then by id, descending. The result and its recorded event share created_at. " +
			"A read leaves out the results of the issues that its caller does not see; pass_stands is judged on every result, and names its evidence among the results shown. " +
			"Each check carries compared_with, the commits and " +
			"branches its results are compared with: for a before_merge check the pull request heads Dispatch holds " +
			"for the check's issue on a branch the check applies to, with merged true " +
			"on a merged pull request's final head: the open and merged " +
			"pull requests attributed to the issue, and those its external links name " +
			"(https://github.com/<owner>/<repo>/pull/<n>) in a repository it does not resolve to, a linked one's head " +
			"carrying that repository as repo (owner/name); for an after_merge check, " +
			"the newest merge that brought the issue's work into each repository's default branch, directly " +
			"or through an integration branch, with merge_commit where Dispatch can identify it; for a " +
			"default_branch check the default branch, including the merge that landed the work there where known. A linked repository basis carries repo. " +
			"Repository applicability restricts every check class to that repository's actual heads or branches, " +
			"including the merge required on a branch and the current deploy of a production or graph check. " +
			"Names ignore case and strip one trailing .git. " +
			"A result of another repository never counts, even at the same SHA. Missing applicable heads " +
			"or invalid nonempty scope do not fall back to the issue's repository. A blank ci_repo retains " +
			"all unscoped required-head obligations. Ordinary checks derive no CI result. " +
			"Where that list is empty the check carries compared_nothing: no_pull_request (the check's issue holds no pull request), no_repository (the issue " +
			"resolves to no repository), repository_unreadable (Dispatch's GitHub reader cannot read the repository: GitHub refused it, or a broker-backed reader serves another repository), " +
			"no_github_reader (Dispatch holds no GitHub reader: no GitHub App key and no broker-backed reader, so it read nothing), " +
			"read_failed (a read Dispatch makes did not answer), not_merged (an after_merge check whose issue " +
			"Dispatch holds no attributed or linked merge into a default branch), " +
			"or no_pull_request_on_branches (no pull request of the issue is on a branch a before_merge check applies to: " +
			"one it names, or, for a check that names none, one that no check names; its pass_stands answers no " +
			"with that reason). A branch name in branches matches in every repository " +
			"of the issue; `<owner>/<repo>:<branch>` matches only in that repository. Repository names ignore case. " +
			"Branch names match exactly. Each check carries " +
			"pass_stands, yes with the roles whose passes stand, and no_role true where a pass of a session that held " +
			"no role of its recording issue stands, which roles never names as an empty role; no; or unknown. A " +
			"before_merge check compared " +
			"with pull request heads names its subjects, the heads a pass must stand at: the head of each open pull " +
			"request in scope, or with none open the final head of the newest merged one in scope, the one that merged " +
			"last; its state from the results at its own commit " +
			"alone: yes, no for fail or no_result, or unknown for pass_and_fail (a pass and a fail at that commit) or " +
			"read_failed (a check CI proves whose check runs at that head could not be read). A pass of the check " +
			"stands only where one stands at each subject; where Dispatch cannot tell which merged pull request " +
			"merged last, it names no subject and answers unknown for read_failed. A before_merge check whose " +
			"heads a failed discovery of a result commit's pull requests could add to also answers unknown for " +
			"read_failed, whatever its subjects answer, except a subject holding a pass and a fail keeps " +
			"pass_and_fail; each subject keeps its own state and each result no basis names is unknown for " +
			"read_failed, except a result of an unreadable linked repository keeps repository_unreadable. " +
			"For a branch check with no known eligible merge, a failed discovery in a repository used for " +
			"merge selection leaves its results and pass_stands unknown for read_failed. The exact stored merge can still read " +
			"at_basis as described below. An unreadable linked repository keeps repository_unreadable. An after_merge check gives " +
			"compared_nothing read_failed instead of not_merged in this case. An after_merge check scoped " +
			"with ci_repo uses only its named repository. A default_branch check scoped to the issue's own " +
			"repository counts only that repository's merges and failed discoveries. " +
			"With a known merge, the same exact-result exception applies. Other results of a repository whose discovery failed become " +
			"unknown for read_failed, while other repositories' results and checks with none in the failed repository keep " +
			"their answers. For a branch check that does not read a live deploy, a pass and a fail at the newest eligible " +
			"commit give unknown for pass_and_fail. A supersession replaces the earlier result it names while the later result " +
			"counts on that branch. A newest unplaced result gives unknown for not_placed. Equally recent candidates without a " +
			"conflicting verdict give unknown for same_recorded_time. " +
			"A production or graph check whose when is after_merge or default_branch reads the current deploy of its program, in its ci_repo or else the issue's repository. " +
			"The program is the one the check names, or else the only program deployed there: with several deployed, pass_stands is unknown for program_not_named, " +
			"and with none, or with no current deploy of the program, for no_deploy. A deploy that does not hold the required merge gives unknown for deploy_not_merged. " +
			"Only a result at the deploy's commit, recorded at or after its deploy time, counts, and with none pass_stands is unknown for no_result_from_deploy. " +
			"pass_stands.deploy names the program, the commit and the deploy time, and not_counted on a result says why it does not count, " +
			"as one of another build or from before that deploy does not. With at, no deploy is read. " +
			"A result left unknown for read_failed by a failed discovery names a linked " +
			"repository in repo only where the result is of that repository and its discovery failed, " +
			"and names none for the issue's own repository. " +
			"Where Dispatch holds no GitHub reader, it makes no discovery read, so no discovery fails, and a " +
			"linked repository it could not read gives no_github_reader in place of repository_unreadable. " +
			"Each result carries commit_stands " +
			"(at_basis, other_commit, or unknown with a reason: repository_unreadable, no_github_reader or read_failed). GitHub's 422 not_available to a compare read, a diff too long to generate, means that the branch does not carry the commit, " +
			"so the result reads other_commit, and not unknown. A result whose commit the record took to be of a linked " +
			"repository is decided by that repository: a before_merge one by the pull request heads compared with, and " +
			"an after_merge or default_branch one by that repository's branches and required merge. " +
			"An after_merge pass requires a merge that brought the work to the repository's default branch. " +
			core.AfterMergeCurrencyText +
			"A linked basis, or an other_commit or unknown answer decided there, names that repository as repo, so a reader can " +
			"tell it from the issue's own repository, which carries none. The basis of a pull request of a fork's " +
			"parent that Dispatch read through the fork names the parent as repo, while its commit is the fork's, so a " +
			"result recorded at that commit stands at it. Each result also carries check_words_moved, " +
			"true where neither its check_sha256 nor its check_version is the check's now, and the check's block differs from the block recorded at that version " +
			"in more than its branches attribute, or no block is recorded there, " +
			"retracted where a retraction stands against it, which makes it no evidence, and supersession where " +
			"an explanation names an earlier measurement. Both measurements remain readable. A check CI proves carries ci, " +
			"read from that check run in legacy mode and from Dispatch's CI record in event mode, at the head of each open pull request of " +
			"the issue, each in that pull request's own repository, or with none open at the final head of the " +
			"newest merged one. One that carries ci_repo is read at the heads of the issue's pull requests in " +
			"that repository alone, compared without case: the head of each open one there, or with none open " +
			"there the final head of the one that merged last there; those heads alone are what it is compared " +
			"with and its subjects, and Dispatch reads no check run of another repository for it. " +
			checkkit.WholeCIJobAbsentText +
			"An agent's record for a verified absent job counts only at the repository and commit Dispatch verified; " +
			"it has no ci member at that head, and a later counted run takes precedence. ci is the read " +
			"of the open pull request of the highest number among its heads, each subject carries " +
			"the read at its own head, and a result is derived from the run at each head on every read, standing at " +
			"the head it was read at. Dispatch stores no such result. Its id is ci-run:<check run id>, with the ids joined by + where runs of several names decide the check, " +
			"its role is ci, its actor is {kind: github_app, id: <the App's slug>} and its session is empty. run names the run, commit_sha is the head and created_at the run's completion. " +
			"observed gives the conclusion, the first " + core.RouteDescriptionNumbers.Sprintf("%d", checkkit.CiObservedOutputRunes) + " runes of the output's title and summary, and the run's URL, one per line. The counts are 0, screenshots is empty and there is no event_seq. " +
			"ci_unread is true on a check while its ci, or the read at any of its subjects, " +
			"has state unread, whatever pass_stands answers; with at, the CI of that commit counts in each repository, and that of another commit does not. Any " +
			"other check carries no ci_unread. One selection decides each check at each head, as the check-state settler " +
			"and the merge bot gate decide it: in legacy mode from the listener's CI record, and in event mode from " +
			"Dispatch's CI record, which only the CI lane's events write " +
			"(GitHub's check_run, check_suite, workflow_run and workflow_job deliveries, Dispatch's repairs of " +
			"them and the backfill) when event serving is enabled. In event mode the read sends GitHub no request for CI; " +
			"in legacy mode it reads each head's check runs from GitHub and each GitHub Actions suite's facts from the listener's record. In event mode a run Dispatch writes itself is " +
			"never CI evidence: the merge window's own runs, legion-verdict by the verdict App where the server " +
			"names one, and the merge window's approval check by its App where the server names both. A run " +
			"of a name counts only by the CI App of that name: " +
			"the App that the repository's .dispatch/ci-checks.yaml names for the name under apps, else the " +
			"file's app_id, else GitHub Actions (App 15368); a run of that name by any other App proves nothing. " +
			"The run of the check's own name decides where the head holds one; else each name that the file's " +
			"checks member maps the check's name to must pass at that head, and a mapped name with no run there " +
			"reads absent, never not_completed; else the check reads absent. The file's version is the one that " +
			"the newest import of the repository's default branch found, and Dispatch keeps each version, so a " +
			"check resolves the same at a head before and after a rename. An entry of checks names only check " +
			"runs that each prove the old name, never a roll-up of other jobs and never a packed leg whose tests " +
			"move from run to run. Of the runs of GitHub Actions, only those that GitHub counts for the pull " +
			"request count: a run of a suite whose workflow event is push, pull_request, pull_request_review, " +
			"pull_request_target, deployment or deployment_status, or is not known. A run of another event, such " +
			"as workflow_dispatch, decides nothing, unless the file's workflows member names its workflow file for " +
			"the name: then only the runs of that workflow count for the name, at every head and whatever their " +
			"event. A skipped run counts for nothing, so it never replaces a run of its name. A run of ci-ok's " +
			"(named ci-ok, or ci-ok (<why>)) that started at or after " + checkkit.CiOKEvidenceEndText + ", or carries no " +
			"started_at, counts for nothing, and a check with no earlier run of ci-ok's reads case absent: a " +
			"check names the job or the test target that proves it, and ci-ok, which judges every job of its " +
			"run, names neither. Within one suite, a " +
			"run whose start, end and conclusion equal those of a run of its name with a lower id (GitHub's copy " +
			"of a job that a partial re-run did not run) counts for nothing, where the suite's recorded attempts " +
			"allow it: c such runs, the first in attempt s, are one job's run and its copies only where no other " +
			"run of the name, skipped or not, starts in attempts s+1 to s+c-1, else they are two jobs and none " +
			"is dropped; runs that all concluded alike decide; " +
			"else, where the suite holds one job of the name, its newest recorded attempt decides. Runs of an " +
			"App other than GitHub Actions have no workflow run, so the name's latest counting run across " +
			"its suites decides them. Where the " +
			"counting runs stand in suites of one workflow file, the newest suite by id and the suite of the name's " +
			"latest run that did not conclude skipped, a copy included, are read, and one outcome of the two " +
			"decides. Else ci reads no_result for the case ambiguous, and its detail names each run and the " +
			"recovery: for runs of two or more workflow files, a workflows entry for the name in a pull request of " +
			"that repository; for two or more runs of the name in one attempt of one suite, distinct job names or " +
			"a new head; where earlier attempts of the suite are not recorded, a new head; for two suites of one " +
			"workflow file that give two outcomes, a re-run of the job in the newest workflow run or a new head. " +
			"In legacy mode, where the listener's record lacks " +
			"the facts of a GitHub Actions suite that the check needs, ci reads unread for read_failed, and " +
			"at an open pull request's current head where GitHub lists a GitHub Actions run whose " +
			"check suite holds no run in that record, a writer's read asks the CI reconcile for a whole read of " +
			"the head (pull_request_heads.ci_read_whole_sha); a read-only caller's read asks none. In event mode, a name a gap of the " +
			"record touches (two completed states of a run that no read of GitHub settled, a delivery the CI lane " +
			"carried without its body, an expired copy whose repair is unreadable, a check suite whose completion, " +
			"workflow run, attempts or runs the record lacks, a fact made before the CI lane's latest activation " +
			"that no backfill read since covered, or no activation of the lane, or its suspension, which touches " +
			"every name) reads unread for read_failed whatever its runs say, " +
			"and its detail names the gap, where a gap of a suite the record knows touches only a name whose CI " +
			"App is that suite's App; so does every name at a head the record holds no row of, or only commit " +
			"statuses of, and a name whose GitHub Actions suite's facts the record lacks. So in event mode a run that " +
			"has not concluded reads unread for read_failed, not no_result for not_completed, while its check suite has " +
			"not completed, and no_result for not_completed, its detail naming the run, once the suite's completion " +
			"reaches the record before the run's own. A name the record " +
			"holds a commit status of and no check run of reads unread for read_failed, since a commit status " +
			"proves no check: a status never decides a check, and no gap a status alone holds keeps a check run " +
			"from deciding one. ci's line, on " +
			"the check and on each subject, marks each run of consecutive " +
			"dropped words with one … in its place. A check takes these reads only at the heads of the pull requests " +
			"it applies to. Where Dispatch holds no head of " +
			"the issue, or none in the check's ci_repo where it carries one (the case no_head), ci names no " +
			"commit, and names the check's ci_repo as repo where the check carries one. at=<commit> compares the " +
			"checks with that one commit, " + commitid.Words + " (400 INVALID_QUERY " +
			"otherwise), and a check CI proves is then read at that commit too, in each repository where it heads " +
			"an open or a merged pull request of the issue (in the check's ci_repo alone where it carries one), and " +
			"carries as ci the read at the first head that commit is " +
			"(pass_stands, not ci, is the verdict at that commit), " +
			"or where the commit is none of its heads no_result for the case " +
			"not_derived_at, whose commit is that commit and whose detail names each head the check is derived at " +
			"and no other, and where the check's pull requests hold no open or merged head at all no_result for the " +
			"case no_head: either way Dispatch reads no check run at that commit. " +
			"results=standing keeps each check's newest result and the evidence its state uses, with result_count, the " +
			"number of all its results. check=<block id> answers just that check with all its results, or no checks when " +
			"the document holds no check of that id. comparisons=none, which needs results=standing, empties compared_with " +
			"and leaves out the subjects of pass_stands, and changes neither pass_stands.answer nor ci_unread. results and " +
			"check together, an empty check, and comparisons without results are 400 INVALID_QUERY. at goes with each of " +
			"these forms. limit 1 to 200 (default 50) and offset; " +
			"an issue with no Verification document answers no checks. A caller that sent " +
			"Dispatch-Trees: 1 is also given each check's text_tree, its whole content as the tree a reader is shown, " +
			"links and references kept, and each result's observed_tree, the tree its observed text is shown as. " +
			"Each check carries repo, the repository of its own issue as the read resolves it (the issue's own " +
			"repository, the nearest one above it, or its project's default), which a basis of that repository does " +
			"not name, so a client reads it here in place of a read of the issue. A result that another issue records " +
			"against the check does not change it. repo is absent where the issue resolves to no repository and where " +
			"that resolve did not answer. " +
			"404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueChecksV2,
		Resource: "checks", Kind: core.KindCollectionForAPI,
		Query:        issueChecksV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: issueChecksV2{}},
		AbsentFields: asof.CheckFields("/items/*"),
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(core.ListRefusals(documentkit.IssueMissingRefusal, issueChecksAtRefusal, issueChecksFormsRefusal, core.FormNotServedAtACutRefusal,
			apicode.Refusal{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			apicode.Refusal{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured})...)...),
		RefusalForm: core.RefusalProblem,
	}
})
