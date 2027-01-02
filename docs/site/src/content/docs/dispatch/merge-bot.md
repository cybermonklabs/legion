---
title: Merge bot
description: How the merge bot chooses ready heads, tests exact groups, lands them, recovers staging work, and reports the evidence it uses.
sidebar:
  order: 8
---

The merge bot records groups of ready pull-request heads, tests their exact combined tree and, in
land mode, merges a passed group into the default branch itself, with no merge queue.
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

- `DISPATCH_MERGE_BOT_MODES` accepts comma-separated `owner/name=off|print|stage|land|drain:<id>`
  entries. Names are trimmed, lowercased, unique and present in `DISPATCH_MERGE_WINDOW_REPOS`.
  An omitted repository is off. A blank setting leaves every repository off. `drain:<id>` is the
  handover out of `land`, and each drain names a drain id of its own, 1 to 64 letters, digits,
  `.`, `_` or `-`; a `drain` with no id is refused. The bot merges nothing new and posts no new
  `merge-bot` success. A landing in flight waits while a merge call it made is pending, counts the merges
  already made at its tested heads, and ends: as landed when every member merged, else discarded,
  with `merge-bot` set back to failure on each head where it posted success and has no confirmed
  merge. A staging that passes in drain ends with its passing verdict and lands nothing, whatever
  mode it started under, recorded as ended in `drain`. Drain records no group and starts no
  staging. A repository is drained when the two in-flight reads below show nothing unfinished.
  A repository in `stage`, `drain` or `land` mode refuses startup where the GitHub App's private
  key is missing, naming the repository and its mode: the merge window, which runs the bot, needs
  the key. In `off` or `print` mode the process starts without it, the merge window off.
- `DISPATCH_MERGE_BOT_GROUP_SIZES` accepts `owner/name=N` for each enabled repository.
  N is a whole number from 1 through 2147483647, both included; stage, drain and land require N
  at most 43, so a stack's unit, which takes a group to N plus half of N, fits the staging
  worker's 64 members. An oversized stage, drain or land setting refuses
  startup without echoing its value. A blank setting is valid only when every repository is off.
  The bot takes ready units in delivery-rank order. A unit is one pull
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
- `DISPATCH_MERGE_BOT_PROFILES` accepts comma-separated `owner/name=<prefix>` entries. Names are
  trimmed, lowercased, unique and present in `DISPATCH_MERGE_WINDOW_REPOS`; a prefix is capital
  letters and digits in words joined by single underscores, from a letter, as the secrets
  broker's names are. Any other entry refuses startup, naming the setting and the entry. The bot
  of a named repository takes the broker's profiles `<prefix>_STAGE`, `<prefix>_STAGE_WORKFLOWS`,
  `<prefix>_LAND` and `<prefix>_LAND_WORKFLOWS` wherever the text below names
  `GITHUB_MERGE_BOT_STAGE`, its `_WORKFLOWS` profile, `GITHUB_MERGE_BOT_LAND` or its `_WORKFLOWS`
  profile, at startup and for each write. So a test repository can hold grants that Legion's
  profiles do not, and Legion's profiles can stay on Legion alone. Every repository posts
  `merge-bot` with `GITHUB_DISPATCH_CHECKS`. A blank setting names none.
- `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` name the secrets
  broker the bot writes to GitHub through, its airlock proxy and the proxy's authority, all three
  or none. `DISPATCH_BROKER_SERVICE_ACCOUNT` names the Google service account the broker serves as
  `dispatch-writer`: Dispatch trades that account's identity token for a session, and Legion names
  no default account. While the three are set, a merge window that writes with the App's key
  refuses to start without it, in any mode, naming the setting; the read-only merge window,
  `dispatch config check` and `dispatch migrate` open no writer session at the broker and accept it unset. Dispatch takes each write's token from a profile of App 5341240: a staging push takes `GITHUB_MERGE_BOT_STAGE`, the `merge-bot` check
  `GITHUB_DISPATCH_CHECKS`, and a squash merge or a stack merge `GITHUB_MERGE_BOT_LAND`. A staging
  push or a merge whose unit has a member that changes a file under `.github/workflows/` takes the
  `_WORKFLOWS` profile of the same write, read from the members' changed files. So does one whose
  member's list GitHub cut short or answered for another head: no read decides those. A read of a
  change list that fails holds the write until a later step reads it. A ref delete takes
  `GITHUB_MERGE_BOT_STAGE`: GitHub needs no workflows permission to delete a ref. Each of these calls and pushes carries the grant's placeholder through the proxy, which swaps in the token, and the conflict worker's pushes and fetches for the bot's staging go through the proxy too; the bot reads the
  push runs and `merge-bot` runs of App 5341240 as its own, since GitHub names that App as the
  actor of what a profile wrote. While a repository is in
  stage, drain or land mode, startup asks for each of the broker's profiles and reads each such
  repository through each, one repository at a time, logs `merge bot profile served` or `merge
  bot profile refused` for each repository and profile, and refuses to start when a profile a
  repository's mode needs is refused for that repository, or when no broker is configured. While
  the broker, its proxy, Google's identity service or GitHub does not answer for such a profile,
  startup waits: it logs `the secrets broker does not answer` with the profile and the error, asks
  again after a second and then at growing waits of up to a minute. Meanwhile `/readyz` answers 503
  with `DISPATCH_MIGRATE_STEP=on`, and without it the server does not listen yet. The broker
  answers 502 `MINT_FAILED` for each failed mint, also when its GitHub App is not installed for the
  repository's owner, so read the logged error of a wait that does not end. Stage
  needs the two `GITHUB_MERGE_BOT_STAGE` profiles, drain and land those, the two
  `GITHUB_MERGE_BOT_LAND` profiles and `GITHUB_DISPATCH_CHECKS`. Off and print need no broker.
- `DISPATCH_MERGE_WINDOW_CI_GATE` names repositories of `DISPATCH_MERGE_WINDOW_REPOS`, comma
  separated, trimmed, lowercased and each named once, whose pull requests the merge window labels
  `merge-window:held` while their verdict is held. After each decision there the window adds the
  label to a held pull request and removes it from a free or unread one, also where another
  writer changed it, through the secrets broker's `GITHUB_MERGE_WINDOW_LABEL` profile, on the
  session the bot's writes use; a write GitHub refused is sent again by the next pass. The window
  leaves a pull request's label alone until its peer-read deadline has passed: 15 minutes from the
  first pass that waits for the peer's read, or from the time a read the peer owes became owed,
  whichever is sooner, so the label changes in the same pass as the check. A pass
  spends at most 20 seconds on label writes, because it holds the merge-window lease meanwhile; a write left over then is sent by the next pass. A gated
  start with no broker, or whose broker refuses that profile or serves it with a token that does
  not read each gated repository, refuses startup; one whose broker does not answer waits, as the
  bot's does. When a repository that the window still serves leaves the setting, the window removes the
  label of each open pull request whose last counted write (one GitHub took, or an add of unknown
  outcome) was its own add, and no other. Keep the broker settings until then: without a label
  writer the labels stay.

A repository leaves `land` through `drain`. Choose an ID that has never appeared in the repository's
journal and set its mode to `drain:<id>`. Wait until that drain is done before switching to `off`
or `print`. Drain starts no staging and sends no new merge call. It waits for pending calls to
settle, posts `merge-bot` failure on each unmerged head where the bot's success stands, and keeps
the success of each head that merged. Then it writes one `drained` row for the ID.
For rollback, read the journal with `drain_ids=true`. The newest row (greatest `id`) must be
`drained`, give this drain's `drain_id`, and have an `intended_at` at or after the start of this drain.
If the row for that ID predates this drain or a later row has superseded it, set `drain:<id>`
with a fresh ID and record when the new drain starts.
The two reads that show what is in flight take
`?repo=<owner/name>&day=<YYYY-MM-DD>` and answer for that one UTC day:
`GET /api/v2/merge-bot/staging` and `GET /api/v2/merge-bot/journal`. Read them for each repository
the bot serves, for every UTC day it ran there in `stage`, `drain` or `land` mode. Nothing is in
flight when no staging has a null `ended_at` and the journal's newest row is the drain's own
`drained` row.

The generated rows specify complete accepted syntax, omissions and startup refusals. They come
from the [registered setting declarations](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings_merge_window.go),
[ParseModes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/modes.go),
and [ParseGroupSizes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/size.go).

GitHub's queue capacity and recorded outcomes do not change N. A label, numeric level or fix of
`main` does not jump the shared delivery-rank order. GitHub's readiness observation does not say
when the pull request became ready, so equally ranked heads are ordered by pull request number.
Infra component inputs are documented in
the [Envoy infrastructure guide](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md).

## Readiness and issue acceptance

A candidate needs GitHub's review decision, effective required checks, and conflict result at
its current head and target base. After a push to the default branch the last read counts until a
newer one replaces it. A queue entry alone does not satisfy this test. For a stacked
layer, Dispatch reads the trunk's rules and checks the layer against its immediate base.
In Legion, `ci` tests the pull-request head merged into its base branch: the small tests that the comparison base's selector
picks for the changed packages, and the checks that Legion's `CONTRIBUTING.md` says it adds to
every pull request.
GitHub reports it on the head; it does not test the combined group.

The bot takes only a pull request whose head branch is in the repository. A pull request from a
fork stays out of every group, in every mode and under either tester, as `from_fork`: the bot
stages no code from a fork. In land mode it stays `from_fork` for a layer of a stack, in place of
`stack_not_proven`. The fact is GitHub's `isCrossRepository`, from the window's reconcile read or
a `pull_request` event's head repository. A staging in flight that holds such a pull request ends
as `not_ready` before it builds or pushes again. In stage and land mode the bot records one
`from_fork` departure for each head of such a pull request, naming the group that left it out,
and tells its issue, where it has one.

GitHub's `APPROVED` decision passes the review condition. `REVIEW_REQUIRED` and `CHANGES_REQUESTED`
do not. An explicit null passes only when the effective rule requires no general approvals.
It does not prove code-owner approval. Dispatch does not count votes or resolve code owners.

Each required context must pass with the producer GitHub's rules identify. A check run passes
with each conclusion GitHub accepts for a required check, `success`, `neutral` or `skipped`, and a
commit status in state `success`; a cancelled run does not pass. An App-pinned check needs a run from that App, not a commit status
of the same name. When GitHub reports a required context on the current test merge, Dispatch uses
that result rather than the result on the head. When the rules require the CI-OK job (`ci-ok` in
Legion), the bot also requires a passing run from the pinned App on the pull request head; a
passing run on the test merge cannot replace it.
A required `Dispatch verification` passes only with a passing run from Dispatch's own App, the one
`DISPATCH_APP_ID` names or else the one its key authenticates as, beside any App the rules pin; a
run from another App or a commit status of that name does not pass. Where Dispatch has no GitHub
App, a required `Dispatch verification` never passes.
The bot omits `merge-bot` from its own App and `merge-window` from Dispatch's own App, which the
window posts it with, and only for admission; the window's readiness omits them the same way, so a
held pull request's own failed `merge-window` run does not make it unready. Both required checks
still apply to the merge. A stale or incomplete observation does not admit a candidate.

In every mode but off, the window publishes a verdict for each open pull request, draft or not.
A draft holds nobody, and the window never admits it.
If GitHub definitively refuses readiness, the window still posts a verdict but does not add
the pull request to the group's admission list.
A pull request holds others by rank only if the bot would take it at its current head, or GitHub's
merge queue holds it. A member of a group in flight on the default branch holds a conflicting pull
request outside its stack at any rank, unless it is a draft. A member last read as a draft whose
state is not read now (its last state read failed, or a read it owes is past
`mergewindow.GitHubReadBound`) may be no draft, so a pull request that it conflicts with is Not
judged, at any rank, and the bot reads that member's state as a fact not read, not as a draft: at
a staging's conclusion the member leaves `not_ready` with the fact `fact_not_read: state`, not
`draft`, and a landing with it waits for the state as for any fact not read. A place in
GitHub's merge queue holds nobody by itself. The check's summary names other conflicts with pull
requests of higher rank as
information only, after the pull request's line, as far as the conflict worker has answered and
the summary has room, and they hold nothing. The line that the bot keeps as a group's evidence
holds no information. An unread issue result or design gate leaves the verdicts it could change
not judged.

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
history is a two-parent merge with a parent in that history, whatever tree the merge records (an older worker's answer proves clean merges alone): a clean merge, a conflict's resolution or a merge that adds an edit. A merge whose base parent its
other parent already holds brings in no base commit, and counts only where it records that other
parent's tree, so it hides no edit. The proof uses the pull
request's own base branch, including a lower layer's branch in a stack. An own change does not
inherit acceptance. GitHub decides whether a review still counts at the current head.

A pull request with no Dispatch issue has no issue acceptance requirement.

A missing required pass produces `issue_acceptance_not_passed`, separately from
`issue_results_not_passed` for `before_merge`. A failed plan, step, carry or check read leaves the
facts unread and the head out. These fixed reasons contain no private step, test or issue detail.
In every mode but `off`, the bot and the window use the issue whose external link is the pull request's own URL, else the one that a standalone `Dispatch: KEY` line in its body names.
An issue mentioned elsewhere does not count.
If that line names no issue of the pull request's repository, because no issue has that key or the issue belongs to another repository, the bot leaves out that pull request and the stack layers above it.
The verdict is `dispatch_claim_unknown_issue` for both keys.
Fix the issue key in the pull request body, or, for an issue of another repository, add the pull request's URL as an external link on the Dispatch issue (`dispatch issue-update --issue KEY --external-link URL`).
A failed attribution read instead leaves the rank unread, because the bot cannot decide whether issue checks apply.

One exception holds while no check of the issue names branches (`branches`): a `before_merge`
check that names no branch keeps no pull request out where its answer at the head is no result,
and either CI proves no part of it or each absent answer at the head comes from a `ci-ok` run
that proves no check. An absent answer because no counting run exists still keeps the pull
request out, including when the check names `ci-ok`. So do a fail at the head, a pass and a fail
at one commit, a read that failed, an unfinished CI run, a head whose CI record the gate cannot
decide (`record_undecided`), a head at which Dispatch read no run of the check, a head that is not
the pull request's stored open head, and a check whose `ci_repo` Dispatch cannot read as
`owner/repo`. So does a check whose newest counted, unretracted result is a fail, where the gate
takes that one newest result from those at the head and at every head that a push replaced on
the pull request: a newer pass at another of those heads leaves the exception in force. A result
at a commit that is not one of the pull request's heads decides nothing here. The interim ends for
an issue once any of its checks names branches. The results routes still answer such a check.

In stage, drain and land mode the bot reads the design gate only for a Legion pull request.
The bot reads the gate even when the ruleset requires `Legion verification` or `Dispatch verification`.
The bot reads the published verdict when it builds a group, when a staging run ends, before the
first merge of a landing step, and for each later unit before its merge.
A head whose required gate does not read open stays out of the group as
`design_gate_not_open`. An absent or unknown publication holds the head too. If the
bot cannot read the gate, it leaves the issue's facts unread and holds the head.
Dispatch takes a publication only from the Legion daemon of the issue's project, on the daemon's own
broker token (it names the project, holds `legion-status` and proves the daemon's session). It refuses
any other publication with `403` (`STEP_WRITER` where no other rule refuses it first), a shared token
that names the daemon's session included, and the stored gate list and `open` stay as they are.

The same [Ready](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/ready.go)
facts reach [Build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/group.go)
in stage-mode proposals. [SelectStagingCandidates](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_selection.go)
admits current ready members or re-read beyond-size heads, not a head excluded by acceptance.

### Where the bot's CI evidence comes from

The bot reads a pull request's issue results only after Ready passed at the head its checks were read at.
For each `before_merge` check that names a CI job in `ci_check`, that read uses the same selection as the results routes and the stored check states, and makes no GitHub check-run listing.
In legacy serving, the default, it answers from the listener's CI record of each of the issue's pull requests at that head.
After [`ci-lane serve`](/legion/dispatch/server/ci-lane/) switches readers, it reads Dispatch's CI record of that head instead.
Only the [CI intake](/legion/dispatch/server/ci-intake/) writes that record, from CI deliveries, repairs and backfill.
By that selection:

- only a run of the App that the repository's `.dispatch/ci-checks.yaml` gives the name counts
  (else its `app_id`, else GitHub Actions), so a passing run of the same name by another App,
  which the window's own lists show as successful, proves nothing;
- in event serving, a run Dispatch writes itself proves nothing: the window's own runs
  (`merge-window`, `Legion merge order` and `merge-bot`) and `legion-verdict` by the verdict App;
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
`listings` and `gets`, counted at each listing of a head's keys and each get of a key that the
record's reader sends: one listing of the keys of each of the issue's pull requests at the head and
one get of each key the listings find. What the reader asks again where such a get finds no message
is not counted.

For a check that the build-service staging run must prove, set
`ci_check="bazel://package:target"`. Add `#TestCase` for a specific case, as in
`ci_check="bazel://package:target#TestCase"`. Use the case name from the target report,
including its class prefix when present. The check still needs a `negative_control`.
Its `branches` and `ci_repo` scopes apply as they do for a check that names a job.
The build-service bot takes eligible heads without a direct result for this staging check.
Before the first merge, it requires a result from the accepted staging run for each applicable staging check.
A failure, a missing result or a target absent from that run makes the member leave the landing
alone as `check_not_proven`, with the check's ID as its test, and its issue is told. The stack
layers above it leave too, as `layer_below_left`. The other members merge from the same staging
commit with no new test, and the full run on `main` tests the tree they land. Later groups leave
the member's head out until the head changes. Where no member stays, the landing fails.
The bot records the checks it proved and compares them with the checks of each unit when it rereads readiness for that unit.

The bot requires at a pull request only the checks that apply to it. It takes the pull request's
branch from the issue's stored pull request heads, with no read of GitHub: a check that names
branches applies to the pull requests on them, and one that names none to the pull requests on branches no check names, each only in its `ci_repo` where it sets one. A pull request Dispatch holds no head of is left out as its results not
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
An unread claim does not remove a possible open pull request from those heads, whether its earlier claim or the broader attribution proposed it. The ordinary results routes do not use the bot's issue assignment.
A fork's claim decides the fork's own issue, rank and readiness, and an unlinked fork is no pull request of another pull request's checks.
For branch applicability, the results route, the check-state settler and the gate use the claim's record first, then the merge window's record if there is no claim record.
If neither supplies a fact, the stored branch stays eligible.
All three treat a pull request they know comes from a fork as having no branch.
In legacy serving the results routes, `?at=` included, read check runs from GitHub, and a check reads `read_failed` there where its selection needs the facts of a GitHub Actions suite that the listener's record lacks.
In event serving the results routes, `?at=` included, read the same record as the gate and answer a name it cannot decide `read_failed`.

## Mergeability freshness

The bot rejects a head GitHub reports as conflicting. `UNKNOWN`, null, or a
missing conflict result does not admit a head. The observation must name the
current head and the target branch. To choose a group, the last observation
before a push to the default branch counts until a newer one replaces it. To
land a member, and for a stacked layer, the observation must also name the
target branch's current commit.

The bot waits for a complete readiness read of a repository before it accepts
that repository's snapshot.
There is no per-process startup cutoff. After an `UNKNOWN` the readiness repair
asks GitHub again 5 seconds later: a sweep's read that stores the `UNKNOWN` wakes
the repair in the same transaction, so a read that its sweep cuts short does not
lose that wake, and the repair's own read sets the time of its next run. An
observation on another head or target branch cannot authorize work. A complete
read can be of any age. Events keep each pull request’s facts current.
The readiness sweep reads each repository of the merge window on its own, at
the same time as the others: at a process's start, and then once five minutes
have passed since the repository's last read began. While the first read of
another repository of the same sweep has not ended, a repository whose read
has ended reads again on the same rule. The sweep ends when its last first read
ends: it cancels each second read that still runs then, its completion write
and a wait to ask GitHub again included, and waits for those reads to stop. A
second read that ends with an error once the sweep has begun to end counts as
cut short: its repository stays due as from the read before it, and its error
is not an error of the sweep, though the read's census log line records it. So
a slow first read delays neither the read nor the next read of another
repository, and a slow second read does not hold the sweep. At start, while a
repository fails its read and
holds no completed read, the read at start tries again after waits that double
up to five minutes, and it tries again sooner when a repository whose last read
was complete is due again.
One Dispatch process at a time holds the sweep's lease, and a process that the
lease refuses tries again at the start of the next five-minute period. Each
process keeps its own due times, so a process's sweep reads at once each
repository that the process has not read itself. Repositories of one owner
share one GitHub App installation, which has one bulk GraphQL request in flight
at a time for the sweeps of all Dispatch processes, so their reads take turns
request by request. After each answer, a read waits so that its GitHub time
comes to about 18 seconds in each minute; two repositories of one owner that
read at the same time aim at about 36 seconds of each minute of that
installation's bulk GraphQL time, and a long request can take more in one minute.
A read of one repository may run for 6m30s and 0.5 s more for each open pull
request Dispatch holds of it. The count of those pull requests has its own
limit of 10 seconds; where Dispatch cannot count them in that time, the read
takes 6m30s and logs `dispatch: merge window readiness read could not count its open
pull requests and takes the fixed bound`. Where pull requests open or close while the sweep
lists them again to confirm its full read, it lists them again, up to three
times, and keeps the full read; a list that fails is tried again in the same
way, and the sweep returns the error of each list that failed. It then reads on its own each pull request that any list names at another
head or target branch, and each one only the full read names where the count
still moves. Where a confirming list names a pull request that the full read did
not answer at that head, and Dispatch holds no open record of it, the sweep
records it. Each sweep that ends its full read renews the repository's
completion: also where GitHub leaves a pull request out of its answer, where
the count still moves, or where the sweep reaches its bound after its full
read. The write of the completion has its own limit of 30 seconds, so a bound
that runs out while the write waits for a lock does not stop it. Each open pull request whose
facts are older than the sweep and that the sweep did not answer then has its
facts made unread and its draft flag unknown, and the sweep wakes the readiness
repair, which reads both again. Where a confirming list sees the count hold,
only the pull requests GitHub left out are made unread. The log line
`dispatch: merge window readiness census` names whether the sweep renewed the
completion (`renewed`), how many pull requests it made unread
(`made_unread`), and the error of each confirming list that failed (`error`).

## Exact groups and staging refs

The store admits one in-flight staging per repository. Its inputs are an explicit base and an
ordered sequence of pull-request numbers and immutable heads. The worker creates one squash
commit per member in that order, each with one parent, the commit before it, and returns each
commit, the final commit and its tree. Each commit's subject is
`merge bot staging: <head> (#<number>)`, with the member's whole head: the chain has one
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
under the same prefix, and the store refuses an intent whose ref has another number or another
tester's prefix. No ref is the bare `<prefix><UUIDv7>`, which Git cannot hold beside the
numbered refs. Only the GitHub tester's prefix is under the push trigger of `ci.yaml`, so only its
push starts a run of GitHub Actions. On a send, the
worker rebuilds the chain and refuses to push if it no longer matches the persisted staging SHA.
Its create-only push accepts a retry only when the remote ref already points at that exact SHA.
The worker does not consult the CI workflow-dispatch journal to recover a staging push.

Ended staging refs become eligible for deletion after **6 hours**, measured from `ended_at` with
database time. Every intended ref of those recorded stagings is checked for deletion, including
a push whose send acknowledgement was lost. A ref already absent counts as deleted; a failed
deletion remains pending for another pass.

These rules are implemented by [startStaging, stagingRequest, tryStagingTransition and finishStagings](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
the worker's [repository.stage and parseStagingRef](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go),
and [StagingRefsToDelete](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging.go).
The `/v1/staging` and `/v1/staging-refs/delete` endpoints are in-cluster worker operations, not
public API routes.

Legion's `.github/workflows/ci.yaml` reports one required `ci` result on ready pull requests
and on the bot's pushes to `automation/merge-bot/**`. On a pull request from a fork or from
Dependabot, and on any pull request while the repository variable `LEGION_PLAN_PULL_REQUESTS`
is `true`, `prepare-packages` can divide the tests among `package-part` jobs; on any other pull
request, both helpers skip. On a staging push, both helpers must be skipped.
Only `ci` builds the targets the group affects
against the `main` commit the group is built on and runs their small tests.
`.github/workflows/main-cache.yaml` runs the same steps on pushes to `main`: its `select` job
selects the affected targets, and one `main-cache` job builds and tests each part of them.
`.github/workflows/repository-cache.yaml` saves the Bazel repository cache.

For a repository that publishes GitHub Actions CI on staging pushes, the staging reader binds to a
`push` run of `ci.yaml` on the intended branch and staged commit, chooses the lowest matching run
ID and reads attempt 1. It reads `ci-ok` for the older split workflow and `ci` for Legion's workflow.
A completed failed run is red even when it published no verdict job. With no matching run after
**10 database-time minutes** from the send, the reader takes the `start` restart below. Before
accepting a verdict, it records the run's completion using database time and rereads readiness
for the exact built heads.

A split preserves stacked chains as units and chooses two ordered halves nearest the midpoint
by member count. The bot considers earlier unconsumed halves first. It uses current recorded
admission, exact heads, exclusions, unit holds and cooldowns before starting a half. A matching
half emptied by eligibility can be consumed without an empty staging or throwaway CI run. A half
whose remaining members all wait out their cooldowns stays pending, and another eligible half can
proceed; in a half that holds others, a waiting member leaves the half, as a member that is not
ready does. A half that matches nothing in the latest group, such as one whose members the group
leaves out as `waits_for_layer`, stays pending, and the bot goes on to the next half or the group.
Fresh head-read failures also leave the half pending while the latest group's ready members can
be considered. When a unit of the half must run alone on `main` (see
[Holds and cooldowns](#holds-and-cooldowns)), that unit runs outside the half, and the half stays
pending in its place, so its other members run as the next half. A half whose heads are proven
changed or closed is retired under version-fenced publication locks.

The latest staging that ended on a result stands for its members at its base, so the bot does
not stage the same members at that base again. A pending half with the same members and heads as
that result at its base is consumed without a staging, and the bot goes on to the next half or
the group. A split stops being a result for its members once a later staging of one of them, at
the same head, ends without a result, as a half does after three cancels: that member was never
tested apart, so once its wait ends the group can be staged again at the same base.

When the bot consumes a half, each member that the half's selection or a fresh read of its head
left out leaves the split with a `not_ready` departure. The bot tells the member's issue. The
departure is no exclusion. The bot writes it in the same transaction as the consume: the start of
the half's staging, the consume of a half emptied by eligibility, or the retirement of an obsolete
half. A half that stays pending records nothing. One case is the fallback to the latest group's
members after unreadable heads. Its members are judged again when the half is consumed.

The departure's test names the cause. It is one of these:

- the group's left-out reason and fact at that head;
- the group's evidence at that head (`verdicts`): the window's rendered verdict, whatever it is,
  or, for a pull request whose trunk is not the default branch, that snapshot fact (the window
  does not judge it);
- a new head, with the old and new heads;
- a unit hold or cooldown;
- a fresh read that failed (the error goes to the log, not to the issue);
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
A target marked as depending on `//:tree` that failed (status `FAILED`) and records named paths
reaches a member only through a named path, a file in its Bazel package, a `BUILD` or
`BUILD.bazel` file in an ancestor directory, or a global file. A staging applies that one rule to
such a target wherever the reader asks whether a member reaches it, also beside a Bazel exit for a
fault of the build service (below). A target without named paths, a target with another status
(such as `TIMEOUT`), and any target outside a staging, uses the ordinary reach rule.

The verdict takes the first of these that applies, in this order:

- `leaves` for the members that alone reach a failed target. A failed job that shows no member as
  the only cause of a failure does not stop them leaving: one with no failed-target file, a file
  the reader cannot read, of a version it does not know, with no packages, global files or failed
  target, or with a mark it does not explain, or a job that exceeded its time limit. A fault in the
  file that names the member, such as an infrastructure mark or a target that failed to build for
  an unknown cause, stops them, and so does a member change the reader could not read.
- `splits` where the cause is unknown: a failed job with no readable failed-target file, a file
  with no build graph or with a mark it does not explain, or a failure the reader cannot attribute
  to a member's change or clear of it.
- `splits` where a failed target reaches several members and none alone, or where a file is not
  complete.
- `runs_again` for cancellation, or for a failed job that has no result. Each run with no result
  counts toward the limit of three runs, whichever jobs gave no result, after which the staging
  ends as `cancelled_three_times`.
- `lands` otherwise: complete evidence that no member reaches any failure left in the verdict
  after comparison with the base.

Stacked chains remain whole where a verdict splits.

The build-service tester reads `failed-targets.json` from the accepted manifest of each failed part.
The deployment pins a released writer for each architecture, and the part checks the archive's digest before using it to collect evidence from the staging checkout.
Missing or unusable evidence leaves the cause unknown.
The plan must account for every test before the bot prepares the part Jobs. If a test has no compatible runner or a part's Job template is missing or unusable, the bot records no result before creating any part Job. The record names the affected tests and retains the accepted plan and target inventory.
The bot also records no result when every failed part shows a recognized worker setup failure or a lost action result, with no evidence that a test ran in that part. The reason distinguishes a failure before the action was sent to the worker from loss of its result. The bot retries the whole staging within its existing limit; a real compile or test failure still goes through failure attribution.

For a recorded split run, the reader uses `failed-targets.json` in each failed test leg's
`bazel-failed-<check run id>` artifact. The file must explain the job's failed `Judge this leg`
step. The aggregate `ci-ok` does not itself supply target evidence. An action's own failure,
`spawn.NON_ZERO_EXIT`, can identify a member when its inputs and diagnostic are known.
Incomplete or inconsistent evidence does not identify a member.
A build failure of a class that Bazel gives where the remote cache lost a blob or an input,
`spawn.REMOTE_CACHE_EVICTED`, `execution.ACTION_INPUT_LOST` or
`actionRewinding.LOST_INPUT_TOO_MANY_TIMES`, names no member and is not an unknown cause where no
member's change reaches the target. Then a group with no other failure lands, and a member that
another failed target names alone leaves. Such a target's rule may read a state that no input
shows, such as the network; as its failure is no result of that rule, the file stays complete for
its other targets. Bazel 8.9.0 also gives `spawn.REMOTE_CACHE_EVICTED` where it cannot write a
parameter file whose name the rule decides, so a member's change can cause that class. Where a
member's change reaches the target, through an input, the target's `BUILD` file or a global file,
or where the writer could not read the target's inputs, the cause is unknown, as for any other
failure that names no member. Every other infrastructure class, such as `spawn.TIMEOUT`,
`spawn.OUT_OF_MEMORY`, `spawn.EXEC_IO_EXCEPTION`, `worker.NO_RESPONSE` or `worker.BORROW_FAILURE`
(an undeclared flagfile), and a signal failure of a build leave the cause unknown, also where no
member reaches the target, since an action's own work can cause them. Where a build failure
coincided with a rise in the recorded machine or job-cgroup out-of-memory kill count, the reader
treats the file as infrastructure evidence, and the cause is unknown.

Where the writer marks the file for a Bazel exit none of 0, 1 and 3, it records the exit as
`infrastructure_exit`. Exit 8, an interrupted run, means the job has no result, whatever its failed
targets. Exits 32 (an error of a remote environment, such as a module registry), 34 (a remote
execution or cache error), 36 (the local environment), 38 (publishing the build's events) and 39
(the remote cache evicted a blob) mean the job has no result only where the file names the build
graph, keeps every failed target, names the files the job runs outside Bazel, no member's change
reaches one of its failed targets, and no member's change reaches a global file or a file the job
runs. A member reaches a file the job runs as it reaches a target's input: it changes, adds or
deletes the file, or deletes a file of a package whose `BUILD` file the job runs, such as a source
file of a tool. The file does not keep every failed target where the writer left one out because the
files it reads did not read whole, or dropped the leg defects to cut targets to the reader's size.
The writer names the files the job runs as `executed_files`: the files `ci-executed.json` lists and
the inputs of the tools it lists, as the checkout holds them, and the names in its `Missing` list.
`executed-inputs` writes there each script or `.github` file that a file it reads names and the
checkout does not hold, such as one a member deleted while another script still names it; such a
name is in no target's inputs. Where the checkout does not hold a file that `ci-executed.json` lists
as found, the writer names no files the job runs. A file from a writer that does not name them
cannot show that no member changed one, so its exit is an unknown cause. To fit the reader's size,
the writer drops `executed_files` first, before any other evidence, so such a cut file gives an
unknown cause too. A member's change can cause each of these exits, also before any target fails: a
registry override in `MODULE.bazel` gives 32, a block in the file that `--downloader_config` in
`.bazelrc` names gives 32 during module resolution, a strategy in `.bazelrc` gives 36, a Build Event
Protocol file flag gives 38, and a script the job runs can give any of them. So a global file
includes each checkout file that `.bazelrc`, or a file it imports, names as an option value, and
each file in the package of a checkout target that such a value labels (`//pkg:name`, `@//pkg:name`
or `@@//pkg:name`), as `--run_under=//bazel/sh:test_path` does: Bazel runs that target with every
test, and no test's inputs name its files. The writer records such a package in `global_dirs`; it
leaves out the root package and labels of other repositories. Otherwise the exit is an unknown
cause. The failed targets of a job that has no result name no member. A target beside exit 32, 34,
36, 38 or 39 that failed for a class an action's own work can cause makes the cause unknown. So does
every other exit, since a member's change can cause it: 2 (a bad option), 4 (no test target), 7
(analysis), 33 (Bazel out of memory), 37 (Bazel's crash), 48 (a broken `MODULE.bazel`) and the rest.
The bot reads the members' changes for each file with a build graph and such a class or exit, so
that it can apply these rules.

For a recorded one-job staging run, the reader takes `bep.json` from the root of `bazel-bep`.
The Bazel Build Event Protocol can name failed tests and actions, but not the input files needed
to attribute them. A test signal leaves the cause unknown unless Bazel reports a pass for that
test in the same configuration. Build failures caused by infrastructure or a signal, or without
a failure class and diagnostic, also stay unknown. Missing or unusable evidence leaves the
cause unknown.

A known failed test or target action is evidence that names no member, rather than an unknown
cause, only if `oom-kills.json` in the same archive reports at least one readable count and no
increase. The file records `vmstat.before` and `vmstat.after` for the runner and `cgroup.before`
and `cgroup.after` for the job. A count the runner cannot read is null, not zero.
Either way the file names no member, so a one-unit staging runs once more alone on `main`.
The job listing supplies separate setup and cancellation evidence.

The build-service Bazel command runs `bazel/stage-change-base.py` when the checkout contains it.
That path passes Legion's base snapshot options to Bazel and records the staged file digests.
For a checkout without the hook, the command uses the configured Bazel options and records the base in the build event metadata.

For a build-service staging, the bot can compare its failure with evidence it already accepted from a full build-service run at the exact base commit.
An accepted run is the recorded full run on that commit of `main`. Where more than one is accepted there, the bot uses none.
Each failed part's file must be readable without an unknown cause.
The bot matches the target and Bazel options across both runs.
The target can be in a different part of the base run.
The bot decides with the evidence available when the staging ends.

When Dispatch confirms the final squash of a build-service group in land mode, it records a full run for that commit, its tree and its first parent.
The same tester runs that exact commit without pushing a new staging ref, even if `main` advances or the final tree check fails the staging.
The staging response lists the run under `main_runs`, separately from the group's tested push.
An unfinished or lost run supplies no base evidence and does not hold the next group.
Dispatch records a lost run as `none` with its diagnostic. It does not submit a replacement automatically.
Drain build-service land stagings before upgrading from a version that did not record the confirmed squash's parent and tree.
A red run records its failed tests with their fix owners.
Set `DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT` before configuring a Build Service tester in land mode.
Use the UUID of a private project document or a document on an open issue.
If the bot cannot attribute a failure to a package owner, it uses the project's default assignee for a project document, or the issue's holder or assignee for an issue document.
The document records failures of `main` only after a confirmed landing has finished or its full run on `main` reports a failure; it records flaky tests as below, in stage, drain and land mode.
Each row shows a test's name to every reader of the document, also for a group that holds a private pull request or never merges, so pick a document whose readers may see every pull request of those repositories.

With `DISPATCH_MERGE_BOT_SECOND_RUN=on`, when a build-service run fails, the bot first runs the failed and blocked targets once more at the same staging commit, before it judges a cause.
The setting is off by default, and Dispatch reads it at startup.
When it is off, the bot judges each failed run without a second run, as a version before this setting does; it can still wait up to 30 minutes for a readable list of `main`'s full runs at the base, as below.
A version before this setting does not read a push's named targets: on a second run's push it plans the full target list, and it can judge that run as a full run, or keep the second run from a result until the group ends as `cancelled_thrice`.
It also cannot land a staging that a named second run tested when a member's required checks need target reports, because the reports of that run cover only its targets; a second run of the full list reports every target, and that version can use them.
So turn the setting on only after every Dispatch pod runs a version that reads it.
Second runs are on once every pod that moves stagings forward has restarted with `on`; until then, a pod with the setting off judges a first failure without a second run.
To roll back to an earlier version:

1. Set the setting off (`off`, empty or unset) on every pod, and read that each pod restarted with it off.
2. Wait until every staging that was open when the last pod restarted has ended, its landing included. Such a staging can hold a second run, which the earlier version judges as a first run; a staging that opens later holds none. The first run's comparison with the base, which the bot journals before the second run starts, is not such a risk: the earlier version reads no such entry and judges that run without a second run. Also wait until the record worker has written each flaky test of those stagings on the document, with no warning left that names one of their runs: the earlier version never writes them.
3. Only then start the earlier version.

A failure that the base already has, where the bot leaves it out of the verdict as below, does not run again.
When a second run follows, the bot journals only the comparison with the base until that run, as a journal entry with `base_comparison` and no cause, and reads no earlier unknown ends; it reads the members' changes only when a failed-target file marks an infrastructure failure of the build service (exit 32, 34, 36, 38 or 39) and lists the files its build ran, which can leave the run with no result.
If the bot finds that journal entry again when no second run is due, for example on a pod with the setting off, it judges the first run against the same base runs, so a failure that the base already has stays out, and journals that cause after the entry, so the record worker and each later read use it.
It reads those base runs again from the journal, not from `main`'s list of full runs.
If they stay unreadable, are gone, or no longer give the failures that the entry left out, for 30 minutes after the result, the staging ends as stalled, and no member is judged.
The bot checks those base runs, and the failures that they give, before it reads the members' changes, so such a staging stalls also while the members' changes cannot be read.
When the entry names no base build, because `main` listed none at the base or none with a result yet, the bot reads `main`'s list of full runs at the base, as a first run does, so a base failure whose result came after the first run ended stays out; if that list stays unreadable for 30 minutes after the result, the bot judges the failures without the base, as a first run does.
A cause that the journal already holds for the run, from any pod, stays the verdict, and the store starts no second run after it.
Once a second run of the push is recorded, no pod finalizes the entry: the next step follows the second run.
A staging that holds a verdict records no further push intent.
The result journals each test with missing output.
If any of them is outside the targets that run again, after the base's failures are left out, the second run tests the full target list instead, also when no failed target is left to run again.
A failed result that an earlier version recorded with only one missing output also gets a second run of the full list, because it does not list the other tests with missing output.
So does a failed result with a failed Job that lists no failed or blocked target, as one that an earlier version recorded without those lists can be: a second run of the listed targets alone could pass while that Job's failures stay untested.
The list goes in each Job's command packed (gzip, then base64), beside the deployment's Bazel options, and Linux limits that command to 128 KiB, so a list that would take a plan or part Job's command on either architecture to 128 KiB also gets a second run of the full list.
A member that is not ready at the first run's end does not keep the others from the second run: it leaves at the second run's end, and the others take that run's result.
The second run is the staging's next push, with the reason `second_run`, the targets in `named` and the first run's push in `named_of`; a second run of the full list has no `named`.
Its plan Job's journal intent holds the targets, the commit and the base's full run on `main` that the first run's comparison read (`base`, absent when the bot read none) before the Job starts, and each Job of a named run tests only those targets (`MB_TARGETS`). Each part Job of a second run, named or of the full list (`MB_SECOND_RUN`), tests with `--nocache_test_results`, so that a cached pass of the first run cannot stand for the second run.
The comparison with the base's failures leaves that option out, as it leaves out the options that do not change a result.
A second run of the full list tests every target, as a first run does.
The plan must list exactly those targets.
A push takes a result only from a plan Job whose intent names the push's targets and, for a second run, the staging commit; otherwise the run has no result, and the same targets run again.
The bot judges each push by the first result that the journal records for it, also when another pod records a different result later.
A flaky test is a test with a test attempt of status `FAILED` or `TIMEOUT` on the first run that passes on the second run; after a second run of the full list, each failed test of the first run that passes in it.
When an earlier version journaled the first run without its lists of failed and blocked targets, those failed tests come from the first run's failed-target files, not from the placeholder that the bot writes for a part that stored no such file, whose statuses do not say that a test ran.
The record worker writes each flaky test on the same document, with the second run, the staging commit, the link to the first run's evidence object and the owner of its fix read at the staging's base, in stage, drain and land mode.
A test that failed to build in another configuration of the first run is flaky by the same rule.
A target that Bazel blocked on the first run, a test with no such attempt, for example one that only failed to build, and a target that is not a test run again but are never flaky.
A second run with no result, such as one where every target passes but a test's output is missing, or one whose journaled result has no recorded target reports, writes no flaky test; its repeat, which tests the same targets after the same first run, writes them.
In a second run that fails, a test with missing output is not flaky, and another test of that run that passes with its output still is.
A second run that an earlier version recorded with only one missing output, or whose failed result does not list its failed and blocked targets, writes no flaky test, because it does not say which tests passed.
The bot judges the failures of the second run, a second run of the full list included, and of each later push by the rules below, and a result that the bot judges schedules no further second run.
A target that fails in a second run and did not fail so in the first run has failed once, for example one that Bazel blocked or whose output was missing there, or one whose first failure the base already has: no member leaves on it.
A member still leaves on a failure that both runs show, and the others are tested again together; with no such failure the cause splits the group, and a group of one unit follows the rule in [Holds and cooldowns](#holds-and-cooldowns).
After a first run that an earlier version journaled without its list of failed targets, no failure of the second run makes a member leave.
A second run leaves out the failures of the base build that the first run's comparison chose, also when it gave none of the first run's failures, read again from the journal and not from `main`'s list of full runs, so a base failure stays out as it would have in the first run.
When that comparison read no base build, because `main` listed none at the base or none with a result yet, the second run reads `main`'s list of full runs at the base, as a first run does.
The bot reads the base only for a run with a failed test that has failure records; if the build that the comparison chose stays unreadable or is gone for 30 minutes after the second run's result, the staging ends as stalled, and no member is judged.
A second run with no result runs again with the same targets, and the first of those runs with a result decides the group.
When the second run passes, the group merges; the landing proves each check from a named second run where it ran that target, and from the first run otherwise, and from a second run of the full list alone.
A named second run's target reports cover only its targets, so the target reports of the whole commit leave out each named run; a full run of the same commit, a second run of the full list included, stays among them.
They also leave out a second run whose plan Job's intent does not name its targets and the staging commit, as when an earlier version started that plan.
A failure of the build service itself in either run runs the same run again, as before.
In a second run, a part that failed before any test attempt runs the second run again with the same targets, also when another part failed a test.

A `FAILED` target with one or more failure records leaves the verdict when the base contains every record at least as many times.
When the bot first compares a failed build-service result with the base, and `main`'s list of full runs at the base stays unreadable for 30 minutes after the result, the bot judges the failures without the base.
A second-run journal entry that the bot reads again does not take this fallback; it stalls as above.
The bot reads each failed-target file with each NUL as U+FFFD, as the build journal keeps it, so a group's failure compares equal to main's journaled failure with the same text.
Record order can differ.
If base sources disagree on the target, it stays in the verdict.
Build failures, timeouts and flaky results also stay in the verdict.
After leaving out a target, the bot needs an empty list of leg defects and no defects in the remaining failed targets to treat the evidence as complete.

The GitHub tester judges a staging from that staging's own run.
In land mode, a group whose GitHub run failed only for tests that no member can have caused merges.
At its staging commit, the CI gate checks `ci-ok` and `ci` need only have ended, and every other required check must pass.
After the landing, `DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT` records each such test with a link to the run and its fix owner.
The historical checker can compare a recorded split-workflow run with the same leg and Bazel options of a completed base run.

The `ci` job publishes `bazel-bep` for its run, and each `main-cache` job publishes
`bazel-bep-<part>` for its part. Neither artifact nor a cache hit supplies a failed input key or
authorizes a merge.

The live bot does not start or continue keyed retries. A staging with a stored retry ends
`retry_unproven`, without a pass or blame. A landing that had already accepted a retry does not
start another merge. The staging report keeps the original records for historical inspection.

Before the GitHub tester judges a concluded non-incomplete run, and before the build service
tester judges any ended run, [notReadyAtConclusion](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_readiness.go)
uses the bot's latest judged window evaluation. If this process has no judged evaluation yet,
or the window's recorded input has moved past that evaluation, the verdict waits; the stall
bounds still apply. Outside-cancel recovery runs before this read and can restart the same
staging without waiting for a judgement. A failed read of that input makes the verdict wait for the
next pass; no member leaves for it. Once the evaluation matches it, a failed read of a member's
issue facts, or a fact that is read and fails, is not ready.

A moved head keeps the staging's existing run-verdict rule: the landing rereads each head before
its merge. In stage mode, where GitHub's queue may still take and land members, a member queued at
its staged head, or absent from the window's read because it merged, keeps the run's verdict the
same way. In drain and land mode, a member absent from the window's read is not ready.
Every other still-current staged head needs an admission and GitHub readiness at that head, and
to land, a read at that base too. Linked issue acceptance and `before_merge` results are reread using the
member's own base. If only conflict-worker answers are missing, or only another pull request's
facts are missing within the window's read bound, the bot keeps the same staging and completed
run for the next judgment. It starts no replacement and merges no member on the pending judgment.
The peer-read bound does not apply to conflict-worker answers.
A known hold, base conflict, or other readiness failure of one member does not end the run for
the others. Each member read not ready leaves with a `not_ready` departure naming the staging's
run and the fact that held it, and so does every member stacked above it. The departure does not
exclude the member from another group once it is ready. A member the window holds, or that its
tree made a draft again, leaves the same way. A member last read as a draft whose state is not read
now leaves the same way too, with the fact `fact_not_read: state`, not `draft`. The other members take the run's outcome: after a
pass, or a failure that no member can have caused, they merge and the landing skips the departed
members; a member that a failed test proves as its only possible cause leaves as `own_failure`;
any other red run splits the others in two. The staging ends `not_ready`, without a split or
failure blame, when the others are one unit and the red run proves no cause, when the run gave no
result, or when no member is left. With no member left, neither tester reads the run's cause, so
a failed read of a failed-target file or of a member's changes cannot keep the staging open.

For any departure, including an unknown or stalled ending, the bot uses the evaluated issue
claim only if it is known at the staged head. Otherwise it keeps the claim recorded at staging.
If that rule selects no issue, the bot writes the comment on the pull request instead, through
Dispatch's GitHub App with `pull_requests: write`, and the issue gets none. Before it writes, it
reads the pull request's comments: a comment of the App that GitHub took in an earlier try, whose
answer or record was lost, starts with the same first line, and the bot records it and writes no
second one. A comment is the App's where GitHub names the App as its writer or the App's bot
account (`<slug>[bot]`) as its author; a comment of another person or App with that first line
does not count. The bot stores the time of each write before it sends it. While no comment of
the App shows that first line, it writes again only two minutes after the last write
(`mergewindow.CheckCreateSettledAfter`), the time GitHub's list may take to show a comment that
it took. Its reads and writes of the comments count as the merge bot's calls to GitHub, in
`/metrics` and the hourly count. Where GitHub refuses the comment for good (the App lacks
`pull_requests: write`, or GitHub itself answers 403, 404 or 410), the bot logs a warning with
GitHub's answer and records the departure as told with no comment. A 403 that GitHub sends for a
rate limit is no refusal. The bot tries again after any other failure, such as a 422, 5xx or 401
answer, a rate limit, or no answer.
A `from_fork` notice with no issue stays recorded without a comment.

Each time the bot tells departures and notices, it reads at most 100 of them: first the ones it
never failed to tell, then the others by their last failure, the oldest first, so departures that
fail again and again cannot keep a new one from being told.

## Cancelled-group and setup recovery

[recoveryOf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_recovery.go)
recognizes cancelled jobs, a failed job with no steps or no failed-step evidence, and setup-only
failures, including `ci-ok` when it fails only in setup. It reads the run's jobs
alone, so an unreadable run listing does not hold a restart.
Setup classification uses known workflow
step identities, plus that job's artifact evidence. They include the runner's own steps, which no
workflow names: `Set up job`, in a split run `Initialize containers` (where it starts the job's services and logs in to their
image registry) and `Stop containers`, `Complete job`, and each `Post <step>`, the cleanup half
of a setup step. They also include the upload of evidence earlier steps wrote, which GitHub's artifact service fails. A job failed in setup when its first failed step is a setup step, it uploaded no evidence of its work, and no step of it was cancelled, left unfinished or failed other than by `failure`. When the job's work ran before that step, as a
Bazel leg's test step does (it records the tests' status and passes), the setup step is the failure
only if no step after it failed: a red leg whose upload also failed still fails in `Judge this leg`,
its own result, and the group splits rather than runs again. Setup
evidence matches the check-run ID, not the display name; it does not search failure-message
words. A real failed work step prevents setup recovery from hiding the test failure.
When the run has ended and no member is ready at its end, the staging ends `not_ready` before
the bot reads setup evidence, so no restart follows and a failed read of that evidence cannot keep
the staging open.
Beside a setup failure, any other job conclusion except empty, `success`, `neutral`, `skipped`
or `cancelled` is a test failure except for a setup-only job, `ci-ok` unless it timed out,
and a job that failed with no steps or no failed step (a lost runner). In particular, setup plus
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

A run that GitHub ends `cancelled`, `stale` or `startup_failure` is no result, even when a job of it
failed or GitHub cannot list its jobs: no member is blamed, and the bot pushes the same commit again.
Its lost work is each job that GitHub cancelled, or `workflow (<conclusion>)`, such as
`workflow (startup_failure)`, where no job explains the end. The exception is a `cancelled` run with
a job that GitHub stopped at its time limit: the bot stores the timed-out jobs with the run's end,
and that stored timeout stays failed work, whatever a later jobs read shows. A push holds a stored
timeout or stored lost work, never both, but for a pod of the release before, which reads no stored
timeout and can store lost work beside it: the bot then goes on with that lost work.
The first lost work stored for a push is its recovery, with
the next push's reason and the pull requests that a third such end names: a stop before the next
push is finished from it at the next step, and a pod that read the push earlier stores no second
recovery, binds no run to the push and does not end the staging from the run it read.
A run that runs again because its failed targets name a cancelled job, while the jobs read shows no
job cancelled, is lost work under the name `cancelled job (failed targets)`.
Recovery pushes the same staging SHA to the next numbered ref. It records each affected job name
once for that push; the records survive new runs, attempts and process restarts. The **third** run
with no result, counted from the staging's pushes whichever jobs it names, ends
`cancelled_three_times` and records the affected work names for all members. This does not create
an own-failure exclusion, but it starts an infrastructure cooldown.
If no matching run appears more than **10 database-time minutes** after a sent push, that run has
no result and is recorded for the work `start`. A selected run that disappears from a successfully
read listing on its ref after that grace takes the same path, retaining its selected run id.
An unreadable listing is not evidence that the run disappeared. Production staging claims
are paced at **2 minutes**; the same-SHA recovery is designed to occur within the 15-minute bound.

The loop tries a normal transition before testing a stall deadline, so an available result is
not discarded merely because its deadline passed. [stagingStallReason](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_errors.go)
uses **30 database-time minutes** for the initial build/first-send budget from staging start,
each later push's send budget from its own intent time, and a concluded-run verdict budget from
its first persisted completion observation. Completed jobs alone do not start the last budget.
A staging tested on GitHub also has 30 minutes from its send until its run is found.
A staging tested on the build service also ends while every pass of its tester fails, such as
where the bot has no build tester or the manager gives no answer: a build that has not started ends
stalled 30 minutes after the send or the last good read (buildStallReason, below), and a build that
started ends as lost at its test limit (below). Set `DISPATCH_MERGE_BOT_NEW_STAGING_TESTER` to
`build` only after every replica runs this release: a replica of the release before writes no
stamp of a good read (`build_read_at`), so a build that only it reads can end as stalled.

A staging tested on the build service has one more stall, [buildStallReason](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_errors.go).
Each pass of any bot whose read of the push's build gives no error stamps the push with the
database time (`merge_bot_staging_pushes.build_read_at`); the store keeps a stamp less than a
minute old. A read that is not due counts: it gives no error only while that process's last due
read gave none, and its watch saw no change. A pass that fails, on a push that is sent and that no
bot stamped for **30 minutes** after the send or the last stamp, ends the staging stalled. So the
end comes at the first such failed pass after those 30 minutes, which the staging interval and the
longer claim below can put a few minutes later. Where the manager stops answering just after a good
read of a Job that waits for admission, with no change for the watch to see, the stamps go on until
that Job's next due read, at its admission limit, and the 30 minutes count from there. A bot whose
every read fails, because it has no build tester or no worker reader, its Job template does not
decode or the manager does not answer it, so does not end a build that another bot reads. While
that bot's last pass on the staging failed, it waits two step intervals longer than the staging
interval before it claims the next staging step (4 minutes at the defaults), so a bot that can read
the build, and that reaches the repository in each of its steps, claims the step first and keeps
stamping it. This is a priority, not a promise: a bot whose steps run long can still come after the
failing one. The longer wait ends with the staging. The stamp and the end have one order: a stamp
takes the staging's row until its write commits, and the end holds the row while it compares the
stamp, so the end refuses a stamp that committed first, and a stamp that waited for an end that
ended the staging stamps nothing. The end refuses a push whose build
journal holds a start of a Job: the manager's admission (`job_admitted`), a worker's copy of the Job
(`job_worker`) or a pod of it (`pod_seen`, `pod_end`). The store writes such a start of a staging
in flight only while no end holds the staging's row, and holds the row until the write commits, so
a start that another bot writes after the read that judged the stall still refuses the end. A start
that a bot sees on the build service while the end holds the row is written after the end: no
lock of the store holds the build service back. A Job that is only intended or created has not
started. This rule does not end a started build whose reads fail.

A test that started has a test limit, which the bot checks only after a pass that failed: a pass
whose reads answer ends no test. A GitHub run bound to its push that the bot has not observed
complete has **6 hours 30 minutes** from its push's stored send time: 30 minutes to bind, then the
6 hours after which GitHub stops a job on its own runners. A push whose run is still unbound
30 minutes after its send ends its staging as stalled before that. A build's limit is the latest of three
times. The first is counted from the send: for the plan Job and then for the part Jobs, the
admission limit, the deadline and two end graces, and then 30 minutes for the verdict,
2 × (`admit_limit` + `deadline` + 2 × `end_grace`) + 30 minutes, **9 hours 30 minutes** at the
default limits. The second is 30 minutes after the last good read of any bot, so a bot whose reads
fail does not end a build that another bot reads. The third is the time by which each Job of the
push's journal reaches its own end, 30 minutes more for the verdict: its admission, or, where the
journal holds no admission, its creation, or its intent where it holds no creation, and the
admission limit; then its deadline and end grace. A deleted Job does not count. A Job counts with
the limits its intent recorded, so a bot with other limits, or with no build tester, counts the
Job's own. A Job whose intent recorded no limits, from a release before the intents recorded them,
counts with the longer of the bot's limits and the default ones; a bot with no build tester has no
limits of its own and counts the default ones, so it can lose such a Job that ran with longer
limits at the default limit. A test that has no result at its
limit ends as lost work with no result, and the push runs again at once. The lost work is
`workflow (no result within its limit)` for a GitHub run and `build-service` for a build. A lost
build records a result of none in the same transaction as the lost work, where the push's journal
holds no result, and the bot then deletes its running Jobs where the manager answers. The bot reads the lost run no more, and the third run with no result ends the
staging `cancelled_three_times`.

Another bot can write after the bot judged the limit reached, so the store judges again in the
loss's transaction, under the staging's row, from what the database holds then. It refuses the loss
where another bot observed the run complete; where the staging has a verdict, as a passing staging
that lands stays in flight; where any bot read the build within the last 30 minutes; where a Job of
the push's journal has not reached its own end; and where the journal's first result was written,
by the database's clock, within the last 30 minutes. A bot with a
build tester acts on that result at its next pass, and its read renews the 30 minutes. A result
that no bot read or acted on within 30 minutes stays the push's result, and the push runs again. A
result, a start of a Job or a read written while the loss holds the staging's row comes after the
lost work, and the store then refuses the push's verdict. A Job's intent and its create take the
staging's row too, and the store refuses both, writing nothing, where the push's lost work is
stored, a newer push replaced it, or the staging ended, as the third run with no result or a
stalled end ends it: a bot that read the push before starts no Job of it, and deletes a Job whose
create it made before its refused write. A main build, whose push comes after the staging's last,
is not refused. A Job whose refused create's delete fails has its intent in the journal but no
record of its creation, so no cleanup deletes it: it stops at its own deadline once it runs. After the loss commits, the bot
reads the push's journal again and deletes each Job of it that the manager still runs, so a Job
created between its first read and the loss's commit is deleted with the others. A bot with no
build tester deletes no Job, and neither does a bot whose reads of the journal both failed, though
the store still reads the journal in the loss's transaction: each Job stops at its own deadline (`activeDeadlineSeconds`) once
it runs, and a suspended Job that the bot did not delete can still run later, as Kubernetes counts
the deadline only while the Job runs.

The stalled writer compares the evaluated [StagingProgress](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_progress.go):
SHA, push number, run, send time, completion time, the last good read of its build, and the number
of the push's stored lost works and whether it holds a stored timeout. Another process's progress,
a recovery, a timeout or a good read it stored included, prevents a stale stall result. Other
transitions compare their expected phase. A lost conditional build write requests a fresh state
read instead of ending the old snapshot stalled.

## Holds and cooldowns

When a `splits` cause leaves only one unit, a group of one member or of one stack's unit, that
unit cannot be divided. With no member named alone, whether the cause is unknown, the evidence is
readable but not complete, or complete evidence shows several members reaching a failure, it
ends `unknown` without naming a member or writing a failure exclusion. A uniquely attributed
failure takes the ordinary `leaves` path instead: a named layer leaves, the layers above it wait
for it in the next group, and the layers below it run once more.

A layer cannot stay in a staging without the layer below it. When a staging ends with
departures, each layer above a departed member that has no departure of its own leaves too, as `layer_below_left` with the number
of the layer directly below it as its test (`#<number>`), and its issue is told. A member that
leaves a landing in flight takes the layers above it with it in the same way, and the other members
merge on. The bot writes the departures of a member and of the layers above it in one transaction,
so a stop between them leaves none. A `layer_below_left` departure keeps no head out of a later group:
the layer goes in again once the layer below it does.

An `unknown` ending of a one-unit group runs that unit once more, alone, as the next staging, on
`main` as it is then. The ending also holds a stack built on that unit at the same heads, such as
one with a layer that became ready above it since: the whole stack runs alone. If that run
passes, the unit merges; in `stage` mode, where nothing merges, the pass ends the hold, and the
unit goes back to its group or half. If it fails, every member leaves as `failed_alone` with the failed
tests, and the unit stays excluded while every one of its layers keeps its departed head; a new
head on any layer brings the whole unit back. The store refuses to start a staging that puts such
a unit beside another. An `unknown` ending of a larger group splits it in board order, and holds
no members or heads back.

`stalled` and `cancelled_three_times` use an infrastructure cooldown. Each member keeps its own
cooldown at its head. Consecutive such endings of stagings that held the member, in any group, use
**30 minutes, 1 hour, 2 hours and 4 hours**, capped at **4 hours**. The deadline is measured from
the latest such ending's database `ended_at`. A later staging that held the member and ended with
another verdict resets the member's next level to one, and so does a staging that held the member
at another head: a head that comes back starts a new row. A different head has a different key.
Expired cooldowns permit another attempt; changing a
staging ID alone does not reset the level.

A waiting member takes no place in the group. The group leaves it out as `cooling_down`, and each
layer stacked on it as `waits_for_layer` behind the layer below it, and gives its place to the
next ready pull request. At each step the bot reads the waits of its last group's members and of
the pull requests that group leaves out as `cooling_down` or `beyond_size`, and when a wait
begins it builds the group again, without waiting for the window's next pass. The window takes a
waiting pull request as one that the bot will not take, so it holds no other pull request. When
the wait ends, the pull request returns with the window's next judgment. A start of a staging reads
its members' waits again in its own transaction. Each member's issue notice includes its own
database-derived retry deadline; the current staging API schema does not expose that deadline.

See [StagingHold and StagingUnitHold](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/unknown_stagings.go),
[StagingMemberCooldowns](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_cooldowns.go),
and [EndUnknownStaging and EndStalledStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/unknown_stagings.go).
If the latest group records a built member as held or draft, or a member is from a fork, before
the staging's push is sent, the staging ends `not_ready` and sends no push. After the push is sent,
readiness is read at the run's end, as above. A member that is not ready then leaves as `not_ready`
and writes no failure exclusion, and the other members take the run's outcome: a member that a
failed target proves leaves as `own_failure`, and its head is excluded. The staging loop has no
staging-run cancellation writer.
[`StaleStackError`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go)
names an upper member that lacks its lower head. That member leaves as `stale_stack` and its
unchanged head stays excluded.

[MergeBotTeller.Tell](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/delivery/merge_bot_tell.go)
queues the issue comment and its deduplication marker in one transaction, keyed by repository,
pull request, head and staging. A failed transaction can be retried; a committed marker prevents
a duplicate comment. For a pull request without an issue, no transaction stays open while the bot
writes to GitHub: the marker's row records the time of each write before the bot sends it, and
the marker records the comment's ID as `github:<id>` once GitHub answers or a later read
finds the comment. An `unknown`, `stalled` or cancellation result reports its real reason, without
inventing a failing test. The notice of an `unknown` ending is no departure: its first line says
that the pull request stays with the merge bot, and its reason says that the unit runs once more
alone on `main`. If that run fails, each member gets its one departure comment. A `not_ready`
departure names the fact that held the member in place of a test.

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
   second, so a member whose head, state or base changes while the change lists are read leaves. A
   change list that cannot be read makes the landing wait for the next step before a new merge; a
   merge GitHub already applied is still counted.
2. Rereads readiness, issue acceptance, `before_merge` results, the design gate and own `ci`
   before each unit: before the step's first merge for every member not merged yet, and before
   each later merge for the unit's own members. A read that fails or stays unread stops the unit.
   A member read not ready leaves with a `not_ready` departure that names the fact, with the stack
   layers above it, and the others go on.
   Before the step's first merge, it also proves the staging's test: for a Build Service staging,
   its accepted result with complete reports; for a GitHub-tested staging, the required checks at
   the staging commit (spec R21, see "Stops and the `merge-bot` failure").
   For a Build Service staging, it compares the unit's staging checks with the checks recorded
   before the group's first merge. Before each success post and merge request, it verifies that
   the stored head, base, GitHub readiness, issue claim, results, acceptance, design gate and CI
   records still match. GitHub refuses the squash if the tested head moves.
   If only conflict-worker answers are missing, or only another pull request's facts are missing
   within the read bound, the passed staging stays intact for the next judgment. The bot posts
   no success and starts no merge for that unit while it waits.
3. Reads the default branch's head, and asks the git worker whether the unit's tested heads still
   merge cleanly onto it. `main` may have moved since the test or between merges; the bot starts no
   new test for that. A unit that does not merge cleanly leaves as `conflict`, naming the files git
   reports, with the stack layers above the member git names, and the other units go on. That
   departure keeps no head out of a later group: readiness reads the conflict against `main` as it
   is then, so the member goes in again once its head merges cleanly. A conflict found when a
   staging starts still keeps its head out. A stack
   layer whose base is not the tested head of the layer below it leaves with a `not_ready`
   departure that names that base. Before the group's first merge, if the recorded window input
   changed, the bot waits for a new evaluation and posts no success in that step.
4. Starts the unit only with at least 30 seconds of the merge-window lease left; the lease ends the
   step a minute after it starts, and a unit the bot does not start waits for the next step. A
   unit it starts runs from here to its merge, or to the reset of its `merge-bot` success, on a
   context of its own bounded at 30 seconds, so the lease's one-minute limit cannot leave a success
   standing on a head that did not merge. When another process took the lease, such a success can
   stand until that process's next step takes it back.
5. Takes the merge's grant from the secrets broker, of `GITHUB_MERGE_BOT_LAND` or, for a unit
   that changes a workflow file, its `_WORKFLOWS` profile, then journals the unit, one row with
   each of its layers and the commit it read, then posts the `merge-bot` check as success on each
   of the unit's heads, and records the post on the row. The merge uses the grant
   taken first. Each head's post takes the grant of `GITHUB_DISPATCH_CHECKS`, which Dispatch asks the
   broker for again once its last release of it is past its reuse, so in a stack's unit such a
   request can fall between the first head's post and the merge. Right before each of those posts
   the bot asks the database whether the row still stands and whether a later pass took the
   merge-window lease. If either is so, it posts no further success and ends the step. If the
   database gives no answer, it also tries to post failure on the unit's unmerged heads. That post
   needs the database too, so while the database stays away, a later step posts it. A pass that lost
   the lease records nothing more of the landing, except what GitHub did with its merges: a refusal,
   a stack merge's request, that the call was never sent, that a layer merged, that the unit merged,
   or that it merged on another commit than the one the bot read.
6. Merges. A plain pull request merges through `PUT /repos/{owner}/{repo}/pulls/{number}/merge`
   with `merge_method` `squash`, `sha` pinned to the tested head, and a `commit_message` with
   `Train-Run: build:<staging UUID>/<push number>` followed by
   `Train-Member: #<number> <tested head>`. The run identifies the accepted build-service result
   for that staging push; for a GitHub-tested staging, `Train-Run` is the decimal ID of the
   push's Actions run.
   A pull request with the label `urgent-release`, in any capitals, gets a last line
   `Release-Lane: urgent` after them. `release.yaml` reads only the last line of the message, in
   any capitals and with LF, CR or CRLF after it or nothing, so the title, a line with more words,
   or a marker line that other lines follow does not count. When the staging's last push has a
   run, the bot sends its own `commit_message`, so pull request text never reaches the message
   body, and the pull request title, the first line, never counts. Such a push runs its release
   in `release.yaml`'s second group, beside the release build under way. Planning, and each
   package's publication, Legion's included, still run one release at a time across both groups.
   A push with no run gets no trailers: unless the pull request is urgent, the bot sends no
   `commit_message`, logs that, and GitHub writes the message from the repository's squash
   setting.
   The title follows the repository's squash setting. GitHub squashes onto the branch as it
   stands at the call, so the bot reads its squash commit's parent. Where it differs from the
   commit the bot read and the squash carries the unit's trailers (below), `main` moved under the
   call; the merge is still the bot's own, and the landing goes on from it. A GitHub
   stack's unit merges through one `PUT /repos/{owner}/{repo}/pulls/{top}/merge-async` call on its
   top layer, squashed and pinned the same way, with no `merge_action`. The shared commit message
   carries one `Train-Run` line and one `Train-Member` line for each layer in stack order, and no
   `Release-Lane` line: every layer's squash takes that message, so a stack layer never takes the
   urgent release lane. GitHub lands one squash
   commit per layer, in stack order. The bot makes no call for a lower layer, and reads the request
   at each later step until GitHub answers `merged` or `failed`. Before confirming a unit, the
   bot parses each layer's squash footer with `git interpret-trailers --parse --no-divider`.
   If `git` is missing or fails, the bot leaves the squash unconfirmed and retries. A squash
   returned by the bot's direct merge call must carry the exact `Train-Run` and ordered
   `Train-Member` trailers for the unit. Other Git trailers, such as `Signed-off-by` or
   `Release-Lane`, may share the footer. The bot journals a direct attempt before it sends the
   request. A refused proxy
   tunnel or an answer the airlock proxy wrote before it forwarded the call, marked
   `Cipher-Proxy-Forwarded: false`, at any status, clears that attempt. If the
   outcome stays unknown on retry, the pending attempt still requires the exact trailers.
   [A merge found done](#a-merge-found-done) can have no Train trailers when the journal holds
   no unresolved direct attempt or recorded direct reply for that tested head in the staging.
   A stack's unit in a repository that `DISPATCH_MERGE_BOT_STACKS` does not name leaves with a
   `not_ready` departure naming `stack_not_proven`, before the bot posts success on its heads.

The merges carry that grant's placeholder, and the check posts carry the grant of
`GITHUB_DISPATCH_CHECKS`, each through the airlock proxy as App 5341240. After the group's last
merge, the bot compares the root tree of that merge's commit with the tree the staging tested, and
logs any difference at info level; the difference stops nothing. The staging ends as landed once
every member merged or left and at least one merged. Where the deployment has a full run, the main
build tests the new tree. Its intent is written when the last member's merge is confirmed, or, where
a member left, when the staging ends as landed: until then a release that reads no departure can
still merge that member.
On a failed landing, the bot posts failure on unmerged heads, including units it never attempted.
The main failure record can use a squash GitHub made outside the landing when the journal
shows every tested head merged and the final squash has the tested tree. The record uses that
squash commit, and the merge journal keeps its outside-merge refusal (`merged_outside_landing`).
It never uses a squash that merged into another branch (`merged_into_another_branch`), which is no
commit of the default branch even where its tree is the tested tree.

### Before the cutover, and stagings another mode started

Land mode posts no `merge-bot` check and merges nothing, in its landing or in its start sweep,
while the rules GitHub applies to the default branch do not require `merge-bot` from App 5341240
alone, still hold a `merge_queue` rule, name allowed merge methods without squash, or were not read.
The start sweep, the hold of a stack merge in doubt and the choice to land a passed staging take
the rules of the merge window's last judgment. The bot reads `/rules/branches/{branch}` again, once
per step, only where it is about to write: just before it starts a staging, after it checks the
members' access, and in the landing's guard, after the merge call's grant is taken and before each
`merge-bot` post and each merge. It starts only a group of the judgment it holds, so the rules it
compares are the rules that group was judged under. Where that read fails, or its rules are not
the ones the window judged under (their version differs), the bot starts and lands nothing and
waits for the window's next judgment. A step that starts and lands nothing reads no rules.
The passed staging stays in flight, and the group the bot records says `ruleset_not_cut_over`
(`waits` in `GET /api/v2/merge-bot/groups`).
A successful `required-set --profile cutover-rollback` check, whose ruleset requires only `ci`,
does not meet this landing guard. Drain is not held, so it still clears standing successes.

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
counts as the bot's own merge when every layer merged at its tested head into the default branch
and each squash commit has one parent: for the first layer any commit, since `main` may have moved
under the merge, and for each later layer the commit of the layer below. A pull request that GitHub
shows merged into another branch, or whose base the bot cannot read, is no merge of the bot's: its
row records the refusal, of the kind `merged_into_another_branch` whatever the squash's trailers
say, and the landing stops. The bot reads the base before it confirms any merge, and before it
reads the squash's trailers:
on the direct squash's reply, when it settles the journal and when it recovers a finished landing
in stage mode. While the bot has not read the default branch, it confirms no such merge and waits.
This covers a merge whose answer the bot lost, and a merge GitHub's
auto-merge made as soon as the bot's success posted. GitHub refuses the bot's call for a pull
request that is merged already, and the bot then applies the same rule. The journal confirms the
unit's row with each layer's squash commit, as `found_done`, and the landing goes on from it.
A squash can count without Train trailers when the journal names the tested heads, records the
parent before the success post, and holds no unresolved direct attempt or recorded direct reply
for that head in this staging. A refusal of a squash returned by the direct merge call stays in
the journal through recovery.
If a squash found done carries any `Train-*` trailer, it must carry exactly the expected Train
run and ordered members. The same rule applies when the bot settles the journal after a restart.
If only the lowest layers merged at their tested heads on that commit chain, they count as the
bot's merges and keep their checks. The landing stops and the unmerged layers go back for another
test. A merge at another head does not count as the bot's: that member leaves with a `not_ready`
departure that names it, and the other members merge on. When an upper stack layer leaves after a
lower layer merged, by such a departure or because GitHub failed the stack call after another actor
merged the lower layer, the bot cannot count the lower squash as a merge of the unit that is left.
The landing then stops after the departure, and the lower layer stays merged.

### Departures, retries and the `merge-bot` failure

A member leaves the landing, with the stack layers above it, when its head, state or base changed,
when it is read not ready, and when it no longer merges cleanly into `main`. GitHub can also refuse
a merge for a reason of its own (a 4xx answer of GitHub that is not a 401, a 403, a 409 on a stack
call, a 429 or a rate limit). An answer the airlock proxy wrote itself is no refusal of GitHub, at
any status: marked `Cipher-Proxy-Forwarded: false`, the merge call did not reach GitHub; marked
`unknown`, its outcome is unknown. Where GitHub refuses the squash of a pull request
that is not in a stack, the bot sets `merge-bot` back to failure on its head and calls it once
more after the wait below. Where GitHub refuses that second call too, the member leaves as
`not_ready`, with GitHub's reason in its test. Where GitHub refuses a stack's merge or fails it,
the departure is `refused` at once, with GitHub's reason as its test. Neither departure keeps a head
out of a later group. GitHub's answer to a stack call names no
layer. Where no layer merged, the layer that the call named, the top, leaves; the layers below it
are called again, so a refusal that belongs to a lower layer shows on that call, and that layer
leaves with the layers above it. Where lower layers merged, GitHub stopped at the first layer that
did not, and that layer leaves with the layers above it. The bot sets `merge-bot` back to failure
on each such head where it posted success, and the other members merge on the default branch as
it is then. The staging ends as landed once every member merged or left and at least one merged,
and each departure gets its one comment.

Where every member left and none merged, the bot discards the staging, so the same heads can be tested
again on the same base. Where GitHub refused one of them, the staging ends `stalled`, and the members
wait the cooldown of a stalled staging first. Else it ends `not_ready`, and they wait for no cooldown.

On a GitHub fault, a call whose answer was lost, a call GitHub answered without acting on it (a
401, a 403, a 429, a rate limit, or a 409 on a stack call while another asynchronous merge request
of the pull request is pending), or a call that never reached GitHub, such as one the airlock
proxy refused before it forwarded the call, the bot first reads whether the merge happened
and starts no other merge until it knows. A unit that did not merge, or the squash GitHub refused
once, is called again after a wait:
15 seconds after the first such call, then twice as long after each later one, up to 16 minutes.
The bot measures each wait from the database time at which the failed call returned, which its
journal stores, against the database clock of the step, and sets no timer. Where that time was not
stored, the wait counts from the failure post, and for a refused squash from GitHub's refusal. The journal row also records the kind of a call
that never reached GitHub or that GitHub did not act on, and the wait reads that kind, never the
words of the failure; a row an earlier release wrote holds only those words, and the bot reads them
as before. A call that never
reached GitHub posts no detail of the proxy on the head; the bot logs it. A call GitHub did not act
on is logged as a warning with GitHub's reason and the pull request: a missing permission or bad
credentials does not end by itself, so every landing waits and calls again, at most 16 minutes
apart, until someone acts. A stack call that GitHub
faulted or whose answer the bot lost, where no layer merged, sets `merge-bot` back to failure on
the unit's heads before the wait: GitHub evaluates rules when it merges, so a merge it may still run
for that call cannot pass.

A stack that merged only in part, a squash with wrong trailers, and a stack request that GitHub
accepted but the bot could not record still stop the landing. Where GitHub refused the rest of a stack that merged in part, the first unmerged
layer first leaves as `refused`, with the layers above it. The bot records the reason, waits while
GitHub still runs a stack merge of the landing, sets `merge-bot` back to failure on each head where
it posted success and that did not merge, and discards the staging. Members that merged stay merged.
Each failure names why the pull request did not merge, and says that it waits to be tested again
in a later group, before which no success stands on its head. The check run and a departure's
comment are public, so each reason names the member and the fact, such as
`member #N issue facts are unreadable`, and not the text of an error. GitHub's own message about
the pull request can appear, in a refusal of its merge or a stack merge GitHub failed. Where an
error caused the failure, the server's warning
`dispatch: merge bot: landing failed; it merges nothing more` holds it in its `error` field; where
it caused a member to leave, the warning `dispatch: merge bot: a member leaves the landing not ready`
holds it.

A GitHub-tested staging lands only when, at the staging commit, each required check of the rules
the bot judged with passed, from each App the rules take it from, and one of them ended with
success (spec R21). The list leaves out the window's checks and `Dispatch verification`, and leaves
out `merge-bot` unless the rules also take it from an App other than the bot's own: Dispatch posts
these on pull request heads alone. Every other check keeps each App the rules name. Where a check is
missing, still running or pending, failed or cancelled, or none ended with success, the landing
stops with a reason that names the check and the staging commit. One exception holds for a staging
whose verdict is `lands`, where the run failed only for tests that no member can have caused (spec
R5): a failed CI gate check, `ci-ok` or `ci`, does not stop its landing, and no check needs to end
with success. The gate check must still be there and have ended, and a cancel still stops the
landing. Every other required check must pass. The staging then ends `stalled`,
not `not_ready`, and the bot stores that before the landing fails, so a rollback that takes
several steps keeps it. The members wait the cooldown of a stalled staging before the bot tests
the same heads again: 30 minutes after the first such end, then 1 and 2 hours, and 4 hours from
the fourth on (see "Holds and cooldowns"). A member whose head moves waits for nothing. Each
member's issue says that the staging ended without a result that lets it merge, with the reason.

A refused merge and a failed stack merge stay on their journal row. So where the process stopped or
lost the lease before it recorded a stack's departure, the next step records it from that row and
does not ask GitHub for that merge again. The next step also counts a pull request's refused
squashes from those rows: it calls a squash that GitHub refused once again after the wait, and
records the `not_ready` departure after the second refusal. If the bot sees that a refused unit's
heads merged in another way before it posts the failure, those heads count as merged.

A failed check post or a plain merge whose outcome is unknown stops that step. The bot clears
successes on heads that did not merge. The next step reads the pull requests again and checks any
merge it finds against the tested head and the default branch, as [a merge found
done](#a-merge-found-done) says.

If the bot cannot read a stack merge result because it has no recorded request, it reads the
layers and their commits. If the whole unit merged at its tested heads on the recorded commit
chain, the bot records it as found done and goes on from that commit. A unit whose merge may still
run at GitHub is in doubt, as the paragraph on `stack_call` below says. Otherwise the bot stops the
group and posts failure on each tested head where it posted success and did not merge. A call that
never reached GitHub also clears those checks if the unit did not merge. The bot does not track the
request after discard.

Each landing step in drain and land mode sets `merge-bot` back to failure on every head of its own staging whose success no running stack merge
holds, no stack merge in doubt holds, and whose pull request did not merge. Each staging step in drain mode, and in land mode once landing is allowed, also sets
`merge-bot` back to failure on each head that did not merge of every journal row of another
staging that is neither confirmed nor `failure_posted` nor in doubt and has no stack merge pending: a process that stopped between a post and
its merge, or a landing that ended, leaves such a success behind. Where every layer of such a row
merged, the row is confirmed only where the squash commits chain from the commit the bot read
before its post, as [a merge found done](#a-merge-found-done) requires; any other such merge is
none of the bot's, and its row records the refusal and the failure, never a confirmation.

Right before a stack's `merge-async` call, the bot marks the unit's row as a stack call
(`stack_call`), and it clears the mark when it records the call's end. A process that lost the
merge window's lease during the call records the call's end and keeps the mark, so the lease's
holder reads what GitHub did with the call. Where GitHub refused the call or answered without
acting on it, or the grants proxy did not forward it, GitHub cannot run that merge later, so the
process clears the mark with the call's end whether or not it still holds the lease. A process can stop after
GitHub accepted the call and before the row recorded the call's request or its end, or the bot can
fail to record a request GitHub accepted. A marked row with no request and a layer that did not
merge is then in doubt: GitHub may still run that merge, and the bot has no request to read. A
lost answer in a running step is no such doubt: the bot reads the unit, posts the failure and
calls again after the wait. The
bot posts nothing on the unit's heads while the row is in doubt, in land and in drain, and the
start sweep leaves them alone too. In land the landing ends in doubt: the bot records the landing's
failure and discards the staging, which frees it for the next group. The row stays open, so a drain
does not write its `drained` row while it is in doubt, and the bot starts no staging for that
repository while it lands there: the merge GitHub may run holds those pull requests and can move
the branch under a new group, and a later group holding them would post `merge-bot` success on
their heads and call `merge-async` again, which GitHub answers 409 for a request already pending.
A repository the bot does not land is not held, since the staging step reads no row there, and
nothing in the bot could settle it. The same staging step settles a row and starts a staging, in
that order, so the bot starts one again in the step after the row settles. A landing already in
flight posts nothing and merges nothing on a head another row in doubt holds, and ends in doubt
instead. The row settles when every layer merged at its tested head or when a recorded push
proves the top layer moved after the latest possible send time, allowing for clock skew.
The push may move the top to a further head after an earlier push inside that window.
GitHub cancels a pending asynchronous merge if a pull request is updated before the merge runs.
The bot reads the unresolved layers again before clearing their checks. The bot records a merge
at the tested head as soon as it observes it, even if the next layer's read fails.
[Merge a pull request asynchronously](https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request-asynchronously)
The bot saves the heads that need a failure post before it sends any failure.
After a restart it resumes at the first unacknowledged head. If a POST reply was lost, the bot
looks for the writer App's check run with the same head, conclusion and external ID.
It records the matching GitHub run ID as the acknowledgement. If a complete listing has no match,
landing and drain wait until two minutes after that POST attempt before sending it again. The
bot logs the unresolved head and the time it may retry. The row stays unsettled until all
failure posts are acknowledged.
A row that records no success posted (`merge`) can be the work of a process that stopped, or lost the
lease, while a success was on its way. A later step posts failure on such a head once that success
shows there, or two minutes after the row's intent. Until then the row stays unsettled, its own
landing merges nothing more, another landing merges no unit that holds a head still waiting for its
failure post, and the bot logs the head it waits for. The step that sent the success
itself does not wait. Two minutes is the bound the bot works with, since a unit sends its calls within
its 30 seconds. A success can come still later, from a process that was frozen right before it sent
the call, or over a connection that was cut for longer. A success whose post got no answer can also
come after its failure, since the step that sent it posts that failure at once. Such a success stands
until the sweep at the next start of a process takes it back.
The startup and drain sweeps preserve any success for a tested head whose merge the journal records.
Right before each failure that a sweep posts, it asks the database whether a later pass took the
merge-window lease, and ends if one did.
A closed pull request settles nothing, since GitHub's documentation gives no outcome for a pending
merge of a pull request that closes. If GitHub never ran or failed the call, its heads stay as they
are until a person merges the top layer or pushes to it. The bot logs each step that finds the row
in doubt. A row with no mark proves that no stack call went out, so it settles as above. The release
before the one that added `stack_call` never writes it, so a stack call it sends and whose request
it loses reads as a plain stop. Its heads get the same failure post they would get on that release.

At each start of the process, before its first merge, the bot waits while a stack merge of the
landing in flight still runs, then lists every open pull request from GitHub with the `merge-bot`
check runs of its App at each one's current head, 100 pull requests a GraphQL query (about 4
points each), and posts failure on each success there that did not merge. A head whose page did
not hold all of its App's check suites or `merge-bot` runs is read alone through REST. A list it
cannot read whole merges nothing. The journal's own part of the sweep is the settling above: a row
that records the failure posted is not read again, since each later success the bot posts has its
own row. The sweep keeps, for the life of the process, what it learned at each head: a read that
found no standing success, or a failure it posted. A step with less than 10 seconds of its lease
left, or a check run it cannot read, stops the sweep there, and the next step reads only the heads
left; a head that moved is a new head. The bot merges nothing until the sweep has reached every
open head. Drain reads, with the same kept progress, every head with no confirmed merge of the
journal rows written after its latest `drained` row (the drain that wrote that row read the
earlier ones clear), and writes its own `drained` row, with its drain id, only once no merge call
is pending and a read of each shows no success standing.

While a success stands, from its post to the end of the merge call, GitHub accepts a merge of that
head by anyone who can merge, auto-merge included; [a merge found done](#a-merge-found-done)
counts it as the bot's own or stops the landing.

The journal is written by
[`mergebotstore`'s `landing.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/landing.go),
and `GET /api/v2/merge-bot/journal` reads it ([Stored records and reports](#stored-records-and-reports)).

## Stored records and reports

`merge_bot_groups` records changed proposals and their omissions.
`merge_bot_marks` fences each repository's accepted judgement and stores separate outcome and staging claim rows.
`merge_bot_outcomes` describes heads that left the queue.
`merge_bot_run_causes` records failed run attempts independently of member outcomes.
Its `base_runs` records the base run and attempt numbers used in the comparison.
`merge_bot_queue_reads` stores exact queue membership and ordered entries, including each entry's state and held-verdict flag.
The newest read with entries is the repository's current queue.
Database compatibility writes keep the earlier judgement, claim and current-queue tables synchronized while an earlier build can serve; those tables remain until a later release proves the copies equal and no deployed build needs them.
[recordQueueRead](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_queue.go)
prunes that repository's reads older than **30 days** when recording a new read.
Writing a new proposal prunes older proposals only from UTC days wholly before the same cutoff.
An old proposal stays if it can still answer a retained shadow lookup or if a staging or its
pending reports need it. Dispatch keeps the first readiness time, source
proposal, delivery rank and earlier unread evidence for each pull request until it has been closed or
merged for more than 30 days. A pull request reopened after that evidence expires has incomplete
first-readiness history.
`pull_request_window_facts.github_readiness` stores the observed head, target base and readiness;
the ordinary mergeability fields remain for rollback.
`pull_request_window_facts` also stores when the pull request got its first approving or change-requesting review (`first_review_at`),
from the first such review a webhook reports while Dispatch knows of no review of that pull request;
a later report of an earlier review moves that time back.
It also stores whether Dispatch has seen such a review at all (`review_seen`), from a webhook or from a reconcile read that shows GitHub's decision approved or changes requested, or a single opinion.
So Dispatch can know that a review happened without knowing when the first one was: where a reconcile read shows a review before any webhook does, `first_review_at` stays empty, and a later webhook does not fill it.

Staging records preserve ordered members, builds, pushes, cancellations, retries and verdicts.
`merge_bot_stagings.departure_issues` records the issues selected for departure notices.
A row of `merge_bot_tells` with no `told_at` records the bot's tries at telling a departure:
`attempted_at` is when it last wrote a departure comment on a pull request with no issue, and
`failed_at` and `failure` are the time and error of its last failed try. The departure stays
untold until the row's `told_at` is set; a reader that means told asks for `told_at`.
Departure/comment records preserve their reporting outcome. Each member's stored endings derive its
infrastructure retry deadline; the current staging API does not return those deadlines.
`GET /api/v2/merge-bot/staging` returns GitHub base comparisons in each push's `base_runs`, with the run and attempt numbers.
For a build-service comparison, `build.result.base_runs` names each source by staging UUID and push number.
An absent build-result list or an empty GitHub list means the verdict compared no base evidence.
Each push also gives how it ended.
`completed_at` is the database time at which the bot first saw the push's GitHub run end (`merge_bot_staging_pushes.completed_at`), or null.
A build-service push never gets `completed_at`: its end is `build.result.recorded_at`.
`timed_out` is the jobs of the run that GitHub ended at their time limit, stored with the run's end; an empty list means the bot stored none.
`cancel` is the lost work the bot stored for the push (`merge_bot_staging_cancels`), or null: its `reason`, the pull requests its departures name (`named`), and each lost work with its run and the time the bot stored it (`observed_at`), ordered by work.
`reason` is the reason of the push after it as stored (`merge_bot_staging_pushes.cancel_reason`), null where an earlier build stored the lost work with no reason.
`named` is as stored (`merge_bot_staging_pushes.cancel_named_pull_requests`): null means Dispatch stored no list (not known), and an empty list means the departures name no pull request.
For a staging that holds a pull request the reader does not see, these works and jobs have empty names, as the staging's `cancels` do.
Each staging gives `tested_at`, the database time at which the bot stored a `passed` or `lands` verdict (`merge_bot_stagings.tested_at`), as stored.
It is null for a staging with any other verdict, and for a `passed` or `lands` staging that an earlier build ended before it stored this time.

Each staging records the tester that started it, `github` or `build` (`merge_bot_stagings.tester`),
and a restart tests the same commit under that tester.
The build-service tester journals each Job's run token and output prefix before submitting it and saves the name and unique identifier that the manager returns.
The tester keeps watches open while Dispatch runs: one on Dispatch's Jobs on the manager, and two on each worker that `workers` in its settings names, one on the Jobs' copies and one on their pods, each selected by the run-token label.
When Dispatch starts, the tester reads from the journal the Jobs of each run that has no result before it opens the worker watches, so the end of a Job that a worker removes before the bot's first read of the run is still journaled.
Kubernetes sends each change, and a change of a Job or pod of a run that the bot reads wakes the bot.
After a lost connection, each watch reads its objects once and opens again after the last change it delivered, so a change made while the watch was closed still arrives, deletes included; where the cluster can no longer resume there, the watch opens after that read, and a worker's Job or pod that the watch saw and that this read lacks counts as deleted. A watch that the cluster did not open, also one whose request had no connection, TLS handshake or response headers within 60 seconds, or whose refusal's text did not arrive within 60 seconds, opens again from the same place, with no new read; a watch that opened has no time limit. After a failed read, a watch that did not open, or a watch that ends with no change, it waits before the next try; the wait grows from one second to one minute.
A run reads the manager only on its first read in a process, after the manager's Jobs were read again, after a change of one of its Jobs or pods, after a read of the run that failed or that started its part Jobs, or when one of its Jobs reaches a limit: its admission limit, or its deadline and the grace after it. A read at the time that the tester gave for its next read applies the limit of that time.
When a staging ends while its run waits, also while Dispatch starts, the tester stops reading that run's Jobs and pods; it also stops once the run's result is saved, and not before, so a save that fails keeps what the watches saw for the next read.
The tester keeps the last version of each Job that the manager's watch delivered, so a Job that the manager removes after the watch saw it complete keeps its result; the tester reads that version only after the manager answers that the Job is gone. Each read of the manager's Jobs counts a kept Job that it lacks as deleted: the tester keeps that Job's last version only for a run that it reads.
A version in which the Job is complete or failed stays against a later version of the same Job that is neither, since a watch that opens again after a read can first deliver older changes.
From the start of the manager's watch until the tester has read from the journal the runs that have no result, it also keeps the last version of each Job that the manager deletes, and after that read it keeps those versions only for the runs it read.
A Job that the manager places on a cluster that `workers` does not name is refused: the tester journals `job_refused` with a reason that names that cluster and the workers, deletes the Job, and the run has no result, so the bot tests again.
`GET /api/v2/merge-bot/staging` shows such a Job with `end` `lost` and that reason in `lost_reason`.
The tester journals the worker's copy of the Job, each pod it sees with the unique identifier of the pod's owner, and each pod's end with its containers' exit codes and termination messages, and journals the end again at each later change of the pod's phase or of its `test` container's end, so the record outlives the worker's cleanup.
PostgreSQL's `jsonb` holds no NUL character, so the journal keeps each NUL in the text of an event's payload, such as a termination message or the log a cause copies, as U+FFFD.
A pod's end that differs from the journaled one only there is the same end.
After that same Job completes, the tester reads the manifest and result objects under the submitted prefix. It does not wait for a worker pod's end: each read of the run journals what the watches saw until then, so a pod end that arrives after the run's last read is not journaled.
It reads each object at the generation that the manifest gives and takes the build verdict from those results as they are: the tester does not check which pod wrote them.
Each object read has a time limit of five minutes.
While reads fail, the bot reads the run again at each step, until `end_grace` (default 15 minutes) after the last Job completed, or `end_grace` after a Job's `deadline` where the manager gives no completion time.
A read that fails after that makes the run lost, with the bucket's error as its reason, unless the journal then holds a result or another number of part Jobs: another Dispatch process stepped the run while the read waited, and the bot reads the run again.
After a lost run, the bot tests a staging again. It does not repeat a landed commit's full run, and goes on to the next one.
A failed manager Job, a manager Job marked for deletion before it completed or removed before the watch saw it complete, or a worker's copy of the Job deleted before it completed while no pod it owns succeeded (its phase is `Succeeded`, or its `test` container exited 0 and its phase is not `Failed`) and the manager's Job is not complete, yields a lost run.
Dispatch's identity needs to create, read, list, watch and delete Jobs and list Workloads in the namespace on the manager, and to list and watch Jobs and pods there on each worker.
`remote_cache` in the build tester's settings is optional. When it names a Bazel cache URL, the
native and Arm builder scripts read from that cache and upload local results. Where Bazel
authenticates directly, set `cache_credential_helper` to its credential-helper argument and supply
the helper and its credential in the Job template. Where a Job connects to a cache proxy, the
proxy can hold the credential. A Kata template's fixed entrypoint receives `MB_REMOTE_CACHE` and
`MB_CACHE_CREDENTIAL_HELPER` and applies the same Bazel options. Without `remote_cache`, native
and Arm Jobs carry no `MB_REMOTE_CACHE` or `MB_CACHE_CREDENTIAL_HELPER`, and a Kata Job sets both
empty, even where the template sets them. The native and Arm scripts then run Bazel with no remote
cache, and a Kata entrypoint must do the same for an empty `MB_REMOTE_CACHE`.
`cache_credential_helper` without `remote_cache` refuses startup.
The plan asks Bazel which targets run on the native parts' platform and which of the rest run on `arm_platform`, whose default is rules_go's `@rules_go//go/toolchain:linux_arm64`; the Arm part tests on it.
Without `native_platform`, the plan's query and the native parts' tests pass no `--platforms`, so they use Bazel's default platform, the one main's full suite tests on.
Each platform must name a `platform` target: Bazel refuses a config setting such as rules_go's `@rules_go//go/platform:linux_amd64` as a platform, and the Job fails.
Each Bazel command of a plan or part Job starts Bazel's server with a 4 GiB heap, the heap main's CI gives the full CI graph: with the 1 GiB heap of the workspace's `.bazelrc`, the plan's query runs out of memory.
The plan reads each target's label from `str(target)` in its compatibility query, because cquery's `target.label` names the target an alias names: an alias runs on a part by its own label, and a part runs only targets that the plan's queries listed.
For each build-service push, `GET /api/v2/merge-bot/staging` returns the journaled Jobs, their accepted evidence and the verdict's `recorded_at` time.

`merge_bot_merges` is the merge journal, with a row for each unit the bot lands, a pull request or
a GitHub stack's unit. The bot writes the row before it posts `merge-bot` success on the unit's
heads or when it finds the unit merged. A `drained` row holds neither staging nor layers.
A unit's row holds its staging, its action (`merge`, `success_posted`, `failure_posted` or
`found_done`), and the commit main stood at when the bot read it before its post (`main_before`).
The first layer's squash builds on that commit, or, where another merge moved `main` after that
read, on a later commit of `main`; `merge-bot-check writer` checks the same rule.
Its layers are ordered bottom first with each tested head, squash commit and time it landed.
The row also holds the refusal's kind and words, the stack merge request, and the times of its
intent, success post, merge confirmation, refusal and failure post.
Migrations document their own tables and columns in SQL headers.
The loop reads the staging it just advanced by repository and staging id, not by sorting
completed history. Ref retention walks a partial index of ended stagings with undeleted refs,
ordered by repository, ending time and id.

All four routes are read-only with respect to GitHub. Their `repo` is `owner/name`; `day` is a real
UTC date in `YYYY-MM-DD` form.
The [HTTP API reference](/legion/dispatch/reference/api/) describes each operation and its response.

- `GET /api/v2/merge-bot/groups` reads proposals on that day, oldest first, including N and fixed
  reasons for omitted pull requests. For `stack_not_proven`, `own_readiness` gives `ready` or a
  readiness reason such as `ci_ok_not_passed`. Older rows omit the field. Issue rank and check
  details require access to the linked project.
- `GET /api/v2/merge-bot/shadow` compares proposals with actual merge-group runs and queue reads.
  A run's cause comes from its run-cause record. Agreement needs the same base and ordered member
  heads. Missing membership, entry evidence or tests does not imply agreement. A reader who does not
  see every project reads no test name there: no record proves which pull requests a run tested.
  Both `/groups` and `/shadow` return HTTP 410 `MERGE_BOT_DAY_NOT_KEPT` for a UTC day wholly before the
  cutoff.
- `GET /api/internal/merge-bot/first-readiness`, for `merge-bot-check` alone, reads retained
  first-readiness evidence in `repo` for 1 to 100 comma-separated pull request `numbers`; both keys
  are required. The answer is `{items, total, next}`: one item for each requested pull request with
  a record, and `next` is always null. Ranks follow the same visibility as the day routes.
- `GET /api/internal/merge-bot/state`, for `merge-bot-check` alone, reads what the merge bot held
  in `repo` at `at`, an RFC 3339 time (both keys required): the first group's pass time, the
  proposal at that time and the stagings in progress. A time before the cutoff returns HTTP 410
  `MERGE_BOT_DAY_NOT_KEPT`.
- `GET /api/v2/merge-bot/staging` reads stagings started on that day, including later pushes and
  terminal updates; with `by=ended` it reads instead the stagings that ended on that day, whatever
  day they started. It returns an empty list when none started (or ended). Departure test details
  and comment links for an issue require access to that issue's project, even if the pull request
  claimed another issue when staging began. This does not redact retry target or key fields. The operator's
  `dispatch merge-bot-staging --repo acme/widgets --day 2026-12-07 --json` prints the wire answer.
- `GET /api/v2/merge-bot/journal` reads the merge journal: each row written, posted, confirmed,
  refused or whose failure was posted on that day, or a layer of which landed that day, and each
  unit row open at that day's start (written before it, and neither confirmed nor its failure
  posted before it), oldest written first. A unit row is thus in the answer of every day from its
  write to its confirmation or failure post. An entry names its `id` (the row's id, the same on
  each day that lists it), its `staging` (empty for a `drained` row), its `drain_id` (the drain id of a `drained` row, only
  where the read adds `drain_ids=true`, and never on another row), its `action`, `main_before`
  (the commit the bot read before its post), `layers` (each layer bottom first: `number`, tested
  `head`, `commit`, its squash commit, and `landed_at`, when it merged: GitHub's `merged_at`, or
  the committer date of the squash commit the bot's own merge call made, which GitHub sets when it
  makes that commit, up to a second before the pull request's `merged_at`),
  `refused_kind` (the [HTTP API reference](/legion/dispatch/reference/api/) says
  what each kind, and an empty one, means), `refused_reason` (the refusal's words, or a fixed
  sentence for a reader who does not see one of the layers' pull requests),
  `intended_at` (when the bot wrote the row, before its post), `posted_at`, `confirmed_at`,
  `refused_at` (when the bot first recorded the refusal) and `failure_posted_at` (when it first
  recorded `merge-bot` failure posted on each head that did not merge). A layer's `commit` is empty
  and its `landed_at` null until the bot records its merge, as it confirms the row or posts its
  failure, also for a layer GitHub already merged. A row the bot wrote by the day GitHub merged a
  layer is in that day's answer, as a row written that day or open at its start; a row the bot
  wrote later, finding the merge done, is in
  it once the bot records the layer's `landed_at`. A
  time a release before it did not record is null, also once this release records the same refusal
  again. A Dispatch without merge bot records answers 404 `FEATURE_OFF`.

A staging's members are historical membership, not a claim that those heads remain ready now.
A current acceptance refusal appears in the group's `left_out`; it does not fabricate a historical
staging departure. A stored notice claim likewise does not prove comment delivery.

The merge window journals each event that can change a pull request's verdict in a repository it
serves (`merge_window_events`), at the event's own time. For a GitHub event that is GitHub's time:
a pull request event's `updated_at`, a default-branch push's `pushed_at`, the `submitted_at` of an
approval and of a review that asks for changes (kind `changes_requested`), a check run's
`completed_at`, and a queue entry's or exit's time in the pull request's timeline. A dismissal, a
queue entry or exit whose time Dispatch could not read, a default-branch push whose listener forwarded no `pushed_at`, and a check run for which the CI record gives no completion time take the time Dispatch recorded them. A change of rank, issue link, result,
design gate or bot group takes Dispatch's time; a write of an issue's plan or of a run of one of
its acceptance steps is a change of result. Each pass that judges the repository fills the rows
recorded before its snapshot with its verdict (`held`, `free` or `unread`, or empty where it did not judge that head), the holders it names
and the time it decided, and every Dispatch process whose roles include `worker` deletes the rows
older than 30 days.
`GET /api/v2/merge-window/decisions?repo=owner/name&day=YYYY-MM-DD` reads that UTC day's rows,
oldest first. Its `repository_reads` member holds three times of the window's reads of that repository, whatever day
is asked: `read_at`, up to when its facts are current, by a read from GitHub or by the events that
GitHub sent; `complete_read_at`, when the newest whole read began; and
`github_readiness_complete_at`, when the newest sweep of the open pull requests' readiness that
ended its full read began. Either read can have left single pull requests or checks unread. A change of an issue's design gates appends no Dispatch event, so
`design_gate_changes` records it, and `GET /api/v2/design-gate-changes?day=YYYY-MM-DD` reads that
UTC day's changes of the issues the caller may see, oldest first. A write of a plan or of an
acceptance run appends none either: `GET /api/v2/workflow-changes?day=YYYY-MM-DD` reads each such
write of that UTC day, its node, `plan` or `acceptance`, its issue and the time Dispatch stamped
it with, for the issues the caller may see, oldest first. These routes write nothing.

In a repository of `DISPATCH_MERGE_WINDOW_CI_GATE`, the window journals each write of
`merge-window:held` (`merge_window_label_writes`): the pull request, the head it judged, `add` or
`remove`, its time and its outcome (`written`; `absent` for a removal of a label the pull request
did not hold; `failed` for a write GitHub refused or one never sent; or `unknown` for one with no
answer that tells whether it landed). A write whose journal insert fails is logged and has no row.
The next pass sends again each label a failed write, or one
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

`merge-bot-check --help` lists its subcommands. Each subcommand's `--help` describes its
inputs, evidence and refusal rules. Exit statuses are 0 PASS, 1 FAIL, 2 invalid arguments and
3 UNKNOWN for evidence that is unreadable, empty, incomplete or cannot settle the answer. `--from-file` reads recorded JSON and `--record`
retains the collected evidence, including an unsuccessful check.

- `required-set` checks the selected ruleset, the rules GitHub applies to the selected branch,
  and the workflow file at that branch. For a live read, pass `--repo`, `--profile`, `--before`,
  `--workflow`, `--ci-app-id` and `--merge-bot-app-id`. `--branch` defaults to the repository's
  default branch, and `--ruleset-id` defaults to the ID in the before record.
  The summary and recording use GitHub's canonical repository name and identify the expected App IDs.
  Replay returns UNKNOWN for missing or inconsistent identity evidence, ambiguous keys,
  unknown keys in the recording envelope, target, or workflow descriptor, and conflicting target flags.
  GitHub can add fields to its responses. Each saved branch response names the repository and
  branch from its request. The saved workflow also names its repository and branch.
  The before and current snapshots must name the selected ruleset ID and target `branch`.
  A repository-owned ruleset observation must corroborate the exact repository.
  Organization sources corroborate the owner alone, and enterprise sources cannot corroborate
  the repository. Capture complete evidence with `--record` if a recording lacks these fields.
  `cutover` checks that the write replaced `ci` with `merge-bot` and that the workflow's push trigger
  for `automation/merge-bot/**` stays. `trigger-removed` checks the same
  change, with no push trigger. `cutover-rollback`: the write replaced `merge-bot` with `ci`, and
  the trigger stays. `cutover-rollback-unwritten`: no write; the ruleset must equal the
  `--before` record, which must have been taken (`--before-taken`) no later than the rollback
  started (`--rollback-started`). Each profile may also require `Dispatch verification` from the
  App that `DISPATCH_APP_ID` names, which the record keeps; any other check fails. `--before` is
  the ruleset's JSON taken before the write. Its required checks must be the profile's starting
  set, and the ruleset's must be that set with the one change. Its name, target, enforcement,
  conditions, bypass list, rules and each rule's parameters must equal the ruleset's. Every rule
  GitHub applies to the branch must come from the selected ruleset and equal its rules.
  The ruleset must require one approving review with or without
  `Dispatch verification`, or zero approving reviews with `Dispatch verification`.
  With zero approving reviews, both the ruleset and the rules GitHub applies to the branch
  must require the check from the App that `DISPATCH_APP_ID` names.
  The `pull_request` rule must require code-owner review in either case.
  `require_code_owner_review: false` fails; a missing setting gives UNKNOWN.
  The check also requires that the ruleset's bypass list hold exactly one entry, the repository
  Admin role in bypass mode `always`. It checks for `deletion`, `non_fast_forward` and linear
  history rules, squash-only merges, no approval of the last push, no
  strict up-to-date policy, no `merge_queue` or `workflows` rule, and no required status checks
  from classic branch protection. It verifies the selected workflow by its Git blob hash. The
  workflow must trigger on pull requests and, under every profile but `trigger-removed`, on
  pushes to `automation/merge-bot/**` alone, and
  the bot accepts either `ci` alone or `ci` with precisely the two pull-request helpers.
  GitHub lists skipped jobs. On a staging push, both helpers must be complete, skipped, without steps
  and on the same commit as `ci`. A successful run with the helpers needs complete build and test records.
  The current workflow runs `ci` on every staging push and on pull requests that are
  not drafts. A draft's skipped `ci` job carries no check named `ci`, since GitHub evaluates the
  job's name expression only when the job runs. A draft's event also starts `prepare-packages`, which
  reads whether the pull request is ready now at the run's head; when it is, `ci` tests the head.
  GitHub can start a draft event's run after the run of "ready for review" at the same head, and a
  required check counts only the newest run of its workflow at a head, so a run that skips on the
  event's draft flag alone hides the ready run's `ci`. The check refuses a `ci` job
  that could pass a skipped run as `ci`, or never start at a staging push or a head of a pull request
  that is not a draft. It accepts `ci` alone under the prescribed draft condition and job name, or
  unconditional, and `ci` with the helpers only under the condition and name that read
  `prepare-packages`' answer. It compares only job conditions and names: it does not read the
  steps that give that answer, so a pass does not show that a late draft run starts `ci`.
  The draft condition under the name `ci` fails, as do `pull_request` types that leave out
  `opened`, `synchronize` or `reopened`, or `ready_for_review` for the job that skips drafts.
  `ci` must run for every pull request into the selected branch, so any branch or path filter
  on the `pull_request` trigger fails.
- `staging` checks the bound ref and commit, attempt-1 jobs and shared-cache evidence of a
  GitHub Actions staging push.
- `github-stack` changes a separately named scratch repository to test how the bot lands a group of
  one plain pull request and a native stack. An agent profile's token of an App other than App
  5341240 opens the pull requests, App 5341240 approves each one at its tested head through its
  `GITHUB_LEGION_REVIEWER` profile, and App 5341240 puts `merge-bot` on the plain pull request's
  head before its squash merge, then on every layer's head before one squash `merge-async` call on
  the top layer, each post after a read of `main`. It reads the three tokens from `GH_AUTHOR_TOKEN`,
  `GH_REVIEWER_TOKEN` and `GH_TOKEN`, never from a flag. It also needs GitHub to refuse three negative
  cases on their own stacks: no merge method (or a merge that leaves no merge commit), a lower layer without `merge-bot`, and a top head
  moved after its test, which the pinned `sha` must refuse. `main`'s rules must hold exactly one
  approving review with a code owner's review, as ruleset 12331919 does; other rules refuse the run
  before its first write, and so does a CODEOWNERS GitHub applies that gives any of its files a code
  owner, or cannot be read: an App's approval cannot be a code owner's. It also refuses
  before its first write unless `GH_TOKEN` reads `current_user_can_bypass` `never` on each ruleset
  that applies `main`'s linear-history, `pull_request` or required-check rule: a bot token that may
  bypass a ruleset merges past its rules. One of `--no-merge-method`, `--lower-unposted`,
  `--moved-layer` and `--wrong-staging` plants that fault in a live run's group instead, and the
  check must then fail. It refuses the production repository by name or by GitHub's id, any `--repo`
  that GitHub answers under another name, and any write that GitHub redirects. Never use this check
  as a read-only production query.
- `writer` checks that every commit of `main`'s first-parent history that landed on a UTC day (by the update of `main`
  that brought it, as main's activity log records it, not by its committer date or its pull
  request's `merged_at`) is the squash commit of a layer of a journal row the bot
  counts as its merge, merged by `legion-implementer[bot]` at the tested head on the commit main
  held at the row's write (a higher layer: on the squash commit of the layer below), with the bot's `merge-bot` success standing there; that no `merge-bot`
  run GitHub lets through stands at the day's end on the head of a pull request open when the check runs, or one in the day's journal, that the bot was not merging; and checks the
  bypass list as `required-set` does. It reads `main` with git at `--main-ref`, fetched after the
  day, which GitHub's `main` must hold.
- `goal` checks group timing, cancellations and new failures on exact landed trees. It reads a
  target that failed to build for a fault of the build service as unread, since the landed record
  holds no member change to show that no member reaches it.
- `verdict-time` checks that Dispatch decides each event that can change a verdict within 30
  seconds at the 95th percentile, reading each event from GitHub or Dispatch, not the journal.
  A live run needs `--source-manifest <file>`, a separate capture of all source events for the
  repository and UTC day. Without that capture, or if the credited pull request list changes
  between pages, the check reports UNKNOWN. A captured event missing from the checker's timing
  inputs fails the check, unless something else makes it UNKNOWN. While Dispatch writes
  `merge-window:held`, it also checks that label, or the App's repair of it, for every decision,
  unchanged verdicts included.

`dispatch merge-bot-shadow` and `dispatch merge-bot-staging` read one repository and UTC day.
Their `--json` option prints the complete wire record. These commands write nothing to GitHub.
