package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const resultsCurrencyClientVersion = "17.1.0"

var ciObservedOutputRunesText = routeDescriptionNumbers.Sprintf("%d", ciObservedOutputRunes)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/results",
	Auth:    authAny,
	Description: "The checks of the issue's Verification document in document order, each with its attributes (when, surface, run, negative_control, ci_check, ci_repo, subject, program; ci_repo, repository applicability for ordinary and CI-derived checks, owner/repo, served as written and absent where the block names none), serves (the references of the statements its block's serves attribute names, each as the block writes it, in the block's order; absent where the block names none), the version its words last changed in and their digest, and every result recorded against it from any issue, newest first: {issue, verification_artifact_id, checks}. A check's text is its words with every word that writes a URL with a scheme dropped wherever it stands (a bare URL, an autolink to one), each dispatch:// address kept as written, and any other Markdown link keeping its text and losing its target; a caller that sent Dispatch-Trees: 1 is also given text_tree, the check's whole content as the tree a reader is shown, links and references kept, and each result's observed_tree, the tree its observed text is shown as. A check's results come newest first by created_at, the time the recording transaction began, with id descending breaking a tie, and a client reading one result per check reads the first. Two results recorded in transactions that overlapped can come back in either order. Each check carries compared_with, the commits and branches its results are compared with, in the order they are asked about. For a before_merge check that is every pull request head Dispatch holds for the check's issue, each {kind: pull_request, commit, pull_request, merged, learned_at: {at, kind}}, merged true for a merged pull request's final head, the kind of time being read_at when Dispatch last read that pull request from GitHub (checked_at) and updated_at when the pull request's own update time, as its newest webhook event carried it (event_at), is the later of the two. Those are the open and merged pull requests attributed to the check's issue, and the open and merged pull requests its external links name (https://github.com/<owner>/<repo>/pull/<n>) in a repository it does not resolve to, each at the head its stored row holds now; the head of a linked one also carries that repository as repo (owner/name), so a reader can tell it from a pull request of the same number in the issue's own repository. For an after_merge check it is {kind: branch, branch} for the branch that issue's pull request merged into and for the repository's default branch, the default branch alone where Dispatch holds no merge of the issue. For a default_branch check it is the repository's default branch alone. Where that list is empty the check carries compared_nothing with its reason: no_pull_request_or_branch (the issue resolves to no repository, or a before_merge check's issue holds no pull request), repository_unreadable (Dispatch's GitHub App cannot read the repository) or read_failed (a read Dispatch makes did not answer). Each check also carries pass_stands {answer, roles, no_role, reason, subjects}: yes with the roles whose passes stand, and no_role true where a pass of a session that held no role of its recording issue stands, which roles never names as an empty role; no; or unknown where the repository could not be read, and, with reason read_failed, for a check CI proves with no subject whose check runs GitHub could not be read (ci state unread). A before_merge check whose heads a failed discovery of a result commit's pull requests in this read could add to (GitHub did not answer that read, Dispatch's read of the repository failed for a reason other than its GitHub App not seeing the repository, Dispatch's own read of the heads stored at the commit did not answer, or an open or merged pull request stored at the commit, or one GitHub names for it wherever its head is, lacks a source of its attribution, which a deleted fork's pull request, whose full read names no head repository, never does) also answers unknown for read_failed, whatever its subjects answer, except where a subject holds a pass and a fail at its commit, which stays unknown for pass_and_fail, each subject keeping its own state, and each of its results at a commit no basis names stands unknown for read_failed, except a result of a repository the issue links a pull request in that Dispatch's GitHub App cannot see, which stands unknown for repository_unreadable. For an after_merge or default_branch check with no known merge in any repository, a failed discovery in any repository leaves every result and pass_stands unknown for read_failed, also where the check holds no result, except a result of an unreadable linked repository keeps repository_unreadable; the check keeps every basis it would name, and an after_merge check, which names none then, carries compared_nothing read_failed in place of not_merged. With a known merge, only results of a repository whose discovery failed become unknown for read_failed, while other repositories' results and checks with none in the failed repository keep their answers, and pass_stands follows the newest deciding result unless a newer unknown precedes it (not_placed). A result left unknown for read_failed by a failed discovery names a linked repository in repo only where the result is of that repository and its discovery failed, and names none for the issue's own repository. A pass stands when its commit is at one of the compared commits, the check's words have not moved since it was recorded, and no retraction stands against it. A before_merge check compared with pull request heads names its subjects, the heads a pass must stand at: the head of each open pull request of the issue, or with none open the final head of the newest merged one, the one that merged last; each {basis, answer, reason, roles, no_role, results, ci}, its state from the results at its own commit alone: yes, no for fail or no_result, or unknown for pass_and_fail (a pass and a fail at that commit) or read_failed (a check CI proves whose check runs at that head could not be read), results the results that decide it. A pass of the check stands only where one stands at each subject, and its roles are the roles that passed at each, and its no_role is true only where each subject holds a pass of a session with no role; unknown takes the reason pass_and_fail where a subject holds a pass and a fail. Where Dispatch cannot tell which merged pull request merged last, since one holds no time of its merge, it names no subject and answers unknown for read_failed. Each result states two facts apart from each other. commit_stands {answer, basis, reason, repo} is where its commit stands: at_basis with the basis it matched (for a check compared with branches, the branch that carries the commit; a basis in a repository the issue links a pull request in, rather than its own, carries that repository as repo, owner/name, whether it is the head of a pull request linked there, as in compared_with, or a branch of that repository, which a result whose commit is taken to be of it is compared with), other_commit, or unknown with the reason (repository_unreadable, read_failed). An other_commit or unknown answer that a repository the issue links a pull request in decided, the one the result's commit is taken to be of, carries that repository as repo (owner/name), so a reader can tell it from an answer about the issue's own repository, which carries none. check_words_moved is whether the check's words moved after the result was recorded: true where the result's check_sha256 is not the check's digest and its check_version is not the check's version, since a check whose stored text another renderer version spelled keeps its version under a new digest. The result's own check_version stands beside the check's version. A result a retraction stands against carries retracted {reason, actor, created_at} and counts as no evidence. With no ?at=, each result also answers currency (current or older) where either word applies, for dispatch clients older than pi-envoy " + resultsCurrencyClientVersion + "; read commit_stands, check_words_moved and retracted instead. A check CI proves is one whose ci_check names a GitHub check run, with when before_merge, no run, a negative_control, and no result recorded against it. It is read from that run at the head of each open pull request of the issue, each in that pull request's own repository, or with none open at the final head of the newest merged one. One that carries ci_repo is read at the heads of the issue's pull requests in that repository alone, compared without case: the head of each open one there, or with none open there the final head of the one that merged last there; those heads alone are what it is compared with and its subjects, and Dispatch reads no check run of another repository for it. Its ci {run, state, case, detail, line, commit, repo, result} is the read of the open pull request of the highest number among its heads, or with ?at= the read at the first head the named commit is (pass_stands, not ci, is the verdict at that commit), and each subject carries the read at its own head: state pass, fail, no_result or unread; case the conclusion that decided it (success, failure, timed_out, action_required, startup_failure, stale, or another conclusion as GitHub wrote it), or neutral, skipped, cancelled, not_completed, absent (no run of that name at the head), no_head (Dispatch holds no open or merged pull request head of the issue, or none in the check's ci_repo where it carries one; no commit, and repo the check's ci_repo where it carries one, else none), not_derived_at (with ?at=, the named commit heads no open or merged pull request of the issue, or none in the check's ci_repo where it carries one, and Dispatch read no run there; commit that commit, no repo, and a detail that names the check's heads alone), read_failed (Dispatch cannot tell which merged pull request merged last, in the check's ci_repo where it carries one, and read no head; state unread) or github_unreadable (state unread); detail one sentence naming the case, with GitHub's own answer where GitHub could not be read; line the pull-request body line for the check, with one … in place of each run of consecutive dropped words; commit and repo the head read, and result the id of the result the read derived, for a pass or a fail. A result is derived from that run at each head read, for a pass or a fail alone, and is stored nowhere: id ci-run:<check run id>, role ci, actor {kind: github_app, id: the slug of the App that made the run}, session \"\", verdict pass or fail, commit_sha the head read, created_at the run's completed_at, observed the conclusion, the run's output title and summary cut to " +
		ciObservedOutputRunesText + " runes, and its URL, one a line, check_sha256 the check's own, and no event_seq. It is compared as a recorded result is, and stands at the head its run was read at. ?at=<commit> replaces compared_with for every check of the issue by that one commit, {kind: named, commit}. The only read of GitHub it leaves is the check runs of a check CI proves, read at its heads as on every read, and at the named commit too, in each repository where it heads an open or a merged pull request of the issue (in the check's ci_repo alone where it carries one), so a derived result stands at the named commit only where that commit is the head it was read at. A value that is not 40 lowercase hex characters is 400 INVALID_QUERY. An issue with no Verification document answers no checks." +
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
		"A result can stand only at a head in the repository that holds the result. Dispatch selects required " +
		"heads across repositories, except for a check that carries ci_repo (below). If any pull " +
		"request is open, every open head is required and merged heads " +
		"are only comparison bases. Otherwise, only the last merged pull request's final head is required.\n\n" +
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
		"issue's repository if none is stored. A writer's read stores the heads GitHub returns. A read-only " +
		"caller uses them only for that request.\n\n" +
		"The result write itself tries this lookup only once. A later read can learn a head that did not " +
		"exist then or whose webhook Dispatch missed.\n\n" +
		"A writer claims each repository and commit for a " + countWord(wholeDurationUnits(delivery.CommitPullReadStaleAfter, time.Minute)) + "-minute interval before applying its answer. " +
		"The claim is in flight until its holder ends it: completed once GitHub's answer is stored, settled (below), " +
		"failed where its ask of GitHub failed, or released where nothing was stored for a reason that says nothing " +
		"about GitHub (the store failed, or the request ended), which lets the next read ask at once. " +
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
		"attribution was stored from a read missing a source (pull_request_heads.attribution_complete false) " +
		"and names another issue or none, since the source it missed may name this issue. If GitHub identifies " +
		"pull requests but none has that head, Dispatch waits " + countInWords(wholeDurationUnits(delivery.CommitPullSettledFor, time.Hour), "hour") + " before trying that pair again. A later " +
		"pull request can still open at the commit.\n\n" +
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
		"branch, a head's check runs, and an installation and its token while the cached token is unexpired. " +
		"What a read keeps for itself, its answers and its memo of the commit messages it read, is dropped with " +
		"the request and never shared with another; what a writer's read stores, the claims, and the " +
		"process's caches of default branches, check runs and App tokens are shared.\n\n" +
		"Dispatch reads paged check runs once for each distinct repository and head, whichever checks read " +
		"that head, within one shared " +
		countWord(wholeDurationUnits(ciReadDeadline, time.Second)) + "-second " +
		"deadline. For each exact check run name, the highest run ID decides. Dispatch reads no check runs if " +
		"the issue has no check that CI proves.\n\n" +
		"A before_merge check that carries ci_repo is read at the heads of the issue's pull requests in that repository " +
		"alone. Dispatch compares the names without case and trims one trailing .git as GitHub does. Each " +
		"choice above is made among those pull requests alone: the open heads there or, with none open there, the " +
		"final head of the one that merged last there. If Dispatch cannot order those merges, the check " +
		"reads read_failed. Those heads alone are the check's bases and required heads, and Dispatch reads " +
		"no check run of another repository for it. A check that carries no ci_repo reads the heads of every " +
		"repository.\n\n" +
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
		"basis still matches it." +
		" Three options narrow the answer, each absent by default, which answers it as above; the answer under any of them is NarrowedCheckResults. ?results=drawn answers each check's drawn result whole, the newest no retraction stands against and whose not_counted is empty, else the newest, and every other result standing-only; ?results=standing answers every result standing-only; ?results=none answers each check with no results member. A standing-only result carries id, commit_sha, verdict, created_at, commit_stands, check_words_moved, retracted and not_counted as the whole result does, and standing_only: true, and none of its words, counts or trees, and no issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256 or event_seq: the check that holds it names its check, and check_words_moved answers for its wording. A check whose words the answer carries carries text only where it carries no text_tree, so a caller that sent Dispatch-Trees: 1 is given text_tree alone, and the check's text is the words of that tree's text runs, read by the rule above. ?check_words=none answers each check without text, text_tree, run and negative_control, and with words_omitted: true. ?check=<block id> answers that check alone, and no check where the document holds none of that id. The options combine; each is named once, and another value, an empty check or a repeat is 400 INVALID_QUERY.",
	Handler:   (*server).listCheckResults,
	Successor: successorIs(http.MethodGet, "/issues/{key}/checks"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the checks of the Verification document's newest version at the cut, with the results and the retractions recorded by then. It reads nothing from GitHub and writes nothing. So it leaves out the GitHub currency of each check and result, and the result that CI derives (ci-run:…). At a cut, from as_of or from a token, ?at= is 400 " + contracts.DispatchAsOfNotServed + ". " + asOfTypelessVersionAtACut, WriteNote: "A read-only caller's read reads GitHub and stores nothing. A writer's read stores what it read from GitHub, as it always has: the pull request heads of a result's commit (pull_request_heads), with the branch commits (branch_commits) and the attribution events (events) that come with them. Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context, and the check blocks are read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueCheckResults{}, Params: issueResultsQuery{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: narrowedCheckResults{}, Narrowed: true}},
	},
})
