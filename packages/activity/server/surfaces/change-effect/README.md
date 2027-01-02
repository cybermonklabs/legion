# Change effect

Change effect compares one repository before and after a selected merge or deployment.
The Activity shell carries its scope and window to this page.
Under a narrower scope, the page asks the reader to switch to all projects before comparing a repository.
The comparison uses its own repository, UTC windows and evidence cutoff.

Get case IDs from `GET /api/change-effect/cases`.
Send a case ID or the full comparison input to `POST /api/change-effect`.
The case list, comparison and merge lookup routes refuse Activity scope and window query parameters.
The Activity OpenAPI document gives the JSON shapes.

## Open a comparison from a marker

Below a merged pull request marker in the Timeline inspector, **Measure change effect** opens this page with the selected change.
If the page asks the reader to switch to all projects, the switch keeps the selected change and its inputs.
Build such links with `changeEffectHref` in `web/src/surfaces/change-effect/link.ts`.
For a pull request number without a revision, the page reads `GET /api/change-effect/merge`.
That route returns the merge revision, the merge time, the base branch and the push workflows that started on that revision.
The page then fills the recorded merge time, the destination and its workflow, seven-day windows on each side of the change, at least 20 measured results per window and at most 10% missing.
If the link's change time differs from the merge record, the page says so and uses the merge record.
The reader chooses the measured workflow, enters the duration limits and says who set them.

## Measure and destination

Workflow duration measures one successful GitHub Actions run attempt from its recorded start to its recorded end.
The measured workflow path, trigger and optional head branch select attempts for both windows.
Windows include the start and exclude the end, and group attempts by start time.
Each attempt counts once, so a re-run is its own attempt.
Failed attempts are counted apart: they are neither measured nor missing.
Pending, cancelled, skipped and stale attempts count as missing, not as zero-duration results.
The response shows what the store captured, the first and last captured attempt and the latest receipt it used.
The route refuses a cutoff later than the current time.

## Rules of the method

These rules hold at any criteria; `methodRules` in `contract.ts` holds the numbers, and the page lists them under the criteria.
Each rule that fails makes the result not verifiable, with its own reason.

- **At least 20 measured successful results in each window.** The criteria cannot set a lower minimum.
- **At most 50% of attempts failed in each window.** Above that, the successful runs are not a representative sample.
  A larger failure share in the comparison than in the baseline also blocks a verdict: the change may have turned slow runs into failures, and the remaining successful runs would then look faster.
  A smaller failure share after the change does not, because fewer failures is part of delivering the work.
- **No gap over 6 hours in the measured population's receipts.** The check reads exactly the measured population (repository, workflow path, trigger and head branch): the last receipt before the window, every receipt inside it and the first receipt after it, all by the cutoff.
  Runs of another trigger or branch say nothing about gaps in this one, so they are not read.
  A longer gap, or no receipt on one side, means the store may have missed runs, so the window's population is unknown.
  Set the cutoff late enough that the workflow has run after the comparison ends.
- **At most 25% of comparison attempts not known to contain the change.** The comparison measures only attempts that tested the change revision: the pull request's recorded merge revision when the store holds it, else the entered revision.
  An attempt tested it when its own revision is the change revision or contains it, or when it is a pull request run whose base is known to have held the change for the whole five minutes before the run was created, up to its creation, because GitHub runs a pull request workflow on a merge of the head with the base, made when the run is created.
  A base's states are intervals. One starts at each of GitHub's push deliveries for the branch, at its push time, with its new revision; the merge record starts one on the branch the change merged into, at the merge time, with the merged revision. Workflow runs are not read, because a run can be created late for an older push.
  An interval is known only when evidence closes it: the branch's next delivery moves it on from that interval's revision, or, for the last interval, the mirror's tip for the branch is that revision, read by a fetch that began after the interval started and ended by the cutoff; the tip closes the interval when its fetch began, since a push may land while the fetch runs. Every other interval is unknown from its start, and so is the time before the first one.
  The server stores only the latest fetch's tips, so only that fetch can close a last interval: rerunning an old comparison after a later refresh can read unknown where it once gave a verdict.
  A delivery without a push time, which the store has before 2026-12-20T01:07Z, could stand for a push at any moment before the store received it, so the branch is unknown from the read start up to its receipt, and its own interval is unknown.
  Copies of one delivery id that agree count once. Copies that disagree on the branch, either revision or the push time are no evidence: the delivery closes nothing, and every branch any copy names is unknown from its earliest push time (or its receipt, if a copy has no push time) until a later state starts.
  A run counts only when known intervals whose revisions the mirror shows contain the change cover the five minutes before it, and no interval there lacks the change or is unknown; deliveries at one moment keep their order of receipt, so an order their revisions contradict leaves the state unknown.
  Every delivery the store received by the cutoff is read, one row per delivery id, whatever the comparison window: a window chooses runs, never evidence. The read starts at the baseline's start, so a state that began before then is unknown; the store holds push deliveries from 2026-12-17.
  A push the store has no delivery for shows only as a break between two deliveries; two missed pushes that undo each other are not seen.
  The store keeps each pull request delivery's base, not the base a run was created against, so the base rule applies only to a pull request whose every delivery by the cutoff names the same one base; one retargeted at any time, or with a delivery that names no base, cannot be placed by its base.
  A re-run keeps its run's creation time, so a re-run of a run created before the merge is placed by its head alone, whenever it starts.
  These attempts cannot be placed and count against the 25%: a pull request run created after the merge that its base cannot place, and one whose revision the mirror does not hold.
  The baseline leaves out attempts on the change's own pull request, and attempts whose revision already contains the change, such as a merge-queue run of the change revision: they tested it, so they are not runs from before it.

## Git mirror

No request calls GitHub.
Each refresh fetches a treeless bare mirror (`git clone --bare --filter=tree:0`) of each repository in `ACTIVITY_CHANGE_EFFECT_REPOSITORIES` and each configured case into `change-effect-mirrors/<owner>/<name>.git` next to `ACTIVITY_DB_PATH`.
It fetches every branch and every pull request head (`refs/pull/*/head`), so a head stays reachable after its branch is deleted.
Git runs with `GIT_NO_LAZY_FETCH=1`, so a commit the mirror lacks is never fetched on demand, and with `GIT_HTTP_LOW_SPEED_LIMIT=1000` and `GIT_HTTP_LOW_SPEED_TIME=60`, so a transfer slower than 1 kB/s for a minute stops.
The whole refresh of one repository, first clone included, must finish within 15 minutes, and the Change effect step as a whole within the surface step budget (60 s, preparation and write together); a mirror that fails or runs out of time records the error and keeps its last tables, and the rest of the refresh publishes as usual. A step stopped by the budget writes nothing in that refresh, so its mirror line shows the reason, and a first clone longer than the budget is tried again at each refresh.
So does a failed read of the run heads from the store.
The refresh then stores the default branch's first-parent history and, for each head of a run and each revision a branch was pushed to, received in the last sixteen days or in a configured case's windows, how much of that history the head contains.
It also stores each branch's tip at the fetch, with the time the fetch began (`change_effect_tips`, migration `change_effect.003`), which closes a base's last known interval.
The first-parent commits a head contains always form a prefix of that history, so one number per head answers the question for every change on it.
Each answer is stored with the commit at the end of the history it was found against; after a rewrite of the default branch that commit is no longer at that position, and the answer is not used until a refresh finds it again.
A change off that history, such as a merge into a release branch, is checked directly: the refresh takes every merged pull request's revision in those days from the store, and each configured case's revision, and records for each one off the history which heads contain it.
One walk of every reachable commit and of every head the mirror still holds, parents first (`git rev-list --all --stdin --topo-order --reverse --parents`), gives both answers for all heads at once.
The refresh keeps, for each push and each closed pull request delivery (by the store's key for it), the revision its newest stored copy names and that copy's receipt, so a copy that replaces an earlier one replaces the revision it named; a pushed revision or merged change stays while any delivery that names it qualifies, and is in a case window when any of them is.
For workflow runs it keeps the head and receipt of each attempt's highest-ranked action.
A head stays in the set while at least one of its run attempts or pushes has a receipt in the last sixteen days or a case window.
The refresh records its store cutoff with these rows.
Each later refresh reads store writes (`written_at`) from `storeVisibilityMarginMs` (15 minutes) before that cutoff and reads the history of each workflow attempt those writes touch.
The overlap allows a receipt that reaches the replica after a read to be picked up on the next refresh.
A write that becomes visible after it falls outside the overlap needs a whole read.
A refresh whose store read or write failed keeps the earlier cutoff, so the next refresh reads from there; a change of the mirrored repositories or of the cases' windows reads the whole sixteen days and windows again.
The store's GitHub and CI views drop every row of a private repository, and a change of visibility writes no row, so a read of the writes since the cutoff cannot see one.
Each refresh therefore first asks which mirrored repositories the views show, as those with a workflow run in `events.ci_runs_public`, and keeps that set with the rows (migration `change_effect.006`, which also keys each receipt by its delivery; a database that takes it reads whole at its next refresh).
When the set differs from the kept one, or a kept row's repository is not in it, the refresh reads the whole sixteen days and windows again: a repository made private loses its rows, and one made public gains its older rows.
A repository with no workflow run is never in the set, so while the rows name it every refresh reads whole.
The page reads these tables in one SQLite transaction per request, so a refresh that publishes during a read cannot mix two histories; it never runs git.
A head the mirror does not hold after the fetch is stored as unknown, but an answer found at an earlier refresh is kept: whether one commit contains another never changes.
A change off the default branch that no refresh checked can be placed only as the revision itself or through the pull request rule.
The result's source coverage shows the mirror's size, its last fetch and any fetch error.

## Criteria source

The reader says whether the criteria come from the change's record and gives its link.
The result labels them "From the change record" only when the server confirms the link: it is one of the selected pull requests' pages, a GitHub issue or pull request page that one of them names as `#<number>` or by a link on `github.com` itself, or a Dispatch issue page or its spec at `ACTIVITY_DISPATCH_URL` whose key one of them names in its title, body or branch.
A key counts only as a whole token: `DEMO-7` is not named by `DEMO-7X`, `DEMO-70` or `XDEMO-7`.
A comment, artifact or diff below those pages is not the record.
Otherwise the result reads "Set by the reader, citing <link>".
The store keeps the first 2,048 characters of a pull request body, so a key past them is missed and the criteria then count as the reader's.

The CI wait of a merged pull request is the union of the wait for the required checks on its exact merged head and its active landing-route interval.
The store does not reconstruct that union at an historical cutoff.
A configured case can supply a native replay archive for the exact repository and window.
The route checks the archive's observation time against the case cutoff.
It does not substitute workflow duration for CI wait.

Use `program:` followed by the exact program name to verify a deployment that Dispatch recorded.
Select a full branch ref such as `refs/heads/main` and a destination workflow: a push workflow that starts on the expected revision.
The destination workflow can differ from the measured one, for example a push workflow beside a measured `pull_request` workflow; without it the measured workflow is used.
For a merge with its pull request number, and a destination that is the merge's base branch, the merge record's revision is the one checked at the destination, so a different entered revision reads not met.
Otherwise the destination read looks for the entered revision, and finding none reads not verifiable.
A change time that is not that pull request's recorded merge time makes the result not verifiable.
For a GitHub environment, enter the environment name.
A successful workflow run is not a deployment receipt.
The verdict says whether the evidence meets the selected criteria.
It does not say the change caused the difference.

## Configure historical cases

Set `ACTIVITY_CHANGE_EFFECT_CASES` to a JSON array in the server's private environment file.
Each entry has `id`, `label` and `input` and may have `changeNumbers` for the pull requests to show and a `note` that the page shows with the case, for example a known limit of its comparison.
Keep internal repository names, revisions and evidence out of the public checkout.
An optional `baselineArchive` or `comparisonArchive` for CI wait has `repository`, `window`, `observedAt`, `href`, `total` and `samples` in milliseconds.
Use the original archive link and the observation time from the source, not the import time.
The case list returns only the configured IDs, labels and notes.

## Check the source queries

`source-sql.test.ts` runs in every test run by replaying ClickHouse's answers from `server/surfaces/change-effect/testdata/recorded-sql.json`.
A recording matches only the exact SQL text and parameters, so a changed query fails until it is recorded again.
To record, run `ACTIVITY_SOURCE_SQL_TEST=1 ACTIVITY_RECORD_SYNTHETIC_SQL=1 bun test server/surfaces/change-effect/source-sql.test.ts` from `packages/activity` with a read-only `tq` login.
That run executes the production queries on ClickHouse against synthetic inline tables, not production tables, and writes the file only when every test passes.
It does not need a local store.
