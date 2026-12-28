package api

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/checks", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  declaredRead("GET /api/v1/issues/{key}/results"),
		Description: "The checks of the issue's Verification document in document order, each with its attributes " +
			"(ci_repo, repository applicability for ordinary and CI-derived checks, owner/repo, served as written and absent " +
			"where the block names none), serves (the references of the statements its " +
			"block's serves attribute names, each as the block writes it, in the block's order; absent where the block " +
			"names none), its text - a link's text, never its target, and each dispatch:// address as written - the version " +
			"its words last changed in and their digest, and results, the results recorded against it from any issue, " +
			"newest first by when the recording transaction began. Each check carries compared_with, the commits and " +
			"branches listed for the check: for a before_merge check, the pull request heads Dispatch holds " +
			"for the issue. applicability is applicable or excluded; only an applicable head can decide standing, and the inventory can show heads that do not decide it. " +
			"An older server can omit applicability. Absence does not say whether an inventory entry applies; use the separately reported subject and its pull request identity. The field is absent on branch and named commit bases. A head has merged true " +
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
			"With ci_repo, a result of another repository does not count, even at the same commit. Missing applicable heads " +
			"or invalid nonempty scope do not fall back to the issue's repository. Without at, an invalid nonempty ci_repo has no comparison bases. It produces no pass, and the check gate still requires it rather than dropping it. A blank ci_repo retains " +
			"all unscoped required-head obligations. Ordinary checks derive no CI result. " +
			"Where that list is empty the check carries compared_nothing: no_pull_request (the check's issue holds no pull request), no_repository (the issue " +
			"resolves to no repository), repository_unreadable (Dispatch's GitHub App cannot read the repository), " +
			"read_failed (a read Dispatch makes did not answer), not_merged (an after_merge check whose issue " +
			"Dispatch holds no attributed or linked merge into a default branch), " +
			"or no_pull_request_on_branches (there are no applicable heads). With that reason, pass_stands answers no. A check can have that reason in pass_stands while its inventory is not empty. " +
			checkApplicabilityDescription +
			"Without at, only heads on branches no check names can determine the standing of a before_merge check without branches. A check with branches lists and applies only to matching heads. A branch name in branches matches in every repository " +
			"of the issue; `<owner>/<repo>:<branch>` matches only in that repository. Repository names ignore case. " +
			"Branch names match exactly. Each check carries " +
			"pass_stands, yes with the roles whose passes stand, and no_role true where a pass of a session that held " +
			"no role of its recording issue stands, which roles never names as an empty role; no; or unknown. A " +
			"before_merge check compared " +
			"with pull request heads names its subjects, the heads a pass must stand at: the head of each open pull " +
			"request the check applies to, or with none open the final head of the newest applicable merge, the one that merged " +
			"last. Its state comes from eligible results at that commit: yes, no for fail or no_result, " +
			"or unknown for pass_and_fail (a pass and a fail there) or " +
			"read_failed (a check CI proves whose check runs at that head could not be read). A pass of the check " +
			"stands only where one stands at each subject; where Dispatch cannot tell which merged pull request " +
			"merged last, it names no subject and answers unknown for read_failed. A before_merge check whose " +
			"heads a failed discovery of a result commit's pull requests could add to also answers unknown for " +
			"read_failed, whatever its subjects answer, except a subject holding a pass and a fail keeps " +
			"pass_and_fail; each subject keeps its own state. An excluded result on a known pull request head reads other_commit. Results Dispatch could not place read unknown for " +
			"read_failed, except a result of an unreadable linked repository keeps repository_unreadable. " +
			"For a branch check with no known eligible merge, a failed discovery in a repository used for " +
			"merge selection leaves every result and pass_stands unknown for read_failed, except that " +
			"an unreadable linked repository keeps repository_unreadable. An after_merge check gives " +
			"compared_nothing read_failed instead of not_merged in this case. An after_merge check scoped " +
			"with ci_repo uses only its named repository. A default_branch check scoped to the issue's own " +
			"repository counts only that repository's merges and failed discoveries. " +
			"With a known merge, only results of a repository whose discovery failed become unknown for " +
			"read_failed, while other repositories' results and checks with none in the failed repository keep " +
			"their answers, and pass_stands follows the newest deciding result unless a newer unknown precedes " +
			"it (not_placed). A result left unknown for read_failed by a failed discovery names a linked " +
			"repository in repo only where the result is of that repository and its discovery failed, " +
			"and names none for the issue's own repository. " +
			"Each result carries commit_stands " +
			"(at_basis, other_commit, or unknown). A result whose commit the record took to be of a linked " +
			"repository is decided by that repository: a before_merge one by the pull request heads compared with, and " +
			"an after_merge or default_branch one by that repository's default branch and required merge. " +
			"A linked basis, or an other_commit or unknown answer decided there, names that repository as repo, so a reader can " +
			"tell it from the issue's own repository, which carries none. When Dispatch represents a fork's pull request through its parent, repo names that parent and head_repo names the fork that owns commit. " +
			"No head_repo is supplied when Dispatch does not record a separate head repository. Each result also carries check_words_moved, " +
			"and retracted where a " +
			"retraction stands against it, which makes it no evidence. A check CI proves reads its job from GitHub in legacy mode " +
			"and from Dispatch's CI record in event mode. Its subjects are the applicable open heads, or the final head " +
			"of the last applicable merge if none is open. A check that carries ci_repo reads no runs in another repository. " +
			"The compared_with list may include more heads than the subjects. " +
			wholeCIJobAbsentText +
			"An agent's record for a verified absent job counts only at the repository and commit Dispatch verified; " +
			"it has no ci member at that head, and a later counted run takes precedence. ci is the read " +
			"of the open pull request of the highest number among its heads, each subject carries " +
			"the read at its own head, and a result is derived from the run at each head on every read, standing at " +
			"the head it was read at. One selection decides each check at each head, as the check-state settler " +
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
			"(named ci-ok, or ci-ok (<why>)) that started at or after " + ciOKEvidenceEndText + ", or carries no " +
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
			"otherwise). Give at_repo=owner/repo with at to limit stored and CI evidence to that repository; the named basis includes it. Malformed query encoding, a repeated or invalid at_repo, or at_repo without at returns 400 INVALID_QUERY. " +
			"A check CI proves is then read at that commit too, in each repository where it heads " +
			"an open or a merged pull request of the issue (in the check's ci_repo alone where it carries one), and " +
			"carries as ci the read at the first head that commit is " +
			"(pass_stands, not ci, is the verdict at that commit), " +
			"or where the commit is none of its heads no_result for the case " +
			"not_derived_at, whose commit is that commit and whose detail names each head the check is derived at " +
			"and no other, and where the check's pull requests hold no open or merged head at all no_result for the " +
			"case no_head: either way Dispatch reads no check run at that commit. limit 1 to 200 (default 50) and offset; " +
			"an issue with no Verification document answers no checks. A caller that sent " +
			"Dispatch-Trees: 1 is also given each check's text_tree, its whole content as the tree a reader is shown, " +
			"links and references kept, and each result's observed_tree, the tree its observed text is shown as. " +
			"Each check carries repo, the repository of its own issue as the read resolves it (the issue's own " +
			"repository, the nearest one above it, or its project's default), which a basis of that repository does " +
			"not name, so a client reads it here in place of a read of the issue. A result that another issue records " +
			"against the check does not change it. repo is absent where the issue resolves to no repository and where " +
			"that resolve did not answer. " +
			"404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueChecksV2,
		Resource: "checks", Kind: kindCollection,
		Query:    issueChecksV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueChecksV2{}},
		Refusals: documentRefusals(listRefusals(issueMissingRefusal)...),
	}
})
