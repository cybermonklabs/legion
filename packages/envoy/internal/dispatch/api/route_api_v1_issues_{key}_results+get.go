package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const resultsCurrencyClientVersion = "17.1.0"

var ciObservedOutputRunesText = routeDescriptionNumbers.Sprintf("%d", ciObservedOutputRunes)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/results",
	Auth:    authAny,
	Description: "The checks of the issue's Verification document in document order, as {issue, verification_artifact_id, checks}. " +
		"Each check carries its attributes (when, surface, run, negative_control, ci_check, ci_repo, subject, program) and its branches as a list if named. " +
		"ci_repo, repository applicability for ordinary and CI-derived checks (owner/repo), is served as written and absent where the block names none. " +
		"Each serves reference appears as the block writes it, in the block's order. The field is absent where the block names none. " +
		"The check carries the version its words last changed in, their digest, and every result recorded against it from any issue. " +
		"The check's text drops every word that writes a URL with a scheme, including bare URLs and autolinks. It keeps dispatch:// addresses as written. " +
		"Other Markdown links keep their text and lose their targets. Dispatch-Trees: 1 also returns text_tree for the check and observed_tree for each result, with links and references kept. " +
		"Results come newest first by created_at (when the recording transaction began), then by id descending. A client reading one result per check reads the first. " +
		"Results recorded in overlapping transactions can appear in either order. " +
		"Each check carries compared_with, the commits and branches it compares with. " +
		"For before_merge, the available bases are stored open and merged pull request heads attributed to the issue or named in its external links (https://github.com/<owner>/<repo>/pull/<n>). " +
		"Each basis carries {kind: pull_request, commit, pull_request, merged, learned_at: {at, kind}}. " +
		"A merged basis contains the final head. learned_at uses the later of checked_at (read_at) and the update time from the latest pull request webhook (updated_at). " +
		"A pull request linked in another repository also names that repository as repo (owner/name), to distinguish pull requests with the same number. " +
		"Without ?at=, a before_merge check with branches compares only with matching heads. A branch name matches in every repository of the issue; `<owner>/<repo>:<branch>` matches only in that repository. Repository names ignore case. Branch names match exactly. " +
		"If branch filtering leaves no heads, compared_nothing and pass_stands.reason are no_pull_request_on_branches. Repository scope is applied first: an empty ci_repo scope keeps no_pull_request_or_branch, repository_unreadable or read_failed instead. " +
		"A part is a pull request that matches any check's branches in the Verification document, in that check's ci_repo repository where it names one. A before_merge check without branches compares with nothing while any part is open; one that carries ci_repo is a check of that repository alone, and compares with nothing only while a part of that repository is open. " +
		"It returns compared_nothing and pass_stands.reason of not_yet_due, pass_stands.answer of no, no subjects, and no derived CI result. " +
		"Once it is due, a before_merge check without branches uses all the issue's heads, or that repository's heads alone where it carries ci_repo. " +
		"An after_merge check compares with branches only once the issue has an attributed or linked merge; the branch and merge rules are below. " +
		"A default_branch check compares with the default branch alone. " +
		"Other compared_nothing reasons are no_pull_request_or_branch (no repository or no pull request), repository_unreadable (the App cannot read the repository), read_failed and not_merged. " +
		"Each check carries pass_stands {answer, roles, no_role, reason, subjects}. The answer is yes, no or unknown. " +
		"A pass stands when its result matches a basis, keeps the check's words, and has no retraction. " +
		"The answer is unknown if Dispatch cannot read the repository and has no comparison basis. A check CI proves with no subjects answers unknown (read_failed) if its CI is unread. " +
		"A before_merge check whose heads a failed discovery of a result commit's pull requests in this read (below) could add to also answers unknown for read_failed, whatever its subjects answer, except where a subject holds a pass and a fail at its commit, which stays unknown for pass_and_fail, each subject keeping its own state, and each of its results at a commit no basis names stands unknown for read_failed, except a result of a repository the issue links a pull request in that Dispatch's GitHub App cannot see, which stands unknown for repository_unreadable. " +
		"For a check that names branches, such a failed discovery answers read_failed in place of no_pull_request_on_branches, since the head it missed could be on those branches; a check not yet due on the heads Dispatch did read stays not_yet_due. " +
		"For an after_merge or default_branch check with no known merge in any repository, a failed discovery in any repository leaves every result and pass_stands unknown for read_failed, also where the check holds no result, except a result of an unreadable linked repository keeps repository_unreadable; the check keeps every basis it would name, and an after_merge check, which names none then, carries compared_nothing read_failed in place of not_merged. " +
		"With a known merge, only results of a repository whose discovery failed become unknown for read_failed, while other repositories' results and checks with none in the failed repository keep their answers, and pass_stands follows the newest deciding result unless a newer unknown precedes it (not_placed). " +
		"A result left unknown for read_failed by a failed discovery names a linked repository in repo only where the result is of that repository and its discovery failed, and names none for the issue's own repository. " +
		"For a due before_merge check, all open heads in scope are subjects. If none are open, the only subject is the final head of the last pull request in scope to merge. " +
		"If Dispatch cannot order the merges, the check has no subject and reads unknown (read_failed). " +
		"Each subject carries {basis, answer, reason, roles, no_role, results, ci}. Results at other commits never decide its state. " +
		"A subject reads yes for a pass, no for fail or no_result, or unknown for pass_and_fail or read_failed. Its results are the IDs that decide that state. " +
		"A pass stands only when one stands at every subject. roles lists the roles whose passes stand at each subject. no_role is true only if each subject has a standing pass from a session with no role. " +
		"roles never includes an empty role. An unknown answer takes the reason pass_and_fail when a subject holds a pass and a fail. " +
		"Each result's commit_stands is at_basis with the matched basis, other_commit, or unknown with a reason (repository_unreadable or read_failed). " +
		"For a branch basis, the branch must carry the commit. An at_basis decision names the linked repository on the basis if it matches there, whether that basis is a pull request head or a branch. " +
		"An other_commit or unknown decision by a linked repository names that repository in commit_stands.repo. " +
		"check_words_moved is true when both the result's check_sha256 and check_version differ from the check's current digest and version. " +
		"A change in how Dispatch renders the text can change its digest without changing the version. The result carries its own check_version. " +
		"A retracted result carries retracted {reason, actor, created_at} and does not count. " +
		"With no ?at=, results also carry legacy currency (current or older) where applicable, for clients older than pi-envoy " + resultsCurrencyClientVersion + ". Use commit_stands, check_words_moved and retracted instead. " +
		"A check CI proves is a before_merge check whose ci_check names a GitHub check run other than merge-bot or merge-window, with no run, a negative_control, and no recorded result. " +
		"Without ?at=, Dispatch reads that run at each subject in the pull request's own repository. A not-yet-due check on that read has no CI or pull-request line. " +
		"A check that carries ci_repo is read at the heads of the issue's pull requests in that repository alone, compared without case, narrowed by branches without ?at=: the head of each open one in scope, or with none open in scope the final head of the one that merged last in scope. " +
		"Those heads alone are what it is compared with and its subjects, and Dispatch reads no check run of another repository for it. " +
		"So a part open in another repository does not hold it back. " +
		"The check's ci {run, state, case, detail, line, commit, repo, result} then describes the highest-numbered open subject or the sole merged subject. " +
		"Each subject carries its own CI read. state is pass, fail, no_result or unread. " +
		"case is a GitHub conclusion (including success, failure, timed_out, action_required, startup_failure, stale, neutral, skipped and cancelled) or not_completed, absent, no_head, not_derived_at, read_failed or github_unreadable. " +
		"absent means the head has no run of that name, or the run is ci-ok's (named ci-ok, or ci-ok (<why>)) and started at or after " + ciOKEvidenceEndText + " or carries no started_at: from then ci-ok proves no check, whatever its conclusion, since a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither. Of a head's runs of ci-ok's, the newest that started before then decides, whatever later run of the name the head holds, and derives as any other run. " +
		"read_failed means that Dispatch could not order the merges, in the check's ci_repo where it carries one, and read no head, or that the credit of the head's pull request is unproven (below). Both read_failed and github_unreadable have state unread. " +
		"no_head means Dispatch holds no open or merged pull request head of the issue, or none in the check's ci_repo where it carries one; ci then names no commit, and names that ci_repo as repo where the check carries one. " +
		"detail names the case and includes GitHub's answer if GitHub could not be read. line is the pull-request body line for the check, with one … in place of each run of consecutive dropped words. " +
		"commit and repo identify the head, and result names the derived result for a pass or fail. " +
		"A derived result is stored nowhere. It carries id ci-run:<check run id>, role ci, actor {kind: github_app, id: the App slug}, session \"\", verdict pass or fail, " +
		"commit_sha of the head, created_at of the run's completion, the check's check_sha256, and no event_seq. Its observed text gives the conclusion, output title and summary (limited to " + ciObservedOutputRunesText + " runes), and URL, one per line. " +
		"Dispatch compares it like a recorded result. It stands at the head where Dispatch read the run. " +
		"?at=<commit> replaces compared_with for every check with {kind: named, commit}. It ignores branches and whether a part is open. " +
		"A before_merge check has no subjects on that read. It answers as a subject at the named commit would: no for fail or no_result, or unknown for pass_and_fail or read_failed. " +
		"Dispatch makes GitHub reads only for checks CI proves. It reads every open head of the issue, or the final head of the last pull request to merge if none is open, of the check's ci_repo alone where it carries one. " +
		"It also reads the named commit in each repository where it heads an open or merged pull request of the issue, in the check's ci_repo alone where it carries one. Only derived results at the named commit count there. " +
		"ci gives the first matching head's read. Use pass_stands for the verdict: a fail or a failed read at the named commit in any of those repositories prevents yes. " +
		"If Dispatch reads heads but none match, ci answers no_result for not_derived_at, with the named commit, no repo and a detail that lists the heads read and no other. " +
		"If the check's pull requests hold no head to read at all, ci answers no_result for no_head. Neither case reads a run at the named commit. " +
		"A value that is not " + commitid.Words + ", is 400 INVALID_QUERY. An issue with no Verification document answers no checks." +
		"\n\n" +
		"dispatch results prints every result, including its observation. The --brief option can shorten " +
		"readings that do not stand at a compared commit.\n\n" +
		"A named commit read has no required heads. A before_merge check still needs a standing pass and no " +
		"standing fail at that commit.\n\n" +
		"Each check names its comparison bases in compared_with. If there are none, compared_nothing explains " +
		"why. Each basis is named, pull_request or branch and can include repo, commit, branch, merge_commit, " +
		"pull_request and learned_at. Only a linked basis carries repo. A branch's merge_commit is the merge a " +
		"result must hold on that branch.\n\n" +
		"An ordinary or CI-derived check carrying ci_repo applies only to that repository's actual heads " +
		"and branches, including the merge required on each branch. Invalid nonempty scope or missing " +
		"applicable heads never falls back to the issue's repository. A result of another repository never " +
		"counts, even at the same SHA. Blank scope preserves every unscoped required-head obligation. " +
		"A branch check whose ci_repo names the issue's own repository counts only that repository's " +
		"merges and failed discoveries. Ordinary checks derive no CI result.\n\n" +
		"A result can stand only at a head in the repository that holds the result. For a due before_merge " +
		"check, Dispatch selects required heads across the repositories and branches in scope as above. " +
		"If any pull request in scope is open, every open head in scope is required and merged heads " +
		"are only comparison bases. Otherwise, only the last merged pull request's final head in scope is required.\n\n" +
		"Dispatch uses merge time and then pull request number to select the last merge. If Dispatch cannot " +
		"learn a needed merge time, the merged set has no known order and the check reads unknown.\n\n" +
		"An external GitHub pull request link can add an open or merged head in a repository other than the " +
		"issue's own. Dispatch matches the link by repository and pull request number. The basis uses the " +
		"current stored head and names the linked repository in repo. An unmerged closed pull request is not " +
		"a basis.\n\n" +
		"Dispatch accepts GitHub pull request links with an owner that matches " + refs.GitHubOwnerPattern + ". " +
		"The repository name accepts letters, digits, " +
		"periods, hyphens and underscores, but cannot be . or ... Links in the issue's own repository do not " +
		"add a basis. Attribution alone selects pull requests in that repository.\n\n" +
		"An after_merge check compares with nothing (not_merged) until the issue has an attributed or linked " +
		"merge, unless a failed discovery leaves it read_failed (below). In each repository it names the base branch of the last merge. It names the default branch " +
		"with a merge only if work reached that branch directly or via an integration branch. Dispatch " +
		"selects the newest recorded integration landing whose final head contains the work's merge. Each " +
		"branch names the merge required there when known. If only linked work merged, Dispatch names the " +
		"issue's own default branch without a merge. No result in the issue's own repository can count there. " +
		"If Dispatch cannot order the merges, it lists possible branches without guessing their merges. A " +
		"result on one of those branches reads unknown.\n\n" +
		"A default_branch check names only the default branch of each applicable repository. When the work " +
		"has no merge, any commit on that branch can count unless a discovery failed (below). Once any attributed or linked work merged, a " +
		"result must contain the work's merge on its repository's default branch. A known absent merge cannot " +
		"count. If Dispatch cannot determine the required merge, it cannot place a result on that branch.\n\n" +
		"If the branch carries the commit but the required merge is unknown, commit_stands.answer is " +
		"unknown unless another branch places the result.\n\n" +
		"A branch check lists its own bases and those of repositories with linked merged work, even before " +
		"any result names a linked commit. Each linked basis names its repository in repo. Each result uses " +
		"only the bases in its own repository: the linked repository that GitHub showed to hold its commit " +
		"when the result was recorded, where there is one, and else the issue's own repository. This rule " +
		"also applies to before_merge results.\n\n" +
		"compared_nothing gives the reason a check has no bases. no_pull_request_or_branch means there is no " +
		"basis to compare. repository_unreadable means the App cannot read the repository and Dispatch has no " +
		"usable branch basis. read_failed means a Dispatch read failed. not_merged means an after_merge check " +
		"has no attributed or linked merge.\n\n" +
		"read_failed means that Dispatch could not learn a fact an answer rests on: a GitHub read failed or " +
		"could not be made (GitHub's error, a refusal, a rate limit, a missing App key, a failed token mint, an " +
		"answer past Dispatch's bounds or one it could not decode, or the read's GitHub deadline, below), a read " +
		"of Dispatch's own rows failed, a pull request's credit to an issue is unproven or could not be read " +
		"whole (below), a merged pull request lacks its time of merge, its base branch or its merge commit, or " +
		"an earlier read's failure still holds for a while, such as GitHub's refusal of a pull request, its " +
		"repository or its history, or a writer's lookup of the same commit's pull requests on the same server " +
		"that failed for a cause other than the read's GitHub deadline alone.\n\n" +
		"For a branch basis, the commit must be on the branch and meet its merge requirement. A commit holds " +
		"a merge if that merge is an ancestor or the same commit. Branch membership alone does not place a " +
		"result if a required merge is unknown or absent.\n\n" +
		"A yes that Dispatch has stored, that a branch carries a commit or that a commit holds a merge, does " +
		"not expire and stays usable without App access. If a needed read fails, the commit is unknown. For " +
		"an earlier after_merge branch only, a non-rate-limit 403 or a 404 means the branch does not carry the " +
		"commit. Dispatch can then use the default branch. Other failures, including rate limits and server " +
		"errors, leave the answer unknown if no branch places the commit. GitHub's 422 not_available to a " +
		"compare read (a diff too long to generate) is no failure but its answer that the branch does not carry the " +
		"commit, as ahead is, so where no other branch carries the commit the result reads other_commit, not unknown.\n\n" +
		"The same 422 not_available answer to the read of whether a commit holds a merge is likewise GitHub's " +
		"answer that the commit does not hold the merge, not an unknown.\n\n" +
		"If the issue resolves to no repository, an unmatched result reads other_commit unless it is a " +
		"before_merge result with a stored linked repository. A before_merge result assigned to a linked " +
		"repository is unknown if the App cannot read that repository. If it is readable and no head matches, " +
		"the result reads other_commit, unless a failed discovery leaves it unknown (below). A branch check uses " +
		"that repository's branches. An other_commit or unknown result includes repo for a linked repository " +
		"and omits it for the issue's own. An at_basis result names a linked repository in basis.\n\n" +
		"pass_stands gives the verdict and, where applicable, its roles, deciding result IDs, commit and " +
		"reason.\n\n" +
		"A before_merge check needs a standing pass and no standing fail at every required head. A pass on " +
		"one head does not cancel a fail on another. A head with both verdicts reads unknown with reason " +
		"pass_and_fail until one no longer counts. An unreadable head or CI read leaves the answer unknown if " +
		"it could still change the verdict. If compared_nothing is no_pull_request_or_branch, the check reads " +
		"no.\n\n" +
		"For a branch check that does not read a live deploy, the first result that counts in newest-first " +
		"order selects the deciding commit. If both verdicts count there, pass_stands is unknown with reason " +
		"pass_and_fail and names the newest of each. A fail alone gives no with reason fail. Passes alone " +
		"give yes and list distinct roles. An earlier result in the list that Dispatch cannot place gives " +
		"unknown with reason not_placed. Dispatch skips results known to be at another commit. If none " +
		"remains, it gives no with reason no_result.\n\n" +
		"A production or graph check with when set to after_merge or default_branch reads its program's " +
		"current deploy in its declared repository, or the issue's repository when unscoped. Only results " +
		"for that build recorded at or after its deploy time count. A named " +
		"program selects that program alone. An unnamed check selects the only deployed program if there is " +
		"one. Several deployed programs without a selection give unknown with reason program_not_named. No " +
		"current deploy gives unknown with reason no_deploy. A deploy that does not hold the required merge " +
		"gives unknown with reason deploy_not_merged. No qualifying observation gives unknown with reason " +
		"no_result_from_deploy. pass_stands.deploy lists the program, commit and deploy time. not_counted " +
		"explains why the wrong build or a result before that deploy does not count. A named commit read does " +
		"not consult today's deploy.\n\n" +
		"currency is a compatibility field for dispatch clients older than pi-envoy " + resultsCurrencyClientVersion + ". A result at a " +
		"matching basis with unchanged check words, no retraction and no not_counted reason has currency " +
		"current. A result at another commit or at a matching basis with changed check words has currency " +
		"older.\n\n" +
		"Dispatch omits currency in other cases, including an unknown commit, a retracted result at its basis " +
		"with unchanged words, and every named commit read. Older clients print unknown when currency is " +
		"absent.\n\n" +
		"Dispatch will remove the field when no client older than pi-envoy " + resultsCurrencyClientVersion + " remains in use.\n\n" +
		"On a Dispatch that holds a GitHub App, a read at the present time can look up in GitHub the pull " +
		"requests of a before_merge result's commit that no basis of its check names, in the result's " +
		"repository (above), unless the App cannot see that repository. This can place a result at a pull " +
		"request that opened after the result was recorded, or whose webhook Dispatch missed. A writer's read " +
		"stores what it learns, and a read-only caller's read uses it for its own request alone. The lookup is " +
		"a failed discovery where the read of the repository fails for a reason other than the App not seeing " +
		"it, the read of the commit's pull requests fails, GitHub's or that of Dispatch's own rows inside it, " +
		"the read of the pull request heads Dispatch holds at the commit fails, an earlier failed lookup of the " +
		"commit still holds, or an open or merged pull request at the commit, or one GitHub names for the " +
		"commit whose head is another commit, has a credit Dispatch could not read whole and credits another " +
		"issue or none. How each check then reads is in the first paragraph above.\n\n" +
		"Dispatch counts the credit of some pull request heads and merges it holds as unproven, such as a " +
		"credit that rests on a list of the pull request's commits that GitHub cut short. On a Dispatch that " +
		"holds a GitHub App, a read at the present time can read such a pull request again to prove its " +
		"credit: a writer's read stores what it learns, and a read-only caller's read uses it for its own " +
		"request alone. A credit still unproven reads not known: the head stays a basis, each result placed at " +
		"it reads unknown for read_failed, and so does the head where it is a subject; a CI subject at such a " +
		"head is unread with case read_failed; and an unproven merge can leave a branch check comparing with " +
		"nothing for read_failed. A read that names a commit (?at=) takes each stored credit as it stands.\n\n" +
		"Dispatch reads paged check runs once for each distinct repository and head, whichever checks read " +
		"that head, within one shared " +
		countWord(wholeDurationUnits(ciReadDeadline, time.Second)) + "-second " +
		"deadline. For each exact check run name, the highest run ID decides. Dispatch reads no check runs if " +
		"the issue has no check that CI proves.\n\n" +
		"A before_merge check that carries ci_repo is read at the heads of the issue's pull requests in that repository " +
		"alone. Dispatch compares the names without case and trims one trailing .git as GitHub does. On a " +
		"read without ?at=, branch filtering and part deferral apply as above; a part open in another repository " +
		"does not hold this check back. Each choice is made among the pull requests in scope alone: the " +
		"open heads there or, with none open there, the final head of the one that merged last there. If " +
		"Dispatch cannot order those merges, the check reads read_failed. Those heads alone are the check's " +
		"bases and required heads, and Dispatch reads no check run of another repository for it. A check " +
		"that carries no ci_repo reads across repositories, with the same branch filtering and part " +
		"deferral on a read without ?at=.\n\n" +
		"ci includes run, state, case, detail and line. Each required head has its own CI answer in the " +
		"check's subjects. The top-level ci describes the first selected head. With ?at= it describes the " +
		"first eligible head at that commit, in the repository the check's ci_repo names alone where it " +
		"names one. If none matches, ci gives no_result with case not_derived_at, the named commit, no repo " +
		"and a detail that lists the check's heads and no other. With no heads at all it gives " +
		"no_head instead. Dispatch reads no run at an unmatched commit. If several repositories have the " +
		"named head, Dispatch checks each. Use pass_stands for the combined verdict. A fail or a failed read " +
		"in any eligible repository prevents yes. A check that carries ci_repo is read at that commit in its " +
		"own repository alone, so a run of another repository there neither decides it nor keeps it from " +
		"yes. state is pass, fail, no_result or unread.\n\n" +
		"The run conclusion supplies case. success passes. failure, timed_out, action_required, " +
		"startup_failure, stale and unlisted completed conclusions fail. neutral, skipped, cancelled, " +
		"not_completed, absent, no_head and not_derived_at give no_result. The read classes a conclusion as " +
		"Dispatch's delivery measures do, which give each conclusion GitHub documents for a check run, a check " +
		"suite, a job and a workflow run one class: pass, fail, no result, cancelled or not completed. " +
		"github_unreadable gives unread for a missing App key, token mint failure, HTTP error, rate limit or " +
		"deadline.\n\n" +
		routeDescriptionNumbers.Sprintf("detail names the case in at most %d runes. For an HTTP refusal, it gives GitHub's status and any ",
			ciUnreadDetailRunes) +
		"JSON message, not the response body or token.\n\n" +
		"For pass or fail, line is - Check <id> (before_merge): <verdict> at <sha>, from CI run <name>. " +
		"<check words>. In other states it is - Check <id> (before_merge): CI run <name> has no result " +
		"(<case>). The line applies the same word and length rules as a recorded result. text can keep an " +
		"issue key that line drops. Dispatch joins retained run-name words with single spaces. If any word " +
		"must be removed, line uses the CI run the check names instead. ci_check and ci.run retain the name " +
		"rather than that replacement.\n\n" +
		"Each passing or failing head contributes a derived result. Its id is ci-run:<check run id>, role is " +
		"ci and actor is {kind: github_app, id: <app slug>}. session is empty. run names the run. surface, " +
		"negative_control and check_sha256 come from the check. commit_sha is the head and created_at is " +
		"completed_at. observed has the conclusion, up to " + ciObservedOutputRunesText + " runes of combined output title and summary, " +
		"and the URL on separate lines. Counts are zero, screenshots is [] and event_seq is absent. Dispatch " +
		"stores no derived result. The same comparison rules determine commit_stands and pass_stands for " +
		"recorded and derived results.\n\n" +
		"A check with ci_check that does not meet the CI rules, or already has a recorded result, reads as an " +
		"ordinary check.\n\n" +
		"Comparison uses the check's issue, not the recording issue. A child's pull request does not become a " +
		"basis for a parent's check because the child recorded a result. A push does not rewrite a recorded " +
		"result. The old head ceases to be its basis when the pull request advances, unless another eligible " +
		"basis still matches it.\n\n" +
		"A read at the present time that may ask GitHub, one on a Dispatch that holds a GitHub App, runs in one " +
		"of the API's " + countWord(resultsComputationConcurrency) + " results slots (resultsComputationConcurrency), " +
		"and waits while every slot is taken, until its caller stops waiting. It waits on no GitHub call past " +
		countInWords(wholeDurationUnits(resultsGitHubTimeout, time.Second), "second") + " after it starts to wait " +
		"for its slot (resultsGitHubTimeout), so its wait for the slot counts against them, and its read of the " +
		"check runs of all its heads ends sooner where its own " +
		countInWords(wholeDurationUnits(ciReadDeadline, time.Second), "second") + " (ciReadDeadline) end first. " +
		"A GitHub call the deadline cuts is a GitHub read that failed (above), so an answer that needed it reads " +
		"not known, with that failure as its cause, and the deadline leaves an answer that needed no GitHub call " +
		"as it would otherwise be. The read goes on and answers.\n\n" +
		"A Dispatch process keeps at most 88 GitHub calls of four of its parts in flight: its results reads, " +
		"the API's and the merge bot gate's, its job intake, its reconcile and its pull-request intake. The " +
		"bound is per process, not per installation, so two processes each keep their own, and it is below the " +
		"100 concurrent requests that GitHub's documentation of its secondary rate limits allows. On top of " +
		"the 88 comes every other GitHub call of the process: those of its other GitHub loops and of the " +
		"routes that call GitHub, the API's GitHub proxy among them. The token mints, the installation lookups " +
		"and the reads of an installation's grant, each POST /results read-through, and the checks that a " +
		"repository holds a commit, which the record route, its dry run and the deploy route make, are such calls.",
	Handler:   (*server).listCheckResults,
	Successor: successorIs(http.MethodGet, "/issues/{key}/checks"),
	Read: readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the checks of the Verification document's newest version at the cut, with the results and the retractions recorded by then. It reads nothing from GitHub and writes nothing. So it leaves out the GitHub currency of each check and result, and the result that CI derives (ci-run:…). At a cut, from as_of or from a token, ?at= is 400 " + contracts.DispatchAsOfNotServed + ". " + asOfTypelessVersionAtACut,
		WriteNote: "A read-only caller's read reads GitHub and stores nothing of what it read. A writer's read stores what it read from GitHub: the pull request heads of a result's commit, of each unproven head or merge of the issue it reads again, and of each merged row it refreshes because the row holds no time of merge or no merge commit (pull_request_heads), each with the marker of a whole read where its attribution is complete, the commit keys of the whole history where it read one, and the id, time and cause of the read where that read left it incomplete, or, for a pull request GitHub refused, the stamp of that refusal; the answers of its branch and holds compares (branch_commits, commit_holds); and, with the heads, the branch commits (branch_commits) and the attribution events (events) that come with them, the issue of a completely attributed head on the pull request's delivery row (delivery_pull_requests, followHeadIssue), the linked read that a stored open or merged head, or the refusal stamp of an open head no issue holds in a merge window's repository, makes due (pull_request_link_reads, unparkLinkedRead), and, for a head the write closes or reopens, the former heads of that pull request whose push is no later than the bound it sets (pull_request_former_heads, endHeadLifetime). " +
			"It also records, for every Dispatch process, each claim on a result commit's pull requests that it completed or settled (delivery.RecordCommitPullAnswered): it inserts or updates the pair's commit_pull_reads row. Each head it stores deletes the commit_pull_reads rows of the commit that head is at, in the head's own transaction (delivery.UpsertPullRequestHead). " +
			"Once its walk, and the keep pass of a read cut short, have recorded, a read that recorded any claim deletes the commit_pull_reads rows whose hold has ended and that no other transaction holds, in one statement (delivery.SweepCommitPullReads). " +
			"Three of its writes run on a context the request's end does not cancel, so they go on after the caller has left: each record the walk makes, for up to " + countInWords(wholeDurationUnits(recordAnsweredBound, time.Second), "second") + " (recordAnsweredBound); the keep pass of a read cut short (keepFetched), which for up to " + countInWords(wholeDurationUnits(keepFetchedBound, time.Second), "second") + " (keepFetchedBound) stores the answers its speculative reads had received whole and its walk had not applied, with their pull_request_heads, branch_commits, events, delivery_pull_requests, pull_request_link_reads, pull_request_former_heads and commit_pull_reads rows, under claims of its own, each record that pass makes running on its bound, not on a bound of its own; and the sweep of the ended holds (sweepAnswered), for up to " + countInWords(wholeDurationUnits(recordAnsweredBound, time.Second), "second") + " of its own (recordAnsweredBound). " +
			"Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context, and the check blocks are read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueCheckResults{}, Params: issueResultsQuery{},
	},
})
