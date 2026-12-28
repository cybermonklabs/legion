package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const resultsCurrencyClientVersion = "17.1.0"

var ciObservedOutputRunesText = routeDescriptionNumbers.Sprintf("%d", ciObservedOutputRunes)

var _ = declareRoute(routeDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/issues/{key}/results",
	Auth:         authAny,
	Sight:        sightPath,
	GitHubCaller: ResultsCaller,
	Description: "The checks of the issue's Verification document in document order, as {issue, verification_artifact_id, checks}. " +
		"Each check carries its attributes (when, surface, run, negative_control, ci_check, ci_repo, subject, program) and its branches as a list if named. " +
		"ci_repo, repository applicability for ordinary and CI-derived checks (owner/repo), is served as written and absent where the block names none. " +
		"Each serves reference appears as the block writes it, in the block's order. The field is absent where the block names none. " +
		"The check carries the version its words last changed in, their digest, and every result recorded against it from any issue. " +
		"Each check carries repo, the repository of its own issue as the read resolves it (the issue's own repository, the nearest one above it, or its project's default), which a basis of that repository does not name, so a client reads it here in place of a read of the issue. " +
		"A result that another issue records against the check does not change it. repo is absent where the issue resolves to no repository, where that resolve did not answer, and at a cut. " +
		"results=standing keeps each check's newest result and the evidence its state uses, with result_count for its complete history. " +
		"check=<block id> returns just that check with its complete history, or no checks when the ID is not in the document. Give at most one of results or check. " +
		"With results=standing, comparisons=none omits the list of comparison bases and per-subject evidence, without changing the overall result. " +
		"The check's text drops every word that writes a URL with a scheme, including bare URLs and autolinks. It keeps dispatch:// addresses as written. " +
		"Other Markdown links keep their text and lose their targets. Dispatch-Trees: 1 also returns text_tree for the check and observed_tree for each result, with links and references kept. " +
		"Results come newest first by created_at (when the recording transaction began), then by id descending. A client reading one result per check reads the first. " +
		"Results recorded in overlapping transactions can appear in either order. " +
		"Each check carries compared_with, the commits and branches it compares with. " +
		"For before_merge, the available bases are the open and merged pull request heads attributed to the issue or named in its external links (https://github.com/<owner>/<repo>/pull/<n>). " +
		"Each basis carries {kind: pull_request, commit, pull_request, merged, learned_at: {at, kind}}. " +
		"A merged basis contains the final head. learned_at uses the later of checked_at (read_at) and the update time from the latest pull request webhook (updated_at). " +
		"A pull request linked in another repository also names that repository as repo (owner/name), to distinguish pull requests with the same number. " +
		"Without ?at=, a before_merge check with branches compares only with matching heads. A branch name matches in every repository of the issue; `<owner>/<repo>:<branch>` matches only in that repository. Repository names ignore case. Branch names match exactly. " +
		"If branch filtering leaves no heads, compared_nothing and pass_stands.reason are no_pull_request_on_branches. Repository scope is applied first: an empty ci_repo scope keeps no_pull_request_or_branch, repository_unreadable, read_failed or not_recorded instead. " +
		"A before_merge check without branches compares only with the heads of pull requests on a branch that no check of the Verification document names, in any when, a branch counting as named only in the naming check's ci_repo repository where that check carries one; one that carries ci_repo uses that repository's heads alone. Where the issue has heads in its scope but none such, compared_nothing and pass_stands.reason are no_pull_request_on_branches. A check whose ci_repo is not a repository compares with nothing. This read answers a check that names no branch as it does any other. " +
		"An after_merge check uses only merges that bring the issue's work to the repository's default branch. " +
		"A default_branch check compares with the default branch alone. " +
		"Other compared_nothing reasons are no_pull_request_or_branch (no repository or no pull request), repository_unreadable (the App cannot read the repository), pull_request_or_branch_not_found and commit_not_found (GitHub refused a read, below), read_failed, not_merged, not_recorded (a fact the answer rests on that no event, result write or history fill has stored) and comparison_budget_spent (below). " +
		"Each check carries pass_stands {answer, roles, no_role, reason, subjects}. The answer is yes, no or unknown. " +
		"A pass stands when its result matches a basis, keeps the check's words, and has no retraction. " +
		"The answer is unknown if Dispatch cannot read the repository and has no comparison basis. A check CI proves with no subjects answers unknown (read_failed) if its CI is unread. " +
		"A before_merge check whose heads a failed discovery of a result commit's pull requests (below) could add to also answers unknown for that discovery's reason, not_recorded or read_failed, whatever its subjects answer, but an answer of unknown for pass_and_fail stands, each subject keeping its own state, and each of its results in its ci_repo, where it carries one, at a commit no basis names stands unknown for that reason, except a result of a repository the issue links a pull request in that Dispatch's GitHub App cannot see, which stands unknown for repository_unreadable. " +
		"For a check, such a failed discovery answers its reason in place of no_pull_request_on_branches, since the head it missed could be on a branch the check applies to. " +
		"For an after_merge check with no known eligible merge, or a default_branch check with no attributed " +
		"or linked merged pull request in the repositories it uses, a failed discovery in a repository the check " +
		"uses for merge selection leaves pass_stands and every result in its ci_repo, where it carries one, " +
		"unknown for that discovery's reason, even where it has no result. An unreadable linked repository keeps " +
		"repository_unreadable. A default_branch check uses the issue's own repository alone where its " +
		"ci_repo names that repository, and else every repository. A scoped after_merge check uses only its " +
		"named repository. It gives compared_nothing the discovery's reason instead of not_merged when a discovery " +
		"there failed. " +
		"With a known merge, only results of a repository whose discovery failed become unknown for its reason, while other repositories' results and checks with none in the failed repository keep their answers, and pass_stands follows the newest deciding result unless a newer unknown precedes it (not_placed). " +
		"A result left unknown by a failed discovery names a linked repository in repo only where the result is of that repository and its discovery failed, and names none for the issue's own repository. " +
		"For a before_merge check, the open heads it compares with are subjects. If none is open, the only subject is the final head of the last of those pull requests to merge. " +
		"If Dispatch cannot order the merges, the check has no subject and reads unknown, for not_recorded where a time of merge no writer stored is missing, else read_failed. " +
		"Each subject carries {basis, answer, reason, roles, no_role, results, ci}. Results at other commits never decide its state. " +
		"A subject reads yes for a pass, no for fail or no_result, or unknown for pass_and_fail or read_failed. Its results are the IDs that decide that state. " +
		"A pass stands only when one stands at every subject. roles lists the roles whose passes stand at each subject. no_role is true only if each subject has a standing pass from a session with no role. " +
		"roles never includes an empty role. An answer is unknown for pass_and_fail where a subject reads unknown for pass_and_fail and no subject reads no. " +
		"Each result's commit_stands is at_basis with the matched basis, other_commit, or unknown with a reason (repository_unreadable, pull_request_or_branch_not_found, commit_not_found, read_failed, not_recorded or comparison_budget_spent). " +
		"For a branch basis, the branch must carry the commit. An at_basis decision names the linked repository on the basis if it matches there, whether that basis is a pull request head or a branch. " +
		"An other_commit or unknown decision by a linked repository names that repository in commit_stands.repo. " +
		"check_words_moved is false when the result's check_sha256 or check_version still matches the check's digest or version. " +
		"If both differ, Dispatch compares the current block with the block recorded at the result's check_version, ignoring only the branches attribute. If the recorded block is missing, the words count as moved. A database read error fails the request. " +
		"A retracted result carries retracted {reason, actor, created_at} and does not count. " +
		"With no ?at=, results also carry legacy currency (current or older) where applicable, for clients older than pi-envoy " + resultsCurrencyClientVersion + ". Use commit_stands, check_words_moved and retracted instead. " +
		"A before_merge check can name a CI job in ci_check. A counted run of that job takes precedence at that head. " +
		wholeCIJobAbsentText +
		"A recorded result for a verified absent job counts only at the repository and commit Dispatch verified and contributes no ci member there. " +
		"A counted CI run that arrives later permanently supersedes the agent's record at that head. " +
		"Without ?at=, Dispatch reads that run at each subject in the pull request's own repository. " +
		"A check that carries ci_repo is read at the heads of the issue's pull requests in that repository alone, compared without case, narrowed to the pull requests it applies to without ?at=: the head of each open one in scope, or with none open in scope the final head of the one that merged last in scope. " +
		"Those heads alone are what it is compared with and its subjects, and Dispatch reads no check run of another repository for it. " +
		"When present, the check's ci {run, state, case, detail, line, commit, repo, result, url} describes the highest-numbered open subject or the sole merged subject. " +
		"A subject's ci describes its own read. state is pass, fail, no_result or unread. " +
		"case is a GitHub conclusion (including success, failure, timed_out, action_required, startup_failure, stale, neutral, skipped and cancelled) or not_completed, absent, ambiguous, no_head, not_derived_at or read_failed. In legacy mode a failed GitHub CI read returns github_unreadable. " +
		"absent means the head has no run of that name that counts: a run of ci-ok's (named ci-ok, or ci-ok (<why>)) that started at or after " + ciOKEvidenceEndText + " or carries no started_at counts for nothing, since from then ci-ok proves no check, whatever its conclusion: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither; of a head's runs of ci-ok's, those that started before then count, whatever later run of the name the head holds. " +
		"ambiguous means the runs that count ended and give no one outcome: runs of two or more workflow files, runs one suite's recorded attempts cannot tell apart, or two suites of one workflow file that give two outcomes; the detail names each run. " +
		"read_failed means that Dispatch could not order the merges, in the check's ci_repo where it carries one, and read no head; that the credit of the head's pull request is unproven (below); or that it could not read the CI checks maps. " +
		"In legacy mode it also means that the listener's CI record lacks the workflow facts of a GitHub Actions suite the check needs; the detail names the suites or says the head has no record. " +
		"In event mode it also means that Dispatch could not read its CI record; that a gap touches the run's name (two completed states no GitHub read settled, a delivery carried without its body, a run GitHub answered 404 or 410 to, a repair abandoned a day after it fell due, missing suite completion, workflow facts, attempts or runs, facts before the latest lane activation that no backfill covered, no lane activation or a suspended lane); or that the record has no row of the head or only commit statuses. " +
		"A gap of a known suite touches only a name whose CI App is that suite's App. A commit status proves no check and never decides one; a gap held by a status alone does not prevent a check run from deciding. " +
		"Both read_failed and github_unreadable have state unread. " +
		"no_head means Dispatch holds no open or merged pull request head of the issue, or none in the check's ci_repo where it carries one; ci then names no commit, and names that ci_repo as repo where the check carries one. " +
		"detail names the case. For github_unreadable it includes GitHub's status and message when available. line is the result line for the check, the line that `dispatch results` prints under `Pull request line:` in every case but no_head, with one … in place of each run of consecutive dropped words. " +
		"commit and repo identify the head. result is the ID of a derived pass or fail. url links to that result's GitHub job when GitHub supplies a link. " +
		"A derived result is stored nowhere. It carries id ci-run:<check run id>, role ci, actor {kind: github_app, id: the App slug}, session \"\", verdict pass or fail, " +
		"commit_sha of the head, created_at of the run's completion, the check's check_sha256, and no event_seq. Its observed text gives the conclusion, output title and summary (limited to " + ciObservedOutputRunesText + " runes), and URL, one per line. " +
		"Dispatch compares it like a recorded result. It stands at the head where Dispatch read the run. " +
		"?at=<commit> replaces compared_with for every check with {kind: named, commit}. It ignores branches. " +
		"A before_merge check has no subjects on that read. It answers as a subject at the named commit would: no for fail or no_result, or unknown for pass_and_fail or read_failed. " +
		"Where no pull request in scope is open, this read orders merged heads by the times of merge Dispatch has stored. In event mode, each check CI proves is read from Dispatch's CI record at every open head of the issue, or the final head of the last pull request to merge if none is open, of the check's ci_repo alone where it carries one. Legacy mode can list check runs from GitHub. " +
		"It also reads the named commit in each repository where it heads an open or merged pull request of the issue, in the check's ci_repo alone where it carries one. An agent result counts there only when the read confirms the job is absent from its repository and commit. " +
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
		"pull_request and learned_at. A linked basis carries repo, and so does the basis of a pull request of a " +
		"fork's parent that Dispatch read through the fork, which names the parent while its commit is the " +
		"fork's. A branch's merge_commit is the merge a result must hold on that branch.\n\n" +
		"An ordinary or CI-derived check carrying ci_repo applies only to that repository's actual heads " +
		"and branches, including the merge required on each branch. Invalid nonempty scope or missing " +
		"applicable heads never falls back to the issue's repository. A result of another repository never " +
		"counts, even at the same SHA. Blank scope preserves every unscoped required-head obligation. " +
		"A branch check whose ci_repo names the issue's own repository counts only that repository's " +
		"merges and failed discoveries. Ordinary checks derive no CI result.\n\n" +
		"For a before_merge check, Dispatch selects required heads across the repositories and branches " +
		"in scope as above. " +
		"If any pull request the check applies to is open, every such open head is required and merged heads " +
		"are only comparison bases. Otherwise, only the last merged pull request's final head in scope is required.\n\n" +
		"Dispatch uses merge time and then pull request number to select the last merge. If Dispatch cannot " +
		"learn a needed merge time, the merged set has no known order and the check reads unknown.\n\n" +
		"An external GitHub pull request link can add an open or merged head in a repository other than the " +
		"issue's own. Dispatch matches the link by repository and pull request number. The basis names the " +
		"linked repository in repo. An unmerged closed pull request is not a basis.\n\n" +
		"Dispatch accepts GitHub pull request links with an owner that matches " + refs.GitHubOwnerPattern + ". " +
		"The repository name accepts letters, digits, " +
		"periods, hyphens and underscores, but cannot be . or ... Links in the issue's own repository do not " +
		"add a basis. Attribution alone selects pull requests in that repository.\n\n" +
		"An after_merge check compares with the newest pull request that merged the issue's work into " +
		"each repository's default branch, either directly or by landing an integration branch. " +
		"Until there is an eligible merge the check compares with nothing (not_merged), unless a failed " +
		"read leaves it unknown. If only linked work merged, Dispatch names the issue's own default branch " +
		"without a merge when it knows the branch. No result in the issue's own repository counts there. If Dispatch cannot tell " +
		"which merge qualifies or merged last, it does not guess the required merge.\n\n" +
		"A default_branch check names only the default branch of each applicable repository. When the work " +
		"has no merge, any commit on that branch can count unless a discovery failed (below). Once any attributed or linked work merged, a " +
		"result must contain the work's merge on its repository's default branch. A known absent merge cannot " +
		"count. If Dispatch cannot determine the required merge, it cannot place a result on that branch.\n\n" +
		"If the branch carries the commit but the required merge is unknown, commit_stands.answer is " +
		"unknown unless another branch places the result.\n\n" +
		"A branch check lists its own bases and those of repositories with linked merged work, even before " +
		"any result names a linked commit. Each linked basis names its repository in repo. A result's own " +
		"repository is the one Dispatch took its commit to be of when the result was recorded, where that was " +
		"a repository of the issue's pull requests other than the issue's own, even once the issue has no pull " +
		"request there, as after its link is removed. Every other result's own repository is the issue's own, " +
		"as is a result whose recorded repository is the one Dispatch now resolves the issue to, or a fork's " +
		"parent whose pull request the issue holds through its own repository, where the issue links no open or " +
		"merged pull request that Dispatch stores under that parent itself, the name an earlier release gave the " +
		"fork's commit at that pull request's head. " +
		"Without ?at=, where Dispatch resolves the issue to a repository, each result, before_merge results " +
		"included, uses only the bases of its own repository.\n\n" +
		"compared_nothing gives the reason a check has no bases. no_pull_request_or_branch means there is no " +
		"basis to compare. repository_unreadable means the App cannot read the repository and Dispatch has no " +
		"usable branch basis. With merged work but no stored default branch, Dispatch cannot select an " +
		"after_merge basis: the check compares with nothing for not_recorded, for read_failed where a writer's " +
		"read of the repository failed, and on a Dispatch with no GitHub App for repository_unreadable. " +
		"not_merged means the issue's work has not merged into a default branch. pull_request_or_branch_not_found " +
		"means GitHub answered a read that a pull request or branch the answer rests on does not exist, and " +
		"commit_not_found that GitHub answered a comparison as naming a commit the repository does not have, " +
		"which GitHub also answers for a commit not yet pushed. A writer stores GitHub's refusal of a fact " +
		"with what it proves, and a read names it by that reason, or by repository_unreadable for a 403 or a " +
		"repository with no installation. A refusal of whether a branch holds a commit holds only at the tip " +
		"it was compared at, and one of whether a commit holds a merge only until the repository's default " +
		"branch moves; then the fact is read again.\n\n" +
		"read_failed means that Dispatch could not learn a fact an answer rests on: the read's comparison of " +
		"two fixed commits failed (GitHub's 5xx, a rate limit, a failed token mint, an answer it could not " +
		"decode, or the read's GitHub deadline, below), a writer's read of the fact failed and it stored the " +
		"fact unread, a read of Dispatch's own rows failed, a pull request's credit to an issue could not be " +
		"read whole by a writer or GitHub refused its read (below), or a merged pull request that the current " +
		"rule read lacks its time of merge. not_recorded means that no event, result write or history fill " +
		"has stored a fact the answer rests on, or that a writer stored it unread past its bound of GitHub " +
		"reads: the repository's default branch, a commit's pull requests, a pull request's credit, base " +
		"branch, merge commit or time of merge, whether a branch holds a commit, or whether a commit holds a " +
		"merge where the read may not ask GitHub (below). comparison_budget_spent means that the read's " +
		"comparison of two fixed commits was refused because the hour's share of those comparisons is spent " +
		"(below).\n\n" +
		"For a branch basis, the commit must be on the branch and meet its merge requirement. A commit holds " +
		"a merge if that merge is an ancestor or the same commit. Branch membership alone does not place a " +
		"result if a required merge is unknown or absent.\n\n" +
		"A yes that Dispatch has stored, that a branch carries a commit or that a commit holds a merge, does " +
		"not expire. A stored no, that a branch does not carry a commit, holds only while the branch's stored " +
		"tip is the tip it was compared at; at another tip it reads not_recorded. If a needed fact is not " +
		"known, the commit is unknown. GitHub's 422 not_available to a " +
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
		"pass_and_fail until one no longer counts, unless its credit is unproven (below). An unreadable head or CI read leaves the answer unknown if " +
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
		"A read at the present time takes the pull requests of a before_merge result's commit that no basis of " +
		"its check names, in the result's repository (above), from what Dispatch has stored: a pull request " +
		"head stored at the commit, or a stored read of the commit's pull requests, which the GitHub intake, " +
		"the result write, the history fill and the delivery reconcile write. It asks GitHub for none. The " +
		"commit is a failed discovery where the store holds neither (not_recorded), where a writer stored " +
		"that read unread (read_failed, or not_recorded past the writer's bound), where a pull request stored " +
		"at the commit has a credit Dispatch could not read whole and credits another issue or none " +
		"(not_recorded, or read_failed where a writer's read of it failed), or where a read of Dispatch's own " +
		"rows fails (read_failed). A repository GitHub refused the App is left out, as an unreadable one is. " +
		"How each check then reads is in the first paragraph above. A Dispatch with no GitHub App makes no " +
		"discovery, and answers each fact the store lacks as one the App cannot read.\n\n" +
		"Dispatch counts a pull request head or merge as unproven where its row is incomplete, including a " +
		"credit from a branch or link, or where its credit could depend on history and no whole-read marker " +
		"proves it. A read takes each credit as stored. A credit still unproven reads not known, for " +
		"not_recorded, or for read_failed where a writer's read of the pull request failed or GitHub refused " +
		"it: the head stays a basis, each recorded result placed at it reads unknown for that reason, the " +
		"head where it is a subject reads unknown for read_failed, and an unproven merge can leave a branch " +
		"check comparing with nothing for that reason. Its uncertainty changes the aggregate only where it " +
		"can change the required heads or whether a result stands: an older unproven pass does not hide a " +
		"definite newer proven before_merge subject. This relevance follows the result's matched " +
		"repository-qualified basis, not another repository's row at the same commit. A default_branch " +
		"comparison accounts for each independently possible newest merge, and an uncertain after_merge " +
		"selection retains the known branch to rule out commits it does not carry, unless discovery " +
		"failed in that result's repository. A read that names a commit (?at=) takes each stored credit as it stands.\n\n" +
		"Except for the legacy CI path below, a read at the present time reads Dispatch's store alone, but for one GitHub read and the " +
		"repository read that can follow it: where a branch " +
		"check needs whether a commit holds a merge, two fixed commits, and the store holds no answer and no " +
		"writer's unread row of the pair, the read asks GitHub's compare of the two, once across every Dispatch " +
		"process: requests that miss the same pair at once wait on one read. Where GitHub answers that compare 404, " +
		"which it answers both for a commit it does not have and for a repository the App cannot see, the same read " +
		"sends one more request, GET /repos/{owner}/{repo}, whose answer tells the two apart; the access log counts " +
		"it as github_repository_probes and not as github_comparison_calls. It stores GitHub's answer in " +
		"commit_holds for good, deleting the pair's commit_holds_unread row, claims the pair in duty_holds and " +
		"spends github_send_allowances, and writes no other fact. The share of those reads is " +
		routeDescriptionNumbers.Sprintf("%d", delivery.ResultsComparisonSendsPerHour) + " REST sends in any " +
		"hour across the App and every Dispatch process, token requests, pages and retries included. With the " +
		"secrets broker's repository tokens in place of an App key, the share counts one send for each grant " +
		"request to the broker and none of the broker's own GitHub sends. A read the share refuses, its compare or " +
		"the repository read after it, places the commit unknown for comparison_budget_spent and stores nothing; " +
		"one GitHub answers 403 places it unknown for repository_unreadable; one it answers 404 places it unknown " +
		"for commit_not_found where GitHub answers the repository read, and for repository_unreadable where it " +
		"answers that read 403 or 404; one it answers 422 for no commit found places it unknown for " +
		"commit_not_found; one GitHub answers 5xx, or past the read's GitHub deadline, and one whose repository " +
		"read fails so, places it unknown for read_failed and stores nothing. The request's cause line, dispatch: a results read " +
		"could not learn a fact its answer rests on, joined to the request by log_id, names each fact an " +
		"answer could not learn: a writer's read stored unread as earlier_log_id, with its failure, or the " +
		"bound it passed. A read queues no repair for these facts: the writers store them.\n\n" +
		"In legacy mode, each distinct repository and head's paged check runs are read once, whichever checks use them, within one shared " +
		countWord(wholeDurationUnits(ciReadDeadline, time.Second)) + "-second deadline. The check-state settler and merge gate use the listener's CI record. " +
		"Where GitHub lists a GitHub Actions run at an open current head but its suite has no run in that listener record, a writer requests a whole CI reread through pull_request_heads.ci_read_whole_sha. A read-only caller and the merge gate's named-head read request none. " +
		"In event mode, Dispatch reads each check CI proves from its own CI record of each head, written by the CI lane's " +
		"check_run, check_suite, workflow_run and workflow_job deliveries, Dispatch's repairs and the backfill. " +
		"That read sends GitHub no request for CI. Each distinct repository and head " +
		"is read once, whichever checks read it, and the check-state settler and the merge bot gate decide each check " +
		"from the same record. In both modes one selection decides each check at each head. In event mode a run Dispatch writes " +
		"itself is never CI evidence: the merge window's own runs, legion-verdict by the verdict App where the " +
		"server names one, and the merge window's approval check by its App where the server names both. " +
		"A run of a name counts only by the CI App of that name: the App that the " +
		"repository's .dispatch/ci-checks.yaml names for the name under apps, else the file's app_id, else " +
		"GitHub Actions (App 15368); a run of that name by any other App proves nothing. The run of the " +
		"check's own name decides where the head holds one; else each name that the file's checks member maps " +
		"the check's name to must pass at that head, and a mapped name with no run there reads absent, never " +
		"not_completed; else the check reads absent. The file's version is the one that the newest import of " +
		"the repository's default branch found, and Dispatch keeps each version, so a check resolves the same " +
		"at a head before and after a rename. An entry of checks names only check runs that each prove the " +
		"old name, never a roll-up of other jobs and never a packed leg whose tests move from run to run. Of " +
		"the runs of GitHub Actions, only those that GitHub counts for the pull request count: a run of a suite " +
		"whose workflow event is push, pull_request, pull_request_review, pull_request_target, deployment or " +
		"deployment_status, or is not known. A run of another event, such as workflow_dispatch, decides " +
		"nothing, unless the file's workflows member names its workflow file for the name: then only the runs " +
		"of that workflow count for the name, at every head and whatever their event. A skipped run counts for " +
		"nothing, so it never replaces a run of its name. Within one suite, a run whose start, end and " +
		"conclusion equal those of a run of its name with a lower id (GitHub's copy of a job that a partial " +
		"re-run did not run) counts for nothing, where the suite's recorded attempts allow it: c such runs, " +
		"the first in attempt s, are one job's run and its copies only where no other run of the name, skipped " +
		"or not, starts in attempts s+1 to s+c-1, else they are two jobs and none is dropped; " +
		"runs that all concluded alike decide; else, where the suite " +
		"holds one job of the name, its newest recorded attempt decides. Runs of an App other than GitHub Actions " +
		"have no workflow run, so the name's latest counting run across its suites decides them. Where the counting runs stand in " +
		"suites of one workflow file, the newest suite by id and the suite of the name's latest run that did not " +
		"conclude skipped, a copy included, are read, and one outcome of the two decides. Else the check " +
		"reads no_result with the case ambiguous, and its detail names each run and the recovery: for runs of " +
		"two or more workflow files, a workflows entry for the name in a pull request of that repository; for " +
		"two or more runs of the name in one attempt of one suite, distinct job names or a new head; where " +
		"earlier attempts of the suite are not recorded, a new head; for two suites of one workflow file that give two " +
		"outcomes, a re-run of the job in the newest workflow run or a new head. Dispatch takes the workflow file, event and " +
		"attempts of each GitHub Actions suite, in legacy mode from the listener's CI record of the issue's pull requests at " +
		"that head, and in event mode from its own CI record of that head, and sends GitHub no request for a suite's facts. " +
		"In event mode a name a gap of the record " +
		"touches reads read_failed whatever its runs say, and every name at a head the record holds no row of " +
		"reads read_failed. So in event mode a run that has not concluded reads read_failed, not not_completed, while its " +
		"check suite has not completed, and reads no_result with the case not_completed, its detail naming the run, once " +
		"the suite's completion reaches the record before the run's own. " +
		"Dispatch reads no check runs and no CI record if the issue has no check that CI proves.\n\n" +
		"A before_merge check that carries ci_repo is read at the heads of the issue's pull requests in that repository " +
		"alone. Dispatch compares the names without case and trims one trailing .git as GitHub does. On a " +
		"read without ?at=, the check reads the heads it applies to as above. Each choice is made " +
		"among the pull requests in scope alone: the " +
		"open heads there or, with none open there, the final head of the one that merged last there. If " +
		"Dispatch cannot order those merges, the check reads read_failed. Those heads alone are the check's " +
		"bases and required heads, and Dispatch reads no check run of another repository for it. A check " +
		"that carries no ci_repo reads across repositories, with the same applicability rule on a " +
		"read without ?at=.\n\n" +
		"ci includes run, state, case, detail and line. It can also include commit, repo, result and url. " +
		"url is present only for a derived pass or fail with a GitHub job link. Each subject's ci, when present, " +
		"describes that head. The top-level ci describes the first selected head. With ?at= it describes the " +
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
		"not_completed, absent, ambiguous, no_head and not_derived_at give no_result. In legacy mode github_unreadable gives unread for " +
		"a missing App key, token mint failure, HTTP error, rate limit or deadline.\n\n" +
		routeDescriptionNumbers.Sprintf("detail names the case in at most %d runes. For an HTTP refusal it gives GitHub's status and any ",
			ciUnreadDetailRunes) +
		"JSON message, not the response body or token.\n\n" +
		"For pass or fail, line is - Check <id> (before_merge): <verdict> at <sha>, from CI run <name>. " +
		"<check words>. In other states it is - Check <id> (before_merge): CI run <name> has no result " +
		"(<case>). The line applies the same word and length rules as a recorded result. text can keep an " +
		"issue key that line drops. Dispatch joins retained run-name words with single spaces. If any word " +
		"must be removed, line uses the CI run the check names instead. ci_check and ci.run retain the name " +
		"rather than that replacement.\n\n" +
		"Each selected run that yields a pass or fail contributes a derived result. Its id is ci-run:<check run id>, role is " +
		"ci and actor is {kind: github_app, id: <app slug>}. session is empty. run names the run. surface, " +
		"negative_control and check_sha256 come from the check. commit_sha is the head and created_at is " +
		"completed_at. observed has the conclusion, up to " + ciObservedOutputRunesText + " runes of combined output title and summary, " +
		"and the URL on separate lines. Counts are zero, screenshots is [] and event_seq is absent. Dispatch " +
		"stores no derived result. The same comparison rules determine commit_stands and pass_stands for " +
		"recorded and derived results, preferring a proven matching basis in the result's repository " +
		"without adding required subjects.\n\n" +
		"A check with ci_check that does not meet the CI rules, or already has an ordinary result, reads as an " +
		"ordinary check. An agent's record for a verified absent job does not make the check ordinary.\n\n" +
		"Comparison uses the check's issue, not the recording issue. A child's pull request does not become a " +
		"basis for a parent's check because the child recorded a result. A push does not rewrite a recorded " +
		"result. The old head ceases to be its basis once Dispatch learns that the pull request advanced, " +
		"unless another eligible basis still matches it.\n\n" +
		"A read at the present time on a Dispatch that reads GitHub runs in one of the API's " +
		countWord(resultsComputationConcurrency) + " results slots, and waits while every slot " +
		"is taken, until its caller stops waiting. It waits on no GitHub call, its comparison of two fixed " +
		"commits included, past " +
		countInWords(wholeDurationUnits(resultsGitHubTimeout, time.Second), "second") + " after it starts to wait " +
		"for its slot, so its wait for the slot counts against them. In legacy mode its read of the check runs " +
		"of all its heads ends sooner where its own " +
		countInWords(wholeDurationUnits(ciReadDeadline, time.Second), "second") + " end first; in event mode " +
		"it reads them from Dispatch's CI record, a read of the database that neither bound ends. " +
		"A GitHub call the deadline cuts is a GitHub read that failed (above), so an answer that needed it reads " +
		"not known, with that failure as its cause, and the deadline leaves an answer that needed no GitHub call " +
		"as it would otherwise be. The read goes on and answers.\n\n" +
		"A Dispatch process keeps at most 88 GitHub calls of four of its parts in flight: its results reads, " +
		"the API's and the merge bot gate's, its job intake, its delivery reconcile and its pull-request intake. The " +
		"bound is per process, not per installation, so two processes each keep their own, and it is below the " +
		"100 concurrent requests that GitHub's documentation of its secondary rate limits allows. On top of " +
		"the 88 comes every other GitHub call of the process: those of its other GitHub loops, the CI and merge " +
		"window reconciles among them, and of the routes that call GitHub, the API's GitHub proxy among them. " +
		"The token mints, the installation lookups " +
		"and the reads of an installation's grant, each POST /results read-through, and the checks that a " +
		"repository holds a commit, which the record route, its dry run and the deploy route make, are such calls.",
	Handler:   (*server).listCheckResults,
	Successor: successorIs(http.MethodGet, "/issues/{key}/checks"),
	Read: readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the checks of the Verification document's newest version at the cut, with the results and the retractions recorded by then. It reads nothing from GitHub and writes nothing. So it leaves out the GitHub currency of each check and result, and the result that CI derives (ci-run:…). At a cut, from as_of or from a token, ?at= is 400 " + contracts.DispatchAsOfNotServed + ". " + asOfTypelessVersionAtACut,
		WriteNote: "The read stores what one comparison of two fixed commits it asks GitHub answers (commit_holds, deleting the pair's commit_holds_unread row), claims the pair while it asks (duty_holds), records a failed attempt (commit_hold_attempts) and spends the comparison share (github_send_allowances), whatever the caller's credential. " +
			"In legacy mode, where an open current head's GitHub Actions suite has no run in the listener's CI record, a writer also requests a whole CI reread by setting pull_request_heads.ci_read_whole_sha. Every such head of the read is requested in one conditional statement (delivery.RequestCIWholeReads). A read-only caller and the merge gate's named-head read request none. " +
			"In event mode the read reads Dispatch's CI record without asking GitHub for CI or writing into the record. " +
			"With Dispatch-Trees: 1, either caller's read may store the trees it reads (text_trees) on a context the request's end does not cancel. " +
			"Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context, and the check blocks are read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueCheckResults{}, Params: issueResultsQuery{},
	},
})
