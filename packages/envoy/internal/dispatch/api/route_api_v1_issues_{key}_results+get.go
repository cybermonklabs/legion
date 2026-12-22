package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
		"Each check carries compared_with, the commits and branches it compares with, in the order Dispatch asks about them. " +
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
		"A before_merge check whose heads a failed discovery of a result commit's pull requests in this read could add to (its ask of GitHub did not answer, the read's own GitHub deadline cutting it among the causes, a read of Dispatch's own rows that ask makes failed, Dispatch's read of the repository failed for a reason other than its GitHub App not seeing the repository, Dispatch's own read of the heads stored at the commit did not answer, or an open or merged pull request stored at the commit, or one GitHub names for it wherever its head is, lacks a source of its attribution, which a deleted fork's pull request, whose full read names no head repository, never does) also answers unknown for read_failed, whatever its subjects answer, except where a subject holds a pass and a fail at its commit, which stays unknown for pass_and_fail, each subject keeping its own state, and each of its results at a commit no basis names stands unknown for read_failed, except a result of a repository the issue links a pull request in that Dispatch's GitHub App cannot see, which stands unknown for repository_unreadable. " +
		"For a check that names branches, such a failed discovery answers read_failed in place of no_pull_request_on_branches, since the head it missed could be on those branches; a check not yet due on the heads Dispatch did read stays not_yet_due. " +
		"For an after_merge or default_branch check with no known merge in any repository, a failed discovery in any repository leaves every result and pass_stands unknown for read_failed, also where the check holds no result, except a result of an unreadable linked repository keeps repository_unreadable; the check keeps every basis it would name, and an after_merge check, which names none then, carries compared_nothing read_failed in place of not_merged. " +
		"With a known merge, only results of a repository whose discovery failed become unknown for read_failed, while other repositories' results and checks with none in the failed repository keep their answers, and pass_stands follows the newest deciding result unless a newer unknown precedes it (not_placed). " +
		"A result left unknown for read_failed by a failed discovery names a linked repository in repo only where the result is of that repository and its discovery failed, and names none for the issue's own repository. " +
		"For a due before_merge check, all open heads in scope are subjects. If none are open, the only subject is the final head of the last pull request in scope to merge. " +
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
		"read_failed means that Dispatch could not order the merges, in the check's ci_repo where it carries one, and read no head. Both read_failed and github_unreadable have state unread. " +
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
		"Each check names its comparison bases in compared_with, in the order Dispatch reads them. If there " +
		"are none, compared_nothing explains why. Each basis is named, pull_request or branch and can include " +
		"repo, commit, branch, merge_commit, pull_request and learned_at. Only a linked basis carries repo. A " +
		"branch's merge_commit is the merge a result must hold on that branch.\n\n" +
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
		"Dispatch uses merge time and then pull request number to select the last merge. When it needs " +
		"missing merge times, it can ask GitHub once per pull request. If the needed times remain unknown, " +
		"the merged set has no known order and the check reads unknown.\n\n" +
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
		"only the bases in its own repository. The record stores the other repository as commit_repo when " +
		"applicable. Results without a stored repository use the issue's own repository. This rule also " +
		"applies to before_merge results, so Dispatch does not ask the issue's repository about a commit that " +
		"only a linked repository holds.\n\n" +
		"GitHub can return 404 if asked to compare a commit that the requested repository does not hold.\n\n" +
		"compared_nothing gives the reason a check has no bases. no_pull_request_or_branch means there is no " +
		"basis to compare. repository_unreadable means the App cannot read the repository and Dispatch has no " +
		"usable branch basis. read_failed means a Dispatch read failed. not_merged means an after_merge check " +
		"has no attributed or linked merge.\n\n" +
		"For a branch basis, the commit must be on the branch and meet its merge requirement. A commit holds " +
		"a merge if that merge is an ancestor or the same commit. Equality needs no GitHub read. Branch " +
		"membership alone does not place a result if a required merge is unknown or absent.\n\n" +
		"Stored yes answers in branch_commits and commit_holds do not expire and remain usable without App " +
		"access. Dispatch does not store a failed read as no. If a needed read fails, the commit is unknown. " +
		"A known absent merge or an after_merge check without a merge needs no commit lookup. For an earlier " +
		"after_merge branch only, a non-rate-limit 403 or a 404 means the branch does not carry the commit. " +
		"Dispatch can then use the default branch. Other failures, including rate limits, server errors and " +
		"canceled requests, leave the answer unknown if no branch places the commit. GitHub's 422 not_available to a " +
		"compare read (a diff too long to generate) is no failure but its answer that the branch does not carry the " +
		"commit, as ahead is, so where no other branch carries the commit the result reads other_commit, not unknown.\n\n" +
		"The same 422 not_available answer applies when Branches.CommitHolds, called by comparisonReader.holds, " +
		"reads whether a commit holds a merge. landingOf and the basis loop treat that commit as not holding " +
		"the merge (mergeAbsent, BranchDoesNotCarry), not as unknown. A writer's read stores that answer in " +
		"commit_holds permanently.\n\n" +
		"If the issue resolves to no repository, an unmatched result reads other_commit unless it is a " +
		"before_merge result with a stored linked repository. A before_merge result assigned to a linked " +
		"repository is unknown if the App cannot read that repository. If it is readable and no head matches, " +
		"the result reads other_commit. A branch check uses that repository's branches. An other_commit or " +
		"unknown result includes repo for a linked repository and omits it for the issue's own. An at_basis " +
		"result names a linked repository in basis.\n\n" +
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
		"Dispatch computes currency without an additional read. Dispatch will remove the field when no client " +
		"older than pi-envoy " + resultsCurrencyClientVersion + " remains in use.\n\n" +
		"When the App can read the result's repository, Dispatch can look up pull requests for a before_merge " +
		"result whose commit does not head a known pull request. This can place a result at a pull request " +
		"that opened after the result was recorded.\n\n" +
		"Dispatch asks GitHub for the commit's pull requests using GET " +
		"/repos/{owner}/{repo}/commits/{sha}/pulls. It uses the stored result repository, or the check " +
		"issue's repository if none is stored. A writer's read stores the heads GitHub returns under its claim on " +
		"the commit (below). Its discoveries write no row for a pull request whose facts, all but its read time, " +
		"are those its discoveries last wrote of that pull request in the same read. A read-only " +
		"caller uses them only for that request.\n\n" +
		"The result write itself tries this lookup only once. A later read can learn a head that did not " +
		"exist then or whose webhook Dispatch missed.\n\n" +
		"Dispatch credits a pull request to an issue from its sources in one order, best first: the issues that link " +
		"it, a GitHub issue its body cites, its branch, its body's Dispatch: trailer, its commits' Dispatch: trailers, " +
		"its title and body, and its commits' other mentions of an issue. The first source that names an issue " +
		"Dispatch holds decides, and credits the first issue it names of the pull request's own repository, or nobody; " +
		"a cited GitHub issue names only an issue of that repository that links it. A pull request whose head is not " +
		"shown to be in its own repository, as a fork's, a deleted fork's or one whose envelope names no head repository, " +
		"is credited to nobody whatever its sources name. So Dispatch reads a pull request's whole commit history only " +
		"where its head is in its own repository and no source above its commits' trailers names an issue Dispatch " +
		"holds. GitHub lists a pull request's newest " +
		"250 commits at most (GET /repos/{owner}/{repo}/pulls/{number}/commits), so a list that long is whole only where " +
		"the pull request counts as many commits (GET /repos/{owner}/{repo}/pulls/{number}). Where it counts more, Dispatch reads " +
		"the history through the comparison of the pull request's base and head commits " +
		"(GET /repos/{owner}/{repo}/compare/{base}...{head}), 250 commits a page: its first page, whose count of the pull " +
		"request's commits fixes how many pages follow, and then the pages after it, laid out in page order, which a " +
		"results read asks up to " + countWord(resultsReadCallCap) + " at a time, each a GitHub call of the read's own " +
		"(below), the pull-request intake two at a time, and every other reader, a POST /results read-through and the " +
		"reconcile among them, one at a time. It takes the history only where each page counts " +
		"the pull request's commits, the commits it reads are that many and end at its head, and every listed commit is " +
		"among them. It reads at most 10,000 commits of one history (delivery's maxHistoryCommits): a comparison that " +
		"counts more is not read past its first page. A history the read cannot take whole is never credited from the " +
		"cut list: the pull request is then judged with the commit keys of a whole read stored at the same head and " +
		"base branch in the history's place, where such keys stand in (below), and its attribution is otherwise left " +
		"incomplete. A history that does not add up for a pull request no longer open, one past the bound, and one " +
		"GitHub refuses (a status that is no outage, a page past the size cap, a page that does not decode, or a " +
		"repository the App cannot read) is refused for good, except, whatever the pull request's state, a commit " +
		"list of fewer than 250 commits that ends at another head than the one the read holds, and a comparison whose " +
		"later page counts another total than its first or whose pages hold more or fewer commits than that total. " +
		"Each of those, every other history read that fails, by an outage status, a rate limit, a timeout, a deadline " +
		"of the read's own or a broken connection among others, and a history that does not add up for an open pull " +
		"request, is read again by a later read. " +
		"Every GitHub call of a read's own, each try of a page, each one-call read and the POST that mints an " +
		"installation token, ends at the latest " + countWord(wholeDurationUnits(resultsGitHubTimeout, time.Second)) +
		" seconds after the read starts to wait for its results slot (resultsGitHubTimeout): a try under way then is cut, " +
		"a wait between tries ends, and no try starts after it, whatever each call's own timeout and tries add up to. " +
		"The check runs of all the heads one read reads share a deadline of their own, " +
		countInWords(wholeDurationUnits(ciReadDeadline, time.Second), "second") + " (ciReadDeadline), which ends them " +
		"sooner where it comes first, and each try ends at the latest " +
		countInWords(wholeDurationUnits(githubapp.RequestTimeout, time.Second), "second") + " after it starts " +
		"(githubapp.RequestTimeout). The installation lookup and the read of the installation's grant, which the client " +
		"makes once for all its callers, are not cut: the read stops waiting for them at its deadline, and they go on to " +
		"a deadline of their own for the client's other callers. The token mint is no such shared fetch, so a read " +
		"whose calls side by side find no unexpired token cached can mint several tokens at once. A POST /results " +
		"read-through bounds the GitHub calls of its own the same way, " +
		countInWords(wholeDurationUnits(resultsGitHubTimeout, time.Second), "second") + " from once it has read the " +
		"heads stored for the check's issue at the commit. No such deadline bounds the check that a repository holds " +
		"a commit, which the record route and its dry run make of a result's commit, and the deploy route and the " +
		"reconcile of a deploy's commit, and which no results read makes; a pull-request intake's history read has " +
		"a deadline of its own of 40 seconds, and the reconcile's history reads have none. " +
		"The read itself goes on: each dependency a call it cut leaves unread reads not known, the error of its cause " +
		"line (below) holding the results read's GitHub deadline passed, and a history stopped there is incomplete for " +
		"the rest of the request. Nothing cut is refused for good, and a writer's claim on a commit whose read failed " +
		"for that deadline alone, which cut its ask of GitHub or a history read inside that ask, is released, so a " +
		"later read asks GitHub again. So a read whose GitHub never answers stops asking it " +
		countInWords(wholeDurationUnits(resultsGitHubTimeout, time.Second), "second") + " after it starts to wait for " +
		"its results slot, while its database reads and writes go on past that, and its wait for the slot ends only " +
		"when its caller stops waiting. A whole history of the most commits a read takes, whose " +
		"pages after the first are read side by side, costs it at most seven call latencies one after another when the " +
		"pool has calls free: the three pages of its commit list, the pull request, the comparison's first page, and " +
		"two rounds of the 39 pages after it. " +
		"Four parts of a Dispatch process bound the GitHub calls each keeps in flight, 88 calls in all, per process and " +
		"not per installation, so two processes each have their own. Its results reads hold one pool of " +
		countWord(resultsCallPoolSize) + " calls, which the reads of its API and of its merge bot's gate share, at most " +
		countWord(resultsReadCallCap) + " of them for one read at once; its job intake reads at most 8 at once, its " +
		"reconcile 8, and its pull-request intake 8, 2 for each of the 4 messages it handles at once. The reconcile " +
		"runs the steps of its pass in turn, so its 8 cover its close step and its check that a repository holds a " +
		"deploy's commit. On top of the 88 comes every other GitHub call of the process: those of its other GitHub " +
		"loops, such as the CI reconcile and verify loops, the redelivery loop, the merge window's reconcile and the " +
		"merge bot beside its gate reads, and those of the routes that call GitHub, the API's GitHub proxy among " +
		"them. The token mints, the installation lookups and the reads of an installation's grant, the checks that a " +
		"repository holds a commit which the record route, its dry run and the deploy route make, and each POST " +
		"/results read-through, which asks one call at a time, are such calls. The 88 are below the 100 concurrent requests that GitHub's " +
		"documentation of its secondary rate limits allows. In a results read, each try of a page, of a commit's pull " +
		"requests, of a pull request or of its history, and each one-call read, a branch or holds compare or a read " +
		"of a repository's default branch, takes one call of the pool for that try's length, within the read's " +
		countWord(resultsReadCallCap) + ", and within them the read asks about its result commits and reads the " +
		"histories their pull requests need side by side. Each head whose check runs a read reads takes one call of " +
		"the pool once its installation token is minted, for the rest of that head's read, and waits for it within " +
		"the check runs' deadline. The API and the merge " +
		"bot each run at most " + countWord(resultsComputationConcurrency) + " reads that may ask GitHub at once, each " +
		"in a results slot of its own.\n\n" +
		"A stored row that a whole history read proved at the pull request's head and base branch, judged under this " +
		"build's attribution rule, holds that history's commit keys and stands in for the history: a read of the pull " +
		"requests of a commit, at that pull request's same head and base branch and on any Dispatch process, takes " +
		"those keys and reads no history, while a refresh of the pull request, such as that of a merged row that " +
		"holds no merge commit, and an intake's write of its head read the history where it can decide the credit and " +
		"take the keys only where that read fails. The keys stand in " +
		"for the commit history alone: the attribution ranks them with the pull request's links, cited issue, branch, title " +
		"and body in its one order of sources. The row is matched by its base branch, " +
		"not its base commit, so after the base branch took in some of the head's commits, a read can still take the " +
		"keys of the larger history the row holds, until the head or the base branch moves or a later write at that " +
		"head reads the history whole and stores the keys of the history it read. Each process also keeps a memo of " +
		"the whole histories that a writer's results read, a POST /results read-through, an intake, a reconcile pass " +
		"and the merge window's refresh of a linked head " +
		"validated through the comparison, by repository, base commit and head commit, within a share of the process's " +
		"memory: the memo drops the histories it kept longest ago past that share and keeps none past 16 MiB. While " +
		"the memo holds a history, a later read of it on that process, by any caller, takes it from the memo and asks " +
		"GitHub for none of its comparison's pages: a read that holds the pull request's base and head commits, as a " +
		"results read and a POST /results read-through do, asks GitHub nothing for it, while one that holds no base, " +
		"as an intake's write of a head, first asks for the pull request's commit list, and for the pull request " +
		"where the list does not settle the history. A read-only " +
		"caller's read adds nothing to the memo, and no read that failed, stopped or did not add up is kept.\n\n" +
		"A head or merge Dispatch stores for the issue is one to trust only where its credit is proven: its source is a " +
		"branch, an external link or a GitHub issue link, which no history changes, or the row is complete and marked " +
		"(pull_request_heads.attribution_whole_read_at) by the write that stored it, one that read every source whole, " +
		"the whole history included where the history could decide the credit, or that judged with the commit keys of " +
		"a whole read stored at the same head and base branch in the history's place. Any other row is unproven, and " +
		"reads as a row whose attribution is incomplete. A read at the present time that names no commit (no ?at=, " +
		"and not the merge bot gate's read at a head), on a Dispatch that holds a GitHub App, reads again the pull " +
		"request of each unproven head and merge of its checks' issues, once each and side by side, before it takes " +
		"any basis or CI subject, but for the rows of an issue whose heads it could not read and a row whose refusal " +
		"still holds (below): a writer stores what it reads, and a read-only caller uses it for its own request alone. " +
		"A row that read proves is a basis as any other, and one it credits to another issue is no longer this issue's. " +
		"One it leaves unproven, its history incomplete, failed or refused for good, reads not known: its head stays a " +
		"basis whose results and subject read unknown for read_failed, its merge leaves the issue's merges in that " +
		"repository unread, so a branch check there compares with nothing for read_failed, and a CI subject taken " +
		"from it is unread with case read_failed. A writer's read again that GitHub refuses for good, of the pull " +
		"request or of its history, stamps the row read, and records the refusal where the row is incomplete. A later read passes over an " +
		"unproven row stamped read under the current attribution rule within " +
		countInWords(wholeDurationUnits(delivery.CommitPullSettledFor, time.Hour), "hour") + " where that stamp " +
		"records a refusal, and reads it not known for that refusal, until that time has passed or a later write, a " +
		"change of the issue links to the pull request, or a branch push that may have closed it replaces or clears " +
		"the stamp. A read-only caller's refusal is stored nowhere, so it holds no later read off GitHub. " +
		"Every other issue reads an unproven row as it reads any incomplete one (below). A read that names a commit, " +
		"with ?at= or as the merge bot gate's read at a head, reads no unproven row again to prove it, and answers " +
		"from the stored rows, except the merge-time refresh any read makes of a merged row that holds no time of " +
		"merge (above).\n\n" +
		"A writer claims each repository and commit for a " + countWord(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute)) + "-minute interval before applying its answer. " +
		"The claim is in flight until its holder ends it: completed once GitHub's answer is stored, settled (below), " +
		"failed where its read of the commit's pull requests failed, or the answer names a pull request headed past " +
		"the commit whose attribution the read could not complete (below), for any cause but the read's own GitHub " +
		"deadline alone, or released where that deadline is the only cause of such a failure or nothing was stored for " +
		"a reason that says nothing about GitHub (the store failed, or the request ended), which lets the next read " +
		"ask at once. " +
		"A read's speculative reads fetch the pull requests of the result commits it plans to ask about side by " +
		"side, ahead of its walk of the results, and the walk takes each such answer it still needs, in the order it " +
		"reaches the results, once that commit's fetch has landed, and discards the rest, so a writer's read stores " +
		"while later fetches are still under way. " +
		"A writer's read whose request ends before the read does keeps each answer its speculative reads had " +
		"already received whole and its walk had not applied: for up to " + countInWords(wholeDurationUnits(keepFetchedBound, time.Second), "second") +
		" from the moment that pass starts, which is itself up to " + countInWords(wholeDurationUnits(recordAnsweredBound, time.Second), "second") +
		" after the request ends, so the last store can run about " +
		countInWords(wholeDurationUnits(keepFetchedBound+recordAnsweredBound, time.Second), "second") + " after it, the read " +
		"applies each such answer under a claim of its own, as the read would have, and asks GitHub nothing more. " +
		"An answer the read asked for in its own serial walk, rather than ahead of it, and had not finished storing " +
		"when the request ended, is not kept: its claim is released, and the heads already stored remain. " +
		"Each claim its holder completed or settled is also recorded for every Dispatch process, and once that record " +
		"is stored each later read on any process that reads those records takes the pair as answered and asks GitHub nothing about it until " +
		"that hold ends. " +
		"Where GitHub named no pull request headed at the commit, the hold lasts until Dispatch stores a pull request " +
		"head at that commit, or for " + countWord(wholeDurationUnits(delivery.CommitPullHeldMost/2, time.Hour)) + " to " +
		countInWords(wholeDurationUnits(delivery.CommitPullHeldMost, time.Hour), "hour") + " after the claim, whichever " +
		"comes first, where Dispatch applied a GitHub pull_request delivery within the last " +
		countInWords(wholeDurationUnits(delivery.CommitPullHeldMost, time.Hour), "hour") + ", the repository read is no " +
		"fork and keeps its name, and GitHub named no pull request of another repository. Otherwise the hold ends " +
		countInWords(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute), "minute") + " after the claim, or " +
		countInWords(wholeDurationUnits(delivery.CommitPullSettledFor, time.Hour), "hour") + " where it settled. " +
		"A record that fails to store is logged, and then only the claim, which holds the reads of its own server, " +
		"holds the pair. " +
		"A record that holds no whole-read marker (commit_pull_reads.answered_whole_at) holds no read off GitHub. " +
		"A read refused by a claim in flight answers that commit for its own request alone, from its own speculative " +
		"fetch or one ask of its own, and stores nothing, so it never answers without the head the other read is " +
		"finding. A read refused by a claim completed after the read began reads the stored rows and its bases " +
		"again, while one completed before it is in those bases already. A read refused by a failed claim asks " +
		"GitHub nothing and reads the discovery as failed. " +
		"Reads planned before any claim can each fetch the pair from GitHub. " +
		"Only the writer whose claim succeeds stores that answer. A read-only caller takes no claim: it reads " +
		"what holds the pair as a refused writer's read does, and where nothing holds it, answers the commit " +
		"for its own request alone.\n\n" +
		"Lookup eligibility is per repository and commit, not per result. Dispatch skips the lookup if it " +
		"already holds an open or merged pull request at that head, regardless of issue, unless that row's " +
		"attribution was stored from a read missing a source (pull_request_heads.attribution_complete false), " +
		"an unproven row among them, and names another issue or none, since the source it missed may name this issue. If GitHub names " +
		"no pull request with that head, a writer's read holds that answer as above before the reads of its server ask " +
		"GitHub about the pair again, and so do the reads of every Dispatch process that read the record of that hold " +
		"once it is stored: until a head is stored at the commit, at most " +
		countInWords(wholeDurationUnits(delivery.CommitPullHeldMost, time.Hour), "hour") + ", where Dispatch hears " +
		"GitHub's pull request events, and else " + countInWords(wholeDurationUnits(delivery.CommitPullSettledFor, time.Hour), "hour") +
		" where GitHub named pull requests, which settles the pair, and " +
		countInWords(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute), "minute") + " where it named none. Where " +
		"a pull request GitHub names is open or merged at another head with an attribution the read could not complete, " +
		"and credits another issue or none, the claim fails instead, for the rest of its " +
		countInWords(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute), "minute") + ", unless the " +
		"read's own GitHub deadline alone left that attribution incomplete, which releases the claim. A read-only " +
		"caller's answer holds no later read off GitHub. A later " +
		"pull request can still open at the commit.\n\n" +
		"A discovery that does not answer leaves every check it could change not known, never a commit no " +
		"pull request heads: an ask of GitHub that fails, by GitHub's error after its retries, a rate limit, the App's " +
		"refusal of that read, the token mint's failure or the read's own GitHub deadline, a read of Dispatch's own " +
		"rows inside that ask that fails, " +
		"a read of the repository that fails for any reason but the App not seeing it (a 5xx, a rate limit), " +
		"a failed read of the stored heads at the commit, a failed claim, an open or merged row at the commit " +
		"whose attribution is still incomplete after the read, or an open or merged pull request GitHub names " +
		"for the commit, wherever its head is, whose attribution the read could not complete and that credits " +
		"another issue or none. A pull request whose full read names no head repository, as a deleted fork's " +
		"does, has no commit messages to read, so that read's attribution is complete; a pull_request envelope " +
		"that names no head repository is not. Nor is an envelope whose body the listener cut from a pull " +
		"request whose head is in its own repository, while one cut from a fork's pull request is complete: a " +
		"fork's head is attributed to nobody whatever its title, body or branch say, so the cut hides no source " +
		"from it. A read that could not take a pull request's whole history (above) could not complete its " +
		"attribution, unless stored keys stood in for that history (above). How each check then reads is in the " +
		"first paragraph above.\n\n" +
		"A failed read of a repository holds no later read of that repository off GitHub, so the next read " +
		"asks again, while the branch steps of a writer's read made while it is fresh take it for their own. A " +
		"repository the App cannot see is held unreadable for delivery.BranchCommitStaleAfter. A cancelled " +
		"request is no failed discovery.\n\n" +
		"A read at the present time names in the server's log the failed reads each not-known answer rests on. Once " +
		"every check is answered, the read writes one Info line, dispatch: a results read answers not known for a read " +
		"that failed, for each such read, however many checks it served. The line carries log_id, the request's id, " +
		"which its access-log line carries too, or, for the merge bot gate's read, which has no request, an id that " +
		"read makes for itself. It also carries the dependency it read (a pull request's history, a commit's pull " +
		"requests or another of the dependencies below, or a read of Dispatch's own rows, such as the pull " +
		"request heads stored at a commit or the merges of an issue), the issue, repository, commit, branch, " +
		"merge or pull request number it read, the checks it served and the error. " +
		"Where the failure is an earlier read's, a claim another read of the same server failed, a stored row an " +
		"earlier read left incomplete or stamped with GitHub's refusal, or a repository or branch an earlier read of " +
		"the same server found the App cannot read, and that claim, row or hold names the read, the line also names " +
		"it: its id as earlier_log_id where that read had one (a request's log_id, a results read's or a POST " +
		"/results read-through's, the id a merge bot gate read makes for itself, an intake's delivery id, or the id " +
		"of a reconcile pass or of a merge-window pass), its time as earlier_at and its error as earlier_error. A row " +
		"judged incomplete because it held no whole-read marker names no earlier read. A history read that the " +
		"read's GitHub deadline stopped while its caller still waited also writes dispatch: a results read's history " +
		"read stopped at the results history deadline, with log_id, the issue, the pull request and its head, the " +
		"pages it asked for as calls (each page once, whatever its tries, a failed one included), the " +
		"comparison's pages left, the time its calls waited on GitHub and the time the read waited for its " +
		"results slot. log_id is on the lines of a logger made with it and on the access-log line of the read's " +
		"request, which adds it itself; other lines carry none. Every line a read at the present time writes through " +
		"its own logger carries the same log_id, the attribution lines Delivery writes within the read among them, " +
		"and a read at a cut writes none of them. Lines written through the process's default logger carry no " +
		"log_id, such as those of Delivery's branch and merge reads and of its reconcile, some of api's own, the " +
		"read of an issue's repository among them, and every line of a POST /results read-through. read_id is on " +
		"the lines that add it alone: Delivery's line of a history read that failed or met a rate limit, and its " +
		"line dispatch delivery: a read stamps a pull request head it could not complete, which a read writes with " +
		"the repository, the number and the cause wherever the stamp it leaves on an incomplete row names it (the " +
		"intake's, for a body the listener cut or an envelope that names no head repository, and a refresh's, for a " +
		"pull request or repository GitHub refused), each naming the id of the read it is part of, which within a " +
		"results read is its log_id, so such a line carries that id twice, and within a POST /results read-through " +
		"that request's log_id, on a line that carries no log_id; and the merge window's refresh and reconcile pass " +
		"summaries.\n\n" +
		"One read reads each of its dependencies from GitHub at most once, a page GitHub times out on, or answers 502 " +
		"or 504, being asked up to three times: a commit's pull requests, a pull request, its " +
		"commit list and the comparison of its history (two commits that name one pull request at one head, or " +
		"a discovery and the refresh of a merged row, read its history once), a commit on a branch, a merge a " +
		"commit holds, a repository's default branch and a head's check runs. The client looks up an installation " +
		"and its grant once for all its callers while its cache holds them, and mints a token where its cache holds " +
		"no unexpired one. " +
		"What a read keeps for itself, its answers, its memo of the histories it read and its memo of the database " +
		"rows it read and wrote, is dropped with " +
		"the request and never shared with another, except that the keep pass of a writer's read cut short stores the " +
		"answers its speculative reads had received whole, within the bounds above, and that a whole history a " +
		"writer's read validated through the comparison joins its process's memo of whole histories. What a writer's " +
		"read stores, that pass included, and each record it stored of a claim it completed or settled are shared by " +
		"every Dispatch process; the process's caches of App tokens and whole histories are shared by every results " +
		"read of one process, and the claims and the cache of default branches by the reads of one server, the API's " +
		"or the merge bot gate's. A results read keeps no cache of check runs: it reads them at each read.\n\n" +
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
		"not_completed, absent, no_head and not_derived_at give no_result. The read classes a conclusion as the " +
		"measures do (delivery.ProofOfCheckRun, measures.OutcomeOf), by cievidence.Conclusion.Class, which gives each " +
		"conclusion GitHub documents for a check run, a check suite, a job and a workflow run one class: pass, fail, " +
		"no result, cancelled or not completed. github_unreadable gives unread for " +
		"a missing App key, token mint failure, HTTP error, rate limit or deadline.\n\n" +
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
		"basis still matches it.",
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
