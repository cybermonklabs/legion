---
title: Merge bot
description: How the merge bot chooses ready heads, tests exact groups, lands them, recovers staging work, and reports the evidence it uses.
sidebar:
  order: 8
---

The merge bot records groups of ready pull-request heads, tests their exact combined tree and, in
land mode, merges a passed group into the default branch itself, with no merge queue.
Its staging, landing and outcome reads run in its own loop.
The merge-window evaluator also asks whether the bot would take a pull request, which can read GitHub for that pull request's own `ci` run.
Each repository has one mode:

- **Off** performs no merge-bot work.
- **Print** records changed proposals, queue outcomes and failed-run causes. It creates no branch,
  starts no CI run and merges no pull request.
- **Stage** also builds and pushes staging refs and records the results it can read. It posts no
  `merge-bot` success and merges nothing.
  When switched from land, it discards the landing in flight and posts no check: a `merge-bot`
  success that landing posted on a head it did not merge stands until a later land or drain start
  sweep posts failure on it. Leave land through drain, never straight to stage, off or print.
- **Land** also lands each passed group: right before each merge it posts the `merge-bot` check as
  success on the heads it merges next, then squash-merges them pinned to their tested heads
  ([Landing a passed group](#landing-a-passed-group)).

The implemented mode surfaces are [Bot](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/bot.go)
and [newMergeBot](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/merge_bot.go).

## Configuration

The [configuration reference](/legion/dispatch/reference/configuration/) is generated from
`envoy-dispatch settings`. The settings take effect at startup:

- `DISPATCH_MERGE_BOT_MODES` accepts comma-separated `owner/name=off|print|stage|drain|land`
  entries. Names are trimmed, lowercased, unique and present in `DISPATCH_MERGE_WINDOW_REPOS`.
  An omitted repository is off. A blank setting leaves every repository off. `drain` is the
  handover out of `land`: the bot merges nothing new and posts no new `merge-bot` success. A
  landing in flight waits while GitHub still runs a stack merge it asked for, counts the merges
  already made at its tested heads, and ends: as landed when every member merged, else discarded,
  with `merge-bot` set back to failure on each head where it posted success and has no confirmed
  merge. A staging that passes in drain ends with its passing verdict and lands nothing, whatever
  mode it started under, recorded as ended in `drain`. Drain records no group and starts no
  staging. A repository is drained when the latest entry of its merge-bot journal is `drained`;
  nothing is in flight there once no staging is unfinished either (below).
  A repository in `stage`, `drain` or `land` mode refuses startup where the GitHub App's private
  key is missing, naming the repository and its mode: the merge window, which runs the bot, needs
  the key. In `off` or `print` mode the process starts without it, the merge window off.
- `DISPATCH_MERGE_BOT_GROUP_SIZES` accepts `owner/name=N` for each enabled repository.
  N is a whole number from 1 through PostgreSQL integer's maximum, both included; stage, drain
  and land require N at most
  [`MaxStagedGroupSize`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/size.go),
  so a stack's unit, which takes a group to N plus half of N, fits the most members a staging
  request to the worker carries. An oversized stage, drain or land setting refuses
  startup without echoing its value. A blank setting is valid only when every repository is off.
  The bot takes ready units in delivery-rank order
  ([`Order`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/order.go));
  N is the only cap. A unit is one pull
  request, or a GitHub stack's layers from the lowest unmerged one up to the highest layer that is
  ready with every layer below it ready, bottom first; each layer counts one place, and no group
  boundary splits a unit. A plain pull request goes in while the group then holds at most N, a unit
  of more layers while it then holds at most N plus half of N (12 at N = 8), and a larger unit is a
  group of its own. The first unit that does not go in closes the group: no lower-ranked unit takes
  the room it leaves. The bot reads each pull request's trunk and stack run as the merge window
  does, so it takes a pull request whose trunk is the default branch; one whose trunk is another
  branch is not the bot's and has no row in the group record.
- `DISPATCH_MERGE_BOT_STACKS` accepts comma-separated `owner/name` entries. Names are trimmed,
  lowercased, unique and present in `DISPATCH_MERGE_WINDOW_REPOS`; any other entry refuses startup,
  naming the setting and the entry. A blank setting names none. Until a repository is named, land
  mode leaves every layer of a GitHub stack, the lowest one included, out of its group as
  `stack_not_proven`, and the other pull requests go as before; print and stage mode take stacks
  either way. Name a repository only after a run in a scratch repository has proven the stack
  route: one squash `merge-async` call on the top layer.
- `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` name the secrets
  broker the bot writes to GitHub through, its airlock proxy and the proxy's authority, all three
  or none. For the bot's writes, Dispatch trades its purpose account's identity token for a
  session the broker serves as `dispatch-writer`, and takes each write's grant from a profile of
  App 5341240: a staging build or push takes `GITHUB_MERGE_BOT_STAGE`, the `merge-bot` check
  `GITHUB_DISPATCH_CHECKS`, and a squash merge or a stack merge `GITHUB_MERGE_BOT_LAND`. A staging
  build or push whose members include one that changes a file under `.github/workflows/`, and a
  merge whose unit has such a member, takes the `_WORKFLOWS` profile of the same write, read from
  those members' changed files. So does
  one whose member's list GitHub cut short or answered for another head: no read decides those. A
  read of a change list that fails holds the write until a later step reads it. A ref delete takes
  `GITHUB_MERGE_BOT_STAGE`: GitHub needs no workflows permission to delete a ref. Each GitHub call
  made with a grant carries its placeholder through the proxy, which swaps in the profile's token.
  The conflict worker's staging builds, pushes and ref deletes for the bot go through the proxy the
  same way. The worker's fetch for the proof of an owner's acceptance (below) takes no profile: it
  carries a token of Dispatch's own GitHub App that can only read that repository's contents, and
  goes through no proxy. A bot that writes through the broker reads the push runs and `merge-bot`
  runs of App 5341240 as its own. While a repository is in
  stage, drain or land mode, startup asks for each of the broker's profiles and reads each such
  repository through each, one repository at a time, logs `merge bot profile served` or `merge
  bot profile refused` for each repository and profile, and refuses to start when a profile a
  repository's mode needs failed for that repository, or when no broker is configured: stage
  needs the two `GITHUB_MERGE_BOT_STAGE` profiles, drain and land those, the two
  `GITHUB_MERGE_BOT_LAND` profiles and `GITHUB_DISPATCH_CHECKS`. Off and print need no broker.
- `DISPATCH_MERGE_WINDOW_CI_GATE` names repositories of `DISPATCH_MERGE_WINDOW_REPOS`, comma
  separated, trimmed, lowercased and each named once, whose pull requests the merge window labels
  `merge-window:held` while their verdict is held. After each decision there the window adds the
  label to a held pull request and removes it from a free or unread one, also where another
  writer changed it, through the secrets broker's `GITHUB_MERGE_WINDOW_LABEL` profile, on the
  session the bot's writes use; a write GitHub refused is sent again by the next pass. A pass
  spends at most 20 seconds on label writes; a write left over then is sent by the next pass. A gated
  start with no broker, or whose broker does not serve that profile with a token that reads each
  gated repository, refuses startup. When a repository leaves the setting, the window removes the
  label of each open pull request whose last counted write (one GitHub took, or an add of unknown
  outcome) was its own add, and no other.

A repository leaves `land` through `drain`: move it to `drain`, wait until it is drained, then move
it on to `off` or `print`. Off and print run no landing step, so a landing left in flight there
keeps any `merge-bot` success it posted. Drain merges nothing and starts no staging; it reads each
stack merge GitHub still runs until it resolves, posts `merge-bot` failure on each head where a
success of the bot's stands and did not merge, and then writes the journal's `drained` row, only in
a step whose read of each such head shows no success standing. A repository is drained when the
latest entry of its journal is `drained`. The two reads that show what is in flight take
`?repo=<owner/name>&day=<YYYY-MM-DD>` and answer for that one UTC day:
`GET /api/v2/merge-bot/staging` and `GET /api/v2/merge-bot/journal`. Read them for each repository
the bot serves, for every UTC day it ran there in `stage`, `drain` or `land` mode. Nothing is in
flight when no staging has a null `ended_at` and the journal's latest entry is `drained`.

The generated rows specify complete accepted syntax, omissions and startup refusals. They come
from the [registered setting declarations](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings_merge_window.go),
[ParseModes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/modes.go),
[ParseGroupSizes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/size.go)
and [ParseStacks](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/stacks.go).

GitHub's queue capacity and recorded outcomes do not change N. A label, numeric level or fix of
`main` does not jump the shared delivery-rank order. Among equally ranked heads, the earliest
readiness comes first, then the pull-request number. Infra component inputs are documented in
the [Envoy infrastructure guide](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md).

## Readiness and issue acceptance

A candidate needs an affirmative mergeability answer for its current head and base branch, not
merely the window's readiness from being in the queue. Its current head needs strict success for
each check main's ruleset requires, at a stacked layer as at any other.
In Legion, the pull-request run of `ci` covers affected builds and small tests; the run on the
bot's staging push tests the combined group.
While stage, drain or land mode is active, the window judges a pull request outside the merge
queue by the same head-check list and requires strict success, so neutral and skipped runs do not count.
Both lists exclude the window's check, by either name,
`merge-window` or `Legion merge order`, and the bot's own `merge-bot` check: a run of App 5341240,
which posts success on it only right before it merges, and failure when it revokes or sweeps an unused success, and a `merge-bot` that no rule pins to an App, which
that run satisfies. A `merge-bot` that the rules take from another App is a check the bot does
not post, and it counts as any other required check. For each required check,
every App named by the rules (`integration_id` in `/rules/branches/{branch}`) must report a passing
run. A same-name commit status or a run from any other App does not count. The CI record and the
window keep the newest run of each name per App, so a newer run from another App cannot hide it.
When no rule pins the check, every producer must succeed: the newest run from each App and each
commit status.
Off and print modes add no strict-success rule to the window's own head readiness.
In print mode, an unqueued pull request holds by rank only while the bot would take it, which
needs strict success.

The bot takes only a pull request whose head branch is in the repository. A pull request from a
fork stays out of every group, in every mode and under either tester, as `from_fork`: the bot
stages no code from a fork. In land mode it stays `from_fork` for a layer of a stack, in place of
`stack_not_proven`. The fact is GitHub's `isCrossRepository`, from the window's reconcile read or
a `pull_request` event's head repository. A staging in flight that holds such a pull request ends
as `not_ready` before it builds or pushes again. In stage and land mode the bot records one
`from_fork` departure for each head of such a pull request, naming the group that left it out,
and tells its issue, where it has one.

The window's approval rule, which the bot shares, holds the pull_request rules of main's ruleset:
no writer's request for changes standing, as many standing approvals as
`required_approving_review_count` requires, and one at least, by distinct reviewers, and, under
`require_code_owner_review`, a standing approval by an owner of each owned file the pull
request changes, by the CODEOWNERS file at main's head: a user it names, or, for a file a team
owns, GitHub's review decision `APPROVED` at the current head, since the window reads no team's
members. A standing approval is one GitHub has not dismissed, of the current head or of an earlier
head, whatever commits followed it. A CODEOWNERS file or file list the window could not read, a review
decision not read where a team owns a changed file, review rules no complete read of this release
recorded, and `require_last_push_approval`, `required_review_thread_resolution` or a
`required_reviewers` entry turned on, which the rule does not enforce, leave the pull request
unread: it neither joins a group nor holds others. A required check that failed at the head answers
before an unread CODEOWNERS file, file list, review decision or review rules, so such a pull
request is not ready. A parameter the rule does not enforce, and an approval that is not ready,
answer before the checks.

In every mode but off, the window judges each open pull request that is not a draft and lands on
the default branch, approved or not.
With the event feed connected, intervening reconcile passes can read only owed repairs.
A lost push, draft change or close can wait for the periodic whole-repository read; a recorded event gap or base move can trigger that read sooner.
A pull request confirmed in the merge queue at its head holds a conflicting pull request outside
the queue and its stack, at any rank.
An unqueued pull request holds by rank only if its issue is not in Backlog, its approval
qualifies for rank and, where the bot's mode is not off, the bot would take its current head.
An approval on an older head grants rank only when verified merges of the default branch are
the only changes from that head to the current one.
At its recorded head, a member of an active group the bot tests or merges can hold an unqueued conflicting pull request at any rank if the member may land on the default branch.
It does not hold a pull request in its own stack, or one that shares its head with the member or with another pull request in the member's stack.
A fact of the bot's that the window cannot read, such as an issue's results or design gate whose read failed, leaves each verdict it could change not judged.
The groups the bot records hold, as members or left
out, only the pull requests that are not drafts and that are queued, hold the approval evidence of
the repository's mode (a standing approval, or a run of the approval check) or have that evidence
unread (`mergewindow.ApprovalSubject`).

Issue acceptance is a separate fact from the `before_merge` checks. A pull request with a
Dispatch issue needs its own acceptance, even if the newest plan names no acceptance step.
On a Legion pull request, the architect's daemon run must accept that pull request, and the
newest run of each `acceptance:owner` step in the plan must also pass. Off Legion, the issue's
assignee must accept the pull request. Each acceptance must be at the current head or satisfy
the Git proof below.

A pull request is Legion if its head branch is its issue's Legion branch, `legion/<KEY>` or
`legion/<KEY>.<suffix>`, or if a step record from a proven daemon session for the issue names it.

For an earlier accepted commit, the conflict worker's `base_merges_only` answer, or its
`forward_merge_only` answer from a worker built before `base_merges_only`, must prove that it is
an ancestor of the current head and that every added commit not contained in the judged base
history is a two-parent merge with a parent in that history, whatever tree the merge records: a
clean merge, a conflict's resolution or a merge that adds an edit. A merge whose base parent its
other parent already holds brings in no base commit, and counts only where it records that other
parent's tree. The proof uses the pull request's own base branch, including a lower layer's branch
in a stack. An own change does not inherit acceptance. The window's approval rule, which counts an
approval at every later head, remains a separate readiness condition.

A pull request with no Dispatch issue has no issue acceptance requirement.

A missing required pass produces `issue_acceptance_not_passed`, separately from
`issue_results_not_passed` for `before_merge`. A failed plan, step, carry or check read leaves the
facts unread and the head out. These fixed reasons contain no private step, test or issue detail.
If a standalone `Dispatch: KEY` line names no issue of the pull request's repository, because no issue has that key or the issue belongs to another repository, the bot leaves only that pull request out.
The verdict is `dispatch_claim_unknown_issue` for both keys.
Fix the issue key in the pull request body, or, for an issue of another repository, add the pull request's URL as an external link on the Dispatch issue (`dispatch issue-update --issue KEY --external-link URL`).
A failed read of the pull request's issue claim instead leaves the rank unread, because the bot cannot decide whether issue checks apply.

One exception holds while no check of the issue names branches (`branches`): a `before_merge`
check that names no branch keeps no pull request out where its answer at the head is no result,
and either CI proves no part of it or each absent answer at the head comes from a `ci-ok` run
that proves no check. An absent answer because no counting run exists still keeps the pull
request out, including when the check names `ci-ok`. So do a fail at the head, a pass and a fail
at one commit, a read that failed, an unfinished CI run, a head whose CI record the gate cannot
decide (`record_undecided`), a head at which Dispatch read no run of the check, a head that is not
the pull request's stored open head, and a check whose `ci_repo` Dispatch cannot read as
`owner/repo`. The interim ends for an issue once any of its checks names branches. The results
routes still answer such a check.

In stage, drain and land mode the bot reads the design gate only for a Legion pull request.
The bot reads the gate even when the ruleset requires `Legion verification` or `Dispatch verification`.
The bot reads the published verdict when it builds a group, when a staging run ends and before
each merge. A head whose required gate does not read open stays out of the group as
`design_gate_not_open`. An absent or unknown publication holds the head too. If the
bot cannot read the gate, it leaves the issue's facts unread and holds the head.
Dispatch stores a publication's `open` only from the issue's Legion daemon's own broker token (it
holds `legion-status` and proves the daemon's session). Any other publication, a shared token that
names the daemon's session included, records one with `open` absent where the issue has none, and
leaves a stored one, the daemon's closed verdict included, as it was.

The same [Ready](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/ready.go)
facts reach [Build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/group.go)
in stage-mode proposals. [SelectStagingCandidates](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_selection.go)
admits current ready members or re-read beyond-size heads, not a head excluded by acceptance.

### Where the bot's CI evidence comes from

The bot reads a pull request's issue results only after Ready passed at the head its checks were read at.
For each `before_merge` check that CI proves (`ci_check`), that read uses the same selection as the results routes and the stored check states, and makes no GitHub check-run listing.
In legacy serving, the default, it answers from the listener's CI record of each of the issue's pull requests at that head.
After [`ci-lane serve`](/legion/dispatch/server/ci-lane/) switches readers, it reads Dispatch's CI record of that head instead.
Only the [CI intake](/legion/dispatch/server/ci-intake/) writes that record, from CI deliveries, repairs and backfill.
By that selection:

- only a run of the App that the repository's `.dispatch/ci-checks.yaml` gives the name counts
  (else its `app_id`, else GitHub Actions), so a passing run of the same name by another App,
  which the window's own lists show as successful, proves nothing;
- in event serving, a run Dispatch writes itself proves nothing: the window's own runs
  (`merge-window`, `Legion merge order` and `merge-bot`), `legion-verdict` by the verdict App, and
  the window's approval check by its App (`DISPATCH_MERGE_WINDOW_APPROVAL_CHECK` and
  `DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID`);
- a check that names a renamed job is read through the map's `checks` entry;
- a failed or running run fails the check, a run that concluded success passes it, and a run
  that proves nothing fails it.

In legacy serving, where the record is missing, overflowed, not whole, or lacks the facts of a
GitHub Actions suite that the selection needs, the check reads `record_undecided`; in event serving
it does so where a gap of the record touches the check's name, or the record holds no row of the
head. Such a check fails, and the pull request is left out with `issue_results_not_passed`, but the
results stay read, so a lower pull request that conflicts with it is judged rather than not judged.
Two runs of one suite that did not conclude alike, where the record holds no attempt for one of
them, as for a suite whose earlier attempts ended before the record kept them, read `ambiguous`
until a new head. In legacy serving each check of either kind is logged at INFO as
`dispatch: merge gate: the listener's CI record cannot decide a check`, with the head, the pull
requests, the suites the record lacks and `fact`: `suite facts missing`, `record overflowed`,
`no record`, `runs not whole`, `no CI bucket`, `settlement not verified` or `earlier attempts not recorded`.
For an absent-job fallback, the diagnostic uses the combined selection and names every pull
request whose record the fallback reads, including former heads.
An ordinary check's diagnostic uses only its own selection; it suppresses no fallback diagnostic.
An ineligible absence or a previously superseded fallback is not a record gap.
In event serving
it is logged as `dispatch: merge gate: Dispatch's CI record cannot decide a check`, with `issue`,
`repo`, `head`, `check_run`, `fact` (`a gap of the record` or `earlier attempts not recorded`) and
`detail`, the selection's detail, which names the gap. A record gap is never `read_failed` at the
gate; a failed read of the record or of the CI checks maps, and the read's other failed reads, of a
commit's pull requests and of branches, stay `read_failed`, which leaves the results not read. Each
check such a read decides is logged at INFO as
`dispatch: merge gate: a read that failed decides a check, so the issue's results are not read`,
with the check, the read that decided it (`at head`) and the `cause` that read carries. In legacy
serving, each read at a head where a check CI proves selected a head logs
`dispatch: merge gate: read the listener's CI record at a head` with `ci_heads` and the record's
`watches` and `gets`, counted at each watch of a head's keys and each get of a key that the
record's reader sends: one watch of the keys of each of the issue's pull requests at the head and
one get of each key the watches find.

The bot requires at a pull request only the checks that apply to it, which
[`checkapply.ChecksForPR`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/checkapply/checkapply.go)
decides. It takes the pull request's branch from the issue's stored pull request heads, with no
read of GitHub. A check whose `ci_repo` Dispatch reads as `owner/repo` applies only to the pull
requests in that repository. A check that names branches applies to the pull requests on them,
and a check that names none applies to the pull requests on branches no check names.
A pull request Dispatch holds no head of is left out as its results not
read, and a head that is not the pull request's stored open head fails every check that applies to it, and the interim waives none of them.
A check whose `ci_repo` Dispatch cannot read as `owner/repo` applies to every pull request,
whatever branches it names, and none of its results stands, so it keeps every pull request of its
issue out with `issue_results_not_passed` until its `ci_repo` is fixed; the interim waives none of
it.
Where the answer names such a head, or a check whose `ci_repo` Dispatch cannot read, the bot logs
`dispatch: merge bot: the issue's results fail checks no result can pass` with `stored_head` and
`asked_head`, or `unreadable_ci_repo` as the check's id and its value, since the group's record
keeps reason codes alone.
The gate uses the bot's issue assignment in the judged repository, even when no check names branches: its read at the head and its read of the pull request's stored head both take that repository's open heads from the issue's explicit claims.
A possible open pull request stays among those heads, whether its earlier claim or the broader attribution proposed it, while Dispatch has not read its head or owes it a link read. After that, its issue is the one an external link to its URL names, else the issue of the pull request's repository that its current claim names. It is removed where that is another issue, or where it has no such link and its current claim is a read of its body that found no `Dispatch:` line, named an unknown issue or named an issue of another repository. It stays where it has neither such a link nor a current claim. In all these cases, an unlinked fork is kept only for its own gate. The ordinary results routes do not use the bot's issue assignment.
A fork's claim decides the fork's own issue, rank and readiness, and an unlinked fork is no pull request of another pull request's checks.
For branch applicability, the results route, the check-state settler and the gate use the claim's record first, then the merge window's record if there is no claim record.
If neither supplies a fact, the stored branch stays eligible.
All three treat a pull request they know comes from a fork as having no branch.
In legacy serving the results routes, `?at=` included, read check runs from GitHub, and a check reads `read_failed` there where its selection needs the facts of a GitHub Actions suite that the listener's record lacks.
In event serving the results routes, `?at=` included, read the same record as the gate and answer a name it cannot decide `read_failed`.

## Mergeability freshness

GitHub's `CONFLICTING` answer records the head and base branch and clears the affirmative answer.
`MERGEABLE` records the affirmative pair and clears the conflicting pair. `UNKNOWN`, null or an
absent answer clears the affirmative pair but retains a known conflict. A push or retarget cannot
reuse an answer from another head and base-branch pair.

With the merge window enabled, a configured repository in a mode other than `off` makes boot read the database clock before its loops start.
Print mode without a GitHub App private key starts with the merge window off and takes no cutoff.
A failed clock read stops boot.
That process accepts an affirmative pair only when its dedicated `mergeable_read_at` is at or after the cutoff.
The timestamp comes from the query's database-clock start and is written under the event fence.
An unrelated `updated_at` write or an old process's `UNKNOWN` write cannot establish freshness.

Each process with an enabled bot publishes its exact cutoff in `server_process_mergeable_barriers`.
Its `server_processes` heartbeat and live window determine liveness. Every evaluator retains its
own cutoff. Reconcile holders repair against the greater of their own cutoff and the newest live
enabled-bot cutoff, including when that holder's repositories are off.

Each refresh, before its other reads, and each pass, after its repository reads and in the time
they leave it, reads at most `windowMergeableReads` stale current-head candidates: first those
never read or tried, then the stalest by the later of their last dedicated read and their last
repair attempt
([window_mergeable.go](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_mergeable.go)).
C stable stale candidates receive a fresh read within `ceil(C / windowMergeableReads)` such
repairs. Passes start every `WindowReconcileInterval`, each with `windowPassTimeout` for its
repository reads and this repair, and refreshes between them, at least `windowWakeGap` apart, can
finish pending batches sooner
([window_reconcile.go](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_reconcile.go)).
This bound assumes GitHub and database availability, a pass whose repository reads leave it time,
and no event that fences out the read. Failed, fenced or omitted aliases stay unstamped for
another pass.

Without an enabled bot repository, boot reads no barrier clock, and the process publishes no
barrier. Its reconcile still runs the targeted stale read, which selects heads only while a live
process with an enabled bot publishes a barrier.
Ordinary mergeability reads still write the dedicated timestamp in every mode. The window's conflict
policy is independent of the bot's freshness cutoff.

## Exact groups and staging refs

The store admits one in-flight staging per repository. Its inputs are an explicit base and an
ordered sequence of pull-request numbers and immutable heads. The worker creates one squash
commit per member in that order, each with one parent, the commit before it, and returns each
commit, the final commit and its tree. Each commit's subject is
`merge bot staging: <head> (#<number>)`, with the member's whole 40-hex head: the chain has one
parent per commit, so its subjects are where a reader of it finds which head each commit staged,
and `merge-group-entries.sh` reads the number at the subject's end. For a stacked member it first
checks that the upper head contains its recorded lower head, then merges using that lower head as
the merge base.

The bot writes each numbered push intent before sending it. A contents-write installation token
is used for the worker's fetch/build, push and later ref deletion; it is not persisted in staging
rows. The ref is `<prefix><lowercase UUIDv7>/<positive push number>`, numbered from 1, with one
prefix for each tester: `automation/merge-bot/` for the GitHub tester and
`automation/merge-bot-build/` for the build-service tester. The shadow's prefix is
`automation/merge-bot-shadow/`. A restart or a retry pushes the same commit to the next number
under the same prefix. No ref is the bare `<prefix><UUIDv7>`, which Git cannot hold beside the
numbered refs. Only the GitHub tester's prefix is under the push trigger of `ci.yaml`, so only its
push starts a run of GitHub Actions. On a send, the
worker rebuilds the chain and refuses to push if it no longer matches the persisted staging SHA.
Its create-only push accepts a retry only when the remote ref already points at that exact SHA.
The worker does not consult the CI workflow-dispatch journal to recover a staging push.

Ended staging refs become eligible for deletion
[`StagingRefsKeep`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go)
after `ended_at`, measured with
database time. Every intended ref of those recorded stagings is checked for deletion, including
a push whose send acknowledgement was lost. A ref already absent counts as deleted; a failed
deletion remains pending for another pass.

These rules are implemented by [startStaging, stagingRequest, tryStagingTransition and finishStagings](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
the worker's [repository.stage and parseStagingRef](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go),
and [StagingRefsToDelete](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging.go).
The `/v1/staging` and `/v1/staging-refs/delete` endpoints are in-cluster worker operations, not
public API routes.

Legion's `.github/workflows/ci.yaml` runs its one job, `ci`, on pull requests and on the bot's
pushes to `automation/merge-bot/**`. On a staging push, `ci` builds the targets the group affects
against the `main` commit the group is built on and runs their small tests.
`.github/workflows/main-cache.yaml` runs the build and test steps on pushes to `main`, with different base selection and cache handling.
Its `main-cache` job saves the Bazel repository cache.

For a repository that publishes GitHub Actions CI on staging pushes, the staging reader binds to a
`push` run of `ci.yaml` on the intended branch and staged commit, chooses the lowest matching run
ID and reads attempt 1. It reads `ci-ok` for a split workflow or `ci` for a one-job workflow.
A completed failed run is red even when it published no verdict job. With no matching run
[`StagingRunGrace`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/intervals.go)
after the send, in database time, the reader takes the `start` restart below. Before accepting a
verdict, it records the run's completion using database time and rereads readiness for the exact
built heads.

A split preserves stacked chains as units and chooses two ordered halves nearest the midpoint
by member count. The bot considers earlier unconsumed halves first. It uses current recorded
admission, exact heads, exclusions, unit holds and cooldowns before starting a half. A matching
half emptied by eligibility can be consumed without an empty staging or throwaway CI run. A
cooldown-blocked half stays pending, and another eligible half can proceed. Fresh head-read
failures also leave the half pending while the latest group's ready members can be considered.
A half whose heads are proven changed or closed is retired under version-fenced publication
locks.

When the bot consumes a half, each member that the half's selection or a fresh read of its head
left out leaves the split with a `not_ready` departure. The bot tells the member's issue. The
departure is no exclusion. The bot writes it in the same transaction as the consume: the start of
the half's staging, the consume of a half emptied by eligibility, or the retirement of an obsolete
half. A half that stays pending records nothing. One case is the fallback to the latest group's
members after unreadable heads. Its members are judged again when the half is consumed.

The departure's test names the cause. It is one of these:

- the group's left-out reason and fact at that head;
- the group's evidence at that head (`verdicts`): the window's rendered verdict, whatever it is,
  or, where the window gave it no verdict, the snapshot fact the group records instead (such as a
  draft outside the merge queue), in the words of
  [`evidenceCause`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_drops.go);
- a new head, with the old and new heads;
- a unit hold or cooldown;
- a fresh read that failed or found no head (a failed GitHub read's error goes to the log, not to
  the issue);
- the layer below, which left;
- an excluded head (`left_staging`);
- for a pull request absent from the window's read, that the read behind the group did not
  include it.

A member that closed or merged is not told. The group keeps evidence only for the members of
in-flight stagings and pending halves. A half is part of a staging that was in flight until its
split, so a half consumed with a group recorded before the split still finds its members'
evidence. The evidence and each left-out row's head are part of the group: a pass that changes
either records a new group. A line that changes for any other open pull request does not.

See [splitStaging and startStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
[ReadStagingSelection and SelectStagingCandidates](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_selection.go),
[NextHalf and ConsumeStagingHalf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_halves.go),
and [RetireStagingHalf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_half_facts.go).

## Failure, retry and cause-finding

A failed job is not automatically blamed on a member.
[FindStagingCause](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/cause.go)
uses the failed-target artifacts and the staged members' changed files. An ordinary target
reaches a member through its recorded inputs and the global and package rules in its artifact.
A target marked as depending on `//:tree` that records named paths reaches a member only
through a named path, a file in its Bazel package, a `BUILD` or `BUILD.bazel` file in an
ancestor directory, or a global file. A target without named paths uses the ordinary reach
rule.

- `leaves` names members that alone reach a failed target.
- `splits` applies when a failed target reaches several members without a uniquely attributable
  failure, or the cause is unknown. Stacked chains remain whole.
- `lands` requires complete evidence that no member reaches any failure left in the verdict
  after comparison with the base, and no cancellation.
- `runs_again` applies to cancellation when no member is uniquely named and no shared failure
  requires a split.

For a recorded split run, the reader uses `failed-targets.json` in each failed test leg's
`bazel-failed-<check run id>` artifact. The file must explain the job's failed `Judge this leg`
step. The aggregate `ci-ok` does not itself supply target evidence. An action's own failure,
`spawn.NON_ZERO_EXIT`, can identify a member when its inputs and diagnostic are known.
Infrastructure failures, signals and inconsistent evidence do not identify a member. Where a build
failure coincided with a rise in the recorded machine or job-cgroup out-of-memory kill count, the
writer marks the file as infrastructure evidence, so the reader checks no out-of-memory count of
its own. A failed-target file that is missing, does not decode, is of a version the reader does
not read, or names no build graph or no failed target, and a truncated changed-file read, leave
the cause unknown. An incomplete failed-target file leaves the cause incomplete, a state apart
from unknown: no group lands on it, a member it names alone still leaves, and where it names no
member alone a one-unit group ends `failed_alone` rather than `unknown`. A `bazel-failed-*`
artifact that cannot be downloaded whole is a read error that the bot retries.

For a recorded one-job staging run, the reader takes `bep.json` from the root of `bazel-bep`.
The Bazel Build Event Protocol can name failed tests and actions, but not the input files needed
to attribute them. A test signal leaves the cause unknown unless Bazel reports a pass for that
test in the same configuration. Build failures caused by infrastructure or a signal, or without
a failure class or without a diagnostic line, also stay unknown. Missing evidence or an unusable
`bazel-bep` archive leaves the cause unknown and splits a group, or ends a one-unit group as
`unknown`.

A known failed test or target action of a one-job run can end a one-unit staging as
`failed_alone` only if `oom-kills.json` in the same `bazel-bep` archive reports at least one
readable count and no increase.
The file records `vmstat.before` and `vmstat.after` for the runner and `cgroup.before` and
`cgroup.after` for the job. A count the runner cannot read is null, not zero.
This describes the staging result, not a file-based match to a member.
The job listing supplies separate setup and cancellation evidence.

For a base comparison, the bot reads existing failed-target files from stagings at the exact
base commit and recorded dispatches of `ci.yaml` on `main` at that commit. It starts no base run
and does not wait for one. It reads only a completed run's newest attempt. A dispatch must have
readable event fields and may set only `request_id`, `migration-base`, `fresh=false`,
`daily-comparison=false`, or an empty `job` or `two-builds-previous`.

A file counts only when it is readable and explains the failure of the same leg with the
same recorded Bazel options. A `FAILED` target with one or more failure records is left
out when the base contains every record at least as many times. Record order does not
matter. If sources disagree on the target, neither clears it. Build failures, timeouts and
flaky results stay in the verdict. After leaving out a target, known-empty leg defects and
no defects in the remaining failed targets are required for complete evidence.

The current `ci` and `main-cache` jobs each publish `bazel-bep` for their own run. Neither
that artifact nor a cache hit supplies a failed input key or authorizes a merge.

The live bot does not start or continue keyed retries. A staging with a stored retry ends
`retry_unproven`, without a pass or blame. A landing that had already accepted a retry does not
start another merge. The staging report keeps the original records for historical inspection.

Before judging a concluded non-incomplete run, the staging step's readiness read
([notReadyAtConclusion](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_readiness.go),
which `stagingReadyAtConclusion` wraps)
uses the bot's latest judged window evaluation. If this process has no judged evaluation yet,
or the window's recorded input has moved past that evaluation, the verdict waits; the stall
bounds still apply. Outside-cancel recovery runs before this read and can restart the same
staging without waiting for a judgement. Once the evaluation matches the recorded input, a
failed read of a member's issue facts, or a fact that is read and fails, is not ready.

A moved head keeps the staging's existing run-verdict rule: the landing rereads each head before
its merge. In stage mode, where GitHub's queue may still take and land members, a member queued at
its staged head, or absent from the window's read because it merged, keeps the run's verdict the
same way. In drain and land mode, a member absent from the window's read is not ready.
Every other still-current staged head needs an admission and ordinary `Ready`, using the
snapshot's required checks and approval policy. Linked issue acceptance and `before_merge`
results are reread using the member's own base. If only conflict-worker answers are missing, or
only another pull request's facts are missing within the window's read bound, the bot keeps
the same staging and completed run for the next judgment. It starts no replacement and merges
no member on the pending judgment. The peer-read bound does not apply to conflict-worker answers.
A known hold, base conflict, or other readiness failure ends the entire staging `not_ready`
regardless of unit count, without splitting it or assigning failure blame.
Each member read not ready leaves with a `not_ready` departure naming the staging's run and the
fact that held it, which is told on its issue; it is no exclusion, so the member rejoins a group
once it is ready. A member the window holds, or that its tree made a draft again, leaves the same
way when the bot ends its staging for that.

## Cancelled-group and setup recovery

[recoveryOf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_recovery.go)
recognizes cancelled jobs, a failed job with no steps or no failed-step evidence, and setup-only
failures, including `ci-ok` when it fails only in setup. It reads the run's jobs
alone, so an unreadable run listing does not hold a restart.
Setup classification uses known workflow step identities
([`stagingSetupSteps`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_recovery.go),
whose comments say why each step is setup), plus that job's artifact evidence. They include the
runner's own steps, which no workflow names, and the upload of evidence earlier steps wrote,
which GitHub's artifact service fails. A job failed in
setup when its first failed step is a setup step. When the job's work ran before that step, as a
Bazel leg's test step does (it records the tests' status and passes), the setup step is the failure
only if no step after it failed: a red leg whose upload also failed still fails in `Judge this leg`,
its own result, and the group splits rather than runs again. Setup
evidence matches the check-run ID, not the display name; it does not search failure-message
words. A real failed work step prevents setup recovery from hiding the test failure.
Beside a setup failure, any other job with a conclusion that `cievidence` classes as neither a
pass, no result nor cancelled is a test failure, but for four kinds of job: a setup-only one, `ci-ok`, the
run's `private-names` job, and one that failed with no steps or no failed step (a lost runner,
which restarts the run). In particular, setup plus
`timed_out` work does not rerun as a setup-only failure.
A `cancelled` job becomes `timed_out` only when an annotation matches GitHub's full
`The job running on runner ... has exceeded the maximum execution time of N minutes.`
message and the job's recorded completion minus start is at least N minutes.
Other messages, shorter or unknown durations, and unreadable annotations keep `cancelled`.

The staging reader checks each cancelled job's own check-run annotations. GitHub's
maximum-execution-time annotation changes that job to `timed_out`, which prevents outside-cancel
recovery even beside a cancelled sibling. A timeout observed by the jobs read remains failed work
if the later attribution read cannot read its annotations. Without an observed timeout, a missing
check-run ID or unreadable annotations leave the job cancelled and produce a fallback log.
Ordinary queue reads keep their existing classification.

Recovery pushes the same staging SHA to the next numbered ref. It records each affected job name
once for that push; counts survive new runs, attempts and process restarts. When the count of any
work reaches
[`CancelLimit`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
the staging ends `cancelled_three_times` and records the affected work names for all
members. This does not create an own-failure exclusion, but it starts an infrastructure cooldown.
If no matching run appears more than `StagingRunGrace` after a sent push, in database time, the same
counter is advanced for the work `start`. A selected run that disappears from a successfully
read listing on its ref after that grace takes the same path, retaining its selected run id.
An unreadable listing is not evidence that the run disappeared. Production staging claims
are paced at
[`StagingInterval`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/intervals.go);
the same-SHA recovery is designed to occur within the 15-minute bound.

The loop tries a normal transition before testing a stall deadline, so an available result is
not discarded merely because its deadline passed. [stagingStallReason](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_errors.go)
uses [`StagingStallAfter`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_errors.go),
in database time, for the initial build/first-send budget from staging start,
each later push's send budget from its own intent time, and a concluded-run verdict budget from
its first persisted completion observation. Completed jobs alone do not start the last budget.

The stalled writer compares the evaluated [StagingProgress](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_progress.go):
SHA, push number, run, send time and completion time. Another process's progress prevents a
stale stall result. Other transitions compare their expected phase. A lost conditional build
write requests a fresh state read instead of ending the old snapshot stalled.

## Holds and cooldowns

When a `splits` cause leaves only one unit, a group of one member or of one stack's unit, that
unit cannot be divided. On readable failed-target evidence that is not complete, with no member
named alone, the failure is the unit's own: every member leaves as `failed_alone` with the failed
tests, and the unit stays excluded while every one of its layers keeps its departed head; a new
head on any layer brings the whole unit back. Otherwise, on an unknown cause or on complete
evidence that several members reach, it ends `unknown` without naming a member or writing a
failure exclusion. A uniquely attributed failure takes the ordinary `leaves` path instead: a named
layer leaves, the layers above it wait for it in the next group, and the layers below it run once
more.

A layer cannot stay in a staging without the layer below it. When a staging ends with
departures, each layer above a departed member also leaves, keeping its own departure reason if
it already has one. Each additional departure is `layer_below_left`, with the number of the layer
directly below it as its test (`#<number>`), and its linked issue is told. A member that
leaves a landing in flight, with a `not_ready` departure, takes no layer above it with it: the
landing stops and the staging is discarded. A `layer_below_left` departure keeps no head out of a
later group. The layer may rejoin when the layer below it is included and it meets the group's
other readiness and size conditions.

An unknown ending holds the exact ordered member numbers and heads while `main` still matches
its base. After the **third unknown ending** of those heads on any bases, the hold requires a
member head change even if `main` moves. A one-unit unknown hold applies to any candidate unit
whose stacked prefix exactly matches it, omitting that prefix and its upper layers while other
units proceed. A strict part of the held unit is not held. The whole-candidate hold reader matches
only the exact full sequence.

`stalled` and `cancelled_three_times` use a separate infrastructure cooldown, not the unknown
hold counter. Consecutive such endings of the same ordered number/head sequence wait longer at
each level, up to a cap
([`stagingCooldownUntil`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_cooldowns.go)).
The deadline is measured from that ending's
database `ended_at`. A different latest terminal verdict resets the next level to one, and
different heads have a different key. Expired cooldowns permit another attempt; changing a
staging ID alone does not reset the level.

One-unit cooldowns can omit their unit from a larger proposal. An exact whole-group cooldown
defers that matching candidate without consuming its half ordinal. The next half read can select
it after expiry. The issue notice includes the database-derived retry deadline; the current
staging API schema does not expose that deadline.

See [StagingHold and StagingUnitHold](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/unknown_stagings.go),
[StagingCooldown and StagingUnitCooldown](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_cooldowns.go),
and [EndUnknownStaging and EndStalledStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/unknown_stagings.go).
If the latest group records a built member as held or draft, or still-current readiness fails
at the end, the staging ends `not_ready` and writes no failure exclusion. The staging loop has no
staging-run cancellation writer; it ignores that run's eventual result.
[`StaleStackError`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go)
names an upper member that lacks its lower head. That member leaves as `stale_stack` and its
unchanged head stays excluded.

[MergeBotTeller.Tell](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/merge_bot_tell.go)
queues the issue comment and its deduplication marker in one transaction, keyed by repository,
pull request, head and staging. A failed transaction can be retried; a committed marker prevents
a duplicate comment. A pull request without an issue has a marker with a null comment ID. An
`unknown`, `stalled` or cancellation result reports its real reason, without inventing a failing
test. A `not_ready` departure names the fact that held the member in place of a test.

## Landing a passed group

In land mode a passed staging stays in flight while the bot merges its members into the default
branch itself; GitHub's merge queue takes no part. Each staging step runs
[landing.step](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/landing.go)
under the merge-window lease. It waits for a window evaluation that matches the window's current
input, then takes the staging's units in their staged order, a stack's layers bottom first. For
each unit not merged yet it:

1. Reads the changed files of the unit's pull requests, up to the first that changes a workflow
   file, which choose the merge's profile, then reads each pull request from GitHub: whether it
   merged already (see "A merge found done"), and otherwise that it is open, at its tested head and
   on its base: the default branch, or the branch of the layer below it. The pull requests come
   second, so a head, state or base that changes while the change lists are read stops the unit. A
   change list that cannot be read makes the landing wait for the next step before a new merge; a
   merge GitHub already applied is still counted.
2. Before the step's first merge, rereads readiness, with linked issue acceptance, `before_merge`
   results and the design gate, for every member not merged yet, so no merge lands part of a group
   whose rest cannot follow. The step reads it once, not again before each later merge: the window
   evaluation it judges by holds for the whole step. A later member whose head, state or base
   changed before step 1's read of its pull request is stopped there, before any post; one whose
   head moves after that read is stopped by GitHub's refusal of the merge pinned to its tested head.
   If only conflict-worker answers are missing, or only another pull request's facts are missing
   within the read bound, the passed staging stays intact for the next judgment. The bot posts
   no success and starts no merge for that unit while it waits.
3. Reads the default branch's head. Before the group's first merge it must be the staging's base,
   or a commit that holds the same tree; before each later merge, the commit the group's last
   merge made.
4. Starts the unit only with at least
   [`landUnitBudget`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/landing.go)
   of the merge-window lease left; the lease ends the step at the bound
   [`Evaluator.LeasedPass`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/evaluator.go)
   sets, and a unit the bot does not start waits for the next step. A unit it starts runs from
   here to its merge, or to the reset of its `merge-bot` success, on a context of its own bounded
   at `landUnitBudget`, so the end of the lease cannot leave a success standing on a head that did
   not merge.
5. Takes the merge's grant from the secrets broker, of `GITHUB_MERGE_BOT_LAND` or, for a unit
   that changes a workflow file, its `_WORKFLOWS` profile, then journals the unit, one row with
   each of its layers and the commit it read, then posts the `merge-bot` check as success on each
   of the unit's heads, and records the post on the row. The merge uses the grant taken first and
   asks the broker for no other. Each head's post takes the grant of `GITHUB_DISPATCH_CHECKS`
   (`brokertokens.Client.Grant`), which Dispatch asks the broker for again once its last release
   of it is past its reuse, so in a stack's unit such a request can fall between the first head's
   post and the merge.
6. Merges. A plain pull request merges through `PUT /repos/{owner}/{repo}/pulls/{number}/merge`
   with `merge_method` `squash`, `sha` pinned to the tested head, and `commit_message` of two
   lines, `Train-Run: <run>` and `Train-Member: #<number> <tested head>`, where the run is the run
   of the staging's last push, whose result the staging ended on. The title stays the
   repository's squash setting's. These are the trailers `main-bypass-check.sh` reads (its part
   14, exactly one of each). Where that push has no run, the request sends no `commit_message`,
   and the bot logs that at Info before the call. GitHub squashes onto the branch as it stands at
   the call, so the bot reads its squash commit's parent: where it is not the commit the bot read,
   the merge is still the bot's own, and the landing stops there. A GitHub stack's unit merges
   through one `PUT /repos/{owner}/{repo}/pulls/{top}/merge-async` call on its top layer, squash
   and pinned the same way, with no `merge_action` and no `commit_message`: `merge-async` takes
   one message for every layer, so it cannot name each layer's member, and the layers' squash
   commits carry no trailers. The bot logs that at Info before the call. GitHub lands one squash
   commit per layer, in stack order. The bot makes no call for a lower layer, and reads the request
   at each later step until GitHub answers `merged` or `failed`. When the bot confirms a unit
   on the expected base, it checks the squash commit messages it already read. If a message
   does not end with that pull request's trailer pair, it logs `a pull request landed with no
   Train-Run or Train-Member trailer` at Info. This includes direct squashes sent without
   trailers, stack layers, and merges GitHub's auto-merge made on the bot's post. A later
   sweep or rollback confirms such a merge first, then reads its staging for the run. Where
   that read fails it logs `a settled merge is confirmed with its trailers unjudged, since its
   staging's run is unknown` once, at Warn with the error, and where the store no longer holds the
   staging it logs the same line once at Info, judging no layer's trailers. A stack's unit in a
   repository that `DISPATCH_MERGE_BOT_STACKS` does not name stops the landing as
   `stack_not_proven`, before any post on its heads.

The merges carry that grant's placeholder, and the check posts carry the grant of
`GITHUB_DISPATCH_CHECKS`, each through the airlock proxy as App 5341240. After the last unit
merged, the default branch's head must still be the commit of that merge, and its root tree must
equal the tree the staging tested; the staging then ends as landed. Any other head or tree stops
the landing, and a different tree also logs an error.

### Before the cutover, and stagings another mode started

Land mode posts no `merge-bot` check and merges nothing, in its landing or in its start sweep,
while the rules GitHub applies to the default branch, as the merge window's last read of
`/rules/branches/{branch}` recorded them, do not require `merge-bot` from App 5341240 alone, still
hold a `merge_queue` rule, or were not read. The passed staging stays in flight, and the group
the bot records says `ruleset_not_cut_over` (`waits` in `GET /api/v2/merge-bot/groups`).
A successful `required-set` check for a ruleset requiring only `ci` does not meet this landing
guard. Drain is not held, so it still clears standing successes.

Land lands only a staging land started (`started_mode`). A staging that passes in land but that
stage mode started was built at stage's group size: it ends with its passing verdict and lands
nothing, and its members are staged again. Stage and land start a staging only from a group
recorded in their own mode; after a mode change the bot waits for the window's next pass to record
one. Before land starts a staging, it marks each unconsumed half of a split that land did not start
consumed with the reason `stage_era`, and starts no staging from it; those members go back to the
ranked candidates with their exclusions, holds and cooldowns, and no CI run is cancelled. Land's
first staging is therefore built at land's N.

### A merge found done

Before it merges a unit, the bot reads whether the unit's pull requests merged already. A unit
counts as the bot's own merge when every layer merged at its tested head and each squash commit
has one parent: for the first layer, the commit that the unit's latest journal row records as read
before its post (or, where no journal row records the unit, the commit where the group's last
merge left the branch), and for each later layer,
the commit of the layer below. This covers a merge whose answer the bot lost, and a merge GitHub's
auto-merge made as soon as the bot's success posted. GitHub refuses the bot's call for a pull
request that is merged already, and the bot then applies the same rule. The journal confirms the
unit's row with each layer's squash commit, as `found_done`, and the landing goes on from it.
If only the lowest layers merged at their tested heads on that commit chain, they count as the
bot's merges and keep their checks. The landing stops and the unmerged layers go back for another
test. A merge at another head or on another parent does not count as the bot's.

### Stops and the `merge-bot` failure

A changed head, state or base, a member read not ready, a moved default branch, GitHub's refusal
of a merge (a 4xx answer that is not a rate limit, a 429 or the airlock proxy's 407) and a stack
merge GitHub failed each stop the landing.
The bot records the reason, waits while GitHub still runs a stack merge of the landing, sets
`merge-bot` back to failure on each head where it posted success and that did not merge,
and discards the staging. Members that merged stay merged, and the next staging builds on the
default branch as it is. Where a member's own change stopped it (a moved, closed or merged head,
another base, or a member no longer ready), that member leaves with a `not_ready` departure told
on its issue. Each failure names why the pull request did not merge, and says that it waits to be
tested again in a later group, before which no success stands on its head.

A failed check post or a plain merge whose outcome is unknown stops that step. The bot clears
successes on heads that did not merge. The next step reads the pull requests again and checks any
merge it finds against the tested head and the recorded parent.

If the bot cannot read a stack merge result because it has no recorded request, it reads the
layers and their commits. If the whole unit merged at its tested heads on the recorded commit
chain, the bot records it as found done and goes on from that commit. Otherwise it stops the
group and posts failure on each tested head where it posted success and did not merge. A call
that never reached GitHub also clears those checks if the unit did not merge. The bot does not
track the request after discard.

Each landing step sets `merge-bot` back to failure on every head whose success no running stack merge
holds and whose pull request did not merge. Each staging step in drain mode, and in land mode once
landing is allowed ([Before the cutover](#before-the-cutover-and-stagings-another-mode-started)),
also sets `merge-bot` back to failure on each head that did not merge of every journal row of another
staging that is neither confirmed nor `failure_posted`: a process that stopped between a post and
its merge, or a landing that ended, leaves such a success behind. Where every layer of such a row
merged, the row is confirmed only where the squash commits chain from the commit the bot read
before its post, as [a merge found done](#a-merge-found-done) requires; any other such merge is
none of the bot's, and its row records the refusal and the failure, never a confirmation.

At each start of the process, before its first merge, the bot waits while a stack merge of the
landing in flight still runs, then lists every open pull request from GitHub with the `merge-bot`
check runs of its App at each one's current head, a page of pull requests a GraphQL query
([`openPullRequestsQuery`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotgithub/open_pull_requests.go),
whose comment gives a page's size and cost), and posts failure on each success there that did
not merge. A head whose page did not hold all of its App's check suites or `merge-bot` runs is
read alone through REST. A list it
cannot read whole merges nothing. The journal's own part of the sweep is the settling above: a row
that records the failure posted is not read again, since each later success the bot posts has its
own row. The sweep keeps, for the life of the process, what it learned at each head: a read that
found no standing success, or a failure it posted. A step with less than
[`sweepReserve`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/landing.go)
of its lease left, or a check run it cannot read, stops the sweep there, and the next step reads
only the heads
left; a head that moved is a new head. The bot merges nothing until the sweep has reached every
open head. Drain reads, with the same kept progress, every head with no confirmed merge of the
journal rows written after its latest `drained` row (the drain that wrote that row read the
earlier ones clear), and writes its `drained` row only once a read of each shows no success
standing.

While a success stands, from its post to the end of the merge call, GitHub accepts a merge of that
head by anyone who can merge, auto-merge included; [a merge found done](#a-merge-found-done)
counts it as the bot's own or stops the landing.

Only the landing store,
[`mergebotstore`'s `landing.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/landing.go),
writes the journal, and
`GET /api/v2/merge-bot/journal` reads it ([Stored records and reports](#stored-records-and-reports)).

## Stored records and reports

`merge_bot_groups` records changed proposals and their omissions. `merge_bot_judgements` fences
each repository's accepted judgement. `merge_bot_outcomes` describes heads that left the queue.
`merge_bot_run_causes` records failed run attempts independently of member outcomes.
Its `base_runs` records the base run and attempt numbers used in the comparison.
`merge_bot_queue_reads` stores exact queue membership.
[recordQueueRead](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_queue.go)
prunes that repository's reads older than `queueReadRetention` when recording a new read. The window's
`pull_request_window_facts` stores mergeability pairs and read times.

Staging records preserve ordered members, builds, pushes, cancellations, retries and verdicts.
Departure/comment records preserve their reporting outcome. Stored endings and cooldown counts
derive infrastructure retry deadlines; the current staging API does not return those deadlines.
`GET /api/v2/merge-bot/staging` returns each push's `base_runs`; an empty list means the
recorded verdict used no base run.
Roll back the reader before running the down migration that removes `base_runs`.
`merge_bot_merges` is the merge journal: one row for each unit the bot lands, a pull request or a
GitHub stack's unit, written before the bot posts `merge-bot` success on its heads, and a
`drained` row for each drain that read no standing success of the bot's. A row's action is one of
[`mergebot.MergeActions`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/land_write.go),
whose comment says what each means. Migrations document their own tables and columns in SQL
headers.
The loop reads the staging it just advanced by repository and staging id, not by sorting
completed history. Ref retention walks a partial index of ended stagings with undeleted refs,
ordered by repository, ending time and id.

All five routes are read-only with respect to GitHub. Their `repo` is `owner/name`; `day` is a real
UTC date in `YYYY-MM-DD` form. The [HTTP API reference](/legion/dispatch/reference/api/) is generated
from the route table, each route's description and its declarations (who may call it, its scopes,
what it serves and how a client pages it); it shows no response schema:

- `GET /api/v2/merge-bot/groups` reads proposals on that day, oldest first, including N and fixed
  reasons for omitted pull requests. For `stack_not_proven`, `own_readiness` gives `ready` or a
  readiness reason such as `ci_ok_not_passed`. Older rows omit the field. Issue rank and check
  details require access to the linked project.
- `GET /api/v2/merge-bot/shadow` compares proposals with actual merge-group runs and queue reads.
  A run's cause comes from its run-cause record. Agreement needs the same base and ordered member
  heads. Missing membership, entry evidence or tests does not imply agreement.
- `GET /api/v2/merge-bot/staging` reads stagings started on that day, including later pushes and
  terminal updates; with `by=ended` it reads instead the stagings that ended on that day, whatever
  day they started. It returns an empty list when none started (or ended). Departure test details
  and issue comment links require visibility of the linked project; this is not a blanket
  redaction of retry target/key fields. The operator's
  `dispatch merge-bot-staging --repo acme/widgets --day 2026-12-07 --json` prints the wire answer.
- `GET /api/v2/merge-bot/tree-checks` reads stored tested-tree check intents created on that day,
  including later phase updates. The bot creates no tree check; the route returns an empty list
  when that day has none. Bound members contain only public pull-request identities, not private
  issue rank fields.
- `GET /api/v2/merge-bot/journal` reads the merge journal: each row written, posted, confirmed,
  refused or whose failure was posted on that day, or a layer of which landed that day, and each
  unit row open at that day's start (written before it, and neither confirmed nor its failure
  posted before it), oldest written first. A unit row is thus in the answer of every day from its
  write to its confirmation or failure post. An entry is one row: what each of its fields means,
  its layers' included, is in the comments of `mergeBotJournalEntryV2` and `mergeBotJournalLayerV2`
  ([merge_bot_journal.go](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/merge_bot_journal.go)).
  Its `refused_kind` is empty for none, else one of the kinds of
  [`mergebot.Refusals`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/land_write.go),
  which says what each kind means. A layer's `commit` is empty
  and its `landed_at` null until the bot records its merge, as it confirms the row or posts its
  failure, also for a layer GitHub already merged. A row the bot wrote by the day GitHub merged a
  layer is in that day's answer, as a row written that day or open at its start, unless the bot
  posted the row's failure before that day; a row the bot wrote later, finding the merge done, is
  in it once the bot records the layer's `landed_at`. A Dispatch without merge bot records answers
  404 `FEATURE_OFF`.

A staging's members are historical membership, not a claim that those heads remain ready now.
A current acceptance refusal appears in the group's `left_out`; it does not fabricate a historical
staging departure. A stored notice claim likewise does not prove comment delivery.

The merge window journals each event that can change a pull request's verdict, with the verdict
each pass gave it, and `GET /api/v2/merge-window/decisions` reads a UTC day of that journal. A change of
an issue's design gates appends no Dispatch event ([The decision journal](/legion/dispatch/server/merge-window/#the-decision-journal)), so
`design_gate_changes` records it, and `GET /api/v2/design-gate-changes?day=YYYY-MM-DD` reads that
UTC day's changes of the issues the caller may see, oldest first. A write of a plan or of an
acceptance run appends none either: `GET /api/v2/workflow-changes?day=YYYY-MM-DD` reads each such
write of that UTC day, its node, `plan` or `acceptance`, its issue and the time Dispatch stamped
it with, for the issues the caller may see, oldest first. These routes write nothing.

In a repository of `DISPATCH_MERGE_WINDOW_CI_GATE`, the window journals each write of
`merge-window:held` (`merge_window_label_writes`): the pull request, the head it judged, `add` or
`remove`, its time and its outcome (`written`; `absent` for a removal of a label the pull request
did not hold; `failed` for a write GitHub refused or one never sent; or `unknown` for one with no
answer that tells whether it landed). The next pass sends again each label a failed write, or one
of unknown outcome, left unmatched. The last counted write of each pull request is kept; every
other write past 30 days is deleted.
`GET /api/v2/merge-window/labels?repo=owner/name&day=YYYY-MM-DD` reads that UTC day's writes,
oldest first, and writes nothing.

## Clean groups for a train run by hand

`merge-groups` (`packages/envoy/cmd/merge-groups`) checks which approved pull requests can land
together without resolving merge conflicts. It calls
[cleangroups.Plan](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/cleangroups/plan.go)
against a local clone, writes round 1's chain of squash commits into the clone and pushes nothing.
From `packages/envoy`:

```sh
gh pr list -R cybermonklabs/legion --json number,headRefOid --limit 3000 > open.json
go run ./cmd/merge-groups --repo <clone> --base <commit> [--main <commit>] \
  --candidates candidates.json --open open.json > plan.json
```

`candidates.json` lists the ready pull requests as
`{"number", "head", "rank", "required", "after", "hold", "base_branch", "head_branch"}`. Only
`number` and `head` must be present. Set `"required": true` or pass `--first 42,57` to reserve
places in round 1. Each `--first` number must be in `candidates.json`.
`--base` is the commit the rounds land on. `--main` defaults to `--base`; give the default
branch's tip explicitly when `--base` is a synthetic chain. The chain must contain `--main`, or
hold a commit with its tree, as a chain does once the default branch has taken the squash commits
of a group the chain tested and the chain has gone on from that tested commit. In the second case
the planner writes a bridge, a commit of `--base`'s tree whose parents are `--base` and `--main`,
lands the rounds on it and names it in the plan's `bridge` (`commit`, `from`, `match`, the commit
of `--base`'s history with `--main`'s tree); round 1's chain stands on it, so a push of the chain
head pushes the bridge too. If the default branch has moved beyond that, build a new chain from
its tip.
On a synthetic base, which includes a bridge, a candidate rides only where its squash onto the
default branch makes the tree the plan tests. That squash merges over the candidate's fork from
`--main`, which can be older than the fork the plan merges over, as it is for a candidate that
merged a chain commit; a stacked layer's squash does the same once the layers below it have
landed and it targets the default branch. Where the two merges differ, the candidate is
`base-conflict` with `merge-base`, naming the files where they differ, and its owner merges the
base once it has landed on the default branch.
Each candidate's head must be in the clone. The plan goes to standard output as JSON,
and a summary to standard error.
If a candidate's head differs between the candidate and open lists, refresh both lists before you retry.

- The planner chooses the largest conflict-free set that includes every member's prerequisites
  and all available required candidates. Lower rank wins ties, then lower pull request number.
  It searches each connected part with a budget of 1,048,576 nodes. If a part exhausts that budget,
  the planner keeps the largest set it found, at least as large as the greedy starting set.
  It marks that part and round as approximate rather than claiming it proved the largest set.
  The path filter skips pairs without a shared file or file/directory overlap. Those pairs can
  still conflict if Git infers a directory rename.
- A candidate with no lower layer that shares several merge bases with a synthetic base, as one
  does that merged both a chain commit and a branch that merged an earlier chain, merges as
  `git merge-tree --write-tree <base> <head>` does, over a virtual base built from all of them.
  Two merge bases that conflict with each other leave conflict markers in that virtual base, so
  Git conflicts in those files whatever either side holds. Only there does the planner take the
  merge over the candidate's fork from `--main` instead: where the candidate holds one merge base's
  version of each such file, that merge keeps the chain's version of them, and it equals Git's
  merge in every other file. Otherwise Git's conflict stands, so a candidate's own change, such as
  a revert, is never dropped. A stacked layer keeps the merge bases its lower layers give it.
- Round 1 is checked as a chain of real merges. Dependencies land first, then migration stamps,
  then required candidates and their prerequisites, then rank and pull request number. The plan
  fails if the required members conflict with one another. A required candidate that cannot
  ride keeps its own status and appears in round 1's `unmet_required` list.
  The planner moves optional conflicts out and retries eligible leftovers in rank order.
  Two members with a pair edge can ride together if they merge cleanly in the chain.
  Only round 1 is verified. For round 2, moved candidates and their remaining prerequisites
  are reserved in rank order wherever they fit.
- `--migrations` sets the file pattern used for migration ordering. When dependencies force an
  older stamp to land after a newer one in the same directory, or the base already has a newer
  stamp, the plan lists the stamp to renumber.
- An owner may need to merge the base once it has landed on the default branch, or update from a
  lower layer's branch. A later-round candidate that conflicts with round 1 is
  `round-1-conflict` with `wait`: its owner merges the default branch once round 1 has landed
  there. For conflicts with round 1, `members` lists confirmed pair conflicts when available.
  Otherwise, it lists members that changed the conflicting files or their directory.
- For `fork-points`, `merge-main` means merge the default branch. With `merge-base-branch`,
  merge the lower branch identified in `members`, which may be below the candidate's base branch.

Refresh the open pull request list and write only the candidates
approved to `round-2-candidates.json`. Use the default branch's tip for
`--main` and the first chain's head for `--base`. Pass the pull requests squashed into that base
with `--landed`. The original head identifies a stacked layer, and the squash commit tells the
planner when that layer entered the chain. Both commits must exist in the clone.

```sh
jq '[.chain.links[] | {number, head, head_branch, commit}]' plan.json > landed.json
gh pr list -R cybermonklabs/legion --json number,headRefOid --limit 3000 > round-2-open.json
go run ./cmd/merge-groups --repo <clone> --main <default-branch-tip> \
  --base "$(jq -r .chain.head plan.json)" --landed landed.json \
  --candidates round-2-candidates.json --open round-2-open.json > round-2-plan.json
```

If the base contains several planned chains, include their links in landing order.
The planner never reapplies a landed lower layer. It checks for its recorded squash in the
candidate's shared fork with the chain or default branch, even if a later commit reverted it.
It leaves the candidate out in these cases:

- The candidate's shared fork does not contain the squash of a landed lower layer,
  or it has a landed lower layer but no single shared fork at or after its fork from `--main`.
  With `base-conflict` and `merge-base`, merge the base into the candidate's branch once it has
  landed on the default branch. `members` names the landed lower layer.
- An active lower layer anywhere in the stack is itself on a landed pull request. With
  `base-conflict` and `merge-main`, `members` names that active layer. Once it has landed on the
  default branch, merge the default branch into the candidate's branch. Merging the lower branch
  does not bring in its squash.
- The candidate forked from an older revision of an active lower layer listed in `members`,
  and the base is a synthetic chain, the lower is itself stacked, or the old revision has no
  single merge base with `--main`. With `base-conflict` and `merge-base-branch`, merge that
  lower layer's current branch into the candidate's branch. Only on a first run
  (`--base` equals `--main`) can the planner use the old revision's own merge base, and only
  if the lower is based on the default branch and the old revision has one merge base with it.

## Operator checks

`merge-bot-check --help` lists its subcommands.
Each subcommand's `--help` gives its inputs, evidence and exit statuses.
The verdict-producing checks take `--from-file` to read recorded JSON and `--record` to retain collected evidence, including an unsuccessful check.

- `required-set` checks that ruleset 12331919 requires the pull-request job `ci` from GitHub
  Actions (App 15368). It also accepts `private-names` from that App,
  `merge-bot` from App 5341240 and `Dispatch verification` from App 5341305. A recorded split workflow instead
  requires `ci-ok`, `pr-title` and `merge-bot`.
  The ruleset must require one approving review with or without
  `Dispatch verification`, or zero approving reviews with `Dispatch verification`.
  With zero approving reviews, both the ruleset and the rules GitHub applies to `main`
  must require the check from App 5341305.
  The `pull_request` rule must require code-owner review in either case.
  `require_code_owner_review: false` fails; a missing setting gives UNKNOWN.
  The check also requires that the ruleset's bypass list hold exactly one entry, the repository
  Admin role in bypass mode `always`. It checks for linear history and squash-only merges, no
  strict up-to-date policy, no `merge_queue` or `workflows` rule, and no required status checks
  from classic branch protection. It verifies `ci.yaml` on `main` by its Git blob hash. The
  workflow must trigger on pull requests and on pushes to `automation/merge-bot/**` alone, and
  `ci` must be its one job, since GitHub lists a skipped job in a run and the bot judges a staging
  run only when it lists
  `ci` alone. The current workflow runs `ci` on every staging push and on pull requests that are
  not drafts. A draft's skipped `ci` job carries no check named `ci`, since GitHub evaluates the
  job's name expression only when the job runs. The check refuses a `ci` job that could pass a
  skipped run as `ci`, or never start at a staging push or a head of a pull request that is not a
  draft: any `if` but `main`'s draft condition under `main`'s name expression, or none; the draft
  condition under the name `ci`; and `pull_request` types that leave out `opened`, `synchronize`
  or `reopened`, or, for the job that skips drafts, `ready_for_review`. `ci` must run for every
  pull request into `main`, so the check refuses any `branches`, `branches-ignore`, `paths` or
  `paths-ignore` filter on the `pull_request` trigger, whatever its value, without reading its
  patterns. A recorded split workflow must have `merge_group`.
- `staging` checks the bound ref and commit, attempt-1 jobs and shared-cache evidence of a
  GitHub Actions staging push.
- `github-stack` changes a separately named scratch repository to test how the bot lands a group of
  one plain pull request and a native stack. An agent profile's token of an App other than App
  5341240 opens the pull requests, App 5341240 approves each one at its tested head through its
  `GITHUB_LEGION_REVIEWER` profile, and App 5341240 puts `merge-bot` on the plain pull request's
  head before its squash merge, then on every layer's head before one squash `merge-async` call on
  the top layer, each post after a read of `main`. It reads the three tokens from `GH_AUTHOR_TOKEN`,
  `GH_REVIEWER_TOKEN` and `GH_TOKEN`, never from a flag. It also runs three negative cases on their
  own stacks: no merge method, a lower layer without `merge-bot`, and a top head moved after its
  test. GitHub must refuse the lower layer and the moved head, the latter through the pinned `sha`.
  For no merge method, GitHub must either refuse the call or merge with single-parent squash
  commits and leave no merge commit on `main`. `main`'s rules must hold exactly one
  approving review with a code owner's review; other rules refuse the run
  before its first write, and so does a CODEOWNERS GitHub applies that gives any of its files a code
  owner, or cannot be read: an App's approval cannot be a code owner's. It also refuses
  before its first write unless `GH_TOKEN` reads `current_user_can_bypass` `never` on each ruleset
  that applies `main`'s linear-history, `pull_request` or required-check rule: a bot token that may
  bypass a ruleset merges past its rules. One of `--no-merge-method`, `--lower-unposted`,
  `--moved-layer` and `--wrong-staging` plants that fault in a live run's group instead, and the
  check must then fail. It refuses the production repository by name or by GitHub's id, any `--repo`
  that GitHub answers under another name, and any write that GitHub redirects. Never use this check
  as a read-only production query.
- `writer` checks that each commit on the fetched first-parent history of `main` that landed on a
  UTC day (by the time of the update of `main` that brought it, as main's activity log records it,
  not by its committer date or its pull request's `merged_at`) is the squash commit of a layer of a
  journal row the bot counts as its merge, merged by `legion-implementer[bot]` at the tested head
  with the bot's `merge-bot` success standing there.
  The row's first layer is on the commit `main` held at the row's write.
  Each higher layer is on the layer below's squash commit.
  For current open pull-request heads and heads in that day's journal, it also checks that no
  `merge-bot` run GitHub lets through stands at the day's end on a head the bot was not merging.
  It checks the bypass list as `required-set` does. It reads `main` with git at `--main-ref`,
  fetched after the day. GitHub's current `main` must contain that ref's tip.
- `goal` checks group timing, cancellations and new failures on exact landed trees.
- `private-names` checks recorded groups for incorrect omissions caused by the private-name scan.
- `verdict-time` checks that Dispatch decides each event that can change a verdict within
  [`verdictTimeLimit`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/merge-bot-check/verdict_time.go)
  at the 95th percentile, reading each event from GitHub or Dispatch, not the journal.
  A live run needs `--source-manifest <file>`, a separate capture of all source events for the repository and UTC day.
  Without that capture, or if the credited pull request list changes between pages, the check reports UNKNOWN.
  A captured event missing from the checker's timing inputs fails the check.

`dispatch merge-bot-shadow` and `dispatch merge-bot-staging` read one repository and UTC day.
Their `--json` option prints the complete wire record. These commands write nothing to GitHub.
