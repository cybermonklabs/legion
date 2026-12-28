---
title: Merge window
---
## Merge window

`DISPATCH_MERGE_WINDOW_REPOS` is a comma-separated list of `owner/name` repositories whose merge window facts Dispatch records and reads again, and whose pull requests the window judges.
An empty list turns the window off.
The worker refuses repository names that start with `.` or `-`.
Dispatch refuses to start if the list has an invalid entry or `DISPATCH_NATS_DISABLED=1` is set with a nonempty list.
`DISPATCH_MERGE_WINDOW_WORKER_URL` is the [conflict worker's address](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/README.md#merge-window-conflict-worker), required beside a repository: an absolute http(s) URL with no credential, which the deployment's Dispatch component renders where it runs the worker (`mergeWindowImage`).
No project setting adds a repository.
The window's reconcile and its evaluator run only in a process whose roles include `worker`.

`DISPATCH_MERGE_WINDOW_QUEUE_CAPS` gives repositories of that list a queue cap: comma-separated `owner/name=<cap>` entries, each repository one `DISPATCH_MERGE_WINDOW_REPOS` names and named once, and each cap a whole number of at least 1, such as `example/repo=10`.
The cap applies only while the recorded base-branch required checks include the exact name `merge-window`.
Otherwise the effective cap is 0: it holds no ready pull request and plans no tail removal, even above the configured cap.
Conflict, delivery-rank and unread-fact holds still apply.
Changing that requirement takes effect at the next evaluation of the recorded rules, without a cap-setting change.
A repository with no entry has no cap, and the window judges it as it did before the cap.
Dispatch refuses to start on any other entry, naming the setting and the entry.
The value is read at boot, so a new value takes effect at the evaluator's first pass after the restart that reads it, with no change of code.

`DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS` gives repositories of that list a running-holder limit: comma-separated `owner/name=<limit>` entries, each repository one `DISPATCH_MERGE_WINDOW_REPOS` names and named once, and each limit a Go duration of at least `1m`, such as `cybermonklabs/legion=90m`.
A repository with no entry has no running holder, and Dispatch refuses to start on any other entry, naming the setting and the entry.
A running holder is a pull request of higher effective delivery rank whose only missing facts of readiness at its head wait for the CI of that head (`mergewindow.RunningHolder`): GitHub's review decision there is `APPROVED` and its conflict result `MERGEABLE`, every other fact holds, and no required check failed, was cancelled or ended without success.
A required check still runs where a counted run has no conclusion yet or a counted status is pending: for a check the rules pin to an App, only that App's newest run counts, and for any other, the newest run of its name by each App and each status of its name (`mergewindow.RunningRequiredChecks`).
Merge-bot counts the same way where the rules take it from an App other than the bot's own (`mergewindow.MergeBotApp`); the bot's own merge-bot, and merge-bot pinned to no App, are the bot's output and no input of a running holder.
Readiness counts merge-bot by the same rule: the checks that judge a head (`requiredChecksRefusal`, `FirstUnsuccessfulCheck`) take it only from an App other than the bot's own.
A required check with no run yet runs where a check run of the App the rules take it from, or of any App where they name none, is queued or in progress at the head: the settlement carries each run's status while it has not completed (`cistore.CheckRunRef.Status`), and a run that completed with no conclusion, or whose settlement carries no status, shows no CI that still runs.
A `before_merge` result whose answer at the head is `not_completed`, a CI run there that has not concluded with no failure standing for the check (`mergebot.IssueResults.NotCompleted`), is no missing fact either, so the window asks the merge bot about such a pull request (`BotTake.Running`).
A running holder holds lower pull requests whose merge would add a conflict to it, as a ready holder does, until the first window pass after the limit from the head's first required-check start, and the held line names it, the check that shows its CI runs, and the end of its limit.
For a `before_merge` result it names the GitHub check of the repository whose run the result waits for (its `ci_check`, `mergebot.IssueResults.NotCompletedRuns`), where the result's `ci_repo` names no repository or names this one, in any case; it never names the result's block id: GitHub shows the check run to every reader of the repository, and the issue's project can be private.
On a public repository whose holder's own issue is of a private project, the line names only the check, and not that an issue's result waits for it, as its rank names nothing of that issue.
It is not ready: the bot takes it into no group, it lends no rank to the layers below it, and it holds no member of a group in flight, which still holds it.
The first required-check start is Dispatch's own time of its first read, at the head, of a run or a status of a required check, or of a check run that counts as evidence for one.
The intake's record of a head's checks, from a checks settlement or from CI events, and the reconcile's read of them store in the head's row of `pull_request_window_check_first_reads` (migration `20261224062257`) the earliest read of each check run of a name by an App, each commit status and each queued or in-progress run by an App, taken from the observation as it was read (`records`): a read whose transaction commits after a later read's keeps its own time.
The reconcile deletes the row of a head that is no longer an open pull request's head once the row is older than 72 hours.
Once the repository's rules are known, the read that writes the head's row stores the start (`required_check_started_at`): the earliest of those reads that counts by the rules in force at that read, the head's reads from before the rules were recorded included where no start is stored yet, and this read alone where one is.
The stored start only moves to an earlier read; no change of the rules and no pass judges it again (`RunningHolderLimits.Apply` reads it).
A new head starts a new limit, a merge of `main` included, and a run again at the same head starts none.
The end of a limit changes the window's input (`RunningHolderLimits.Apply`), so the first pass after it judges the repository also when nothing else changed.
Passes are scheduled by the evaluator's interval (`PassInterval`), not at the end of a limit: a pass that waits for the evaluator's lease, or for a GitHub token after a backoff, judges later, and the hold lasts until that pass.
The value is read at boot, so a new value takes effect at the evaluator's first pass after the restart that reads it.

`DISPATCH_MERGE_WINDOW_APPROVAL_CHECK` and `DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID` name the deployment's approval check: the name of a check run, and the GitHub App, by its id, whose run of it counts.
Both are set or neither; unset, approval is a standing approving review in every repository.
A repository of `DISPATCH_MERGE_WINDOW_REPOS` whose rules require a check of that name is in check mode (`mergewindow.Ready`), and every other one stays in review mode.
A repository's cutover is the step at which its rules require the check, and nothing in Dispatch changes for it: the window reads the rules at each evaluation.
Dispatch refuses to start with one set without the other, an App id that is not a positive whole number or is above 2147483647, the most GitHub's GraphQL `Int` holds, the name `merge-window`, or either one set while `DISPATCH_MERGE_WINDOW_REPOS` names no repository, naming the settings.
Set both, and run a Dispatch release that reads the check, before any repository's rules require it.
From the first complete pass after the restart that reads the settings, each pull request the reconcile reads holds a read of the check, or the check marked unread where GitHub's answer is no read of it, in review mode too.
The complete pass lists every open pull request but reads only those with an approving review at any commit or with reviews past the list's first page, and those Dispatch holds approved, queued or with their reviews unread (`readOpen`, `readRetained`), unless the repository's merge bot mode is not `off`.
There it reads every open pull request: each one the list answers, and each whose head row Dispatch holds open (`WindowReconcile.WithEveryPullRequest`).
So at its cutover a repository's other pull requests hold no read of the check: in check mode the window takes the check as unread where the head's checks name a run of it, and the repair pass reads each of those.

`DISPATCH_MERGE_WINDOW_CI_GATE` names repositories of `DISPATCH_MERGE_WINDOW_REPOS` whose pull requests the window labels `merge-window:held` while their verdict is held: comma-separated `owner/name` entries, each trimmed, lowercased, one `DISPATCH_MERGE_WINDOW_REPOS` names and named once; blank gates no repository (`mergewindow.ParseCIGate`).
After each decision in such a repository the window adds the label to a held pull request and removes it from a free or unread one, also where another writer changed it; a pull request whose labels no read has read, one with no decision at its current head, and one whose label already matches get no write (`Evaluator.setLabels`).
A pass that judges the repository compares the labels with the decisions it made; a pass whose input did not change compares them with the decisions recorded of that input (`merge_window_decisions`, `Evaluator.setRecordedLabels`), so a label another writer changed is put back, and a write GitHub refused is sent again, without a judgement.
No verdict reads the labels, and the completed input does not hold them (`fingerprintOf`).
The reconcile reads each pull request's labels, one page of 100, into its facts (`pull_request_window_facts.labels`), and a pull request with more keeps the labels it had; GitHub's answer to each write of the window's own becomes the pull request's labels at once.
Each write goes through the secrets broker's `GITHUB_MERGE_WINDOW_LABEL` profile and the airlock proxy (`DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL`, `DISPATCH_BROKER_CA_FILE`), on Dispatch's one session at the broker, which the merge bot's writes share, four at once at most.
A pass spends at most 20 seconds on label writes, summed over them (`Evaluator.LabelBudget`), since it holds the merge-window lease while it writes: a write GitHub has not answered by then ends with an unknown outcome, a write not yet sent is not sent, and the next pass compares the labels again and sends each that does not match.
After the pass's judgements, each current repository, and each repository in a retry wait whose labels the pass did not set (it did not judge it, or its judgement stopped before its decisions), has its labels compared with the decisions it recorded.
The App client it goes out on holds, records and counts it as one of the window's calls (`merge_window`) under the installation of App 5341240, whose token the profile holds, as the merge bot's writes through the broker are counted.
When a repository leaves the setting, the window removes the label of each open pull request whose last counted write was its own add, and no other label (`Evaluator.removeOwnLabels`): a counted write is one GitHub took, or an add of unknown outcome, which may have landed; a failed write and a remove of unknown outcome do not count.
It reads the journal of the open pull requests alone, so a closed pull request keeps the label until it opens again.
With no broker set it removes none, and logs once that such labels stand.
Dispatch refuses to start on an entry the window does not name or one named twice, and, with any entry, where no broker is set or where the broker does not serve `GITHUB_MERGE_WINDOW_LABEL` with a token that reads each gated repository (`newMergeWindowLabels`).

When adding pull request draft or stack fields, roll their listener before Dispatch.
The listener's pull request payload carries `draft`, `stack_read` and the pull request's stack (`stack_number`, `stack_base_ref`, `stack_position`, `stack_size`), and it publishes each merge group GitHub asks checks of or destroys on `notifications.github.<owner>.<repo>.merge_group`.
A payload of an older listener carries no `draft` and no `stack_read`: Dispatch then keeps the pull request's state unread and its stack as it was until the reconcile reads them.
The delivery intake decodes reviews only for repositories in the window (`intakeKey`).
In legacy serving it also reads the listener's check settlements for those repositories.
After [`ci-lane serve`](/legion/dispatch/server/ci-lane/), the window uses Dispatch's CI record instead.
The delivery intake decodes a merge group of a repository that `DISPATCH_MERGE_WINDOW_REPOS` or `DISPATCH_MERGE_GROUP_CANCELS` names [Merge-group cancel](/legion/dispatch/server/merge-group-cancel/), and records the window's facts of a merge group only for a repository of the window.

Three prerequisites come before a repository is named in `DISPATCH_MERGE_WINDOW_REPOS`:

- GitHub sends `merge_group` only to an App that holds Merge queues read and subscribes to the event.
  Until the deployed App has that grant and subscription, merge groups come only from the reconcile's queue read.

- The `gh` runs below use its configured credential, not necessarily Dispatch's deployed App credential.
  Before enabling a repository, verify that the deployed App can read `mergeQueue`, `stack` and the writers' reviews.
  Measure a complete pass with its installation token first, since a refused read fails the pass at that read.

- Grant the App Checks write for that repository, so the evaluator can post the `merge-window` check run.

- Where the default branch's rules require a code owner's review, the App reads the CODEOWNERS file and each pull request's changed files with Contents and Pull requests read.
  It reads no team's members, which needs an organization permission: for a file a team owns, the pull request's `reviewDecision`, which GitHub computes with team code owners included, answers.

`pull_request_heads` records a pull request's current head and branches.
Other tables hold the window's observations.
`pull_request_reviews` holds each reviewer's latest opinion, by submission time then review ID, and whether a writers-only read of GitHub returned it (`write_access`).
`pull_request_window_facts` holds draft, fork, stack, queue, closed-head and head/base mergeability observations.
With an approval check configured, it also stores the reconcile's last read of that check (migration `20261207014407`):
the head the read was at, the check's name, and GitHub's newest run of it by the configured App there, its id, App, conclusion and completion time, or none.
Beside that read it keeps the greatest run id of the check that a read has answered (`approval_check_answered`), which only the reconcile's write of a read writes, the greatest run id that the CI intake's view of the head asked a read for (`approval_check_asked`), which no read writes, and when the last ask was recorded, until a read of the open pull request that began after the ask, or the refresh that took the ask, ends it.
`pull_request_window_checks` holds the window's view of a head's checks (below) by pull request and head.
`merge_window_repositories` holds the default branch, its head, its required check names, the App each rule pins a required check to and whether a merge_queue rule applies (`required_check_apps` and `merge_queue`, migration `20261218084107`), and the pull_request rules' review requirements (migration `20261219115016`).
It records the highest required approval count and whether any rule requires a code owner's review, approval of the last push, all threads resolved or, through a `required_reviewers` entry, at least one approval.
It also holds the time of the last complete read and whether it found the repository private (`private`, migration `20261222135801`; null where no read of this release recorded it, which the check reads as public).
`merge_window_merge_groups` holds each merge group until it is destroyed and the webhook replay period has passed.
A queue read supplies only fallback group metadata;
a later GitHub event replaces that fallback, and neither another event nor another queue read replaces already recorded GitHub metadata (`delivery.recordWindowMergeGroup`).
[`TestedBases`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/tested_bases.go) accepts the event's base, not the queue fallback.
A queue read marks a group destroyed if no entry heads it and its record is more than an hour old.
This has the same effect as GitHub's destroyed event.
A headless entry prevents this prune unless it is `QUEUED` or `UNMERGEABLE` with a read pull request.
Other headless states, including unknown states, and headless incomplete entries still keep groups open.
A present head is always recorded and protected.
`merge_window_queues` holds each repository's merge queue as the last read of it found it, front first:
each entry's pull request and head, its place and its state as GitHub numbers and names them, its head commit where GitHub builds it a merge group, and whether a client put it in against a held verdict, the check the window posted at that head a failure when a read first found the entry there.
`merge_window_code_owners` holds, for a repository whose rules require a code owner's review, the complete read's last read of its CODEOWNERS file at the default branch's head, the first of `.github/CODEOWNERS`, `CODEOWNERS` and `docs/CODEOWNERS` that holds one, or why the read failed;
a failed read keeps a good read at the same head.
The CODEOWNERS query uses the same bounded retries as the other GitHub fact reads.
`pull_request_window_files` holds, for each open pull request the window reads in such a repository, its changed files at the head and base they were read at, a renamed file's earlier path too, or why the read failed.
A pass reads these lists for every repository it read, a complete read or a repair, after the repository reads and mergeability repair.
It chooses pull requests within 10 seconds, in the order it read the repositories.
A repository not chosen in time waits for the next pass and is named in a warning (`readPassFiles`).
The pass then reads until the later of its four-minute deadline and 35 seconds after choosing ends.
At its longest, 4 minutes 45 seconds (`windowPassMost`), the pass still leaves 15 seconds before the next is due.
It chooses at most 100 pull requests per repository, taking ordinary missing lists before catch-up lists.
Within either group it chooses pull requests whose readiness waits for code owners (`mergewindow.Ready` answers `code_owners`), then the rest.
Within each part, it takes lists that never failed at their head and base in number order, then the least recently failed (`merge_window_file_failures`).
The refresh that confirms a pull request's approval reads them too.
Both process ordinary work across the repositories they read before spending the time left on upgrade catch-up.
In each group, a pass reads every repository's readiness-blocking lists, in repository read order, before reading any of the remaining lists.
After missing and catch-up lists, the pass uses its remaining file-read time to reread up to ten complete lists across the repositories it read, oldest first.
A list becomes eligible at six hours old, even if its head and base branch name have not changed: an ordinary merge to the base can change GitHub's list at the same head.
A backlog can delay the reread past six hours.
The window keeps using the last complete list until a complete reread replaces it, unless the head, base, or recorded counts invalidate it first.
A failed reread, including a truncated response, defers another attempt for one hour.
A rate limit or the end of the file phase does not start that wait.
Each wakes the evaluator when it records any list.
The window reads a list again if the pull request's head or base branch name changes, if its last pull_request body gives other counts of its change (`changed_files`, `additions`, `deletions`) than the list was read at, if GitHub reports a force push to that base branch, or if that branch is deleted or created.
`merge_window_base_force_pushes` records these base branch events.
A recorded event makes listings that started before it unread, even if those listings finish after it.
Dispatch deduplicates deliveries by their GitHub delivery ID.
Two different deliveries in the same second can mark the same base because GitHub's timestamp and destination cannot distinguish a replay from a return to the same tip.
The next pass or an approval refresh reads the missing list with the normal bounds.
If Dispatch cannot record the invalidation, the push event's whole write fails with it and the event is handed back; past the head write's cap it is parked, and the park keeps the pushed branch owed (`merge_window_base_moves_owed`).
The next repair pass writes that branch's invalidation, marked uncertain, and ends the debt in the same transaction; no replay of the push is needed.
A base move the queue read finds with no push applied gets the same invalidation of the default branch, unless a push event applied the move while the queue was read.
Deploy the listener first.
Then replace Dispatch without overlapping the previous and new merge-window writers, keeping the listener and its delivery queue running.
The previous Dispatch build can acknowledge a push without marking it or finish a file read without checking the mark, so both its intake and file reads must stop before the new build migrates.
An old listener's push that reports a changed tip without the force flag marks its saved lists unread and sends their rereads through the shared catch-up allowance, even after the upgrade finishes.
Do not roll the listener back below this version while the new Dispatch serves the merge window: ordinary pushes would keep marking lists unread.
Before returning to a Dispatch build that ignores invalidations, suspend merge-window decisions and restore cache freshness before resuming them.
The migration treats saved lists as unread on every previously cached base:
neither the default-branch name nor the current branch rules prove that a branch could not move during the lifetime of those lists.
The scheduler and approval refresh share an allowance of 360 catch-up REST request attempts per hour across all repositories and Dispatch processes using the database, including file pages, retries and confirmation reads.
An exhausted allowance opens again one hour after its last admitted request.
A partially read list stays unread and starts over when it can be read again.
The allowance does not apply to normal file reads for new heads or retargets.
Dispatch records a list only if GitHub still reports the expected head and base branch name after listing.
For lists below GitHub's 3,000-entry cap, as for lists at the cap, Dispatch checks that the number of distinct file names matches GitHub's changed-file count.
A mismatch fails the read and leaves the list to be read again, except when the list reaches the cap and GitHub reports more than 3,000 files.
A pass forgets the files and failed file reads of a pull request that is no longer open.
Each page of the list is read within 16 MiB, the bound of the other large GitHub listings.
A page of 100 files past that bound is read again from the first page as pages of 10.
If a page of 10 still exceeds the bound, Dispatch records a missing list as unread and keeps an aged complete list.
One pull request's file read, its pages and the read that confirms its head and base, takes at most 30 seconds, less than the file reads' least time, so the first read of every pass meets its own bound before their end;
a read that bound cuts short records no list, and the reads go on to the next pull request.
A read that fails on its own, its bound among the reasons, records its failure, which puts that pull request behind those in its part whose read never failed there;
a read cut off by the end of file reads, a rate limit, or the catch-up allowance keeps its place.
The end of the file reads stops them where they stand and is no failure of the pass, so a backlog of file lists never keeps a repository's read from completing;
a rate limit ends that repository's file reads and is a failure of the pass unless it occurs during the optional rereads.
The pass log counts completed repository reads (`complete`), whole lists recorded (`files_read`), lists recorded unread because GitHub counts more files than the 3,000 it lists or a page passes the bound (`files_capped`), failed file reads (`files_failed`), and chosen lists left unread (`files_left`), including those held by the catch-up allowance.
It gives the time spent choosing lists (`files_choosing`) and the longest read that recorded a list (`files_longest`).
Changes to reviews, window facts, checks, repository facts, and merge groups notify the evaluator on `dispatch_merge_window`.
Base invalidation wakes it when the branch has an open pull request or saved files.
A complete read writes `merge_window_code_owners` before its repository update wakes the evaluator; a file read wakes it after storing the list.
A queue read that changes which pull requests are queued notifies through the rows it writes in the others, but a write of the queue record alone, as a refresh's queue read makes, wakes no evaluator:
its effect waits for the next timed pass, at most `PassInterval` later, while a complete read wakes the evaluator through its write of `merge_window_repositories`.
An older pull request event does not replace head, draft, fork or stack observations.
A queue move, and a push to a pull request queued or waiting for a queue read, requests a new queue read without asserting membership;
a queue read writes only the rows whose queue place it changes.
A standing approval counts only once a writers-only read of GitHub returns it (`latestOpinionatedReviews(writersOnly: true)`).
GitHub counts no approval from an account that cannot write to the repository, but a public repository accepts reviews from any account.
A review event proves no write access: its approval is kept without write access, counts for nothing, and wakes a refresh, which reads the pull request's reviews writers-only.
A writer's approval therefore counts a refresh after its event:
about two seconds, and up to four minutes and 45 seconds while a repair pass or a complete read and its file reads hold the lease.
While the pull request's reviews are marked unread, as a read that failed leaves them, no refresh reads them, and the approval counts only at a later pass's read of the pull request that no event fences off:
a complete read whose list read of it is fenced off reads it again directly, which narrows that wait and does not end it.
The first snapshot of the repository that an evaluator pass reads after the approval counts is the first to hold it.
A pass reads every repository's snapshot before it judges any ([The `merge-window` check run](#the-merge-window-check-run)), so a pass whose read of the repository came before the approval counted uses that earlier snapshot for any verdict it posts, and the write that counted the approval wakes the next pass.
The verdict can therefore follow the approval by one more evaluator pass, and by more where that pass does not judge the repository or its post waits for the check-write limits, a retry or a token mint (same section).

Readiness also holds the pull_request rules of the base (`mergewindow.Ready`, which the merge bot shares): no writer's request for changes standing, as many standing approvals, of the head or of an earlier head, as the rules require, by distinct reviewers, and, where they require a code owner's review, a standing approval by an owner of each owned file the pull request changes, a user the CODEOWNERS file names, or, for a file a team owns, GitHub's review decision `APPROVED` at the head (`pull_request_window_facts.review_decision`).
A CODEOWNERS file or file list the window could not read, a review decision no read at the head answered where a team owns a changed file, and review rules no complete read of this release recorded (`merge_window_repositories.reviews_read`) leave readiness unread, so the pull request neither joins a group nor holds others; so does `require_last_push_approval`, `required_review_thread_resolution` or a `required_reviewers` entry turned on, which readiness does not enforce, and, in check mode, any review rule.
A required check that failed at the head answers before an unread CODEOWNERS file, file list, review decision or review rules, so such a pull request is not ready and holds nothing; a turned-on rule that readiness does not enforce (`unenforcedRule`), and a review not ready, answer before the checks.
A pull request that a fact the window read already keeps from ready holds nothing either, whatever its unread fact says (`settledNotReady`): where its state, its reviews, its approval check, its review rules, a turned-on rule that readiness does not enforce, or its code owners were not read, its queue place was read and it is not queued, and its checks were read at its current head, where a required check failed, still runs or has no passing run (with the merge bot's strict head checks, has no successful run), the window asks nothing about its change, and a lower-ranked pull request whose change conflicts with it is not Not judged on it.
Its own readiness, and so its own verdict and line, still names the fact not read.
A pull request whose checks were read only at an older head, whose queue place was not read, or whose checks are the fact not read may still turn ready, so it still makes a lower-ranked conflicting pull request Not judged.
Its current head is the head its head row holds (`pull_request_heads`): where a read answered a newer head that the head row does not hold yet, its state stays unread and this rule reads the checks of the head row's head until the head row's repair (`headRow`) moves it, so a lower-ranked pull request stays free in that gap on a check that failed at the older head.

An approval or a request for changes recorded by an event stays unconfirmed until Dispatch records a writers-only read of the pull request's reviews.
During that interval, the window keeps the pull request in its snapshot with its reviews unread.
This prevents a new success for its shared head or a lower-ranked conflicting pull request, unless a required check at its head keeps it from ready (above).
A confirmed queue entry keeps its `Queued` success.
The existing stale-read rule still applies.
Outside the merge queue, a pull request that GitHub answers `CONFLICTING` at its current head and base is refused before its reviews are read.
It holds nothing, so a lower-ranked conflicting pull request can get a success.

`delivery.ReadWindow` reads the head rows and the reviews in two statements.
The evaluator's read (`delivery.Attributor.LoadWindowSnapshot`) and the tail plan's read (`delivery.ReadWindowTail`) run both statements in one read-only REPEATABLE READ transaction, so both statements read one snapshot.
The review statement itself identifies unconfirmed approvals, which covers a reader outside such a transaction, where each statement reads its own snapshot.
For that reader, a replacement between the statements counts as a confirmed approval or makes the reviews unread.
A recorded writers-only read ends that state whether it returns or omits the approval.
The omitted case includes an approval from an account that cannot write.

A writers-only read that fails marks the reviews it asked for unread, so the approval it was to confirm reads as unknown, not absent, until the next repair pass reads that pull request again, approved or not; a refresh that stops marks each approval it did not read the same way, and a read an event fenced off asks for another refresh while the approval is still unconfirmed.
The last observed membership stays unread until a queue read answers it at the current head.
In legacy serving, the window reads the listener's settlements and key-value CI record; a sparse settlement preserves failed checks it omits.
In event serving the window's view of a head's checks (`cievents.WindowView`) comes from Dispatch's CI record, which the [CI intake](/legion/dispatch/server/ci-intake/) builds from GitHub's events.
Each check name's newest run, the highest id across every workflow and App, decides: a pass, a failure or a run not completed, once the verdict rule has left out a `tester`, `architect` or `legion-verdict` run that `DISPATCH_VERDICT_APP_ID` does not admit.
Each context's newest commit status, in any state, merges with the runs of its name: a failure or an error fails the name, a `pending` status runs a name nothing failed, and a success passes a name no run decides and leaves every other name as its runs decide it.
A name that a gap of the record touches reads unread, never passed, whatever its runs and status say, and the window's own checks are left out (`windowOwnCheck`).
The rules of the selection that the results routes and the check states settler apply (`cichecks.Select`) do not apply to the window.
After each batch it commits, the CI intake records the view of each head of a window repository whose record the batch changed, for each open pull request whose current head that is (`delivery.CIWindow.RecordHead`); the reconcile records it again when it reads the head (`WindowReconcile.readChecks`).
Both read the committed record, and a view replaces the one held only where its generation, the stream sequence of the record's newest row, is not lower.
A push moves the recorded base only from the commit it extends.
A stack's chain of base branches steps onto no fork's pull request, since a fork's head branch can share a layer's name.

GitHub's events keep the window's state ([`window_apply.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_apply.go)).
The window reads GitHub's body where an envelope carries one (`githubbody.PullRequestOf`, `ReviewOf`, `PushOf`) and the capped payload where it carries none.
Each event's write is one transaction with its delivery's `merge_window` row of `applied_deliveries` and its repository's stream position (`merge_window_event_positions`), and the delivery intake acknowledges the event only after it commits, so a boot resumes at the first event the stored state does not hold.
A write that fails is handed back, under the head write's cap, and past it parked: its pull request owes one read (`merge_window_repairs`).
A marker (a body too large for one message), GitHub's Event Streams `merge_conflict`, and a review or checks settlement at a head the window does not hold each owe one read of the pull request they name.
A repair pass stamps `read_at` with the pass's start only where the delivery durable is bound and holds no window event the window has not applied:
its acknowledgement floor has reached the stream's last sequence read at that start, or the stream holds nothing for it, undelivered or unacknowledged.
The floor moves only on a message the durable's filters take, and the stream carries the agent, Dispatch, Slack and CI subjects they leave out, so one message of another lane after the last window event leaves a caught-up durable below that sequence.
Otherwise the window gives way after `GitHubReadBound`.
The merge window reconcile runs a repair pass at start and every five minutes (`WindowReconcile.Repair`), with a four-minute deadline for its repository reads, which the file reads after them can outlast by up to 45 seconds (below).
It starts with the repository whose last first turn was longest ago, or one never first, in configuration order.
It records each attempt and the first turn in `merge_window_reconcile_attempts` before starting its read.
Replicas share the rotation across lease handoffs;
a repository started near the deadline still gets a first turn on a later pass, and one the deadline leaves unstarted is a failure of the pass, logged as not started.
For each repository the repair pass reads the merge queue, which also answers the default branch and its head, so a push to the base whose event was lost is repaired there, and the default branch's rules, since no event the listener's App receives says a ruleset changed.
It then reads directly, at most 40 a pass and the longest owed first, each open pull request that owes a read:
each `merge_window_repairs` row, each whose head row holds another head than its facts, each with its state, reviews, stack or approval check unread, in a repository whose merge bot mode is not `off` each open head row with no facts, and in check mode each whose head's checks name a run of the check the last read does not hold.
It reads the CODEOWNERS file only where a push to the base touched a path GitHub reads it at or says too little to tell (forced, created, deleted, no commits or as many as GitHub lists, a commit naming no paths).
A pass reads pull requests' changed files in one step after every repository's read, for every repository it read, a complete read or a repair, quiet or not (`readPassFiles`).
The files' own state chooses what it reads:
each pull request with no current list recorded at its head, its base and the counts (`changed_files`, `additions`, `deletions`) recorded for that head, at most 100 a repository a pass, those whose read never failed first (`passFileHeads`).
So a push to an approved pull request has its code owners read in the pass that repairs it, a failed or cut read of a missing list is read again at the next pass, a backlog past 100 drains across passes, and a body that gives different counts at the same head has the files read again.
A repair stamps it only where every read the repository owed was made as well.
A complete read that leaves an open pull request with no mergeable answer, GitHub still computing the merges after a base move, owes another complete read at the next pass, up to three more at that base (`windowUnknownReads`;
`merge_window_repositories.mergeable_unknown_reads` counts the run for `mergeable_unknown_base`, so a new base move begins a run of its own):
one measurement on agent-infra read 87 of 100 open pull requests `UNKNOWN` 12 seconds after a push to main, and none 78 seconds after it.
Only a pull request that read answered itself counts (its `mergeable_read_at` at or after the read's start):
one the list records nothing of, unapproved outside a merge-bot repository or pushed since, keeps no answer however many complete reads come.

Each pull request owes a mergeability read when an event leaves the window with no answer at its head and base branch: a push to it, its opening, a retarget, or any event of one no read has answered (`merge_window_repairs`, reason `mergeable`).
The next repair pass reads it, one direct read; an answer of `UNKNOWN`, while GitHub computes, keeps the debt for the pass after.
A push that moves the base is different: the window keys each answer by head and base branch name, so every answer it holds was GitHub's at the old base.
Such a push records `base_moved_at`, and the next pass reads the repository whole; its list answers every open pull request's `mergeable` in the pages it already reads, which costs less than one direct read each.
A base the queue read finds moved with no push event the window applied, a lost push, reads the repository whole in the pass that finds it.

A repository is read whole at its cold start: when no complete read of it is recorded (`merge_window_repositories.complete_read_at`), or when a gap of the window's events was recorded after its last complete read began (`merge_window_event_gaps`).
It is also read whole by the slow reconcile, once an hour: at the repair pass twelve periods after its last complete read (`merge_window_repositories.repair_passes`), or at the first pass more than an hour after it by the database's clock, where passes were missed.
A gap is recorded where events may have been lost before the window applied them: the delivery durable created at the stream's next message with no start of its own while the window holds positions, the stream created again (its identity, `bus.StreamIDMetadataKey`, changed), the durable not caught up for the stream's MaxAge less an hour, a malformed or undecodable envelope of the repository, and a fall of the delivery durable's `NumPending` between two first deliveries by more than the one delivery takes.
Only a delivery lowers that count by one and only a stored message raises it, so a larger fall means messages left the stream before their delivery: a purge, an expiry or a loss (`intakeDelivery.checkMissed`).
A purge while no intake runs, or one that as many new messages mask between two deliveries, shows no fall; the slow reconcile bounds it.
A failed HTTP delivery never reaches the stream; Dispatch's webhook redelivery sweep has GitHub send it again, and the window applies it then.
A lost event that leaves no other evidence, a dismissal or request for changes, a draft flip, a retarget or stack change, a close, or an `opened` of a pull request no other event names, is caught by a gap where one is recorded, and otherwise by the slow reconcile, so no lost event leaves a pull request's state wrong longer than an hour.
The complete read reads the list of open pull requests, 100 a page.
From that list, it reads and records each pull request with an approval at any commit or reviews beyond the first page.
In a repository whose merge bot mode is not `off`, it records every pull request the list answers (`WindowReconcile.WithEveryPullRequest`).

Within the pass or refresh deadline, each GitHub read that times out or returns HTTP 502 or 504 is tried up to three times, with waits of one second and then two seconds.
This applies to installation and permission lookups, queue and branch-rule pages, the open list and direct pull request reads, further review pages, and the mergeability and CODEOWNERS queries.
Each GraphQL attempt takes its slot again, and it releases that slot before any retry wait.
The retry rule does not apply if a local slot wait ends before the query is sent.
The retry rule does not apply to a rate limit, cancellation, GraphQL field error or unreadable response.
`readPull` reads further review pages, subject to the ten-page bound and failure rules below.
It reads directly each pull request absent from what the list recorded that Dispatch holds approved, queued or with its reviews unread, and, in a repository whose merge bot mode is not `off`, each one whose head row is open.
For an unchanged, complete short page of branch rules, Dispatch reuses the decoded rules only after an authenticated `304 Not Modified` for the same repository, branch and installation.
It reads paginated rules in full.
A branch-rule read that still fails does not refresh the stored rule facts.
A pass due while the lease is held elsewhere, by a sibling's refresh say, stays owed: it is tried again about two seconds later, with no refresh of this process in between, until it runs or another process's pass serves those five minutes.
A refresh notification (`delivery.MergeWindowRefreshChannel`) wakes one refresh (`WindowReconcile.Refresh`), at least two seconds after the last read began, under the same lease and deadline as a repair pass.
For each repository in turn, the refresh reads directly each open pull request with an approval no writers-only read has returned, then that repository's merge queue if a queue move is due, then at most 20 of the pull requests an issue link owes the window a read of and whose read is due, the longest owed first; where it took 20 and more were due when it began, it asks for another refresh, which the loop holds two seconds.
Both a repair pass and a refresh repair stale mergeability for live print-mode processes, taking at most one minute of their four-minute deadline: a refresh before its reads, and a repair pass after its repository reads, with the time they left, so the first repository of a pass has the whole deadline.
[`readStaleMergeability`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_mergeable.go) bounds each batch, orders stale heads by the later of their last read and last repair attempt, and sends each repository's batch in the order of its first selected head, so omitted aliases and a slow repository cannot keep other heads from their turn.
A batch that leaves more candidates schedules another attempt without a notification, unless an earlier repair pass is due.
A due query that fails (the selection of a repository's queue move and approvals) marks that repository's unconfirmed approvals unread and the refresh goes on; a rate limit ends that repository's reads and marks unread each approval of it the refresh did not read, and the refresh goes on to the next repository; the refresh's deadline ends it and marks unread each approval it did not read; and any other failure leaves its other reads to run.
In a repository in check mode, the serving CI view can ask for a direct refresh of a pull request when it names a newer run of the approval check.
The request is recorded in `approval_check_asked` by `askWindowApprovalCheckRead`.
The refresh does not repeat a run already confirmed by the stored read at that head.
Each run id asks at most once and a newer one asks again, so a run of that name by another App, which no read returns, asks at most once.
No read writes `approval_check_asked`, so a read that stored a run still running stops no ask of that run's completion.
The refresh reads the asked pull requests with the approvals it reads, and ends each ask it took, whether the read wrote, failed, or found no pull request.
An unanswered request ends with the check marked unread and the reason for that pull request recorded (`answerApprovalCheckAsks`).
A view of a newer run can ask for another read.
Otherwise, a refresh that reads the pull request for another reason answers the check, or the next repair pass reads it.
An ask recorded while the read was in flight, or one whose read an event fenced off, which stamps it again and asks for another refresh, stays due.
The repair passes, the cold starts and the refreshes run on one goroutine and one connection of the lease pool (`merge window reconcile`, `WindowReconcile.Run`), so none runs beside another.
A process that lost that lease in the middle of a pass writes nothing more once the new holder has advanced the lease's generation, which it does before its first write ([Processes](/legion/dispatch/server/processes/)).
The `merge-window-github-readiness-repair` lease covers the separate reader for pull requests whose GitHub observations an event invalidated.
The `merge-window-github-readiness-sweep` lease covers the periodic sweep.
Neither readiness reader needs the ordinary reconcile lease.
A pull request whose reviews are unread is not read again by a refresh: the next repair pass reads it, so one whose reviews run past ten pages, or whose read failed, costs one read a pass, not one a wake.
A queue read answers every queue move recorded before it began, and a move recorded during it leaves another read due.
If the queue read still fails after the applicable retries, the next repair pass reads the queue again, subject to GitHub's wait after a rate limit.
The list is GitHub's own record of open pull requests and their reviews, unlike the search index, which can trail an approval and omit an approved pull request.
A direct read that finds a retained pull request closed removes its reviews, so it is read once; in a repository whose merge bot mode is not `off`, an open head row that the read's repair leaves open brings it back at each pass until the row closes.
An open pull request gets a head row if none exists.
If the stored head, head branch or base differs from the current read, the window refreshes the row through `Attributor.freshPullRequestHead`, on the window's clock (`WindowReconcile.headRow`).
In a repository whose merge bot mode is not `off`, it also refreshes an open pull request, draft or not, whose body claim is not current at its head and at GitHub's last edit of its body (`lastEditedAt`).
A review or a comment moves GitHub's `updatedAt` and not the body, so it reads nothing; a body edit whose event never reached Dispatch is read at the next pass.
If that refresh fails, the window owes a retry and reads the rank as unread only where the stored row still differs from its read or holds no current claim: a claim that an event stored while the refresh was in flight stands.
An exact external link decides the issue without reading the body.
Otherwise an agreeing row needs no GitHub read for attribution.
If an issue link already owes a read, that read repairs the row instead.
An incomplete attribution read leaves the rank unread and records the retry with the head row.
A pass takes old attribution retries before head repairs can add new ones, so it does not start a second head repair in the same pass.
An individual pull request or commit page read within a repair still uses the GitHub retry rule.
A repair that fails while the head row and the facts hold different heads marks the pull request's state unread, with that failure as its reason (`WindowReconcile.headRow`).
The reason stands, in every write of the facts a later pass makes, until a repair succeeds or the head row agrees with a read, also through a pass that leaves the repair to a read an issue link owes; the same failure on a later pass writes nothing.
If GitHub answers that a lower layer is closed or merged, the window omits it from the stack even when the attribution read cannot repair its open row.
This observation does not record a merge or change issue attribution.
An authoritative open read or a newer event that says the pull request is open clears it.
A head row written from an event holds the issue the event decides, read as the delivery reconcile would read it, though the listener cuts most bodies (`recordPullRequestHead`).
The listener carries the attribution inputs of a body it cuts, read from the whole body: its issue keys, the GitHub issues it cites and its `Dispatch:` trailer lines, with the version of the parser that read them (`prtext.ReadBody`, the envelope's `body_inputs`).
An event with them is attributed as one with the whole body, and its merge-bot claim is read from those trailer lines.
Three cut events read GitHub instead, each through the delivery reconcile and never on the event path:
an envelope whose inputs pass the 48K cap of a carried body, which the listener then omits (the permanent case, and no body Dispatch has measured comes near it);
an envelope of a listener of an earlier release, which carries no inputs at all (only while a rollout runs the two releases side by side, and over once both images carry the field);
and an event of a row written before this release, whose stored read inputs the reconcile fills once (`ListStalePullRequestHeads`), after which that row's events read nothing.
A cut envelope of this release within the cap, at a row this release wrote, reads GitHub neither at its event nor at the pass after it.
A head whose repository GitHub names null, a deleted fork's (the envelope's `head_repo_deleted`), credits nobody, cut or not, so such an event leaves the row read and stores no merge-bot claim; a read of GitHub stores the same.
The commit messages are read from GitHub only for a head and base whose keys no write stored: a write that read them stores the keys they name with the head and base they are proven to be of (`storeCommitKeys`), a merged pull request's own list, a list of one page whose last commit is the head, or else GitHub's comparison of the base and the head (`CommitMessageReads.readAt`).
A later event of that head and base is attributed from them (`storedCommitKeys`).
A complete write stores the digest of the inputs it read other than the commits (`read_inputs_digest`); an event at the row's head and base whose inputs have that digest reads no commit list and keeps the row's read (`keptHeadRead`), as does one at a row written before digests whose read credited the commits, where the event names no candidate of its own.
A write that could not read the commit list stores no digest, so the next event of that head reads the list again: a row GitHub refuses the commits of owes the merge window nothing and is read by its own events.
A write whose commit messages came from a list of a pair it could not name, which every intake read of a pull request's numbered commit list is, stores a mark that stands for no inputs: it keeps no event, and it does not read as a row written before digests, so no later write files that head's keys and every later event at that head reads the list again.
So a pull request whose issue needs its commit messages reads that list at every one of its events, until a read of the reconcile's, whose base is GitHub's own answer, files its keys and digest; dispatch://INFRA-10045 removes that read by comparing the base and the head, which names both.
An event that cannot change the issue of a pull request whose issue is decided without the commits, or of a row the reconcile last read, makes no GitHub read, and an event that can change the issue lands the new one at once.
An intake's commit read ends 20 seconds before the message's deadline (`headWriteReserve`), so a read GitHub holds leaves the row written, incomplete and unread.
An issue write that adds or removes a link to a pull request leaves its head row unread after its commit (`Attributor.LeaveLinkedHeadsUnread`), for the delivery reconcile.
For a repository the window serves, `Attributor.QueueLinkedReads` records a new pending generation in the issue write's transaction and wakes the refresh and evaluator at commit.
It records the change even if the first pull request head is not yet visible.
A pending read without a head uses no GitHub requests or places in the refresh batch.
A head repair that makes the pull request readable wakes its pending refresh.
That statement reads the head rows without a lock and locks only its own rows, last in the write's batch, so the issue write takes no head row and no owner for it, and a head write that holds the pull request's row does not hold the issue write.
A process that dies after the commit leaves the read owed, and the window's repair pass, at its start and every five minutes under its lease, reads it with no notification.
A repository the window does not run for, one it read before included, and a process whose window is off owe no such read and wake nothing; the delivery reconcile reads those rows.
The process and its API each hold that one list (`Attributor.WithMergeWindow`, `api.DepsInput.MergeWindowRepos`).
A repair pass, a cold start or a refresh reads at most 20 owed attributions per repository, oldest first.
The window owes a read after an issue link changes or a head repair cannot finish attribution.
Other unread heads remain the delivery reconcile's responsibility.
The head row stores none of the other facts the attribution reads (the body, the commit messages, the head repository), so that one read of the pull request applies the link, at the refresh the link wakes rather than at the delivery reconcile's next pass; until it does, the row keeps the issue of its last read for the results and the delivery timeline.
While the read is owed, the window says `Not judged: the Dispatch issue of #<n>` where it needs that issue's rank.
The window posts no new success from that rank, and a queued pull request keeps its queued verdict.
Stamping a head row as checked does not settle an owed read.
A read deletes the owed row only where it still holds the generation the read selected, and wakes the evaluator in the same statement, also where the issue did not change: each link change writes a newer generation, so a change made during the read keeps its own read owed.
A read GitHub refuses puts the owed row a minute ahead with its generation (`windowLinkRetryAfter`), so no refresh asks for it again before then and the next repair pass asks for it once; a new link change brings it back to now; a rate limit or the deadline leaves it as it is.
A response that supplies no attribution or omits an input a later read can get, such as a commit list GitHub failed to answer, leaves the read owed.
A read that got every other input and whose commit list GitHub refuses for good (a status that is no outage, a page that does not decode, an answer too large, a repository it cannot read) stamps the row and owes the window nothing, since no later read of that head gets more: the window judges the row's peers on what it holds, and the next event at a new head reads the commits again.
Only a read that completes attribution, or one whose last missing input is such a refusal, settles it.
If a refused head lookup stamps an open head without an issue, the same write marks its attribution pending for the window.
The delivery reconcile keeps its stamp.
A targeted refresh waits until the retry is due.
A merged pull request's pending entry ends without reading GitHub.
A repair pass or a cold start parks an entry for a closed but unmerged or not-yet-seen pull request without spending a request or a batch place, and the next head write that stores it as open or merged makes the entry due again.
The head write and the pass take the same transaction advisory lock for the pull request before they change its pending read.
If the head write commits first, the pass sees the open or merged head and does not park the entry.
A refresh whose attribution a later link change overtook before its write leaves the head row unread again and owes the window one more read (`leaveUnreadIfOvertaken`).
GraphQL's `stack` field supplies stack membership.
A refused stack field marks the stack unread.
GraphQL's `mergeable` field supplies GitHub's conflict answer in the same read, under the same write fence.
`CONFLICTING` records the answered head and base branch.
`MERGEABLE` records an affirmative pair and clears the conflict.
An `UNKNOWN`, null or absent answer clears that affirmative pair but retains the last conflict while GitHub computes the next answer.
A mergeability query can be retried after a transport failure, but not just because GitHub answers `UNKNOWN`; the scheduled mergeability repair reads it again.
Only a pair matching the head row's current head and base applies.
A push or retarget therefore does not reuse a conflict from a different pair.
A print-mode process requires an affirmative read begun at or after its database-clock boot cutoff (`delivery.Attributor.LoadWindowSnapshot`).
The process registry preserves that cutoff across re-admission; an ordinary reader with no cutoff keeps its existing interpretation.
With an approval check configured, the same fields also ask GitHub for the check at the pull request's head (`delivery.windowApprovalCheckSelection`): the head branch's last commit, the check suites there of the configured App, each with its own App and commit, and each suite's latest run of the check's name.
The suites are filtered by the App alone: GitHub's suite filter by name (`CheckSuiteFilter.checkName`) selects a suite by its own name, not by a run's, and on 2026-12-07 it answered no suite at a head of cybermonklabs/legion where the runs' filter by that name (`CheckRunFilter.checkName`) found three runs.
A filter is a request, not proof: a run counts only where GitHub's answer names the configured App as its suite's App, the pull request's head (`headRefOid`) as its suite's commit and the check's name as the run's own, and of those the run with the greatest id is the newest.
An App has one check suite at a commit unless it creates more, and the runs' filter answers one run in a suite, so the read asks for two suites and two runs in each (`windowApprovalCheckPage`).
An answer GitHub refused a part of, one whose last commit is not the head, or one with more than two suites or two runs is no read: it marks the check unread, never that no run counts.
The read is written with the other facts under the same event fence, at the head it read, and the window reads it only at the head row's head.
In check mode a pull request with no read of the check at its head has it unread where its head's checks name a run of the check's name, or its last read found a run at another head; with neither, it has no run of the check.
With a read at its head, the check stays unread while the serving CI view names a newer run, or the read's own run with a different conclusion.
The next repair pass reads a changed conclusion if no new refresh request is made.
A read answers each run the head's checks named before it began only where the head's checks did not change during the read, so a run of another App's is unread until one such read.
The serving view names the newest run of each check name by id, status and conclusion.
A run of that name from another App can be newer than the trusted App's run.
The window uses the stored approval read until it reads the trusted App's run again from GitHub.
A repair pass starts every `WindowReconcileInterval` (5 minutes), takes at most `windowPassMost` (4 minutes 45 seconds), and reads at most 40 pull requests per repository.
A pass that stops early or leaves reads owed does not update `read_at`.
If no pass updates it, the window holds no head once `mergewindow.GitHubReadBound` (15 minutes) has elapsed since the last update.
In check mode the repair pass reads open pull requests with an unread approval check, a run the last read did not answer, a changed conclusion, or a last read at another head.
GitHub's answer for the configured App decides.
A run of that name by another App is read again at each pass while the head's checks name it, since no read holds it.
Approval-check repair adds no reads in review mode or with no check configured, and without that configuration its selection remains the selection of a window without the check.
The mergeability repair is independent of approval-check mode.
A reconcile write does not replace head or review facts an event wrote after the read began.
Reconcile takes the checks of approved heads, and of heads with a run of the approval check, from the listener's CI bucket in legacy serving or Dispatch's CI record in event serving, without a GitHub check rollup.
A head with no usable record, or a failed read of that record, does not establish readiness.

A queue read failure keeps the last known membership unread and leaves the request pending.
A partial queue response establishes only the entries it identifies.
Another read repairs the unread entries.
Other failed reads leave `read_at` unchanged.
A review GitHub answers with no author, commit or time is no opinion and is left out: GitHub names no author for an account deleted since it reviewed.
A further review page or a direct batch query that times out or meets a gateway error gets the GitHub retries before its facts are marked unread.
A pull request's opinionated reviews are read at most ten pages deep; one with more, or whose further review page answers null, fails or does not advance, is still recorded, with its head and facts from the read and its reviews marked unread, so it stays in the window as Not judged on its reviews, unless it is outside the merge queue and GitHub answers it `CONFLICTING` at its head and base, which refuses it before its reviews are read.
That write has a one-second bound of its own, so a review page that the pass's deadline or a cancellation cut short still records the pull request.
After a rate limit, the pass's deadline or a cancellation, its head row waits for the next pass, since only a GitHub read of the pull request writes a missing head row.
Of the reads that leave reviews unread, only a review query that still fails after any retries fails the pass.
More pages than the bound, a null page or a page cursor that does not advance leave that one pull request's reviews unread and fail nothing, though each keeps its cause beside the mark and puts the pull request in the pass's WARN line (below), as a failed query does.
A listed pull request whose read fails does not stop the list: the pass reads and records the pull requests after it, then the retained pull requests (`readRetained`), then fails, and `read_at` stays at the last complete read.
Nor does a GraphQL error GitHub answers for one pull request of the list, other than for its stack or its approval check: where GitHub names the pull request's number, its state and reviews are marked unread with GitHub's answer as their reason and the pass reads it no further, and the pass reads the rest of the list and the retained pull requests, then fails (`acceptWindowErrors`, `readOpen`).
A direct read of a retained pull request that fails does not stop the direct reads either: the pass reads the pull requests after it, then fails.
A GraphQL error GitHub answers for one pull request of a direct read, other than for its stack or its approval check, marks that pull request's state and reviews unread with GitHub's answer.
A whole batch that still fails after any retries leaves the reviews of that batch's pull requests unread.
Either way the direct read goes on to the rest and the pass fails, but GitHub's answer that no such pull request exists (`NOT_FOUND`) is an answer and fails nothing (`readDirect`).
A rate limit, the pass's deadline or a cancellation stops the list or the direct reads at once.
One repository's failed read does not stop the next one's, a rate limit's included.
GitHub budgets each installation's primary GraphQL points and REST calls apart, and the [shared ledger](/legion/dispatch/server/processes/#running-more-than-one-process) holds reads under that installation's limit before they are sent (`github_rate_limits`).
The pass's error names each repository whose read failed, and only the pass's deadline or a cancellation ends the repositories' reads.
The file reads after them run until the later of that deadline and 35 seconds after their choosing (above).

Across Dispatch processes, each GitHub App installation has one GraphQL slot for bulk reads and a separate slot for targeted reads.
The full merge-window pass uses the bulk slot, and refreshes, queue-move intake and snippets use the targeted slot.
A targeted read can use its slot while a census page is in flight on the same installation.
Each process queues calls for the same installation and slot before taking a database connection, so one installation cannot fill the lane's connection pool with waiters.
Each lane uses up to four connections per process.
At that limit, another installation can wait for a connection.
A call that cannot take its slot within 20 seconds, or within the caller's earlier deadline, returns a slot-wait error without sending a query.
The merge window does not sleep after a query.
The pass and refresh log slot acquisition time as `wait` and the HTTP request time as `github_time`.
On an explicit secondary refusal from GitHub, Dispatch records the installation's backoff and pauses installation GraphQL across the App for GitHub's indicated wait as a precaution.
A query without a mutation costs one point of GitHub's secondary limit of 2,000 a minute.
The live driver observed one primary point per queue query and per list query without the approval check's selection.
On 2026-12-07 GitHub's dry run (`rateLimit(dryRun: true)`) priced a list page of cybermonklabs/legion at 1 primary point, without the approval check's selection.
The same day it priced the approval check's selection alone on a list page of 100 of that repository's open pull requests: 4 points with two suites and two runs in each, which the read asks (`windowApprovalCheckPage`), 4 with two suites and one run, 3 with one of each and 7 with five of each, against 1 point for the page without the selection.
An installation has 5,000 primary points an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).
Each pass logs its queries, points, open pull request list pages (`open_pages`), GitHub time, waits, unread facts, and wall time (`dispatch: merge window reconcile pass`).
It also logs each attempted repository's completion, stage, error and wall time as `dispatch: merge window repository read`.
GitHub read errors name the stage and the call or slot wait that was cut short.
It counts head lookups GitHub answered separately: missing heads (`heads_written`), mismatched heads or branches (`heads_repaired`), and completed owed attribution reads (`heads_read`); a lookup GitHub refused counts in none of them.
Each pass and each refresh also logs one WARN line for each pull request a read left a fact of unread (`dispatch: merge window reconcile: a pull request's facts are left unread`): the repository, the number, and under `unread` each fact with the whole answer that left it so, GitHub's own or the read's failure (`WindowReconcile.logUnread`).
The `requests` field in each pass and refresh log counts HTTP attempts by method and endpoint template, configured repository, App installation ID, and HTTP status.
It includes retries, attribution reads, installation lookups, and token mints.
An empty installation ID means the client did not know it, and status `0` means the attempt received no HTTP response.
Before the list replaced the search, complete passes measured on 2026-11-29 with `TestWindowReconcileLive` (`DISPATCH_WINDOW_LIVE=1`) used `gh`, so each time includes `gh`'s start:

| Repository | Approved open pull requests | Queries | Points | GitHub time | Waits | Complete pass |
| --- | --- | --- | --- | --- | --- | --- |
| cybermonklabs/legion | 170 | 10 | 10 | 13.9 s | 27.8 s | 42.9 s |
| The deployment repository | 99 | 6 | 6 | 9.2 s | 18.4 s | 28.8 s |

Those two passes took about 72 seconds together.
`TestAHeavyCompletePassStaysWithinItsBound` uses a historical fake-clock calibration of 11.1 seconds per 9 queries from an earlier search-page measurement.
Its 55-query scenario stays within 204 seconds.
That assertion is not a latency guarantee for current GitHub reads.

The list replaces the search, rather than adding a second enumeration.
For a calculated example of 470 open pull requests, `readOpen` needs `ceil(open pull requests / 100) = ceil(470 / 100) = 5` list queries.
This is a sizing example, not an observed repository count.
At that dry run's price, those five list queries cost five primary points and five secondary points.
With an approval check configured each list page also carries the check's selection, which the dry run priced alone at 4 points a page against 1 without it; no dry run priced the whole selection with two suites and two runs.
The baseline adds a separate one-page queue read, with no further review pages, retained direct reads or head repairs.
It takes six GraphQL queries and one branch-rules HTTP read.
Further review pages, retained direct reads and attribution reads add their existing costs.
In a separate measurement, a gVisor run of `TestWindowReconcileLive` on 2026-12-06 read eight list pages and one queue page from GitHub, without the approval check's selection.
Those queries cost nine primary points.
That pass took 38.70 seconds, including 12.47 seconds in GitHub queries and 24.94 seconds of pacing waits.
The driver read the real GitHub list, queue and rules through the role's App credential.
Its attribution reads and absent CI record were fixtures.
These times do not measure production attribution repairs.

### GitHub readiness observations

The independent readiness sweep records GitHub's review decision, effective review and check rules, check results with their App, and conflict state for an observed head and target base.
It reads the complete merge queue and lists every open pull request.
It reads the default branch's effective rules once and asks for check rollups in batches of 20, only for possible candidates whose trunk is that branch.
For a native stack, the trunk can be the default branch even when the pull request's immediate base is another branch.
Other pull requests count toward coverage without a rules or rollup read.
A request for changes leaves a positive decision unread until GitHub shows that the same reviewer replaced the request with a later approval, or that GitHub dismissed the named review.
A review dismissal leaves approval unread until GitHub reports the named review dismissed and confirms the aggregate for the observed head.
A ruleset event leaves the rules unread until the default branch's effective rules reflect the delivered policy for that branch.
A status or check-run event can leave a required check unread before the combined check result settles.
That invalidation applies to the observed head or validated test merge.
A check run from a different App does not replace a check result pinned to one App.
Dispatch keeps recent runs by repository, commit, name, and App even before it knows which pull request uses that commit.
A later read cannot expose a superseded run on either commit, even when a direct read was the only source of the newer run.
Check events on a pull request already known not to be a candidate do not start a repair.
Before the first observation, the last recorded default-branch rules can filter check events for a pull request targeting that branch, if no ruleset event has arrived.
When an observed candidate's rules become unread, the window keeps check events without starting another repair.
Only runs required by the verified rules can leave a pull request's check results unread.
Status, ruleset and check-run deliveries use the Dispatch intake's explicit `notifications.github.<owner>.<repo>.readiness` subject, not the repository authority subject.
It starts at most once per five-minute period and allows six minutes and 30 seconds per repository.
The separate readiness coverage clock records the start of the last sweep that covered every subject and read the queue.
A missing page is not coverage.
An explicit `UNKNOWN` conflict result does not mean the pull request is mergeable.
A candidate with that result still needs readable review, rules and head checks to count toward coverage.
A push to the target branch marks the conflict result `UNKNOWN` and the test-merge checks unread.
The next readiness read verifies the target ref and the test merge's two parents with GitHub before it records those facts again.
Each sweep logs the subject count, candidate count, rule reads, time spent on GitHub calls, total elapsed time, and whether the sweep completed.
The independent observations do not change admission in this release.

To roll back the readiness reader, redeploy the previous image.
Keep the tables and their migration record.
For a database rollback in a maintenance window, stop all processes that use the reader before running the readiness down migration.
It discards the observations and deletes the migration record in the same transaction so a later release can create the storage again.

### The `merge-window` check run

The window's evaluator (lease `merge-window`, `mergewindow.Run`) posts a check run named `merge-window`, through the App, to the head of each open pull request of those repositories that may land on the default branch and that is queued, or is not a draft and is approved at any commit or holds reviews not read, an approval no writers-only read has returned among them, and to each open merge group's commit; in a repository in check mode, a run of the approval check read at its head, or that check not read, takes the place of an approval and of reviews not read.
A pull request may land on the default branch where its trunk is the default branch or was not read, or where the default branch was not read (`mergewindow.window.subject`, `mayLandOnDefault`).
In a repository whose `DISPATCH_MERGE_BOT_MODES` entry is not `off`, it posts one to the head of each open pull request that may land on the default branch and is queued or not a draft, approved or not.
It runs once at start, after each write of the window's facts (`dispatch_merge_window`, which an issue link's mark that owes the window a read, and the end of that read, also notify) and each event commit (`dispatch_events`, which carries a change of a priority, a board rank or an issue link), two seconds apart at least, and five minutes after a pass at most (`mergewindow.PassInterval`); a pass is also due at the moment a repository turns unread and the window gives way on it (below).
Each statement that inserts rows into the decision journal (`merge_window_events`, below) notifies `dispatch_merge_window`, so the start or end of a merge-bot group, which writes its journal rows directly, wakes it too.
A change of an issue's results, plan, acceptance runs or design gates wakes it through `merge_window_dispatch_changes`: the change's own trigger writes a record there where the window has read a repository, that insert notifies `dispatch_merge_window`, and the evaluator's next pass takes every record and turns it into a journal row for each open pull request it touches (`merge_window_journal_claimed_dispatch_changes`, which takes the pull requests of a repository whose merge bot reads claims by those claims), so a record that touches none leaves no row.
A pass reads every repository's snapshot, one after another, before it judges any repository: [`Evaluator.pass`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/evaluator.go) calls `Evaluator.classify` for each repository, which reads its snapshot, and only then `Evaluator.judge` for each repository that is due, which judges from that snapshot.
Each read (`delivery.Attributor.LoadWindowSnapshot`) is one read-only REPEATABLE READ transaction, so the facts and the queue record it reads are one snapshot of the database.
For a repository whose merge bot mode is not `off`, that read takes every open pull request that is not a draft (`delivery.Attributor.LoadEveryWindowSnapshot`), and the pass adds the merge bot's facts of the repository (`mergebot.View`): the members of its groups in flight, the heads it excluded and each pull request's revision of its issue's results, plan, acceptance runs and design gates, and of the open pull requests the gate places for that issue by explicit claims, all part of the completed input.
The bot and the window use the issue whose external link is the pull request's own URL.
If no issue links the pull request, they use the issue named on a standalone `Dispatch: KEY` line in its body.
That line names an issue only where the issue belongs to the pull request's repository.
An issue mentioned elsewhere does not count.
If neither source names an issue, the pull request has no issue rank and the bot reads no issue checks or acceptance for it.
If a declaration names no issue of the pull request's repository, because no issue has that key or the issue belongs to another repository, the bot leaves that pull request out without holding any other pull request, and the check gives the same answer for both keys.
A failed issue read leaves the rank unread.
Each read of a declaration records whether the head branch is in the pull request's own repository; a pull request event that names no head repository leaves the declaration unread until the window reads the pull request.
An event of an issue's conversation, delivery or people's state (an ask, a comment, a message, a thread, a claim, among others) moves no revision.
A change of the open pull requests the gate places for the issue moves it, though such a change writes no event: another pull request's `Dispatch:` line that names or stops naming the issue, a declaration that goes unread or is read again, or an owed link read.
There a pull request holds others by its rank only while the bot would take it at its current head, and a member of a group in flight holds a conflicting pull request at any rank; the view keeps each such answer that read every fact while the pull request's facts, its base, its repository's rules and its issue's revision stay as they were, and the CI records of the listener's that its read folded keep their version (`mergebot.TakeCache`).
That version comes from a watch of the CI bucket's record keys that reads no record (`cistore.RecordRevisions`): it digests the bucket stream's creation time and each folded record's spellings with their revisions, so every Dispatch process that watches the bucket gives the same version for the same records, and a write of such a record, as of a merged or body-claimed pull request's at the commit, makes the repository due with no read of the bucket.
A spelling leaves the version once it is the bucket's MaxAge old, even before the server removes it, and the settler's read of the head leaves it out of its fold from the same moment.
In the event serving mode an answer that rests on CI is not kept: no version guards it there, so each pass that judges the repository reads it again.
For a snapshot read in the legacy serving mode, the view keeps an answer only if the watch's local generation stays unchanged across its results read; unrelated writes after that read do not invalidate it.
Until the watch has read every record, after a start, a connection gap or a detected bucket replacement, the record versions are unread, and the window certifies no completed input of a legacy snapshot while they are unread; a snapshot read in the event serving mode folds none of the listener's records and waits for no watch.
A fact of the bot's that the pass cannot read, an issue's results or design gate whose read failed among them, makes each verdict it could change not judged.
After a failed read of an issue's results or design gate the pass is due again by itself, since no input of the window moves when that read works again: 5 seconds after the pass ends at first, and at most a minute, or at the end of a mint hold that is later for a replica with no cached check token.
No other unread fact sets such a retry.
One of the snapshot's moves the input when its read works, and the pull request's own `ci`, which the bot reads at GitHub, is asked for again at the next pass that judges the repository.
It then asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow.Evaluate`), and posts changed verdicts.
It sends them subject by subject, each with every question its verdict reads, in two tiers.
First it serves members of a group in flight, the top-ranked subjects at those members' heads, and ready pull requests the merge bot would take, in the order it may admit them.
It takes each subject whole when it fits the remaining budget.
It uses the budget left for the other subjects, least recently served first.
The budget is the worker's measured pace, the answers it gave the last pass the deadline stopped (64 before any pace is known), and a first-tier subject larger than it goes to the second tier; only a second-tier subject larger than the budget left is split, taking it whole on its turn from where its last turn stopped, and a subject's turn ends with its attempt, its unanswered questions resent on its next turn.
The pass sends no request once less than the worker's five-second margin remains before its deadline.
The evaluator also hands a judged snapshot and its evaluation to the configured [print-only merge bot](/legion/dispatch/merge-bot/).
The hook keeps them without I/O; the bot's separate loop reads GitHub and records proposals and outcomes outside the evaluator's lease.
Worker reads share a five-minute deadline, which each conflicts request carries: the worker answers by it every question it finished and an error for each other one, the pass keeps every answer it got, and an unanswered question leaves its subject not judged, never held by fewer holders and never given another subject's verdict at its head.
Where the repository has a queue cap, the window gives its places once for each way the missing answers may come, each head waiting on answers taking no place or the places of any set of its subjects that may turn out free, and frees a candidate, or makes it wait, only where every way does so alike; else the candidate is not judged, as is every subject at such a head.
With more than four subjects waiting on answers, every candidate under the cap is not judged unless the queue has a place for all of them at once.
Answered questions are reused while their commits remain relevant; transient failures retry with a delay of five seconds to one minute, and deterministic stale stacks wait for changed inputs.
Outside a confirmed queue place, readiness in review mode needs a standing approval: one at the head, or one of an earlier head of the pull request, whatever commits follow it.
The window counts an approval as GitHub counts it under rules that neither dismiss an approval on a push nor require an approval of the last push: an approving review GitHub has not dismissed counts at every later head, after an ordinary commit, a merge of the base or of another branch, a merge of three or more parents, and a rebase or force push alike.
A review GitHub dismissed counts for nothing, and a writer's request for changes stands at every head until that writer approves or GitHub dismisses it.
A code owner's approval counts for that owner's paths, those of the files the current head changes, so a path of another owner that a later commit adds needs that owner's approval.
The pull request's own standing review does not depend on the conflict worker.

With such an approval, the pull request is ready only once every check the repository requires has passed at its current head: a check run concluded `success`, `neutral` or `skipped`, or a commit status in state `success`.
A check pinned by the rules (`required_check_apps`) needs a passing run from every App they name.
A same-name commit status or a run from any other App does not count.
The window reads the newest run of each name per App from the CI record and from the settlement's [`check_runs_by_app`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/README.md#ci-check-settlement).
It judges each run by its own conclusion.
When no rule pins the check, the newest run from each App and each same-name commit status must pass.
An older run from another App that failed still fails an unpinned check beside a newer run that passed.
Each required check's own result counts, not the end of all the head's checks, so a check the repository does not require holds nothing back, also while it runs.
A required check that failed, is still running, is left unread by a gap of the record, or has no run from a required App leaves the pull request not ready.
The verdict names the check and how it stands.
The window's own check runs do not hold readiness, nor does the bot's own `merge-bot`: a run of App 5341240, or a `merge-bot` that no rule pins to an App, as [`requiredChecksRefusal`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/ready.go) defines.
A `merge-bot` that the rules take from another App holds readiness as any pinned check does, and the decision journal records its concluded runs.
No view of the current head's checks, or a failed read of its CI record, leaves readiness unread, and a view of an older head says nothing of the current one.
A pull request in the merge queue stays ready by its place there, whatever its checks say.

In a repository in check mode, approval is only a run of the approval check by its App at the current head, concluded `success`, and the line's basis says `approval check <name> passed at <sha7>`.
An approving review alone, a run of the same name by another App and a run at an older head supply no approval, and no approval check counts across a merge of the base: the check's writer posts the check at the resulting head.
A run still in progress, one that concluded otherwise, or none at the head leaves the pull request not ready, and the verdict names the check and how it stands; an approval check that was not read leaves readiness unread.
The window reads the configured approval App directly from GitHub.
It judges other pins for that check name from its view of the CI record.
A pull request in the merge queue stays ready by its place there in both modes.

The conflict worker returns both `forward_merge_only` and `base_merges_only`.
The merge window reads this answer for delivery priority, and the merge bot reads it for an owner's acceptance.
The former accepts only clean base merges with their clean trees; the latter accepts every two-parent base merge whatever tree it records: a clean merge, a conflict resolution, or a merge that adds another edit.
A two-parent commit beside a base commit the branch already holds brings nothing in, and both fields accept it only where it records the branch's own tree, so it hides no edit.

An unchanged completed input repeats no worker work.
Immutable conflict answers remain cached.

The completed input is shared in Postgres under the evaluator's lease.
A changed pass invalidates it before posting, and only a complete pass restores it, so a partial pass or another replica cannot skip a stale verdict.
It is the input of one build: the commit the image build stamps (`buildversion.ConnectionBuild`), the version of the verdict rules and the conflict method's version, so a new release judges each repository once again, and writes only the verdicts that change.
While replicas of two releases share the lease, a pass of one release after a pass of the other judges again.
A conflict answer of another method than this build's (`conflicts.MethodVersion`) is no answer, and before a repository's first complete read, which gives the base, the worker is asked nothing.

A pull request waits while its merge would add a conflict to a ready pull request of higher delivery rank: its issue's effective rank in Dispatch's one board-rank order across projects, in which an issue's priority orders nothing (`compareEffective`); two different issues that share an effective rank hold neither the other, and a pull request with no issue ranks lowest.
To get that priority outside the queue, the pull request must not belong to a Dispatch issue in Backlog.
In review mode, it must have a standing approval at its head, or at an earlier commit from which the worker verifies that only merges of the default branch lead to the head.
An ordinary commit after the approval breaks the carry, even if the branch also merges the default branch.
If the carry cannot be read, a conflicting lower-ranked pull request gets no new success on that missing fact, and the next pass retries the read.
In check mode, the trusted approval check must pass at the current head.
The requirement applies to holds by rank, stored stack lending and priority for limited queue places.
It does not change which standing reviews count for the pull request's own check, including a check shared by several pull requests or read for a stack.
Outside the merge queue, a pull request with `CONFLICTING` at its current head and base is not ready.
Its approvals do not make it a holder.
A pull request whose read queue place matches its head stays ready and retains its hold.
A pull request's issue is the one its attribution names.
A key in its branch name or its text names an issue only where the issue belongs to the pull request's repository, so the attribution goes on past a key of another repository's issue as past a key that names no issue.
A `Dispatch:` line in its body or its commits stops the attribution at any key it names: where no issue of the pull request's repository has that key, whether the key names no issue or one of another repository, the pull request has no issue.
Only when a read decided that attribution names none, and no link read is owed, can an external link supply the issue.
The link must name the pull request's own URL.
Dispatch compares URLs without case.
If several issues link it, the first issue key in byte order supplies the rank.
This lets an issue link a pull request in a second repository without changing attribution's repository rule.
When a pull request is not queued and has no Dispatch issue, its own check summary line gives the `dispatch issue-update --issue KEY --external-link URL` command.
On a public repository the line gives it too where the pull request's own issue is of a private project, so that line is the same, byte for byte, as the line of a pull request with no Dispatch issue.
To link an issue in another repository, put this pull request's URL on that issue as an external link.
The check omits the advice when it names the pull request only as another pull request's holder.
A pull request that is not in the merge queue also waits while its merge would add a conflict to an entry that a queue read found in the queue at its head and that lands on the default branch, whatever that entry's rank, until that entry leaves the queue, and the check names that entry as the holder: the queue lands the entry first, so the pull request could not merge before it, and GitHub would only take it out of the queue later for the conflict.
The window asks the worker that question, at any rank, of each queue entry and of each pull request whose queue place it has not read, where that pull request may land on the default branch: its trunk is the default branch or was not read.
The queue read records the head it found each entry at, and where that head differs from the pull request's head and is not the head of the asking pull request or of the layer asked about, the window asks about both heads.
A conflict with either, or a question with no answer, about such a pull request whose queue place was not read gives no new success.
An entry with no head commit that may land on the default branch gives no new success to any pull request outside its stack.
A head that several pull requests share is judged at its highest-ranked ready pull request.
If ready pull requests tie at the top, the head is held only when every tied pull request is held.
A pull request at that head whose own stack is not up to date, or whose queue place at that head is unread under strict head checks, keeps its own verdict whatever the verdict of the top pull requests, tied or not, and whatever else of its own is unread: Not judged on that fact, or held where a holder of its own run holds it.
The head's check then fails, and no list offers that pull request to the merge bot: its own entry is left out, during a queue stay below as at any other time.
Under a queue cap that head takes no place, since the cap cannot free what its check holds, and the places go to the heads it can free; with no cap there are no places, and every other pull request at that head keeps the entry the list gives it.
If a pull request at that head is already in the queue, the check stays successful until it leaves the queue.
The summary still names a hold or an unread fact for another pull request at that head and says that the shared check cannot hold it during that stay.
If a queue read fails, Dispatch keeps the published check for a last-confirmed queue place at the same head and base, including a layer in a stack that targets the default branch, provided no queue move is pending.
Dispatch can update that check's summary, but cannot create a new success or treat the unread queue place as readiness.
The one other keep, under a queue cap, holds on other conditions: a run is published at the head, the queue record and GitHub's facts are read, and the head's own verdict is one the cap alone decides, so it never covers a hold or an unread fact (below).
For a stack, the window judges every change the request would land, using the effective ranks of its ready layers.
The window replays each assignment of the unread facts relevant to a verdict through the same rules as a fully read snapshot.
A fact is relevant if it can affect the subject's run, a possible conflicting holder, or a candidate that can contend for the same scarce queue places.
A rank on a head that cannot enter the queue and cannot affect a hold does not count.
One assignment supplies one value to each distinct fact.
The window keeps a pass or wait only if all assignments agree.
If they disagree, it reports Not judged on the facts that change the outcome.
The window tries at most four relevant unread facts and sixteen assignments for a subject.
If either limit would be exceeded, it reports Not judged on those facts without trying a partial set.
A request still needs its own rank and approval facts to post a new successful check, with or without a queue cap; replay can still show what those unread facts mean for other requests.
A hypothetical pass does not add a request to the merge bot's admission list when the published verdict is Not judged and no admission was already recorded.
A conflict with the default branch counts in every outcome once the worker finds it for a change on the same base and lower layer.
A shared head is still judged at its top pull requests, and a pull request at it whose own stack is not up to date, or whose queue place is unread under strict head checks, still keeps its own verdict; a queued pull request keeps the check successful, and a window that gives way still gives way.
Where the window judges a pull request Not judged, on its own facts or on its head's, the check publishes it as a conflict with the default branch instead if its run is base-settled: the worker found the run's landing to conflict with the default branch and answered every conflict question of the run, no fact of the run itself is unread, and its delivery rank, its readiness, its stack and, under strict head checks, its queue place at this head were read.
GitHub holds such a run until the default branch is merged in, so no fact not read of another pull request can change that.
The published conflict counts as a pass in the head's check, which passes where no other pull request at the head fails it, even where this page says an unread fact gives no new success.
Only the published verdict changes: the window still judges the pull request Not judged, so each other pull request at its head gets the verdict it would get otherwise, the replay of unread facts works from Not judged, and the queue cap and the merge bot's admission list are the same as without it.
A layer that a read fact keeps from being ready is no such layer: a required check that has not passed at its head, a request for changes that stands, too few approvals, a set of code owners that no approval meets, an approval check that has not passed at its head, or no approval at all; and so is a draft whose state was read, while a draft flag beside a state not read counts for nothing here, since a read of the state that fails leaves the flag of the last one.
Under strict head checks, a pull request with no successful required check is still ready if it is queued.
If its queue place is unread, the window tries queued and not queued rather than changing the result of the check.
At a head it shares with another pull request, it is Not judged on that queue place, since the outcome where it is not queued keeps that verdict and the one where it is queued passes.
A queue place read at a different head does not establish a place for the current head.
A change on a read non-default trunk does not hold by rank; if it conflicts and holds by an unread queue place, the window still reports that place as unread.
A ready upper layer gives each lower layer it still needs its rank for judging that lower layer's check, even when the lower layer was requested alone.
The upper layer must meet the priority rule before its rank can make the lower layer hold other work.
In a replay, a lender's readiness and rank come from the same assignment as the verdict of its own head.
An unread rank is tried at distinct positions relative to the other relevant ranks, including ties.
Ranks that cannot change the verdict do not create new replay positions.
The window recomputes this on each pass.
A stale, unread, or broken stack does not lend rank.
A failed stack read does not establish a trunk for a pull request based on another branch.
Under a queue cap, the window considers it as a possible contender if its existing base branches form a run to the default branch.
It tries no stack, relevant stacks on the default branch, and distinct new stack identities.
The stack only enters or lends rank in readings that establish it.
Only a selected in-repository branch defines each lower layer.
Members of a valid stack do not hold one another.

A configured queue cap adds one more rule, after every other one, only while the base branch requires `merge-window`.
A pull request that every other rule frees takes a place in the merge queue, and the queue has as many places as its cap leaves beside the entries its last read found: every entry counts, one a client put in against a held verdict and one GitHub names no pull request for included.
Some places are taken first, since the cap cannot hold their checks: a pull request whose queue place waits for a read after a move of it, and that the recorded queue does not name, is on its way in and may already be in the queue, so it keeps its verdict and takes a place, as does each pull request every other rule frees at its head; and a pull request at the head of a queued one takes a place.
Each of them is logged by its head's verdict: where another pull request at that head is held or not judged, the head's check is a failure, and the log says so.
A pull request the recorded queue names whose move waits for a read, a dequeue or an ejection, a late delivery of an enqueue the read already found, or a re-enqueue after a push, keeps the run published at its head until the queue read answers, but only where a run is published at that head, the head's own verdict is one the cap alone decides (free, a wait for the cap or a wait for a layer below it, never held or not judged), and the queue record and GitHub's facts are read.
While it keeps the run, the window posts nothing there, not even its summary, the cap neither frees it nor makes it wait, its entry counts against the cap as the record says, and a layer above it in its stack takes it as queued.
A head kept as published reserves places for its other members that the window frees, before the cap ranks other requests.
Otherwise its head gets the window's own verdict: a conflict holds it, a head pushed since with no run gets its verdict at once, and with the queue record or GitHub not read it is Not judged, as every pull request is then, until the window gives way (below).
When a head might pass in a replay, its uncharged members can take places.
The recorded queue still counts a member only once.
The replay applies the ordinary cap order, including stack prerequisites and the places taken before ranked candidates.
It also considers unread readiness times at positions where the order of equal-rank candidates can change.
With fewer places, the pull requests ready for priority take them first: highest effective delivery rank, then highest own issue rank.
At equal rank, the earlier recorded readiness time goes first.
In review mode this is when the required reviews stood, and in check mode it is when the trusted approval check completed.
Pull requests with no recorded time follow those with a time.
The lower pull request number breaks a tie.
A pull request without priority takes a place only after every pull request with priority has one, by rank, then number.
Places go in that order until one does not fit: it waits, and so does every pull request after it.
A head that needs more places than the cap takes them when it is first in that order and the queue is empty.
A head the window judges for several pull requests takes a place for each, since its one check frees them all.
A layer of a stack enters the queue only after every layer below it, and GitHub queues a layer with the layers below it, so under a cap a layer is freed only where each layer below it in its landing run is queued or freed in the same pass: a lower layer takes its place before any layer above it, and a stack whose bottom is not ready while its top is takes places only after every ready pull request.
Where a lower layer is neither queued nor freed, the layer above waits for that layer, not for the cap, since GitHub's merge queue takes a stack bottom layer first: its title names that layer (`Waiting for #<lower>, a layer below it, to enter first`), and its line and its admission (`waits for #<lower>, a layer below it, to enter first`) name it too and nothing of the cap.
Where the lower layer cannot be freed at all, one with no approval for instance, the layer above holds no place and stops no one.
While places are short, a pull request whose effective rank holds a rank not read is Not judged and takes no place in the actual allocation, but it can still take a place in a possible allocation.
The recorded queue is not read (`the merge queue of <repo>`) where no read of it is recorded, where its read is older than the repository's last complete read (a replica of an older release completes reads that record no queue), where it is older than 15 minutes, where a pull request read as queued is missing from it (a replica of an older release refreshes the queue alone without recording it), or where its order and GitHub's positions disagree, as a read torn across pages would leave them: with a cap, every pull request the cap would judge is then Not judged.
A pull request already in the queue keeps its success.
Every verdict is `completed`:

| Verdict | Conclusion | Title |
| --- | --- | --- |
| Free | success | `No ready pull request of higher delivery rank conflicts with #<n>` |
| Queued | success | `In the merge queue: #<n> lands` |
| Conflicts with the default branch | success | `#<n> conflicts with <default branch>: GitHub holds it until <default branch> is merged in` |
| Merge group | success | `Merge group: the queued pull requests land` |
| Held | failure | `Held by #<q>[, #<q2>...]` |
| Not judged | failure | `Not judged: <the first fact not read>` |
| Gives way | success | `Could not judge, holds nothing: GitHub not read since <time>` |
| Waiting for the queue cap | failure | `Waiting for the queue cap: #<n> waits for a place in a queue capped at <cap>` |
| Waiting for a layer below it | failure | `Waiting for #<lower>, a layer below it, to enter first` |

A fact not read can be an issue link no read decided (`the Dispatch issue of #<n>`, never treated as no issue), `the delivery rank of #<n>`, an issue's delivery rank (`the delivery rank of the Dispatch issue of #<n> (<why>)`), a fact of a pull request's readiness that a read did not answer (`the state of #<n> at <sha7>`, `the reviews of #<n>`, `the checks of #<n> at <sha7>`, `the approval check of #<n> at <sha7>` or `the queue of #<n>`), its base's review rules (`the review rules of #<n>'s base`), a turned-on rule that readiness does not enforce (`the rule <rule> of #<n>'s base`), its code owners (`the code owners of #<n>`), GitHub's review decision where a team owns a changed file (`GitHub's review decision of #<n> at <sha7>`), the owners of a path that names an email as an owner (`the owners of <path> in #<n>`), `the stack of #<n>`, a conflict the worker did not answer (`the conflict of #<x> with #<q>`), the merge bot's facts (`the merge bot's groups, exclusions and issue results of <repo>`), a fact the merge bot could not read of a pull request that may hold others by rank (`the Dispatch results of #<n>'s issue`, `the <fact> of #<n>` with the fact as `mergebot.factWords` names it, or `GitHub's mergeable answer of #<n>`; `window.botUnread`), or GitHub itself.
None of these justifies a new success.
A fact not read of a pull request of any rank that may land on the default branch is named the same way in the verdict of each pull request it may hold, and such a pull request with no head is named `the state of #<q>` (`unreadFact`); one that a required check read at its head keeps from ready may hold none (`settledNotReady`, above).
An unread queue place of a pull request of any rank that may land on the default branch is unread readiness too; an unconfirmed approval leaves its reviews unread, and an unread queue record says `the merge queue of <repo>`.
Each line that names a fact names after it, in parentheses and cut at 200 characters, the answer of the read that left it unread, GitHub's own or the read's failure (`pull_request_window_facts.unread_causes`), where one is recorded: a read that found no CI record of the head names `no CI record of the head`, and a fact unread because no read has given it yet, such as checks no read has reached or a queue move that waits for its read, names no answer (`unreadText`); reviews unread only because they hold an approval or a request for changes that no writers-only read has returned name that opinion and its reviewer, which `ReadWindow` gives and no read records; the title names the fact alone.
A stale stack says `the stack of #<n>, not up to date`.
The window gives way when the stored `merge_window_repositories.read_at` is more than 15 minutes old (`mergewindow.GitHubReadBound`).
It then gives way on every head that is not queued, before any rule that holds a head or leaves it Not judged, unread reviews included.
A head's give-way summary keeps `GitHub not read since <time>` first, followed by each fact not read, with its answer, that the head would otherwise name; the give-way conclusion and title do not change.
A completed repository read stores its start time as `read_at`, not its completion time.
Partial reads do not renew it.

Before any complete read, the window instead uses persistent `merge_window_passes.watched_at` (`mergewindow.GiveWayUnreadSince`).
The first evaluator write that inserts the repository's pass row stores that pass's watched time, and no later write changes it.
Heads that need repository facts remain `Not judged: GitHub not read yet` until `watched_at` is more than 15 minutes old.
Within that bound, startup posts no success that its first complete read would withdraw.
The give-way title names `read_at`, or `watched_at` before any complete read, so every replica uses the same stored time.
No event marks the moment either time turns more than 15 minutes old, so each pass before it answers that moment as its next pass, whether it judged the repository or skipped its unchanged input, and the window gives way at the bound, not at the next five-minute pass.

Each head the window would hold gets a success whose title and line say it could not judge and why.
No hold applies meanwhile, including a queued pull request's hold, and no head waits for the queue cap.
A queued pull request keeps its queued success, and a merge group lands.
The window asks the worker no conflict question.

An evaluator must run and reach its database and GitHub to replace an existing failure with that success.
While all Dispatch processes are down, the existing check stays.
After a complete read stores a `read_at` within the bound, the window judges every head again.
A hold that applies then stands again, a new entry waits for a place while the queue is at its cap, and no queued entry is removed.
That success lets the merger proceed under the repository's other rules.
The summary has a line per pull request at the head, with its rank and its readiness (`approved at <sha7>`, the commit a standing approval approved, the head's where one stands at the head, `approval check <name> passed at <sha7>` in check mode, or `queued`), and a held line names each holder, its rank, its readiness, which for a member of a merge-bot group in flight is `in a group the merge bot tests or merges`, and the files git names; it holds 60,000 bytes at most.
Unread readiness says `<fact> not read`.
Otherwise it says `not ready`, with the refusal reason when one exists.
For example: `not ready: GitHub answers that #<n> at <sha7> conflicts with <base>`.
A queue-cap wait line names the queue's length and cap, and how many pull requests wait above it.
That number includes pull requests that are not ready.
The line also names the places taken first and each pull request that holds one.
It names the places given to heads above it in the pass, and the places its own head needs.
The sum of the queue's length and these three place counts is more than the cap, unless another pull request waits above it.
The count waiting above includes each pull request that waits for the cap before it.
It also includes each layer that waits for layers below it that each wait for the cap or are so counted.
That layer takes a place right after them.
A layer that waits for a lower layer that cannot enter the queue does not add to the count.
A lower head that is Not judged can enter only in a possible allocation, not in the published wait counts.
A line of a pull request that waits for a layer below it names that layer and that the pull request cannot enter the queue before it, and no number that moves as the queue does, so the queue's moves patch nothing of it.

For `merge-window`, a head whose conclusion changes, whose posted run is not confirmed, or that has no posted run gets a new run.
A change to the title or summary alone patches the confirmed run's title and summary, which the posted verdict's row then keeps.
So a change of the holders the title names makes no new run, and the CI settlement that wakes a Legion merger comes only when the verdict does.
A head where every pull request gives way gets no patch of its summary alone: that summary names each conflict question the window could not ask and the latest answer of each unread fact, so while GitHub is unread every pull request that comes, goes or changes rewrites it at each such head, and the run's conclusion and title, which are what a merge reads, stay.
A new title still patches such a run, and so does a posted verdict's row whose summary is not known, after a patch whose answer was lost.
Each run the window creates logs `dispatch: merge window: create a check run` with the head, the run's id and its reason.
[`createReason`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/evaluator.go) defines those reasons.
The title of a wait for the queue cap names no number that moves as the queue does.
A wait's summary can change with the queue's length, places taken first, places given, places needed or count waiting above.
The window patches that summary while the head's conclusion and title stay the same.
A change of the pull requests at a head can change both its places needed and its title.
A new title with the same conclusion is patched too, on a confirmed run, as above.
Within a pass, the window posts every repository's new runs before any patch: each installation's new runs as soon as its repositories are judged, in the one order below.
It then posts every repository's patches: first those on the whole of each limit (a queue stay's patch, whatever the title of the run it keeps, and a merge group's patch); then the other patches, on the half, the run posted longest ago first across the repositories.
Each limit below has two shares:

- The half: a patch that keeps its run's conclusion and changes only its title or summary, outside a live merge group, and not a queue stay's, reserves an attempt only while the installation's attempts of the last minute are fewer than 30 and of the last hour fewer than 240, half of each limit, however long it has waited.

- The whole: new runs, conclusion changes, queue stays' patches and merge groups' writes use the whole of each limit, so the other half is theirs alone.

A patch the half refuses waits, as any refused post does, until an attempt frees; a repository's posting ends at that refusal, after every write of its pass on the whole of each limit.
Under a backlog where new runs hold the half, a title or summary can stay stale until the installation's attempts of the hour fall under 240; then the stalest runs are patched first.

A temporary patch failure retains the run; the window forgets it when GitHub says it is gone, or when a 403 `Invalid app_id` is followed by a read that proves another App owns it.
`merge_window_verdicts` keeps the run each head was last given, written only once GitHub has answered or once a read finds the run of a create whose answer was lost or came back to a pass that had lost its lease (below); a row of a head the window no longer judges goes after seven days.
GitHub's check-run API takes no idempotency key, so each create sends `external_id` `<head>:<attempt>`, where `<attempt>` is the id of the attempt's row in `merge_window_post_attempts`.
A create whose answer was lost (no answer, one that cannot be read, a 5xx, or a 408, which says GitHub could not answer in time) leaves its attempt unresolved, and the window's next read of that head's runs looks for that `external_id` before it plans anything for the head.
The run found is that attempt's, and where it is GitHub's latest run at the head, it becomes the head's posted run, so the pass patches it rather than make a second run of the same verdict.
A pass that loses its lease while GitHub answers its create records the run's id as the attempt's receipt in place of the head's posted run; where the next read of the head finds that run GitHub's latest, with no run of the App above it, the run becomes the head's posted run the same way.
A create of a success holds its head from before it is sent until 75 seconds after its reservation (`mergewindow.createHeld`: the minute its send may last, the ten seconds GitHub works on a request at most, and five of room for clocks), the longest it can still become a run, so a pass that a rolling update or a lost lease cuts off during the create leaves the hold behind.
An answer ends the hold, and where the answer was lost, the hold moves to 15 seconds after it (`mergewindow.createLands`).
While a hold lasts, the head gets no new success, so a second success does not race GitHub's work on the first; a failure still posts at once.
The attempt's `success_held_until` holds that time, apart from `observe_after`, which schedules the head's next read and which the head's absence and a retry rewrite.
A head's absence from the judged heads keeps the hold, so a head that comes back is held for what is left of it; a lost failure holds no success there or anywhere else.
A run a read adopts while a hold lasts becomes the posted run unconfirmed, since the held create can still land above it, so a failure verdict posts again at once rather than leave the held success to become GitHub's latest.
A hold ends at its time, but the head's success waits as well for the head's next complete read, since only a read can show the lost create's run absent.
That read is due when the hold ends, also where another lost write at the head brought a read during the hold: that read leaves the head unread for its pass and keeps the holding create's next read at the hold's end, so the success waits for its hold alone.
The window logs each run it finds as `dispatch: merge window: found the run of a lost create`, with `repository`, `head`, `attempt`, `check_run` and `adopted`, whether the run became the head's posted run.
A create or a patch is sent only until a minute after its attempt's reservation (`mergewindow.postSendBy`): the client sends nothing of it later, and GitHub ends its work on a request within ten seconds, as it documents.
A complete read of the head that starts two minutes or more after an attempt's reservation (`postSettled`) settles that attempt where the attempt is due at that pass: a create whose `external_id` the read does not list is taken as having made no run, which the window logs as `dispatch: merge window: a lost create made no run, unless an older build sent it`, with `repository`, `head` and `attempt` (a create of a build before `<head>:<attempt>` carried the head alone, so no read finds it by its attempt), and a patch's run is judged as the read finds it.
A read that another attempt of the head brings settles no attempt that is not yet due, and moves that attempt's next read five minutes on with the rest of the head's (`mergewindow.PassInterval`), but for a create whose hold lasts, which keeps its next read at the hold's end.
So a write whose answer was lost costs at most two complete reads of its own: the next pass's, and, where that pass came within two minutes of the write, one more five minutes later (`mergewindow.PassInterval`).
A read that fails moves the head's next read five minutes on; a head that a pass's read budget does not reach, or that falls past the pass's 60 heads (`publicationReadsPerPass`), stays due for the next pass.
Create and patch attempts share limits of 60 per rolling minute and 480 per rolling hour across every repository and replica on one App installation, below GitHub's [secondary limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits) of 80 content-generating requests a minute and 500 an hour.
The [named check publisher](#the-named-check-publisher) shares both limits with the window.

Reservations are atomic in Postgres; refused requests count, but requests held locally before sending do not.
Among the merge window's planned new runs of an installation, those that free a pull request (a success) post first, and the holds (a failure) after them; every new run posts before every patch.
A hold that revokes a pass, a failure at a head whose posted run passes or is not confirmed, or at a head with a write not yet settled, such as a success create whose answer was lost, posts just before the first freeing run of its own repository, so GitHub never shows passing both a pull request just freed and one that the same change now holds: held by it, waiting for the queue cap's place it takes, or Not judged on a question about it.
The window judges each repository from its own snapshot, so no hold of one repository stands for another's pull request, and another repository's freeing runs post before such a hold.
A hold with nothing to revoke, at a head with no posted run and no write not yet settled, waits behind every freeing run of the installation, and so does a revoking hold of a repository with no freeing run in the pass.
Within each kind, merge-group acknowledgements post before ordinary pull-request heads: their entries are already in the queue, their verdict holds the queue, and their check has no delivery rank.
Groups post by the smallest positive queue position recorded for an entry naming their head, with placed groups before groups without a recorded position.
Equal positions and unplaced groups use the repository's name, then the head, to break a tie.
Ordinary pull-request heads keep the higher delivery rank first: each head at the highest effective rank of its pull requests (`mergewindow.postOrder`, which puts a rank read before one not read, then follows `CompareRank`'s one board-rank order across projects), then the repository's name and the head.

That create order applies to the planned creates across all repositories on one App installation, which share its limits.
A repository the pass does not plan holds back nothing of the others.

Patches post after all new runs and use `Evaluator.patch`'s separate order, without merge-group or queue-position priority:

1. Patches on the whole of each limit go first: a queue stay's and a merge group's.

2. Then the patches on the half, the run posted longest ago first (its recorded posting time, which every replica reads from the database).

3. Among the patches on the whole of each limit, which posting time does not order, and among patches on the half posted at the same time, those other than a wait's numbers go first.

4. Within each class, failures go first.

5. Ties use configured repository order.

6. Remaining ties use the head.

Deferred writes wait until both limits allow them.
Queue-position ordering selects the first eligible slot among groups; it does not guarantee a post before destruction or timeout when the budget stays exhausted.
A pass first reads each repository's snapshot and stored pass state without calling GitHub, then mints check tokens only for repositories due to be judged.
It takes the installations one at a time, in the order of their first due repository in the configured list: it judges that installation's due repositories and then posts their new runs in that one order, so an installation's new runs wait for its own repositories and for the installations judged before it in the pass; every repository's patches post after the last installation's new runs.
A repository that is current, held by a retry backoff, whatever its cause (a 5xx, a 401, a failed reservation or journal write, a rate limit or a full limit), or by a mint retry time, or unread, is not judged and holds back no post of another repository: it waits for its own retry time, and its posts go in the order above when it is planned.
A due repository whose check-token mint fails is judged on its own and posts nothing.
A refused mint stores its own retry time, `merge_window_passes.mint_retry_at`, which every replica reads; `retry_at` stays the retry of the same input's publication.
The mint is held for the wait GitHub's refusal names (`githubapp.RateLimitError`), else for the pass backoff of the mints that failed in a row, five seconds doubled at each up to a minute, counted from the moment the refusal returns, and for no longer: an App without Checks write waits the same pass backoff.
A replica with no cached check token mints nothing before that time, changed input included; one with a cached token judges and posts changed input at once.
A publication, a completed pass or a cached token's use neither clear nor move another replica's mint retry time: only a fresh mint's success clears it.
Input that changes after a refused post, with no mint retry time ahead, is minted and posted by any replica at once, and only the same input waits for `retry_at`.
At the give-way bound each unread gap gets one fresh mint through the hold: `merge_window_passes.mint_give_way_since` stores the start of the gap, the last complete read's start time or `watched_at`, whose give-way mint was tried, written under the pass's lease before the mint, so a refused one counts, its refusal sets a new mint retry time, and no replica tries another for that gap before the new time.
Within one replica a failed mint is also remembered for the same wait, so a pass that cannot write the stored time still asks GitHub no sooner.
A held, unread or current repository is never minted, and its installation is not read.
A full limit, a GitHub rate limit, or a failed reservation or journal write ends the posting of the repository that meets it, and a token GitHub refuses ends that repository's too; each other repository of the installation meets the same limit at its own next post, and another installation's posts go on.
The evaluator's plan of those posts reads nothing and writes nothing: `mergewindow.planPosts` says which new runs and which patches each head's verdict changes of its posted one, and `mergewindow.installationOrder` alone puts the new runs of an installation's repositories, or of one repository, in the order above; `patch` orders the patches.
Before posting, the evaluator logs `dispatch: merge window: computed the check-run plan` for every evaluated head, including kept and unchanged heads and posts a later refusal leaves unattempted.
Its `conclusion` and `title` are the computed verdict, separate from the recorded run's identity, verdict and confirmation in the `recorded_*` fields.
The `plan` is `planned_create`, `planned_patch`, `keep` (no write planned for a recorded run), or `defer` (no write planned and no recorded run available to the plan).
`posted_verdicts_read` is false when the stored verdicts could not be read, so every evaluated head is deferred without claiming that no run exists.
`kept` marks the queue cap's decision to keep the published run as it is; groups carry `queue_position`, 0 where none is recorded.
A planned create or patch is not a confirmed write: `dispatch: merge window: posted the check run`, with `check_run_id`, records a successful GitHub answer after the publication journal accepts it.
Each line of one post carries its `head`, `create`, `conclusion`, `title` and `group`, and a group's `queue_position`.
A post the check-write limits refuse logs `dispatch: merge window: check-write budget refused`, with `retry_at`, the moment the limits next allow an attempt, and `minute_attempts` and `hour_attempts`, the installation's attempts of the last minute and of the last hour that the reservation read found.
Each pass of the evaluator logs one line for each repository it judges (`dispatch: merge window pass`), and its `requests` field counts that repository's GitHub requests as the reconcile pass counts its own (above): by method and endpoint template, configured repository, App installation ID, and HTTP status.
It counts the installation lookups, the token mints, the App identity read, the check-run reads and the check-run writes, including a write GitHub refused.
It also carries the queue's length (`queue_entries`), its effective cap (`queue_cap`, 0 when no cap is configured or the recorded base-branch required checks omit the exact name `merge-window`), how many of its entries clients put in against a held verdict (`queue_entries_against_held`), and the admission list the pass judged (`admissions`), each pull request every other rule frees, in this order: first those whose place the cap cannot hold, one on its way into the queue and one at the head of a pull request queued or on its way in, each by its head's verdict; then those the cap frees, in the order it gives them places while places are short and in the order of the heads otherwise; then those that wait, for a place or for a layer below them; and last those whose rank was not read, or, with the queue not read, every other one, not judged; each as `#<n> free`, `#<n> waits`, `#<n> not judged` or `#<n> held`, then its effective rank with each board rank, its readiness, when it became ready (`ready since <time>` or `unknown`) and why, a wait for a layer below it starting `waits for #<lower>, a layer below it, to enter first` and naming no queue cap; a pull request at a head kept as published is not in it.
Its `queue_stays_kept` and `queue_stays_withheld` count the heads a queue stay or the cap's keep kept as published, and those left with no run because none was published there.
Its `judgement` is the bot judgement the pass drew, 0 when it drew none, which the merge bot's marker (`mergebotstore.Store.LatestJudgement`) reaches once the bot has recorded that pass.
Its `ask_by` is the deadline every conflicts request of the pass carries, in UTC as RFC 3339 with nanoseconds, `0001-01-01T00:00:00Z` where it asked nothing; the conflict worker logs `merge window: answered conflict questions` for each request with its `deadline` in the same form, so the two match as text and each request reads against its own pass.
Every GitHub call of the window made with an installation token, of the reconcile and of the evaluator, the reads that confirm the conflict worker's token mints included, is counted in the [GitHub rate reading](/legion/dispatch/running-dispatch/#github-rate-reading) under the caller `merge_window` ([`mergewindow.GitHubCaller`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/model.go)); a mint itself runs under the App's JWT, which no count holds.
A pass whose check-token mint fails logs the line too, with every other count zero and the requests the mint made.
An App without Checks write is tried again at the pass backoff, so these lines show what those tries cost.
The evaluator asks for a token restricted to the configured repository and Checks write, and reads it again before the repository's patches, which post after every later repository is judged; a token with a minute or less of its life left is minted anew.
Without that grant it posts nothing and logs one error per repository until it can mint the token.
The renewal before the patches is bounded by the same mint retry time as a mint at the start of a pass, without the give-way bound's one mint: while `merge_window_passes.mint_retry_at` or the replica's remembered failure is ahead it mints nothing and the repository's patches wait for that time, and a refused renewal stores its own retry time for every replica, as any refused mint does.
The conflict worker receives a separate token restricted to the repository and Contents read.
The ordinary Dispatch client continues to mint only read tokens.

The production App needs Checks write and, for merge-group deliveries, Merge queues read and the `merge_group` event.
The deployment and GitHub ruleset stay unchanged until those changes are approved for the App and installations that will run the window.
GitHub holds each merge-group commit to every required check for 180 minutes (the ruleset's `check_response_timeout_minutes`), so once the check is required a Dispatch down that long fails every merge group; a merge group's success needs no read and no worker.
Until a ruleset requires `merge-window`, GitHub shows the check on approved pull requests but does not block a merge on its result.
In this shadow mode, a Legion merger still waits before adding a pull request to the merge queue if the window holds it.

### The named check publisher

The publisher records posted runs by repository, head commit, and check name in `check_run_verdicts` and records write attempts in `check_run_post_attempts`.
The installation limit counts attempts in both `check_run_post_attempts` and `merge_window_post_attempts`, so this build needs the migration for every check write under that limit, including the window's and the merge bot's.
During a rolling deployment, an older build counts only `merge_window_post_attempts`.
No Dispatch server process calls the named check publisher yet.

A call is for one `owner/name` repository and one named check, under a publication lease, with at most one decision per head.
Each decision must conclude `success` or `failure`, and each success must supply a check that the decision is still current.
An invalid call fails before a GitHub request or database write, and an empty call does nothing.

For a head that is not held or unread, the publisher creates a run when it has neither a recorded run of the current App for that check nor a run it adopted during recovery.
The run has the check's own name, so the caller gives each named check a name distinct from `merge-window` and from the App's other checks; the publisher does not refuse `merge-window`.
If an existing current-App run has a changed conclusion or is unconfirmed, the publisher completes that run in place with the intended conclusion and output.
If only the title or summary of a confirmed run changes, it patches the output.
If the conclusion and output of a confirmed run are unchanged, it makes no GitHub write and records only a changed decision revision, after checking that a success is still current.
Conclusion updates, and new runs and output patches on active merge groups, can use the full shared limit.
An output patch outside an active merge group, and a new run outside one, including a run replacing another App's, can use only half of each limit, however long they wait.
New merge-group runs go first, then updates and a merge group's output patches, then the other output patches, the run posted longest ago first, then the other new runs, so a refused half-limit write never stops a write the full limit allows.
Within each group of new runs, successes go first, while among updates and among output patches, failures go first.

The publisher uses the window's recovery rules above for lost creates and their `external_id`, lost-lease receipts, runs GitHub says are gone or owned by another App, send deadlines, settling attempts, and read backoff, with its own attempt table.
A head that leaves the batch keeps its unresolved attempts and any hold.
Every named write holds its head from before it is sent until GitHub's answer is recorded, at most 75 seconds after the reservation; a lost answer moves the hold to 15 seconds after that answer.
A held head, or one whose runs are unread, gets no new run or success, but a failure update of a known run stays eligible in that call, in its write order, within the limit and unless the call has stopped.
A complete read due after the hold checks for a late write, and the publisher restores the intended result in place if that write changed the run.
Rows of `check_run_verdicts` do not expire; a later reservation prunes an installation's resolved attempts once they are an hour old, and keeps unresolved ones.
Each call allows at most 60 observation requests over at most 60 unresolved heads due for a read, with the rest left due.

After recording an attempt and just before sending any success write, the publisher checks that the decision is still current.
It skips a superseded success and returns the unsent reservation, and an error from the current-decision check stops the call.
A refused or failed reservation, a failure to record the attempt, a failure to undo an unsent success's record, GitHub's rate limit on a write, or a checks token GitHub rejects with 401 also stops later writes in that call.
The publisher drops a rejected token and mints a replacement on a later call.
Other GitHub write failures leave the call incomplete while later writes go on, and a lost answer leaves the attempt for a read.
The publisher reports when the shared limit frees, when GitHub's rate-limit wait or a failed-mint backoff ends, when an unresolved attempt is next due for a read, or, for any other call it leaves incomplete without an error, five seconds on.
The token-mint backoff stays in the publisher's process, rather than in the window's stored backoff.

### The one removal of a queue's tail

When a cap first applies to a repository, the entries behind every merge group GitHub is building leave the queue once, from the tail, and wait outside it by rank; after that removal, a queued entry lands.
The cap applies only while the recorded base-branch required checks include the exact name `merge-window`; otherwise the tail command and API plan no removal.
`envoy-dispatch merge-window-tail <owner/name>` prints the plan for a configured repository at that effective cap, from one read-only transaction over the database `DATABASE_URL` names.
It prints when GitHub and the queue were read, the plan time, queue length and cap, building entries front first and removals tail first, with each entry's place, pull request, state and head (`mergewindow.TailRemovals`).
An entry is being built in each of GitHub's states but `QUEUED`: `AWAITING_CHECKS`, `MERGEABLE`, `LOCKED`, `UNMERGEABLE` (taken as built, the safe side) and a state the window does not know; the queue read records each entry's state and place (`MergeQueueEntry.state` and `position`).
It lists every entry behind the hindmost one being built, and every entry where none is; none at or ahead of a building one.
It writes nothing and dequeues nothing: a role runs it once per repository after the cap first applies, and dequeues its listed entries tail first with a Legion App that may dequeue.
GitHub starts building entries while the removal runs, so before each dequeue the role reads that entry again, and dequeues it only while it is still `QUEUED` and behind every entry that is not; otherwise it stops and runs `merge-window-tail` again for a new plan.
The command prints that line under its list.
It exits 0 for a plan, an empty removal list included; 1 when it cannot plan, a setting is refused or the database cannot be read; and 2 for missing, extra or unserved repository arguments.
A plan cannot be made without an active effective cap, fresh recorded GitHub facts, a read queue, known entry states and recorded order matching GitHub's positions.
The [tail route declaration](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/route_api_v1_merge-window_repos_%7Bowner%7D_%7Bname%7D_tail+get.go) serves the same plan at the same effective cap to authenticated callers, including read-only tokens, and writes nothing.
The generated [HTTP API](/legion/dispatch/reference/api/) and [HTTP API v1](/legion/dispatch/reference/api-v1/) references name the routes the build mounts; the declaration names no successor in this build.
A plan that lists nothing is a `200` whose `refused` says why, and a repository the window does not serve in that process is `404 NOT_FOUND`.

### The decision journal

The window journals each event that can change a verdict in a repository it serves in `merge_window_events`, at the event's own time.
The delivery intake writes a row for each GitHub event of a pull request (a push, a close or reopen, a draft change, an approval given or dismissed, a review submitted that asks for changes, a queue entry or exit, a label change and a change of base branch) and each push to the default branch, with GitHub's time: `updated_at`, the push's `pushed_at`, the review's `submitted_at`, and, for a queue move, the time of its event in the pull request's timeline, which the intake reads as the envelope arrives and without which it writes no row.
A dismissal and a push to the default branch whose listener forwarded no `pushed_at` take the time the row is written.
The CI intake writes a row for the newest concluded run of each required check other than the window's and the bot's own at an open pull request's current head, as it records the view of that head (`journalWindowCheckRuns`), with the run's `completed_at` as Dispatch's CI record holds it, or the time the row is written where the record holds none.
A change of an issue's rank, issue link or results, of its plan or of a run of one of its acceptance steps (a change of results), and of its design gates (`design_gate_changes`), is recorded by its own write's trigger in `merge_window_dispatch_changes`, which reads only whether the window has read a repository (`merge_window_repositories`), so that write does not depend on the window's other tables and a Dispatch whose window never ran records none; each pass of the evaluator turns those records into a row for each open pull request they touch, with Dispatch's time, before it reads the journal.
The start and end of a merge-bot staging write their rows directly, with the staging's time.
Each pass that judges a repository fills the rows written before its snapshot with its verdict of the row's pull request (`held`, `free` or `unread`), whether it changed, its holders and its time, in one transaction with `merge_window_decisions`, the verdicts it decided, of which it writes only those that changed, and `merge_window_decision_inputs`, the completed input they are of; a pass whose input did not change fills new rows from those.
Each process whose roles include `worker`, whether or not its window runs, deletes every five minutes the journal's rows whose event is older than 30 days, of any repository, decided or not, the Dispatch changes no pass journalled within a day, and each write of the held label older than 30 days that does not count or that a later counted write followed (`mergewindow.RunJournalPrune`).
`GET /api/v2/merge-window/decisions?repo=<owner/name>&day=<YYYY-MM-DD>` answers a UTC day's rows of a repository, oldest first, to every authenticated full member, and writes nothing.
Its Dispatch rows carry the events of the issues its pull requests link, of any project, and no statement holds them to the caller yet, so the sight gate refuses a restricted member `403 RESTRICTED_MEMBER` (`sightUntilPrivate`).

The window journals each write of `merge-window:held` in `merge_window_label_writes`: the pull request, the head it judged, the action (`add` or `remove`), its time and its outcome (`written`; `absent` for a removal of a label the pull request did not hold; `failed` for a write GitHub refused with a 4xx other than 408, or one never sent, such as one the shared rate limit held, which changed nothing; or `unknown` for one that ended with no answer, a 408, a server error or an unreadable answer, which may have landed).
The last counted write of each pull request is kept, since the removal of the window's own labels when a repository leaves `DISPATCH_MERGE_WINDOW_CI_GATE` reads it.
`GET /api/v2/merge-window/labels?repo=<owner/name>&day=<YYYY-MM-DD>` answers a UTC day's writes of a repository, oldest first, to every authenticated full member, and writes nothing; the sight gate refuses a restricted member `403 RESTRICTED_MEMBER` (`sightOpenOnly`), as it does the merge bot's reads.

An issue's design gates change with no Dispatch event, on purpose: an event would feed the daemon's intake with facts it caused.
`writeDesignGates`, which both `PUT /api/v1/issues/{key}/design-gates` and the issue `PATCH` go through, records each change of the stored record, its gates and its publication's `open`, in `design_gate_changes` (id, issue, `changed_at`) in the write's own transaction, and a write that leaves the record as it was records nothing.
`GET /api/v2/design-gate-changes?day=<YYYY-MM-DD>` answers a UTC day's changes of the issues the caller may see, oldest first, and writes nothing.

