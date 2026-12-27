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
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/results",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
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
		"Each check carries compared_with, the commits and branches it compares with, in the order Dispatch asks about them. " +
		"For before_merge, the available bases are stored open and merged pull request heads attributed to the issue or named in its external links (https://github.com/<owner>/<repo>/pull/<n>). " +
		"Each basis carries {kind: pull_request, commit, pull_request, merged, learned_at: {at, kind}}. " +
		"A merged basis contains the final head. learned_at uses the later of checked_at (read_at) and the update time from the latest pull request webhook (updated_at). " +
		"A pull request linked in another repository also names that repository as repo (owner/name), to distinguish pull requests with the same number. " +
		"Without ?at=, a before_merge check with branches compares only with matching heads. A branch name matches in every repository of the issue; `<owner>/<repo>:<branch>` matches only in that repository. Repository names ignore case. Branch names match exactly. " +
		"If branch filtering leaves no heads, compared_nothing and pass_stands.reason are no_pull_request_on_branches. Repository scope is applied first: an empty ci_repo scope keeps no_pull_request_or_branch, repository_unreadable or read_failed instead. " +
		"A before_merge check without branches compares only with the heads of pull requests on a branch that no check of the Verification document names, in any when, a branch counting as named only in the naming check's ci_repo repository where that check carries one; one that carries ci_repo uses that repository's heads alone. Where the issue has heads in its scope but none such, compared_nothing and pass_stands.reason are no_pull_request_on_branches. A check whose ci_repo is not a repository compares with nothing. This read answers a check that names no branch as it does any other. " +
		"An after_merge check uses only merges that bring the issue's work to the repository's default branch. " +
		"A default_branch check compares with the default branch alone. " +
		"Other compared_nothing reasons are no_pull_request_or_branch (no repository or no pull request), repository_unreadable (the App cannot read the repository), read_failed and not_merged. " +
		"Each check carries pass_stands {answer, roles, no_role, reason, subjects}. The answer is yes, no or unknown. " +
		"A pass stands when its result matches a basis, keeps the check's words, and has no retraction. " +
		"The answer is unknown if Dispatch cannot read the repository and has no comparison basis. A check CI proves with no subjects answers unknown (read_failed) if its CI is unread. " +
		"A before_merge check whose heads a failed discovery of a result commit's pull requests in this read could add to (GitHub did not answer that read, Dispatch's read of the repository failed for a reason other than its GitHub App not seeing the repository, Dispatch's own read of the heads stored at the commit did not answer, or an open or merged pull request stored at the commit, or one GitHub names for it wherever its head is, lacks a source of its attribution, which a deleted fork's pull request, whose full read names no head repository, never does) also answers unknown for read_failed, whatever its subjects answer, except where a subject holds a pass and a fail at its commit, which stays unknown for pass_and_fail, each subject keeping its own state, and each of its results at a commit no basis names stands unknown for read_failed, except a result of a repository the issue links a pull request in that Dispatch's GitHub App cannot see, which stands unknown for repository_unreadable. " +
		"For a check, such a failed discovery answers read_failed in place of no_pull_request_on_branches, since the head it missed could be on a branch the check applies to. " +
		"For a branch check with no known eligible merge, a failed discovery in a repository the check " +
		"uses for merge selection leaves its results and pass_stands unknown for read_failed, even where it " +
		"has no result. An unreadable linked repository keeps repository_unreadable. A scoped after_merge " +
		"check uses only its named repository. It gives compared_nothing read_failed instead of not_merged " +
		"when a discovery there failed. " +
		"With a known merge, only results of a repository whose discovery failed become unknown for read_failed, while other repositories' results and checks with none in the failed repository keep their answers, and pass_stands follows the newest deciding result unless a newer unknown precedes it (not_placed). " +
		"A result left unknown for read_failed by a failed discovery names a linked repository in repo only where the result is of that repository and its discovery failed, and names none for the issue's own repository. " +
		"For a before_merge check, the open heads it compares with are subjects. If none is open, the only subject is the final head of the last of those pull requests to merge. " +
		"If Dispatch cannot order the merges, the check has no subject and reads unknown (read_failed). " +
		"Each subject carries {basis, answer, reason, roles, no_role, results, ci}. Its state comes only from results at its commit. " +
		"A subject reads yes for a pass, no for fail or no_result, or unknown for pass_and_fail or read_failed. Its results are the IDs that decide that state. " +
		"A pass stands only when one stands at every subject. roles lists the roles whose passes stand at each subject. no_role is true only if each subject has a standing pass from a session with no role. " +
		"roles never includes an empty role. An unknown answer takes the reason pass_and_fail when a subject holds a pass and a fail. " +
		"Each result's commit_stands is at_basis with the matched basis, other_commit, or unknown with a reason (repository_unreadable or read_failed). " +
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
		"ambiguous means the runs that count ended and give no one outcome: runs of two or more workflow files, runs one suite's recorded attempts cannot tell apart, or two suites of one workflow file that give two outcomes; the detail names each run. read_failed means that Dispatch could not order the merges, in the check's ci_repo where it carries one, and read no head; that it could not read the CI checks maps; in legacy mode, that the listener's CI record lacks the workflow facts of a GitHub Actions suite the check needs, and the detail names the suites or says the head has no record; in event mode, that it could not read its CI record, that a gap of its CI record touches the run's name (two completed states of a run that no read of GitHub settled, a delivery the CI lane carried without its body, a run GitHub answered 404 or 410 to, a read the CI repair gave up a day after it fell due, a check suite whose completion, workflow run, attempts or runs the record lacks, a fact made before the CI lane's latest activation that no backfill read since covered, or no activation of the lane, or its suspension, which touches every name), where a gap of a suite the record knows touches only a name whose CI App is that suite's App; that the record holds a commit status of the run's name and no check run of it, since a commit status proves no check; or that the record holds no row of the head, only its commit statuses, or no facts of a GitHub Actions suite the check needs. A commit status never decides a check, and no gap a commit status alone holds keeps a check run from deciding one. The detail names the gap or the suites. Both read_failed and github_unreadable have state unread. " +
		"no_head means Dispatch holds no open or merged pull request head of the issue, or none in the check's ci_repo where it carries one; ci then names no commit, and names that ci_repo as repo where the check carries one. " +
		"detail names the case. For github_unreadable it includes GitHub's status and message when available. line is the result line for the check, the line that `dispatch results` prints under `Pull request line:` in every case but no_head, with one … in place of each run of consecutive dropped words. " +
		"commit and repo identify the head. result is the ID of a derived pass or fail. url links to that result's GitHub job when GitHub supplies a link. " +
		"A derived result is stored nowhere. It carries id ci-run:<check run id>, role ci, actor {kind: github_app, id: the App slug}, session \"\", verdict pass or fail, " +
		"commit_sha of the head, created_at of the run's completion, the check's check_sha256, and no event_seq. Its observed text gives the conclusion, output title and summary (limited to " + ciObservedOutputRunesText + " runes), and URL, one per line. " +
		"Dispatch compares it like a recorded result. It stands at the head where Dispatch read the run. " +
		"?at=<commit> replaces compared_with for every check with {kind: named, commit}. It ignores branches. " +
		"A before_merge check has no subjects on that read. It answers as a subject at the named commit would: no for fail or no_result, or unknown for pass_and_fail or read_failed. " +
		"Where no pull request in scope is open, this read can ask GitHub for missing merge times to order merged heads. In event mode, each check CI proves is read from Dispatch's CI record at every open head of the issue, or the final head of the last pull request to merge if none is open, of the check's ci_repo alone where it carries one. Legacy mode can list check runs from GitHub. " +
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
		"Each check names its comparison bases in compared_with, in the order Dispatch reads them. If there " +
		"are none, compared_nothing explains why. Each basis is named, pull_request or branch and can include " +
		"repo, commit, branch, merge_commit, pull_request and learned_at. A linked basis carries repo, and so does " +
		"the basis of a pull request of a fork's parent that Dispatch read through the fork, which names the " +
		"parent while its commit is the fork's. A " +
		"branch's merge_commit is the merge a result must hold on that branch.\n\n" +
		"An ordinary or CI-derived check carrying ci_repo applies only to that repository's actual heads " +
		"and branches, including the merge required on each branch. Invalid nonempty scope or missing " +
		"applicable heads never falls back to the issue's repository. A result of another repository never " +
		"counts, even at the same SHA. Blank scope preserves every unscoped required-head obligation. " +
		"A branch check whose ci_repo names the issue's own repository counts only that repository's " +
		"merges and failed discoveries. Ordinary checks derive no CI result.\n\n" +
		"A result can stand only at a head in the repository that holds the result. For a before_merge " +
		"check, Dispatch selects required heads across the repositories and branches in scope as above. " +
		"If any pull request the check applies to is open, every such open head is required and merged heads " +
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
		"any result names a linked commit. Each linked basis names its repository in repo. Each result uses " +
		"only the bases in its own repository. The record stores the other repository as commit_repo when " +
		"applicable. Results without a stored repository use the issue's own repository. This rule also " +
		"applies to before_merge results, so Dispatch does not ask the issue's repository about a commit that " +
		"only a linked repository holds.\n\n" +
		"GitHub can return 404 if asked to compare a commit that the requested repository does not hold.\n\n" +
		"compared_nothing gives the reason a check has no bases. no_pull_request_or_branch means there is no " +
		"basis to compare. repository_unreadable means the App cannot read the repository and Dispatch has no " +
		"usable branch basis. read_failed means a Dispatch read failed. With merged work but no cached " +
		"default branch name, Dispatch must learn the branch from GitHub before it can select an after_merge " +
		"basis. Without a GitHub reader this stays repository_unreadable or read_failed. not_merged means " +
		"the issue's work has not merged into a default branch.\n\n" +
		"For a branch basis, the commit must be on the branch and meet its merge requirement. A commit holds " +
		"a merge if that merge is an ancestor or the same commit. Equality needs no GitHub read. Branch " +
		"membership alone does not place a result if a required merge is unknown or absent.\n\n" +
		"Stored yes answers in branch_commits and commit_holds do not expire and remain usable without App " +
		"access. Dispatch does not store a failed read as no. If a needed read fails, the commit is unknown. " +
		"A known absent merge or an after_merge check without a merge needs no commit lookup. " +
		"Failed branch reads leave the answer unknown. GitHub's 422 not_available to a compare read " +
		"(a diff too long to generate) means the branch does not carry the commit, as ahead does. " +
		"The result reads other_commit, not unknown.\n\n" +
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
		"issue's repository if none is stored. A writer's read stores the heads GitHub returns. A read-only " +
		"caller uses them only for that request. In legacy mode, at an open pull request's current head where GitHub lists " +
		"a GitHub Actions run of a check's name (any name a check asks for or maps through .dispatch/ci-checks.yaml) whose check suite holds no run in the listener's CI record, " +
		"a writer's read also asks the CI reconcile for a whole read of that head " +
		"(pull_request_heads.ci_read_whole_sha); a read-only caller's read asks none, and the merge gate's one read at a head asks none.\n\n" +
		"The result write itself tries this lookup only once. A later read can learn a head that did not " +
		"exist then or whose webhook Dispatch missed.\n\n" +
		"A writer claims each repository and commit for a " + countWord(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute)) + "-minute interval before applying its answer. " +
		"The claim stays in flight until its holder ends it in one of four ways: completed, settled, failed or released. " +
		"The holder completes the claim once it stores GitHub's answer for a discovery the read's GitHub deadline did not cut and no discovery failure failed, an at-head pull request whose history could not be read being no such failure, and records the answered pair for every process. " +
		"Where the store wrote heads and none is headed at the commit, and the long hold below does not apply, the holder settles the claim instead, recording a " + countWord(wholeDurationUnits(delivery.CommitPullSettledFor, time.Hour)) + "-hour hold for every process. " +
		"The holder fails the claim where a failure the GitHub deadline did not cause failed the discovery (GitHub's commit-pulls read failed, or an open or merged pull request not headed at the commit was left with incomplete attribution not crediting the issue), including when storing that answer also failed, while keeping the writer's request-local overlay for the rest of this read. " +
		"The holder releases the claim, letting the next read ask GitHub immediately, when the caller's request ended before storing, when the GitHub deadline cut the discovery and no failure the deadline did not cause failed it, or when storing failed with no discovery failure (still keeping the writer's request-local overlay for the rest of this read). " +
		"A discovery the GitHub deadline cut, in any of its GitHub calls or in a wait to try one again, stores nothing, and the read answers that commit for its own request alone from what it read: each check it could change reads not known where what the cut left unread fails the discovery by the rules below, while a cut of the history of a closed, unmerged pull request alone leaves the commit answered as a whole read answers it. " +
		"A writer's read whose request ends before the read does keeps each answer its speculative reads had " +
		"already received whole: for up to " + countInWords(wholeDurationUnits(keepFetchedBound, time.Second), "second") +
		" from the moment that pass starts, which is itself up to " + countInWords(wholeDurationUnits(recordAnsweredBound, time.Second), "second") +
		" after the request ends, so the last store can run about " +
		countInWords(wholeDurationUnits(keepFetchedBound+recordAnsweredBound, time.Second), "second") + " after it, the read " +
		"applies each such answer under a claim of its own, as the read would have, and asks GitHub nothing more. " +
		"An answer the read asked for in its own serial walk, rather than ahead of it, and had not finished storing " +
		"when the request ended, is not kept: its claim is released, and the heads already stored remain. " +
		"Each claim its holder completed or settled is also recorded for every Dispatch process, so each later read on " +
		"any process takes the pair as answered and asks GitHub nothing about it until that hold ends. " +
		"Where GitHub named no pull request headed at the commit, the hold lasts until Dispatch stores a pull request " +
		"head at that commit, or for " + countWord(wholeDurationUnits(delivery.CommitPullHeldMost/2, time.Hour)) + " to " +
		countInWords(wholeDurationUnits(delivery.CommitPullHeldMost, time.Hour), "hour") + " after the claim, whichever " +
		"comes first, where Dispatch applied a GitHub pull_request delivery within the last " +
		countInWords(wholeDurationUnits(delivery.CommitPullHeldMost, time.Hour), "hour") + ", the repository read is no " +
		"fork and keeps its name, and GitHub named no pull request of another repository. Otherwise the hold ends " +
		countInWords(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute), "minute") + " after the claim, or " +
		countInWords(wholeDurationUnits(delivery.CommitPullSettledFor, time.Hour), "hour") + " where it settled. " +
		"A read refused by a claim in flight answers that commit for its own request alone, from its own speculative " +
		"fetch or one ask of its own, and stores nothing, so it never answers without the head the other read is " +
		"finding. A read refused by a claim completed after the read began reads the stored rows and its bases " +
		"again, while one completed before it is in those bases already. A read refused by a failed claim asks " +
		"GitHub nothing and reads the discovery as failed. " +
		"On the same server process, a writer's planned fetch registers the repository and commit before asking GitHub. A fetch that lands no answer leaves the registration as it lands; a whole answer keeps it until the leading read has finished its walk and the keep pass below. " +
		"A later read on that same process whose planned fetch needs that pair, after its own authorization check, joins the registered fetch within its own context instead of asking GitHub; a waiting caller cancels none of the leading fetch's work. " +
		"A whole answer or failure is shared with the leader's identity, each waiter taking its own copy, while a fetch that its caller's end or its GitHub deadline cut, in any of its GitHub calls, answers no waiter, which reads the pair in its own walk. " +
		"Read-only callers and unplanned serial-walk fetches never register or lead a flight; a read-only caller may join an existing writer flight, takes no claim and stores nothing. " +
		"Separate server processes do not join. " +
		"Joined fetches use Dispatch's own repository token, never the requesting caller's credential.\n\n" +
		"Lookup eligibility is per repository and commit, not per result. Dispatch skips the lookup if it " +
		"already holds an open or merged pull request at that head, regardless of issue, unless that row's " +
		"attribution was stored from a read missing a source (pull_request_heads.attribution_complete false) " +
		"and names another issue or none, since the source it missed may name this issue. If GitHub does not identify " +
		"a pull request with that head, Dispatch applies the completed and settled claim rules above. " +
		"A later pull request can still open at the commit.\n\n" +
		"A discovery that does not answer leaves every check it could change not known, never a commit no " +
		"pull request heads: GitHub's error after its retries, a rate limit or the App's refusal of that read, " +
		"a read of the repository that fails for any reason but the App not seeing it (a 5xx, a rate limit), " +
		"a failed read of the stored heads at the commit, a failed claim, an open or merged row at the commit " +
		"whose attribution is still incomplete after the read, or an open or merged pull request GitHub names " +
		"for the commit, wherever its head is, whose attribution the read could not complete and that credits " +
		"another issue or none. A pull request whose full read names no head repository, as a deleted fork's " +
		"does, has no commit messages to read, so that read's attribution is complete; a pull_request envelope " +
		"that names no head repository is not. Nor is an envelope whose body the listener cut from a pull " +
		"request whose head is in its own repository, while one cut from a fork's pull request is complete: a " +
		"fork's head is attributed to nobody whatever its title, body or branch say, so the cut hides no source " +
		"from it. How each check then reads is in the first paragraph above.\n\n" +
		"A failed read of a repository holds no later read of that repository off GitHub, so the next read " +
		"asks again, while the branch steps of a writer's read made while it is fresh take it for their own. A " +
		"repository the App cannot see is held unreadable for delivery.BranchCommitStaleAfter. A cancelled " +
		"request is no failed discovery.\n\n" +
		"One read asks GitHub each of its dependencies once: a commit's pull requests, a pull request and its " +
		"commit messages (two commits that name one pull request, or a discovery and the refresh of a merged " +
		"row, page its commits once), a commit on a branch, a merge a commit holds, a repository's default " +
		"branch, in legacy mode a head's check runs, and an installation and its token while the cached token is unexpired. " +
		"What a read keeps for itself, its answers and its memo of the commit messages it read, is dropped with " +
		"the request and never shared with another, except that a read of the same process joining its registered fetch takes a copy of that fetch's whole answer, and the keep pass of a writer's read cut short stores the " +
		"answers its speculative reads had received whole, within the bounds above. What a writer's read stores, that " +
		"pass included, and the record of each claim it completed or settled are shared by every Dispatch process; " +
		"the claims themselves and the process's caches of default branches, check runs and App tokens are shared " +
		"by the reads of one process.\n\n" +
		"In legacy mode, Dispatch reads paged check runs once for each distinct repository and head, whichever checks read " +
		"that head, within one shared " +
		countWord(wholeDurationUnits(ciReadDeadline, time.Second)) + "-second " +
		"deadline, and the check-state settler and the merge bot gate decide each check from the listener's CI record. " +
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
		"not_completed, absent, ambiguous, no_head and not_derived_at give no_result. The read classes a conclusion as the " +
		"measures do (delivery.ProofOfCheckRun, measures.OutcomeOf), by cievidence.Conclusion.Class, which gives each " +
		"conclusion GitHub documents for a check run, a check suite, a job and a workflow run one class: pass, fail, " +
		"no result, cancelled or not completed. In legacy mode github_unreadable gives unread for " +
		"a missing App key, token mint failure, HTTP error, rate limit or deadline.\n\n" +
		routeDescriptionNumbers.Sprintf("detail names the case; where it names an unread check-run listing, a failed read of the CI checks maps or of a CI record, or a read_failed selection, it is bounded to %d runes, but not where the fallback of a recorded absence names a failed read of the listener's CI record; other explanatory details (such as ambiguous runs, pending runs, fallback notes and not_derived_at head lists) are not clipped to that bound. For an HTTP refusal, it gives GitHub's status and any ",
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
		"recorded and derived results.\n\n" +
		"A check with ci_check that does not meet the CI rules, or already has an ordinary result, reads as an " +
		"ordinary check. An agent's record for a verified absent job does not make the check ordinary.\n\n" +
		"Comparison uses the check's issue, not the recording issue. A child's pull request does not become a " +
		"basis for a parent's check because the child recorded a result. A push does not rewrite a recorded " +
		"result. The old head ceases to be its basis when the pull request advances, unless another eligible " +
		"basis still matches it.\n\n" +
		"A read at the present time that may ask GitHub runs in one of the API's " + countWord(resultsComputationConcurrency) +
		" results computation slots and waits while every slot is taken until its caller stops waiting. " +
		"Across the API's results reads and the merge bot gate's reads, each server process bounds concurrent GitHub calls to a shared pool of " +
		routeDescriptionNumbers.Sprintf("%d", resultsCallPoolSize) + ", with at most " +
		routeDescriptionNumbers.Sprintf("%d", resultsReadCallCap) + " concurrent calls per read; a token mint and an installation lookup take no slot. Each call takes its per-read slot before the shared pool and releases both before it waits to try again. " +
		"Each results read also bounds its GitHub calls, all but the installation lookup of a fork's parent, to " + countInWords(wholeDurationUnits(resultsGitHubTimeout, time.Second), "second") +
		" from the moment it begins waiting for its results slot, ending them without cancelling database reads or writes; a discovery that deadline cut stores nothing, and what it answers and how it ends its claim follow the rules above, while answers needing no GitHub call stay intact. " +
		"In event mode, CI reads Dispatch's Postgres CI record without GitHub calls or either deadline.",
	Handler:   (*server).listCheckResults,
	Successor: successorIs(http.MethodGet, "/issues/{key}/checks"),
	Read: readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the checks of the Verification document's newest version at the cut, with the results and the retractions recorded by then. It reads nothing from GitHub and writes nothing. So it leaves out the GitHub currency of each check and result, and the result that CI derives (ci-run:…). At a cut, from as_of or from a token, ?at= is 400 " + contracts.DispatchAsOfNotServed + ". " + asOfTypelessVersionAtACut,
		WriteNote: "A read-only caller's read may ask GitHub for comparison facts and stores nothing. A writer's read stores what it reads from GitHub: the pull request heads of a result's commit (pull_request_heads), with the branch commits (branch_commits) and the attribution events (events) that come with them, the issue of a completely attributed head on the pull request's delivery row (delivery_pull_requests, followHeadIssue), the linked read a stored open or merged head makes due (pull_request_link_reads, unparkLinkedRead), and the bounds of the open lifetime. Closing without a merge or reopening removes former heads whose push is no later than the bound of the lifetime it ends (pull_request_former_heads, endHeadLifetime). A merge keeps former heads for result carries. " +
			"In legacy mode, at each open pull request's current head where GitHub lists a GitHub Actions run of a check's name (any name a check CI proves asks for or maps through .dispatch/ci-checks.yaml) whose check suite holds no run in the listener's CI record, a writer's read also sets that pull request's pull_request_heads.ci_read_whole_sha to the head, every such head of the read in one conditional statement (delivery.RequestCIWholeReads), which asks the CI reconcile for a whole read of each; the merge gate's one read at a head lists no check run, so it asks none, and the read writes nothing into the CI record itself. " +
			"In event mode the read reads Dispatch's CI record without asking GitHub for CI or writing into the record. " +
			"It also records, for every Dispatch process, each claim on a result commit's pull requests that it completed or settled (delivery.RecordCommitPullAnswered): it inserts or updates the pair's commit_pull_reads row, then deletes the rows whose hold has ended and that no other transaction holds. Each head it stores deletes the commit_pull_reads rows of the commit that head is at, in the head's own transaction (delivery.UpsertPullRequestHead). " +
			"Two of its writes run on a context the request's end does not cancel, so they go on after the caller has left: each record the walk makes, for up to " + countInWords(wholeDurationUnits(recordAnsweredBound, time.Second), "second") + " (recordAnsweredBound), and the keep pass of a read cut short (keepFetched), which for up to " + countInWords(wholeDurationUnits(keepFetchedBound, time.Second), "second") + " (keepFetchedBound) stores the answers its speculative reads had received whole, with their pull_request_heads, branch_commits, events, delivery_pull_requests, pull_request_link_reads, pull_request_former_heads and commit_pull_reads rows, under claims of its own; each record that pass makes runs on its bound, not on a bound of its own. " +
			"Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context, and the check blocks are read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueCheckResults{}, Params: issueResultsQuery{},
	},
})
