# merge-bot-check

Run from `packages/envoy`.

```sh
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json --run "$run" --sha "$staged_sha"
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before ruleset-before.json --workflow .github/workflows/verify.yml \
  --ci-app-id CI_APP_ID --merge-bot-app-id MERGE_BOT_APP_ID
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --repo OWNER/REPO --day "$day" --check-name "$check" --record private-names.json
go run ./cmd/merge-bot-check goal --repo OWNER/REPO --from "$cutover" --days 7 \
  --actions-config actions.json --main-record-workflow .github/workflows/publish-record.yml \
  --main-cache-workflow trunk-tests.yml --main-cache-job "Verify trunk"
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --repo OWNER/REPO --actions-config actions.json \
  --ref-prefix automation/merge-bot/ --since "$window_start" --until "$window_end"
```

These commands only read. `required-set` requires `--repo owner/name` for a live read.
The other commands default to `cybermonklabs/legion` and accept `--repo` to select another repository.
GitHub reads use `GH_TOKEN` when set.
`--github-api` changes the API base URL, including for local process checks.
Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Supply `--actions-config` to `staging`, `cause`, `untouched` and `goal` for live reads.
Use the Actions settings in effect for the runs being audited.
`workflow` is the filename under `.github/workflows/`, such as `verify.yml`.
The JSON file also takes `verdictJob`, `singleJob`, `exemptJob`, `reportJob`, `failedTargetsStep` and `buildStep` as display names, and `setupSteps` and `singleSetupSteps` as arrays of display names.
A run that lists the job named `singleJob` exactly once and no job named `verdictJob` is a one-job run, and that job is its work job. `reportJob` is the one job the pull-request workflow may hold beside it, which a staging run may list once and which gives no verdict; a failure of a job beside the work job fails the run, and its evidence is missing. When `singleJob` and `verdictJob` name the same job, a run that lists that job alone is a one-job run, and a run that lists other jobs too is a split run.

New records keep their selectors.
For older records, use the same selector flags with `--from-file`.
In a staging window, `buildStep` supplies the work step. Use `--build-step` for a historical record when neither the record nor the configuration names it.
For `goal`, `--main-record-workflow` identifies the publisher of the main records.
`--main-cache-workflow` and `--main-cache-job` identify the workflow and job that publish main-branch Bazel evidence for a failed single staging job.
Pass the single job's display name if it publishes `bazel-bep`; main's run must list that job once, and other jobs beside it publish no evidence.
For matrix jobs named `<job> (<part>)` that publish `bazel-bep-<part>`, pass the display name before the part suffix.
For `private-names`, `--check-name` is the exact name used in Dispatch omissions and GitHub check runs.
Replay reports UNKNOWN when a supplied selector conflicts with the recording or necessary evidence is unreadable.

Use `merge-bot-check --help` to list the checks. Use
`merge-bot-check <subcommand> --help` for its purpose, evidence, exits and flags.
Both help forms accept `-h` and exit successfully without reading an API.

- `staging` checks a `push` run of the workflow named in `--actions-config` on
  `automation/merge-bot/<staging>/<n>` at the staged commit.
  The run's `actor` and attempt 1's `triggering_actor` must each be App 5341240's bot user,
  `legion-implementer[bot]` with id 343353655. Any other identity fails. A missing or unreadable
  identity gives UNKNOWN. The run and the job named by `singleJob` for a one-job run or by
  `verdictJob` for a split run must pass. `--forbid-job pr-title` applies the historical title-check
  exclusion. A decorated variant of the configured verdict or exempt job with a `(dispatch)` or
  `(staging)` suffix also fails when that variant is not itself a configured selector.
  For a one-job run, the check reads the root `bep.json` in `bazel-bep`. For a split run,
  it reads each `bazel-bep-<job>-<leg>` artifact's `ordinary/bep.json` or `empty-part` marker.
  Each artifact must name this run and head, and the run must have no later attempt that could replace the evidence.
  Missing, incomplete or replaced evidence gives UNKNOWN. Each Bazel invocation must name
  a remote cache and enable `--remote_upload_local_results`. Disabled cache reads or test-result
  reuse fail the check. The record keeps only the cache endpoint's scheme and host.
  The checker downloads each archive to a temporary file that it unlinks at once, and reads
  only the evidence entry. An archive over 2 GiB is UNKNOWN.
  Without `--sha`, it finds the staging whose push names the run.
- `required-set` checks the selected ruleset, the rules GitHub applies to the selected branch,
  and the workflow file named by `--workflow`, a `.yml` or `.yaml` file directly under `.github/workflows/`.
  `--branch` defaults to the GitHub repository's default branch.
  `--ruleset-id` defaults to the `id` in the `--before` ruleset JSON.
  `--ci-app-id` and `--merge-bot-app-id` give the expected GitHub App IDs for `ci` and `merge-bot`.
  The summary names GitHub's canonical repository, the branch, ruleset, workflow and expected App IDs.
  The audit fails if GitHub returns no active rules for the branch or returns rules from any other ruleset.
  A profile names the one change the write made and whether the workflow has a staging push trigger.

  For Legion, run the audit with these inputs and the appropriate profile and before record.

  ```sh
  go run ./cmd/merge-bot-check required-set --repo cybermonklabs/legion --profile cutover \
    --before ruleset-before.json --ruleset-id 12331919 --branch main \
    --workflow .github/workflows/ci.yaml --ci-app-id 15368 --merge-bot-app-id 5341240
  ```

  - `cutover`: the write replaced `ci` with `merge-bot`, and the push trigger
    for `automation/merge-bot/**` stays. It holds from the cutover's one write until the trigger's removal merges.
  - `trigger-removed`: the same change, and no push trigger.
  - `cutover-rollback`: the write replaced `merge-bot` with `ci`, and the push trigger stays.
    A rollback after the cutover's write uses it, with the record taken before the rollback's write.
  - `cutover-rollback-unwritten`: no write, for a rollback before the cutover's write.
    The ruleset requires `ci`, the push trigger stays, and the ruleset equals the `--before` record. GitHub's
    `updated_at` is not later than the record's. `--before-taken` and `--rollback-started` give
    when the record was taken and when the rollback started; a record taken after the rollback
    started fails.

  Every profile may also require `Dispatch verification` from the App that `DISPATCH_APP_ID`
  names. The record keeps that App (`dispatch_app_id`), and a read that requires the check while
  `DISPATCH_APP_ID` is unset gives UNKNOWN. Any other required check fails, as does a check
  pinned to the wrong App or no App. Missing enforcement, rules or required checks give UNKNOWN.
  `--before` names GitHub's JSON of the ruleset taken before the write
  (`gh api repos/OWNER/REPO/rulesets/RULESET_ID`). Its required checks must be the profile's
  starting set, `ci` or `merge-bot` under `cutover-rollback`, with `Dispatch verification` allowed.
  A missing or empty required-check list gives UNKNOWN.
  The ruleset's required checks must be exactly that set with the profile's one change,
  so a write that also drops or adds `Dispatch verification` fails. The record's name, target,
  enforcement, conditions and `bypass_actors` must equal the ruleset's, as must each rule
  and its parameters. An absent or empty required field on both sides of a comparison gives
  UNKNOWN and names the field. An unreadable record, or an unread `updated_at` or time,
  gives UNKNOWN. The record keeps the profile, before record, times, Dispatch App and audit
  inputs. `--from-file` can replay it without querying GitHub.
  The audit checks that the before record holds the selected ruleset ID.
  If supplied alongside `--from-file`, `--repo` must match the recorded repository.
  The ruleset must hold no `merge_queue` rule, set
  `strict_required_status_checks_policy` to false, keep its `deletion`, `non_fast_forward` and
  `required_linear_history` rules, and allow squash alone in its `pull_request`
  rule's `allowed_merge_methods`. The ruleset must require one approving review
  with or without `Dispatch verification`, or zero approving reviews with
  `Dispatch verification`. With zero approving reviews, both the ruleset and the
  rules GitHub applies to the selected branch must require the check from the App `DISPATCH_APP_ID` names.
  The `pull_request` rule must set `require_code_owner_review` to true even
  when it requires zero approving reviews, and `require_last_push_approval` to false. A missing
  `pull_request` rule or an explicit false code-owner review fails. A record that lacks the
  policy, the merge methods, the review count, the code-owner review setting or the last-push
  setting gives UNKNOWN. The
  ruleset's `bypass_actors` must hold exactly one entry: `actor_type`
  `RepositoryRole`, `actor_id` 5 (the repository Admin role) and `bypass_mode`
  `always`. A second entry or any other actor type, ID, or mode fails.
  A missing or empty bypass list gives UNKNOWN. Every rule GitHub applies to the branch
  (`GET /repos/{repo}/rules/branches/{branch}`, every active ruleset at any level) must come from
  the selected ruleset, and they must be exactly its rules, each with its parameters. A rule
  from any other ruleset fails, as does a `merge_queue` or `workflows` rule. The audit reads
  classic branch protection (`GET /repos/{repo}/branches/{branch}/protection`) and
  fails any active required status check there. A 404 `Branch not protected` gives UNKNOWN
  if it also contains `enabled: true` or a `required_status_checks` object.
  An HTTP 200 protection object with `enabled: false` disables any checks still listed there.
  For an HTTP 200 protection object without a check object, the recording saves
  `required_status_checks: null`. An active check object must contain both `contexts` and
  `checks` and name at least one check. Other response forms and repeated JSON keys give
  UNKNOWN. The audit still prints its summary and the findings from the other checks when
  it cannot read protection for the bound branch. GitHub sends `bypass_actors`
  only to a caller with write access to the ruleset, and classic protection
  only to a token that may read it, so the cutover's reading needs such a
  token. The pull-request workflow must trigger on `pull_request`, and, under every profile but
  `trigger-removed`, on pushes to `automation/merge-bot/**`, with `automation/merge-bot/**` among
  the push trigger's `branches` and no other filter beside `branches`; under
  `trigger-removed` any push trigger fails. The merge bot tests a group by pushing it to
  `automation/merge-bot/<staging>/<n>` and judging that push's run, so a workflow whose push
  trigger does not name that pattern fails, and so does a tag or path filter beside the branches.
  A branch beside `automation/merge-bot/**`, such as `main`, passes. The branches are read in
  GitHub's order, where the last pattern that matches a ref decides: an exclusion that takes a
  staging push back fails, and an exclusion of other refs, or one a later pattern undoes, passes.
  Each pattern is read against several staging refs, two stagings with a first push and a later
  one of each, where `*` matches no `/`, `**` matches any characters, and `?` and `+` repeat the
  character before them: an exclusion that takes only some of them back fails, and a pattern this
  check cannot read fails as an exclusion. Other jobs
  may not run beside `ci`: a staging push's run lists `ci`, and the job `--report-job` names
  under the name GitHub lists, which is a job's `name` where it has one and its key where it has
  none, and no other job, since GitHub lists a job its condition skips too. A matrix on that job
  fails, since GitHub lists one job for each entry. `--report-job` may not name `ci`. The bot reads `ci` among a
  staging run's jobs and counts a failure of another job as missing evidence. A workflow with no
  `ci` job fails, and so does another job that takes the check name `ci`, since its run would
  list `ci` twice. `ci` waits for no job and runs on every staging push and every pull
  request that is not a draft, at each of its heads:
  - Under the name `ci`, or with no name, it has no `if`. Its `pull_request` trigger's `types`
    include `opened`, `synchronize` and `reopened`, GitHub's default when `types` is left out.
  - To skip a draft, it must use the name
    `${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}`,
    which GitHub evaluates only when the job runs, with
    `if: github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft`.
    Its `types` also include `ready_for_review`, since a draft marked ready with no new commit
    starts only a `ready_for_review` run.

  Any other `if` fails. GitHub reports a skipped job as a passing check, so the draft `if`
  under the name `ci` fails, and so does the draft name with any other `if`. Other types
  beside the required ones pass.

  A `pull_request` filter applies to the whole workflow, and `ci` must run for every pull
  request into the selected branch, so the trigger takes no branch or path filter.
  Any `branches`, `branches-ignore`, `paths` or `paths-ignore` filter fails, including an empty list.
  The check does not read filter patterns. A `pull_request` trigger or `types` the check cannot
  read gives UNKNOWN, and so does any other key under the trigger.
  The check resolves YAML aliases. The workflow's path and ref must match the selected file and
  branch, and its text must match its Git blob hash. Missing or conflicting workflow evidence
  and unreadable YAML give UNKNOWN.
- `staging --ref-prefix <prefix> --since <time> --until <time>` judges a window of the GitHub
  tester instead of one run. It refuses `--run` and `--sha`, and needs `--since` before
  `--until`, each RFC 3339, and a prefix that ends in `/`. It lists the pushes from GitHub's
  repository activity (`GET /repos/{repo}/activity`, newest first, followed by its `Link` cursor
  until an entry older than `--since`), independently of the journal: each `push`, `force_push`
  or `branch_creation` of a ref under `refs/heads/<prefix>` timed from `--since` through
  `--until`. A recorded push outside that population fails. For each push it reads the runs of
  every workflow on that branch at that commit (`GET /repos/{repo}/actions/runs?branch=&head_sha=`)
  with their `total_count`. For the configured workflow it reads attempt-1 jobs with their steps
  and `total_count`, and the run's `bazel-bep` artifact, both `bep.json` and, where the test invocation followed a separate
  build invocation, `build.json`. It reads the bot's journal (`GET /api/v2/merge-bot/staging`)
  for each UTC day from the day before `--since` through the day of `--until`.
  The window fails when it holds no push, when a push started zero or multiple runs of the
  configured workflow or a run of another workflow, or when the push moved its ref to another
  commit than its staging's. A run of the configured workflow fails the check when it tests
  another commit, has an event other than `push`, has an actor other than the bot user, or does
  not list the configured `singleJob` exactly once, or lists the configured `verdictJob`.
  A staging run lists the configured `singleJob`, and may list the job `reportJob` names, which
  the publisher adds to the pull-request workflow and which GitHub lists even where its condition
  skips it. It lists no other job, and a run that lists one fails, a second job of that name
  too. The verdict is the single job's. A run that failed in the report job alone lands the
  staging, with the verdict `lands`, as the bot judges it: the report job publishes results and
  tests nothing of the group. A run that failed in any other job, beside the report job or not,
  is red, and a staging recorded `passed` or not `lands` for a run that failed in the report job
  alone fails the check. The run's own conclusion, which GitHub takes from every job, is still
  read, as the bot reads it. It also fails when a run ended and no
  journal staging pushed its ref; and when the journal names another run for a push, or no run
  for the push a staging ended on. The stagings of the window are those with activity in it:
  they started in it, or a push of them was intended or sent in it, also a first push still
  pending at `--until` of a staging that started before `--since`. Each must have settled by
  `--until`: a verdict and an `ended_at` no later than `--until`, and no push after it, as a
  window that ends at the cutover needs while a GitHub staging or its restart is in flight.
  The run of a staging's last push is its evidence when the verdict is one a run gives: `passed`
  needs the configured single job's success, no failed or cancelled job beside it that is not
  exempt, and a completed run that concluded `success`. `lands`, `leaves`, `splits`
  and `unknown` (a failed run whose evidence names no member, or is incomplete) need a failure of
  the single job, of a job beside it that is not exempt, or of the completed run (`failure`,
  `timed_out`, `startup_failure`, `action_required`, `stale` or an unknown conclusion). A job that
  reaches its time limit ends `cancelled`, and the bot reads its check-run annotations to tell a
  timeout from another cancellation; the record holds no annotations. So the verdict is UNKNOWN
  where a cancelled job decides it: a `passed` verdict beside a cancelled exempt job, a verdict
  that is not `passed` on a run with a cancelled job that is not exempt and no timed-out job that
  is not exempt, or such a verdict with no failure beside a cancelled exempt job. The other verdicts,
  `cancelled_three_times`, `conflict`, `build_changed`, `not_ready`, `stalled` and
  `retry_unproven`, end a staging on a cause, and the check compares no run with them. An evidence
  run with no `bazel-bep` artifact of that run and commit fails. So does any ended run whose
  configured work step concluded `success` or `failure` with no such artifact, also where the
  journal records it lost: a later push of the same staging has the reason `outside_cancel` or
  `retry`. A lost run with no artifact passes only where the attempt-1 record of its single job shows why:
  a step before the configured work step failed, the job was cancelled, or it failed with no failed
  step, the lost runner. Each Bazel invocation in a run's `bazel-bep` must use the shared cache, as
  above. The artifact must hold the build invocation before the test. Where the configured work
  step succeeded, the artifact must hold the test invocation too. A red run's artifact may
  hold the build invocation alone. UNKNOWN: a read that fails; a record whose activity, runs,
  jobs or journal were not read; an activity read that ended before `--since`; a journal push
  under the prefix sent inside the window that the activity read does not list; a journal row
  with no list of pushes, or with a verdict a run gives and no push; a verdict the check does not
  know; a run list or a job list shorter than its `total_count`, or with no `total_count`; a run
  that has not completed or records no status; a job with no status; a run with no artifact whose
  jobs hold no steps, a job record missing the configured work step, a `bazel-bep` artifact with no
  build invocation or with no test invocation where that step succeeded, and a run whose latest attempt is not 1, since the check reads
  attempt 1's jobs. Window mode does not test that a BEP stream ran to its end; it reads each
  invocation's command options.
  `--record` writes a window record with `ref_prefix`, which `--from-file` tells from a run record.
- `writer` checks that the merge bot made every merge of a UTC day into `main`, as its journal
  (`GET /api/v2/merge-bot/journal`) records it. Run it soon after the day, from a checkout whose
  `--main-ref` (default `origin/main`) was fetched after the day's end. It reads that ref's whole
  first-parent history with git and places each commit by when it landed on `main`: when the
  update of `main` that brought it happened, as `main`'s activity log records it
  (`GET /repos/{repo}/activity?ref=refs/heads/main`, newest first, followed by its cursor only to
  the GitHub API the reading was given). An update brings each first-parent commit from its
  `after` down to its `before`; a force push, whose `before` is not below its `after`, brings the
  commits from its `after` down to the merge base GitHub's compare gives for its `before` and
  `after` (`GET /repos/{repo}/compare/{before}...{after}`, a read error where GitHub no longer
  holds `before`), so a rewind to a commit `main` held before brings nothing; the update that created `main`, from the all-zero commit, brings its `after` and every commit below it, with no compare. Committer dates are out of order
  on `main`, because the merge queue committed a group before `main` moved to it, and GitHub
  stamps a pull request's `merged_at` up to a second after `main` moved, so no rule reads either
  to place a commit; a direct push after midnight counts on its own day only. The pull request
  GitHub merged as each commit (`GET /repos/{repo}/commits/{sha}/pulls`, then the pull request
  for its `merged_by`) names who merged it. The walk goes down from the tip to the first commit
  that landed before the day and before every row's write, and stops sooner at a commit that
  nothing in the log, read to its end, dates. Each commit on the way costs one or two GitHub
  calls, so a reading long after the day costs more; a `--main-ref` just past the day's end
  bounds it. A tip that is not GitHub's `main` must be on it (GitHub's `compare` gives `ahead` or
  `identical`) and must have landed after the day's end; otherwise the day is UNKNOWN. A commit
  no update in the activity log brought, an unread log, or a shallow checkout (a read error)
  gives UNKNOWN.

  The rows are the day's journal: the route lists a row on each UTC day of its `intended_at`,
  `posted_at` or `confirmed_at`, and of any layer's `landed_at`, and on each day it is open at the
  start, a unit row written before the day that the bot had neither confirmed nor posted failure
  for by then. So a landing in flight for the whole day is in the answer. A row an older release
  wrote holds no `failure_posted_at` or `landed_at`, so it is missing from a day
  that only those times would name: a later day on which a layer of a row whose failure it posted
  merged, or the merge day of a row it found merged and wrote afterwards. A layer of such a row
  then fails as having no journal row. Run the release that writes these times before the bot
  lands anything. Each commit that
  landed on the day must be the squash commit of a layer of one row, merged by
  `legion-implementer[bot]` with id 343353655 at the head its group tested. A row's merged layers
  must be a run from its lowest layer, each held to the
  bot's own merge: on `main_before` or the layer below, with the success that let it merge. A
  confirmed row's layers count as the bot's merges, and so does the merged run of a row whose
  failure the bot posted or whose merge GitHub refused (a stack whose merge GitHub failed after
  its lower layers merged), unless the bot refused them as merged outside its landing (its
  `refused_kind` is `merged_outside_landing`, `mergebot.RefusedMergedOutside`), which fails. A
  layer of a row the journal has not settled (no confirmation, no failure posted, not
  drained, as the bot's own `settled()` decides) that merged with nothing wrong gives UNKNOWN: the
  bot can still confirm it. `main_before` must be the commit `main` held at the row's write: it
  landed no later than the write, and nothing replaced it before. The next row must read the
  commit the bot's last merge made, unless a row that confirmed no merge or a `drained` row lies
  between them. At each merged head, the newest `merge-bot` check run of App 5341240 posted no
  later than the merge must be a success posted no earlier than the row's write, and no later run
  may replace it. GitHub stamps whole seconds, so these orders compare at the second.

  At the day's end no `merge-bot` run of App 5341240 that GitHub lets through for a required check
  (`success`, `neutral` or `skipped`) may stand on an open pull request's current head or on a
  head a row of the day names, unless that head merged by then, or a row held its landing then.
  Such a row was written before the day's end, was not confirmed before it, and posted that
  success (it started no earlier than the row's write, and no run of the App that is not a success
  came after the write and before it); and its merge was confirmed at or after the end, the head
  is a layer of its merged run that merged then, or the bot gave the merge up at or after the end.
  The bot gives a merge up when it records its refusal (`refused_at`), or its failure post where
  it records no refusal (`failure_posted_at`): a success that stands at the end on a head the bot
  gave up before the end fails, with that time. Where only a row the journal has not settled
  could hold it, or a row whose give-up time the journal does not hold (a release before those
  times wrote it) and whose success a later run replaced, the day is UNKNOWN. The ruleset's bypass
  list must pass the same rule as in `required-set`, read after everything else. Missing or null
  `bypass_actors`, an unread journal, a refusal with no `refused_kind` (an older release wrote it)
  or with a kind this check does not know, an unread check-run list or pull request, or a day with
  no commit on `main` gives UNKNOWN. The report lists each merge found done with its head, its
  parent and the time from its success to the merge. A reading lists the check runs of each open
  pull request's head, one call or more for each.
- `private-names` uses `--check-name` to audit recorded omissions against the pull request base
  at the pass and the latest scan started by that pass. A sufficiently old successful scan makes
  a main-based omission wrong. Omitting a stacked pull request for this check is also wrong.
  It judges an omission again at the next
  recorded group when the head and base stayed unchanged. Consecutive records of
  one unchanged wrongful omission count once. Passes that record no new group are
  not themselves judged; the summary counts omissions without a bounding group.
  Redacted checks and unreadable heads, pass times or base histories are UNKNOWN.
  A wrong row takes precedence over UNKNOWN in the exit
  status. Use a Dispatch token that can see every project: a narrower token
  redacts checks and cannot give a clean result.
- `goal` checks R10 over `--days` days (7) from `--from`, the cutover's time in RFC 3339
  (`2026-12-09T05:00:00Z`): the windows start at that time, not at a day boundary. A pull
  request is ready when the latest recorded group lists it as a member, leaves it out
  `beyond_size`, or leaves it out `stack_not_proven` with `own_readiness: "ready"`. A staging in
  flight also makes each of its members ready. The latest group at or before a time is, in the
  order Dispatch's own lookup orders groups, the highest of the groups whose `pass_at` is at or
  before it: the highest `judgement`, then the latest `pass_at` and the highest id, since `pass_at`
  is a pod's clock. A group with no judgement gives UNKNOWN. If no staging in flight holds the
  pull request, `fact_not_read` and `not_judged` mean its readiness is unknown. For a
  `stack_not_proven` row, apply that distinction to `own_readiness`: a failed readiness check
  means not ready, but an unread fact or an absent field means unknown. Other reasons, including
  a window wait such as `waits_for_cap`, mean not ready. A
  pull request ready at no time in the window whose readiness is unknown at one gives UNKNOWN, and
  so does one with a record of unknown readiness before its first ready record. An hourly reading
  is UNKNOWN when one of the
  top-ranked 10% whose readiness there is unknown has waited over 4 hours and none that is ready
  has; the backlog rule is UNKNOWN when the unknown readiness at the start or the end could change
  its answer. The population is every pull request ready and not merged at any time in the window
  whose merge target is `main`: its base is `main`, it is a layer of a stack whose trunk is `main`
  (GitHub's stack object on the pull request, open or not, read through GraphQL, since REST API
  version 2022-11-28 carries none), or its merge commit is on `main`'s first-parent history. A
  ready pull request whose target is another branch is listed and left out; one whose base was not
  read, or whose stack GraphQL could not answer, gives UNKNOWN. Each one's first ready record, read
  back to its creation, gives its first ready time and its delivery rank; a left-out row recorded
  before the groups read answered ranks takes the rank of the pull request's earliest record that
  has one, and the report counts those. A rank not read, redacted, never recorded, or with an issue
  and no `ranked` (the ordering inputs `mergewindow.CompareRank` reads, which the groups and staging
  reads answer) gives UNKNOWN, so use a Dispatch token that sees every project. A wait runs from the
  first ready time to GitHub's `merged_at`, or to the window's end. The check fails when the
  top-ranked 10% (rounded up, by
  `mergewindow.CompareRank`) wait over 2 hours at the median; when, at any hourly reading, the
  oldest of them ready and not merged has waited over 4 hours; when merges a day fall below the
  floor, the smaller of the week before's merges a day and the window's newly ready pull requests
  a day, which is 0 after a week before with no merges, so the floor cannot fail then; when more
  pull requests are ready and not merged at the end than at the start;
  when 20% or more of group runs are cancelled; or when a commit the bot merged adds a failed test
  not on `main`'s record. A window with no ready pull request gives UNKNOWN. The report also
  prints the median wait of the merged pull requests and the runner job-minutes of both weeks,
  from `--job-minutes-file` (below); these gate nothing.
  Merges into `main` are read from `main`'s own first-parent history, which goal reads with `git
  log --first-parent` at `--main-ref` (`origin/main` by default) in the checkout it runs in, or in
  `BUILD_WORKSPACE_DIRECTORY` under `bazel run`; fetch the ref first. A `--main-ref` that starts
  with `-` is a usage error (exit 2). A pull request merged into `main` when its merge commit
  (`merge_commit_sha`) is a first-parent commit, whatever its base, so a native stack's upper
  layer, based on the layer below, counts; it counts in the week its `merged_at` falls in. The walk
  goes down main's first-parent history from its tip, skipping each commit committed after the
  window's end, to its boundary: the first commit whose pull request
  merged before the week before's start (with a minute's slack). It ends by `merged_at`, not by
  committer date, because a merge queue can commit a group hours before `main` reaches it, up to
  43 hours on cybermonklabs/legion.
  For each first-parent commit goal reads `GET /repos/{repo}/commits/{sha}/pulls`, one core call
  each, under REST API version 2022-11-28, whose pull requests carry `merge_commit_sha`: the answer
  must name exactly one merged pull request, whose merge commit is that commit. No merged pull
  request (a direct push committed in the week before or the window), several, one whose merge
  commit is another commit or that carries no `merge_commit_sha`, or a read that failed gives
  UNKNOWN naming the commit, and the floor is not judged; the waits and the backlog, which do not
  read the count, are judged still, and the run exits 1 when one of them fails, else 3. A FAIL of
  any rule goal judged outranks an UNKNOWN in the exit status. History that cannot be read (no such ref,
  git fails), whose tip is older than the window's end, or with no boundary, as a shallow
  clone's does, gives UNKNOWN. goal records the history with each answer, so `--from-file` replays
  them.
  Merged pull requests also come from one GitHub search per day, `is:merged`, whatever their base;
  group runs come from separate push and merge-group queries per day for the configured workflow.
  A day at GitHub's 1,000-result limit gives UNKNOWN rather than a partial verdict. Each pull request the window's merged search
  lists must have a `merged_at` inside the window in its own facts, and each whose `merged_at` is
  inside it must be in the search and carry its merge commit. A first-parent commit belongs to the
  one merged pull request its commits/pulls answer names with a matching `merge_commit_sha`: another
  pull request whose `merge_commit_sha` is that commit did not merge into `main`, and the report
  lists it outside the count when its facts merge it into another branch, such as a fast-forward
  into another branch onto that commit. One whose facts merge it into `main` (base `main` or not
  read) while the answer gives its commit to another pull request gives UNKNOWN naming it. Each
  merge `main`'s history
  counts whose facts goal did not read, as the week before's, must be listed by a merged search,
  so a short or broken week-before search over merges `main` shows is never read as a floor of 0,
  while a genuinely empty week, its history empty too, keeps the floor of 0. A merge into `main` by
  its facts whose merge commit `main`'s history lacks gives UNKNOWN. A pull request merged in the
  window into another branch has no merge commit on `main`: the report lists it outside the count,
  it needs no landed evidence, and it waits no longer. A number that a merged search lists more
  than once, which a recorded file can hold, also gives UNKNOWN.
  The bot's merges are read from its merge journal (`GET /api/v2/merge-bot/journal`, one row per
  unit: its staging, action, `main_before`, the times of its intent, post and confirmation, its
  refusal, and its ordered layers, each the pull request, its tested head and its squash commit),
  over the same days as the groups and stagings, and recorded. A receipt is a confirmed row whose
  action is `success_posted` or `found_done`, the two actions the bot writes when it confirms a
  merge (`merge` is the row before the post, never confirmed): the bot's own landing of those
  layers, whatever `merged_by` reads, since a member another token merged at the tested head onto
  the commit the bot read is the bot's own merge. The receipts bind first: each pull request
  merged into `main` in the window binds to the receipt layer whose commit is its squash commit,
  at its number and merged head, and that receipt to its staging, of which it must be a member.
  A merge that matches no receipt leaves the failed-test rule when a person merged it
  (`merged_by.type` `User`), as the admin bypass is: the report names it, and it counts for the
  floor and the waits as every merge does. One that App 5341240 or another App (type `Bot`)
  merged, one whose identity or account type was not read, one that two receipts hold, and one
  whose receipt names another head or a staging the record lacks, give UNKNOWN naming it.
  `main`'s first-parent history orders a staging's merges. A group whose members all merged is held
  to the tested tree: its last commit's tree, the staging commit's tree and the tree of the
  staging's last push's run are one. That run's evidence is attempt 1 and its jobs, the attempt the
  bot judged. A later attempt can replace its artifacts and makes the failed-test rule UNKNOWN.
  A group the bot stopped part way uses that run's evidence alone. The report names its merged members.

  For a recorded one-job staging push, a failed configured work job, or a failed job beside it, makes the check fail.
  When its configured build step failed, the checker reads root `bep.json` in `bazel-bep` from the
  same run and head and reports any named targets. With both main-cache selectors, the report
  can also show the named targets on the selected main-branch workflow and job. This context
  does not decide the staging verdict.

  For a split run, the checker reads each failed work leg's `bazel-failed-<check run id>`
  artifact, omitting the configured verdict job. The complete main record selected at the last
  merge's time must contain every failed target at the same input key. Otherwise the report
  names the new failure and its staging and merged pull requests.
  Unreadable evidence leaves the week's failed-test rule UNKNOWN. The checker still reports
  the waits, the floor, the backlog and the cancellation rule.
  Every GitHub core read of the collection keeps 5,000 calls of the shared App budget for other
  sessions: once a response of GitHub's core budget, whose `X-RateLimit-Resource` is `core` or
  absent, says 5,000 calls or fewer remain, the next read waits until a second after the reset that
  response names, or an hour on when it names none, and then goes on. This covers the pull-request
  facts, the run slices, the main records' publications, and each landed commit's tree, evidence
  run, jobs, artifacts and downloads. goal reads no job for the job-minutes, so a run takes minutes
  and the hold is a safety that should not trigger. A core read GitHub refuses because the budget
  is spent (403 or 429, none left) is sent again after the reset. A token whose core limit is 5,000
  an hour or less never rises above the floor, so the collection stops at once and is UNKNOWN: a
  person's token is such a token.
  `--github-token-command` gives goal its token: goal runs the command, in place of reading
  `GH_TOKEN`, for the first token, again 50 minutes after each token it gave, after each wait for
  a reset, and once on a 401, when it sends the refused request again, since a GitHub App
  installation token lasts an hour. A command that fails, or a second 401, makes the collection
  UNKNOWN, naming the command's exit. goal never logs, records or prints the token or anything
  else the command prints.
  The runner job-minutes of both weeks come from the spend dataset, not from GitHub.
  `job-minutes.sh` beside this README writes, for goal's window and the week before it, the
  distinct `ci.yaml` runs of cybermonklabs/legion and the minutes their jobs ran (a job a re-run
  copied, or one that did not run, counts nothing), and every UTC day each window touches with
  whether the dataset loaded that day whole; it lists the days itself, so a day with no load row
  reads "no load recorded". `--dataset` names the spend dataset (`<project>.agent_spend`), which the
  deployment's spend README gives, with the readers who may query it under "Who can query"; the
  script needs `bq`, `jq` and GNU `date`, and one of those readers' identities. One run scans about
  869 MB for two weeks. goal records the file `--job-minutes-file`
  names, so `--from-file` gives the same report. A week's job-minutes is UNKNOWN, naming why, when
  no file is given; when the file cannot be read, is not the script's or is for another repository;
  when it holds no window with exactly goal's times; when a day the week touches is missing from it
  or not loaded whole; or when it counts no run. A reading of cybermonklabs/legion runs with its
  GitHub App installation token:

  ```sh
  cmd/merge-bot-check/job-minutes.sh --dataset <spend dataset> --from <cutover> --days 7 > job-minutes.json
  go run ./cmd/merge-bot-check goal --repo cybermonklabs/legion --from <cutover> --days 7 \
    --actions-config actions.json --main-record-workflow .github/workflows/ci-main-record.yaml \
    --main-cache-workflow main-cache.yaml --main-cache-job main-cache \
    --job-minutes-file job-minutes.json \
    --github-token-command '<a command that prints the App installation token>' --record <file>
  ```

  The merged searches spend GitHub's search budget instead, 30 calls a minute that every session on
  the identity shares, whose calls left never hold the core reads. Each search page carries the
  search's total, so no count request is sent. A search waits for that budget's reset when the last
  search response said no call was left, and a search GitHub refuses because another session spent
  the budget is sent again after the reset.
- `verdict-time` checks that Dispatch decides each event that can change a pull request's
  verdict within 30 seconds at the 95th percentile. It reads each event of the UTC day from its
  own source: GitHub's repository activity (and a fork's, for a pull request whose head is in
  one), each pull request's issue events (a move in GitHub's merge queue is no such event),
  reviews (approvals and requests for changes) and the runs of the checks `main`'s rulesets
  required at each run's time, at the heads it held, and
  Dispatch's event log, its writes of issues' plans and acceptance runs
  (`GET /api/v2/workflow-changes`), design-gate changes and stagings by start and by end day.
  For a live run, `--source-manifest` names a JSON object with `repo` (owner/repository), `day`
  (the same UTC date), and an `events` array from an independent capture.
  Include every source event in the UTC day for every scoped pull request, including every
  label change and every event missing from the checker’s reads.
  Each event has `source` (`github` or `dispatch`), `kind`, `source_id` (the source identifier,
  or an empty string if none), `number` (the pull request number or `0` for `main_push`), `head`
  (the commit), and `at` (the source time in RFC 3339, preserving fractional seconds).
  The check prints the manifest path and the SHA-256 digest of the file it read.
  An absent, unreadable, empty, or incomplete capture gives UNKNOWN. A captured event missing
  from the timing inputs fails the check. `--record` saves the manifest with the evidence so
  `--from-file` replays it without reading the original file again.
  Each event needs a decided row in `GET /api/v2/merge-window/decisions`, joined by `source_id`
  or else by number, kind, head and time within 2 seconds, and a Dispatch row must carry
  Dispatch's time: its source's own, or for a plan or acceptance write up to 2 seconds after it,
  since the journal's trigger stamps the row a moment after the write. The check judges the label
  for each reported decision whenever the labels route answers, even when it returns no writes.
  The labels route is read every day. If it returns HTTP 404, the check reads
  [pull request #11123](https://github.com/cybermonklabs/legion/pull/11123), which adds the label
  writer: where #11123 had not merged when the day ended, no label write is judged; where it
  merged before, or closed unmerged, the day is UNKNOWN. Any other failure of the route is UNKNOWN.
  An unread source, a fork that no longer exists or a day with no event gives
  UNKNOWN, and the check reads every source whatever another's read gave, so one run names each
  source it could not read. The GitHub collector pages one list of all pull states in creation
  order. Updating or closing a pull request leaves its sort key unchanged. It reads details for up to
  eight pull requests concurrently and saves them in pull request number order. If GitHub limits
  a request, the readers pause together and retry the same request, including a continuation page.
  For an issue-scoped event, the checker reads all pull requests credited
  to the issue from `GET /api/v2/issues/{key}/pull-requests` and rewinds later credit changes to
  find which ones were credited at the event time. An external link alone does not credit a pull
  request. Each page must give the same list `revision`; missing or different revisions give
  UNKNOWN even when the count stays the same. The required
  checks are those of the version of each branch ruleset in force at a run's time. A ruleset last
  written at or before the day began is read as it stands (`GET .../rulesets/{id}`), which a
  GitHub App token may read. A ruleset written later is read from its history
  (`GET .../rulesets/{id}/history`), which GitHub keeps for 180 days and gives only to a token that
  can read the administration of the ruleset's source, the repository's or the organization's: a
  GitHub App token without it was refused (HTTP 403, 2026-12-20), and such a run reads the day as
  UNKNOWN. A ruleset read as it stands is read through the repository's endpoint, which answers an
  organization's ruleset that applies to it. A ruleset deleted since the day, or an
  organization's ruleset that no longer applies to the repository, is in no list, so the check
  cannot see it. A pattern with `**` reads as UNKNOWN, since GitHub matches it across path
  segments. A plan or acceptance write's time comes from Dispatch's process and its row's time
  from the database's clock, so a skew between them larger than the write itself reads as a row on
  another clock. The
  design-gate and workflow reads leave out projects the caller does not see, so run the check with
  a Dispatch token that sees every project: a narrower one reads a subset as the whole day.
  For each decision whose source event is in the day, the checker considers the positions allowed
  by the label timeline and decision journal. `held` needs `merge-window:held` on. `free` and
  `unread` outside a peer-read gap need it off. A decision is met if the label already matches,
  or if an App 5341240 write of the needed kind follows before the first decision on another
  head, for the opposite state, or in a peer-read gap. One write can meet multiple decisions.
  In a gap, an `unread` decision with a later `peer_read_until` needs the App to leave the label
  alone until the next decision or that deadline, whichever comes first.

  A decision passes when all allowed histories meet it and fails when all miss it. If the evidence
  permits both outcomes or contradicts itself, the decision is UNKNOWN. A person's reversal of a
  tamper before its decision and a possible late pre-gap write applied during a gap are UNKNOWN.
  Another App can make the tamper, and unreadable actor attribution can hide a person's reversal.
  A possible reversal leaves a decision unresolved when the label could match at the decision.
  A day's label check fails if any decision fails, passes if every decision passes, and is
  otherwise UNKNOWN.

  | Fact | What the checker can order | Source |
  | --- | --- | --- |
  | K1a | Assume at most 2 s of difference between the Dispatch process and PostgreSQL clocks. | Dispatch workers and PostgreSQL run on Google hosts synchronized with Network Time Protocol. Thirty-two reads bracketed the API process minus PostgreSQL difference at −1.099243 to 0.968364 s. See `mergewindow/evaluator.go:569` and `20261223225043_merge_window_labels.up.sql:10`. |
  | K1b | Assume at most 3 s of difference between GitHub and Dispatch process clocks. | Paired HTTP response times bracketed GitHub minus Dispatch at −1.999139 to 1.267854 s. These samples measure the API clocks. The historical issue-event producers and workers are covered by the assumption. |
  | K1c | Assume at most 2 s of difference between GitHub and PostgreSQL clocks. | GitHub's HTTP response time and PostgreSQL's `as_of` query in `api/v2_asks.go:575` bracketed GitHub minus PostgreSQL at −1.202320 to 0.988492 s. |
  | G1 | A GitHub event printed at second `s` happened from `s` to before `s+1 s` in GitHub time. Apply the skew bounds separately. | GitHub's issue-event `created_at`, read in `verdict_time_collect.go:179`. |
  | G2 | Use the listed order of one pull request’s issue events. The matching independent manifest covers label changes in its UTC day, allowing 3 s of clock uncertainty at each edge. Start with both label states possible, including an opposing state left by a tamper before coverage began. A named held-label event sets the state. An unnamed event can concern the held label or another label. | The full-day source manifest and the [GitHub issue events](https://docs.github.com/en/rest/issues/events#list-issue-events-for-an-issue) list. A creation timestamp, HTTP response date or later listed event cannot establish coverage. |
  | T1 | A known trigger precedes delivery. A match by verb, time and head leaves an unmatched trigger possible. A label webhook can still be pending or absent when the timing journal already associates a decision with a different source event. | `delivery/window_events.go:183` records the webhook's verb and `pull_request.updated_at`. `mergewindow/decisions.go:134` reads the rows owed a decision. |
  | D1 | A pass samples its decision time before it tries to record the verdict and sends any label requests. A row filled later records its fill time. | `mergewindow/evaluator.go:569`, `mergewindow/evaluator.go:596`, and `mergewindow/decisions.go:220`. |
  | J1 | A successful reply precedes its own journal insert. A successful request can leave the label unchanged, and one App event can match more than one request in the evidence. Only a supported link to the event gives an insert-time upper bound. | `mergewindow/ci_gate.go:243`, `mergewindow/ci_gate.go:264`, `mergewindow/ci_gate.go:272`, and `githubapp/labels.go:20`. |
  | J2 | A refused or absent write cannot be the repair. An unknown outcome leaves open whether and when GitHub applied it. An attempt can lack a journal row. | `mergewindow/ci_gate.go:247` and `mergewindow/ci_gate.go:271`. |
  | C1 | Decisions from different workers are strictly ordered by wall time only when the difference exceeds 4 s. A later sample of a different verdict or head bounds the latest possible close at that sample plus 4 s. An unchanged copy of the same gap does not establish a new decision. Pending and unread decisions leave optional closers. | `api/merge_window_decisions.go:51`, `mergewindow/decisions.go:170` and the evaluator's per-pass lease in `mergewindow/evaluator.go:134`. |
  | C2 | The decisions route selects the day before, the day and the day after by source-event time. A missing decision might still close after the subject and before its repair or gap deadline. | `verdict_time_collect.go:39` and `mergewindow/decisions.go:181`. A commit of a verdict need not fill a source row. |
  | P1 | The writer omits a request from a same-head snapshot while the process clock is before the peer-read deadline. An earlier request can still take effect during the gap. | `mergewindow/ci_gate.go:123` and `mergewindow/ci_gate.go:259`. |

  The historical clock bounds are operating assumptions. The output counts definite decisions
  that become UNKNOWN when the clocks are unordered. A journal insert with no proven event link
  supplies a diagnostic only. The check needs the manifest to cover a gap through its latest
  possible end or to show that an unmatched label state could not be repaired before a known
  closer. Those comparisons give UNKNOWN when they extend beyond the covered UTC day.
  A live recording started before one hour after the adjacent source day ends is too early to
  judge. That wait gives the source queries time to settle.

  Run the label-only measurement from `packages/envoy` with
  `go test -tags testhooks -v -run '^TestVerdictTimeLabelMeasurements$' ./cmd/merge-bot-check`.
  Set `VERDICT_TIME_RECORDINGS` to also measure each JSON recording in a local directory.
  Run `python3 cmd/merge-bot-check/testdata/verdict-time/review/plants.py` to exercise the
  historical inference mutations with Go overlays. Set `VERDICT_TIME_SIMULATIONS=10000000`
  on `TestVerdictTimeSoundness` for a larger simulation.

## Measure how the bot lands a stack

`github-stack` writes. It lands a group of one plain pull request and a native GitHub stack the
way the merge bot does, and runs three negative cases. It needs a scratch repository whose `main`
rules are those of the profile `cutover` (`--profile cutover`, the default and the one profile),
the rules legion's `main` holds from the cutover: linear history, squash as the one merge method,
no `merge_queue` rule, no requirement that branches be up to date
(`strict_required_status_checks_policy` false: the plain squash moves `main` before the stack
merges), and `merge-bot` from App 5341240 alone as the required check. GitHub sends only the
rules of an active ruleset in `main`'s rules, so a disabled or evaluate-only ruleset leaves them
unmet. Any other required check, from any App or none (`ci`, `ci-ok` or `pr-title` among them),
is not the profile's and refuses the run before its first write, as a record of it gives UNKNOWN.
Its `pull_request` rule must require exactly one approving review with a code owner's review
(`required_approving_review_count` 1 and `require_code_owner_review` true), as legion's ruleset
12331919 does: the run approves every pull request it merges, once, as App 5341240, and under a rule
that needs no approval GitHub merges without one, so a pass would not show that the approval
counts. Any other count, a rule that records none, or a rule without the code owner's review
refuses the run before its first write. Reviewers required by name (`required_reviewers`), which
the three identities cannot meet, refuse it too. A required-checks rule that records no
`strict_required_status_checks_policy` gives UNKNOWN.

The code owner's review stands only while no code owner owns the run's files, which all sit under
`merge-bot-stack-<nonce>/`. A code owner is a user or a team, never an App, so App 5341240's
approval cannot be a code owner's review, and GitHub would refuse every merge. So the run reads
CODEOWNERS at `main`'s head before its first write, from `.github/CODEOWNERS`, `CODEOWNERS` and
`docs/CODEOWNERS` in that order, and judges the first one GitHub finds, as GitHub does. A line owns
a file when it is the last line whose pattern matches that file and it names an owner; a later line
with no owner leaves the file unowned. The patterns follow gitignore's rules as GitHub keeps them:
`*` and `/` match every file, a pattern ending in `/*` matches only the files directly in its
directory, and `!`, `[ ]` and `\` are plain characters. A line that owns any of the run's files
refuses the run before its first write, naming the file and the pattern, and so does a CODEOWNERS
place it cannot read. The record keeps the read: `main`'s head, the files the run writes, and each
place's HTTP status and text. legion's `.github/CODEOWNERS` owns none of those paths.

It acts as three identities, as production's common case does, and reads each one's token from the
environment; no flag takes a token, and none reaches the record:

- `GH_AUTHOR_TOKEN`, an agent profile's token of an App other than App 5341240, opens every pull
  request: it pushes the branches and opens the pull requests and their stacks. In the deployment's
  broker, the proof App profile is such a profile, and it is behind the broker's
  proxy: its release is a placeholder, and the proxy puts the installation token in its place only
  in a request that goes through the proxy. So run the command inside the grant, targeted to the
  scratch repository:
  `agent-secrets <profile>=GH_AUTHOR_TOKEN --target owner/scratch -- go run ./cmd/merge-bot-check github-stack …`.
  That run puts the placeholder in `GH_AUTHOR_TOKEN` and points the command's `HTTPS_PROXY` at the
  proxy. The placeholder copied into `GH_AUTHOR_TOKEN` outside such a run reaches GitHub as it is,
  and GitHub refuses it.
- `GH_REVIEWER_TOKEN`, App 5341240's token from its `GITHUB_LEGION_REVIEWER` profile, approves each
  pull request. GitHub refuses an author's approval of its own pull request, and counts this one
  because App 5341240 is not the author.
- `GH_TOKEN`, App 5341240's installation token, posts `merge-bot`, commits the staging ref and
  merges.

The run refuses before any write when one of the three is empty.

```sh
go run ./cmd/merge-bot-check github-stack --repo owner/scratch --profile cutover --layers 3 --record stack.json
go run ./cmd/merge-bot-check github-stack --from-file stack.json --profile cutover --layers 3
```

The command refuses `cybermonklabs/legion` and a `--repo` left to its default before it sends a
request. Before it reads anything else, it reads the repository and refuses it when GitHub answers
it as `cybermonklabs/legion`, by full name or by id, under another name than `--repo`, or with a
default branch other than `main`: GitHub answers a renamed repository's old name with the repository
it names now, and sends writes there too. It follows no redirect of a write, since a 307 re-sends
the write, its token and its body to where it points. It then reads the rules GitHub applies to
`main` (`GET /repos/<repo>/rules/branches/main`) and `main`'s classic branch protection
(`GET /repos/<repo>/branches/main/protection`) and records both. A rule above that is not met
refuses the run before its first write, and so do a `workflows` rule, a classic protection that
requires a status check, a classic protection the token cannot read (any answer but a 200 or a
404 `Branch not protected`) and CODEOWNERS that owns the run's files; a record of such rules or
such a read gives UNKNOWN. Every read of a pull request asks API version
`2022-11-28`: GitHub's default version, `2026-03-10`, answers no `merge_commit_sha`.

Before its first write it also reads, with `GH_TOKEN`, each ruleset that applies one of those rules
to `main`: every `ruleset_id` that the linear-history, `pull_request` and required-check rules name
(`GET /repos/<repo>/rulesets/<id>`). Each must answer `current_user_can_bypass` `never`. A bot token
that may bypass a ruleset (`always`, or `pull_requests_only`, which covers a pull request's merge)
merges past its rules, so the plain pull request's `PUT .../merge` would not show that `merge-bot`
and the approval gated it. Any other value, or a ruleset the token cannot read, refuses the run
before its first write and names the ruleset and the value. The record keeps each read under
`ruleset_bypass`, and a replay judges it again.

The group: it reads `main` (the tested main), and with the author's token opens one plain one-file
pull request on `main` and `--layers` one-file layers (2 through 30), each on the one below it and
the first on `main`, makes the layers a native stack (`POST /repos/<repo>/stacks`) and reads each
layer's stack object and author back. With the bot's token it commits the staging tree, `main`'s
tree with every file of the group, on the tested main, and pushes it to a staging ref. With
`GH_REVIEWER_TOKEN` it approves the plain pull request and every layer at its tested head
(`POST /repos/<repo>/pulls/<n>/reviews`, `event` `APPROVE`, `commit_id` the head), and records each
review's id, login, `commit_id` and time. It then reads `main` and posts `merge-bot` success on the
plain pull request's head, and squash-merges it with `PUT /repos/<repo>/pulls/<n>/merge` and `sha`
pinned. It posts `merge-bot` on every layer's head, each after a read of `main` that finds the plain
pull request's squash, and calls `PUT /repos/<repo>/pulls/<top layer>/merge-async` once, with
`merge_method` `squash` and `sha` at the top layer's tested head. It reads the request's result
until it reads `merged` or `failed`, for at most 5 minutes. A read of `main` that finds another
commit stops the run. GitHub keeps a `merge-bot` success valid after `main` moves, so each post
follows its read.

It passes when `main` took the plain pull request's squash commit and then one squash commit per
layer in stack order, each with one parent and the first on the tested main; every pull request was
opened by a login other than App 5341240's, reads merged by that App (`merged_by` is `<slug>[bot]`,
the slug read from the App's own check run), and has an approval from that same login at its merged
head, submitted no later than its merge call (compared in whole seconds, as GitHub gives
`submitted_at`); each pull request has App 5341240's `merge-bot` success at its head, posted before
its merge call and after a read of `main` that found the main it was tested on (the tested main for
the plain pull request, the plain pull request's squash for each layer); the plain merge named its
tested head and `squash`; GitHub closed the stack (`GET /repos/<repo>/stacks/<n>` answers
`open: false`); and `main`'s tree is the staging tree. It fails a pull request opened by App
5341240, left open, merged by another login or merged with no such approval, a `merge-bot` post
from another App or not a success, a stack left open, the plain pull request merged after a layer,
squash commits out of stack order, a merge commit with two parents, a tree that differs, a group
call not on the top layer at its tested head or without `squash`, more or fewer than one recorded
`merge-async` call on the top layer or `PUT .../merge` of the plain pull request, a recorded merge
call for any layer, a write that names one of the group's pull requests (under `/pulls/<n>` or
`/issues/<n>`) other than its approval and its one merge call, any write that names the group's
stack, an unstack call or a GraphQL write, and a record of `cybermonklabs/legion`.

The negative cases each run on their own fresh two-layer stack, with pull requests and a stack number
of their own, and the check needs all three. Each approves both layers at their tested heads first, so
that a missing approval refuses none of them:

- `no-merge-method` posts on every layer and calls `merge-async` with no `merge_method`. GitHub must
  refuse it, or leave no merge commit; a merge commit on `main` fails.
- `lower-layer-unchecked` posts on the top layer only and calls with `squash`. GitHub must refuse
  the stack whole, for the missing `merge-bot`: a refusal that does not name `merge-bot` is UNKNOWN,
  and a layer that merges fails.
- `moved-head` pushes one commit to the top layer's branch after its test, reads the pull request
  until GitHub answers the moved head (GitHub's read of a pull request can lag a push), approves the
  moved head, posts on every layer's current head, the moved top included, and calls with `sha` at
  the tested top head. GitHub must refuse it by the pinned `sha`: the refusal counts only when its
  text names the head or its sha (`Head branch was modified`, `head sha`, or one of the two heads)
  and names neither `merge-bot` nor an approval, whether it comes as an HTTP 4xx, 400 and 409
  included, or as a result that reads `failed`. Any other refusal is UNKNOWN, and a merge fails.
  Without the read, a call made while GitHub still answered the tested head would be refused for
  its missing `merge-bot`, and the check could not tell that refusal from the pin's.

A refusal is an answer to the call that GitHub judged (an HTTP 4xx other than 401, 403, 404 or 429,
and for `merge-async` other than 400 and 409 too, except in `moved-head` and a `--moved-layer` run)
or a result that reads `failed`, and the record keeps GitHub's message. For `merge-async`, GitHub
answers 400 after only its basic pull request checks, with no rule run, and 409 when another request
is already pending, so neither speaks to the other cases. GitHub answers `PUT .../merge` at a sha
that is not the head with 409 `Head branch was modified`, and may answer `merge-async` the same way,
so in `moved-head` the text decides, and in a `--moved-layer` run, whose group calls at the stale
sha, a 400 or 409 refuses the group's call and fails the run. After a refused call, or a result that
reads `failed`, the run posts `merge-bot` failure on each head where it posted success, so no
success stands on a head it did not merge.

It gives UNKNOWN for unreadable stack state (a stack object, the stack's `open`) or `main` history
(a merge commit, its parents, `main`'s tree), an author or a review it cannot read, a missing
`merge-bot` post or read of `main`, a request whose result never ended, an answer GitHub did not
judge (none, 401, 403, 404, 429 or 5xx, and for `merge-async` 400 and 409) to the plain merge or to
`merge-async`, a stack number or pull request number that appears twice, a negative case whose
outcome cannot be read or that did not test what it names (its approvals, each submitted no later
than its call; its posts, each App 5341240's success posted before its call and right after a read
of the case's tested main; its call; and for `moved-head` the read of the moved head before the
first post), a record with no writes, a missing read of `current_user_can_bypass` on a ruleset of
the route's rules or one that is not `never`, and a missing or unreadable read of CODEOWNERS or one
whose file owns the run's files. A replay needs the record's `--layers`.
On every exit the command keeps the pull requests and refs as evidence.

A live run's control plants one fault in its group, alone, with one flag, and opens no negative
case; the check must then fail:

- `--no-merge-method`: the group's `merge-async` call names no `merge_method`.
- `--lower-unposted`: the lowest layer gets no `merge-bot` post before the call.
- `--moved-layer`: after the posts, one commit moves the top layer's head, and the run reads the
  pull request until GitHub answers it, then calls with `sha` at the tested head.
- `--wrong-staging`: the staging holds one file that no pull request holds.

```sh
go run ./cmd/merge-bot-check github-stack --repo owner/scratch --layers 3 --moved-layer --record moved-layer.json
go run ./cmd/merge-bot-check github-stack --from-file moved-layer.json --layers 3
```

The record names its fault, so a replay takes no fault flag. A fault record that does not show its
fault (the group's call with a merge method, a post on the lowest layer, no moved head that GitHub
answered before the call, or no file only the staging holds) gives UNKNOWN, and so does one that
holds a negative case.

## Inspect a failed leg from a recorded split workflow

`failed-targets` writes the leg's `failed-targets.json` from the recorded verdict, one Bazel
query file per failed target and the workflow's executed file list. It follows symlinks in
those inputs. The split workflow put the file in `bazel-failed-<check run id>`. The command
exits 0 when it writes the file, even if some inputs are missing: the file records why it is
incomplete, and incomplete evidence cannot authorize landing. The current pull-request
workflow instead publishes `bazel-bep`.

The file records the leg's canonical Bazel command options, its defects and each target's
defects separately. `--tree FILE` marks targets that a Bazel query shows depend on `//:tree`.
`--outputs DIR` reads each failed target's `test.log`. `<n>.label` identifies the target,
`<n>.log` holds its output, and `<n>.cut` marks incomplete output. The writer records one
part per Gazelle diff hunk or failed Go test case, and one part for the whole output of other
targets. A missing or cut log, or a line the parser cannot place, yields no records. Only
Gazelle records for a marked target supply named paths.

To fit the reader's size limit, the writer drops records and named paths first, then the
other optional version-2 fields. Only then does it start dropping targets. Without
`leg_defects`, the reader uses `complete` as written.

`untouched` reads the matching recorded group run:

```sh
bazel run --config=ci //packages/envoy/cmd/merge-bot-check -- untouched --repo OWNER/REPO \
  --run "$run" --self "$verdict_check_run" --base "$base" --head "$tested_sha" \
  --actions-config actions.json --record untouched.json
```

Pass `--staging` for a staging push. The audit binds the workflow and event to attempt 1 and
excludes the job whose name matches `verdictJob` and whose check run ID matches `--self`.
It reads each failed work leg's file and `git diff` from the base to the tested head.
It passes when `mergebot.FindCause` finds a complete run with no cancelled job and no failed
target the group's change reaches. An older record with only the run ID needs explicit
`--actions-config` to supply its historical workflow. Collect a new record to capture GitHub's
attempt-1 workflow facts.

## The released writer and its executed inputs

Each `legion-envoy-vX.Y.Z` release holds `merge-bot-check-amd64.tar.gz` and
`merge-bot-check-arm64.tar.gz`. Each holds the static binary `merge-bot-check` and its
`THIRD_PARTY_NOTICES`, and the release's `SHA256SUMS` lists its SHA-256. The archive is for
Dispatch's build-service part Jobs to download by that digest and run the writer from, so that a
staging commit that breaks the writer's own build still gets its failed-target file. To check an
archive by hand:

```sh
gh release download legion-envoy-vX.Y.Z --repo cybermonklabs/legion \
  --pattern merge-bot-check-amd64.tar.gz --pattern SHA256SUMS
grep ' merge-bot-check-amd64.tar.gz$' SHA256SUMS | sha256sum --check
```

`executed-inputs` writes `ci-executed.json`, the `--executed` input of `failed-targets`. It lists
the checkout's files that the part's command runs outside Bazel: each `--entry`, and each
script that those files name. A change to one of them reaches every failed target of the part.
The scan reads text, so it can list a script that a run skips; `failed-targets` adds the
checkout root's Bazel files (`MODULE.bazel`, `.bazelrc` and the like) on its own.

```sh
merge-bot-check executed-inputs --workspace "$PWD" --entry bazel/stage-change-base.py \
  --out ci-executed.json
```

Where its `Tools` list is not empty, `failed-targets` also needs `--tools`, a Bazel query of
those tools' inputs.

## Replay a staging failure

```sh
go run ./cmd/merge-bot-check cause --repo cybermonklabs/legion --run "$run" \
  --actions-config actions.json --members "$first_pr@$first_head,$second_pr@$second_head" --record cause.json
```

Use the pull request numbers and full head commit IDs in the staging report.
Run the replay before a departed member pushes to its branch: a changed head
makes the result UNKNOWN.

The command uses `GH_TOKEN` to read GitHub and `DISPATCH_URL` and `DISPATCH_TOKEN`
to read the staging record. It reads attempt 1 by default. The staging report
records base evidence only for attempt 1, so any other `--attempt` gives UNKNOWN.
The output lists failures left out with their base attempts, the members that
reach the remaining failures, and the cause verdict. It starts no workflow run.

The staging response's `pushes[].base_runs` lists the base attempts that the bot
compared, including attempts whose records differed. The `goal` audit reads
only those attempts, applies the comparison again, and judges the remaining
failures. If a recorded file cannot be read, the audit reports UNKNOWN instead
of using a newer attempt.

## Collect and replay the Legion audits

Use the Actions settings from the deployment that produced the runs. Set `actions` to the path
of that JSON file. Set `window_start` and `window_end` to the recorded stage window and set
`cutover` to the recorded cutover time. Run from `packages/envoy`.

```sh
go run ./cmd/merge-bot-check staging --repo cybermonklabs/legion --actions-config "$actions" \
  --ref-prefix automation/merge-bot/ --since "$window_start" --until "$window_end" --record staging-window.json
go run ./cmd/merge-bot-check staging --repo cybermonklabs/legion --actions-config "$actions" \
  --run "$run" --sha "$staged_sha" --forbid-job pr-title --record staging-run.json
go run ./cmd/merge-bot-check goal --repo cybermonklabs/legion --actions-config "$actions" \
  --from "$cutover" --days 7 --main-record-workflow .github/workflows/ci-main-record.yaml \
  --main-cache-workflow main-cache.yaml --main-cache-job main-cache --record goal.json
go run ./cmd/merge-bot-check private-names --repo cybermonklabs/legion --day "$day" \
  --check-name private-names --record private-names.json
```

For saved historical fixtures, use the settings in `testdata/staging/actions.json`. These commands
exercise recorded positive cases and controls before merging changes to the audit itself.

```sh
fixture=cmd/merge-bot-check/testdata
go run ./cmd/merge-bot-check staging --actions-config "$fixture/staging/actions.json" \
  --from-file "$fixture/staging/window-pass.json"
go run ./cmd/merge-bot-check staging --actions-config "$fixture/staging/actions.json" \
  --forbid-job pr-title --from-file "$fixture/staging/synthetic-pass.json"
go run ./cmd/merge-bot-check goal --actions-config "$fixture/staging/actions.json" \
  --main-record-workflow .github/workflows/ci-main-record.yaml \
  --from-file "$fixture/goal/week.json"
go run ./cmd/merge-bot-check private-names --check-name private-names \
  --from-file "$fixture/private-names/clean.json"
```

Each command above reports `PASS`. The window fixture includes a failed run that agrees
with its journal verdict. For the negative controls below, run each command separately.

```sh
go run ./cmd/merge-bot-check staging --actions-config "$fixture/staging/actions.json" \
  --forbid-job pr-title --from-file "$fixture/staging/title-beside-verdict.json"
go run ./cmd/merge-bot-check staging --actions-config "$fixture/staging/actions.json" \
  --from-file "$fixture/staging/re-run-replaces-artifacts.json"
go run ./cmd/merge-bot-check private-names --check-name private-names \
  --from-file "$fixture/private-names/success-before-pass.json"
```

The title control reports `FAIL` naming `pr-title`. The replaced artifact reports `UNKNOWN`
naming attempt 2. The private-names control reports `FAIL` for a main-based pull request
omitted after the configured check passed.
Run the controls that edit recordings and the local HTTP fixtures with the package tests.

```sh
go test -p 2 -count=1 -v ./cmd/merge-bot-check/ \
  -run '^Test(StagingWindowFromFile|StagingWindowLiveRecordsWhatItReads|StagingLiveRecordingReplaysTheSameEvidence|GoalFromFile|GoalRunsListTheBotsPushRuns|GoalPassesOverTheVerdictJob|GoalReadsMainPushBEPAsContextForRedCI|GoalUsesOnlyRecordedBaseAttempts|CauseReplaysRecordedStaging|UntouchedBindsTheAttemptBeforeReadingJobs|UntouchedCanRecordTheHistoricalSelector|UntouchedPassesOnlyAFailureNoChangeReaches|PrivateNamesLivePaginatesAndReplaysOneReadPerKey|RecordedInputCanBeRecordedAgain)$'
```

The window controls change the workflow, ref, commit, job, artifact, journal or work step and
assert the corresponding `FAIL` or `UNKNOWN`. The goal controls cover the wait, merge floor,
backlog, cancellation rate, new failed test and empty population, and the base replay refuses a
different attempt. The untouched controls refuse the wrong workflow or a check run ID that
belongs to a work job. The HTTP fixtures check that the renamed selectors govern the requests
and verdicts, and the re-recording controls replay the named evidence without the original flags.

## Record and replay

Every command supports `--record path.json` and `--from-file path.json`:

```sh
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before before.json --workflow .github/workflows/verify.yml \
  --ci-app-id CI_APP_ID --merge-bot-app-id MERGE_BOT_APP_ID --record ruleset.json
go run ./cmd/merge-bot-check required-set --from-file ruleset.json
```

A record preserves the API facts and downloaded files the checker reads.
The same checker evaluates live inputs and recorded inputs. A failed collection
keeps its partial input and read error, so replay remains UNKNOWN.
`required-set` replays the saved repository, profile and target. Any target flags must match.
The current and before snapshots must each name the selected ruleset ID and target `branch`.
Each saved branch response names the repository and branch from its GitHub request.
The saved workflow also names its repository, branch, path, and Git blob hash.
A repository-owned ruleset observation must corroborate the exact repository.
An organization source corroborates the owner alone, and an enterprise source cannot corroborate the repository.
Replay rejects duplicate keys, case variants of known keys, and unknown keys in the recording
envelope, target, branch response scopes, or workflow descriptor. GitHub responses can carry additional fields.
The audit returns UNKNOWN and names the required evidence when a read is missing or empty.
Capture the audit again with `--record` if a recording lacks those fields.
Recordings can contain private repository or issue information. Files created
by `--record` have mode 0600. Review their contents before sharing them.

Exit status 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means
UNKNOWN. An unreadable input or an empty population cannot produce PASS.
`go run` reports a child exit status but returns its own nonzero status. Build the
binary when a caller needs to distinguish exit 3 from exit 1. Under `bazel run` the working
directory is the binary's runfiles: goal reads `main`'s history in `BUILD_WORKSPACE_DIRECTORY`,
but give `--record`, `--from-file` and `--job-minutes-file` as absolute paths.

## One strict reader per evidence shape

The five checker branches adopt the shared readers in `strict.go`, `read_dispatch.go`,
`read_github.go`, `read_audit.go`, `read_objects.go`, `read_files.go` and `bind.go` when
they rebase onto this foundation. `staging` uses the GitHub list reader and `required-set` uses
the shared strict decoder for replay.
`decodeStrict[T](source, raw, closed)` returns the value and every gap between the bytes and `T`:

- a field whose json tag holds no `omitempty` must be present, because the producer always serves
  it;
- only a pointer takes `null`;
- a value of another type, and an enum value the `enum` tag does not list, are gaps;
- a shape that embeds `closedObject`, or any shape read with `closed`, refuses a key it does not
  hold; a shape that embeds `openObject` takes the fields GitHub adds, and still requires its
  identity and its times.

The required lists come from Dispatch's published contract in
`packages/contracts/schemas/dispatch-openapi-v2`. Fields the checkers read ahead of their
producer are listed in `testdata/contracts/ahead-of-the-producer.json` with the commit they were
read at, and `contract_test.go` fails once the published schema holds one of them.

Each gap carries the JSON path it was found at and, where it concerns one key, that key:

- a whole item in a complete list can prove PASS or FAIL;
- an item gap makes UNKNOWN only the conclusions about its key (`gaps.about`);
- a gap with no key leaves the whole source unread (`gaps.whole`), so no claim of absence stands;
- a source the verdict does not reach is not read (`gaps.reaching`);
- a repeated key is UNKNOWN for that key (`uniqueBy`), unless a check's text names it a fault.

A list read keeps its rows as the API gave them (`listPages`), so `--record` writes what the read
saw and the strict decode happens where the verdict is made. An enveloped GitHub list must carry
`total_count` equal to the number of rows read. The list is incomplete if any page reports
`incomplete_results: true` or the total reaches GitHub's 1000-result limit. Each next-page link
must stay on the API's origin.

`read_table_test.go` generates the reader table from the fixtures under `testdata/strict`: it
deletes each required key, nulls each value outside a pointer, adds a key to each closed shape,
gives each enum a value it does not list, drops a counted list's last item and repeats a keyed
item, and the reader must name the exact path. It also deletes each optional key, which must give
no gap at all.

## Local tests

```sh
go test -tags testhooks -count=1 ./cmd/merge-bot-check/
go test -tags testhooks -race -count=1 ./cmd/merge-bot-check/
go vet -tags testhooks ./cmd/merge-bot-check/
```

The job-minutes tests run `job-minutes.sh`, so the tests need `jq` and GNU `date` on `PATH`.

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers. They do not write to GitHub.

The reset-wait cases share a test-controlled clock with their GitHub stand-ins so
the early-request assertions do not depend on machine speed.
The command uses the real clock outside those cases.
