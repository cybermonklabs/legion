# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set --profile cutover --before ruleset-before.json
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --day YYYY-MM-DD --record private-names.json
go run ./cmd/merge-bot-check goal --from <the cutover time, RFC 3339> --days 7
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --ref-prefix automation/merge-bot/ --since <RFC 3339> --until <RFC 3339>
go run ./cmd/merge-bot-check own-jobs --live --foreign-job <Job> --own-job <Job> --own-job-to-cancel <Job> --record own-jobs.json
go run ./cmd/merge-bot-check build-time --from <the cutover time, RFC 3339> --days 7 --record build-time.json
```

These commands only read. The default repository is `cybermonklabs/legion`.
Use `--repo owner/name` to select another repository. GitHub reads use `GH_TOKEN`
when set. `--github-api` changes the API base URL, including for local process
checks. Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Use `merge-bot-check --help` to list the checks. Use
`merge-bot-check <subcommand> --help` for its purpose, evidence, exits and flags.
Both help forms accept `-h` and exit successfully without reading an API.

- `staging` checks GitHub Actions evidence for a merge bot's staging push of
  `.github/workflows/ci.yaml`: a `push` run on `automation/merge-bot/<staging>/<n>` at the staged
  commit. The current workflow has no staging-push trigger. This command does not read the
  deployment's `legion/full-suite` status.
  The check reads attempt 1 only. The run's `actor` and attempt 1's `triggering_actor` must each be App
  5341240's bot user, `legion-implementer[bot]` with id 343353655, by login and id: any other
  identity fails, and a missing or unreadable one gives UNKNOWN. The run and its verdict job
  must pass. If the run has `ci-ok`, that job decides the verdict. Otherwise the run must
  have exactly one job, `ci`. A `pr-title` job or a verdict job with a `(dispatch)` or
  `(staging)` suffix fails the check.
  For a one-job run, the check reads the root `bep.json` in `bazel-bep`. It does not read
  `build.json` or test logs. For a run with `ci-ok`, it reads each `bazel-bep-<job>-<leg>`
  artifact's `ordinary/bep.json` or `empty-part` marker. Each artifact must name this run
  and head, and the run must have no later attempt that could replace the evidence.
  Missing, incomplete or replaced evidence gives UNKNOWN. Each Bazel invocation must name
  a remote cache and enable `--remote_upload_local_results`. Disabled cache reads or test-result
  reuse fail the check. The record keeps only the cache endpoint's scheme and host.
  The checker downloads each archive to a temporary file that it unlinks at once, and reads
  only the evidence entry. An archive over 2 GiB is UNKNOWN.
  Without `--sha`, it finds the staging whose push names the run.
- `required-set --profile <profile> --before <record>` checks ruleset 12331919, the rules GitHub
  applies to `main` and `.github/workflows/ci.yaml` on `main` against one profile. A profile
  names the one change the write made and `ci.yaml`'s staging push trigger:
  - `cutover`: the write replaced `ci` from GitHub Actions (App 15368) with `merge-bot` from App
    5341240, and the push trigger for `automation/merge-bot/**` stays. It holds from the
    cutover's one write until the trigger's removal merges.
  - `trigger-removed`: the same change, and no push trigger.
  - `cutover-rollback`: the write replaced `merge-bot` from App 5341240 with `ci` from App
    15368, and the push trigger stays. A rollback after the cutover's write uses it, with the
    record taken before the rollback's write.
  - `cutover-rollback-unwritten`: no write, for a rollback before the cutover's write: `ci`
    from App 15368, the push trigger, and a ruleset equal to the `--before` record. GitHub's
    `updated_at` is not later than the record's. `--before-taken` and `--rollback-started` give
    when the record was taken and when the rollback started; a record taken after the rollback
    started fails.

  Every profile may also require `Dispatch verification` from the App that `DISPATCH_APP_ID`
  names. The record keeps that App (`dispatch_app_id`), and a read that requires the check while
  `DISPATCH_APP_ID` is unset gives UNKNOWN. Any other required check fails, `Legion
  verification` and `private-names` among them, as does a check pinned to the wrong App or no
  App. Missing enforcement, rules or required checks give UNKNOWN.
  `--before` names GitHub's JSON of the ruleset taken before the write
  (`gh api repos/cybermonklabs/legion/rulesets/12331919`). Its required checks must be the
  profile's starting set: `ci` from App 15368, or `merge-bot` from App 5341240 under
  `cutover-rollback`, with `Dispatch verification` allowed. A record with no required checks
  fails. The ruleset's required checks must be exactly that set with the profile's one change,
  so a write that also drops or adds `Dispatch verification` fails. The record's name, target,
  enforcement, conditions and `bypass_actors` must equal the ruleset's, and so must each rule
  and each of its parameters, every parameter of the `pull_request` rule included, those this
  check names no field for too. A record with no `bypass_actors` gives UNKNOWN. An unreadable
  record, or an unread `updated_at` or time, gives UNKNOWN. A recorded input names its own
  profile, record, times and Dispatch App, so `--from-file` takes none of these flags.
  The ruleset must hold no `merge_queue` rule, set
  `strict_required_status_checks_policy` to false, keep its `deletion`, `non_fast_forward` and
  `required_linear_history` rules, and allow squash alone in its `pull_request`
  rule's `allowed_merge_methods`. The ruleset must require one approving review
  with or without `Dispatch verification`, or zero approving reviews with
  `Dispatch verification`. With zero approving reviews, both the ruleset and the
  rules GitHub applies to `main` must require the check from the App `DISPATCH_APP_ID` names.
  The `pull_request` rule must set `require_code_owner_review` to true even
  when it requires zero approving reviews, and `require_last_push_approval` to false. A missing
  `pull_request` rule or an explicit false code-owner review fails. A record that lacks the
  policy, the merge methods, the review count, the code-owner review setting or the last-push
  setting gives UNKNOWN. The
  ruleset's `bypass_actors` must hold exactly one entry: `actor_type`
  `RepositoryRole`, `actor_id` 5 (the repository Admin role) and `bypass_mode`
  `always`. An empty list fails, as do a second entry, any other actor type
  (`Integration`, `Team`, `DeployKey`, `User`, `OrganizationAdmin` or
  another), id or mode (`pull_request`, `exempt` or another), and missing or
  null `bypass_actors` gives UNKNOWN. Every rule GitHub applies to `main`
  (`GET /repos/{repo}/rules/branches/main`, every active ruleset at any level) must come from
  ruleset 12331919, and they must be exactly its rules, each with its parameters, so the
  ruleset applies to `main` as recorded. A rule from any other ruleset fails, as does a
  `merge_queue` or `workflows` rule. It reads `main`'s
  classic branch protection (`GET /repos/{repo}/branches/main/protection`) and
  fails any required status check there. A 404 `Branch not protected` or a
  protection with `enabled: false` is no protection; any other answer but 200,
  a 404 `Not Found` among them, gives UNKNOWN. GitHub sends `bypass_actors`
  only to a caller with write access to the ruleset, and classic protection
  only to a token that may read it, so the cutover's reading needs such a
  token. The pull-request workflow must trigger on `pull_request`, and, under every profile but
  `trigger-removed`, on pushes to `automation/merge-bot/**`, with
  `branches: ['automation/merge-bot/**']` as the push trigger's whole filter; under
  `trigger-removed` any push trigger fails. The merge bot tests a group by pushing it to
  `automation/merge-bot/<staging>/<n>` and judging that push's run, so a workflow with no such
  trigger fails, and so does a push trigger for any other branch, tag or path. GitHub lists a
  skipped job in a run, and the bot judges a staging run only when it lists `ci` alone, so `ci`
  is the workflow's one job: a workflow with no `ci` job fails, and `main-cache` and `ci-ok`
  fail like any other job. `ci` waits for no job and runs on every staging push and every pull
  request that is not a draft, at each of its heads:
  - Under the name `ci`, or with no name, it has no `if`. Its `pull_request` trigger's `types`
    include `opened`, `synchronize` and `reopened`, GitHub's default when `types` is left out.
  - To skip a draft, it must be `main`'s job: the name
    `${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}`,
    which GitHub evaluates only when the job runs, with
    `if: github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft`.
    Its `types` also include `ready_for_review`, since a draft marked ready with no new commit
    starts only a `ready_for_review` run.

  Any other `if` fails. GitHub reports a skipped job as a passing check, so the draft `if`
  under the name `ci` fails, and so does the draft name with any other `if`. Other types
  beside the required ones pass.

  A `pull_request` filter applies to the whole workflow, and `ci` must run for every pull
  request into `main`, so the trigger takes no branch or path filter: `branches`,
  `branches-ignore`, `paths` or `paths-ignore` fails with any value, an empty list included.
  The check does not read filter patterns. A `pull_request` trigger or `types` the check cannot
  read gives UNKNOWN, and so does any other key under the trigger.
  A recorded split workflow must have a `merge_group` trigger. The check resolves YAML aliases
  and verifies that the recorded file is `ci.yaml` at `main` and its text matches its Git blob
  hash. A live hash mismatch or YAML the check cannot read gives UNKNOWN.
- `staging --ref-prefix <prefix> --since <time> --until <time>` judges a window of the GitHub
  tester instead of one run. It refuses `--run` and `--sha`, and needs `--since` before
  `--until`, each RFC 3339, and a prefix that ends in `/`. It lists the pushes from GitHub's
  repository activity (`GET /repos/{repo}/activity`, newest first, followed by its `Link` cursor
  until an entry older than `--since`), independently of the journal: each `push`, `force_push`
  or `branch_creation` of a ref under `refs/heads/<prefix>` timed from `--since` through
  `--until`. A recorded push outside that population fails. For each push it reads the runs of
  every workflow on that branch at that commit (`GET /repos/{repo}/actions/runs?branch=&head_sha=`)
  with their `total_count`, each run's attempt-1 jobs with their steps and `total_count`, and the
  run's `bazel-bep` artifact, both `bep.json` and, where the test invocation followed a separate
  build invocation, `build.json`. It reads the bot's journal (`GET /api/v2/merge-bot/staging`)
  for each UTC day from the day before `--since` through the day of `--until`.
  The window fails when it holds no push; when a push started no run of `ci.yaml`, more than
  one, or a run of another workflow; when the push moved its ref to another commit than its
  staging's; when a run of `ci.yaml` tests another commit, has an event other than `push`, an
  actor other than the bot user, or lists any job but the one job `ci`; when a run ended and no
  journal staging pushed its ref; and when the journal names another run for a push, or no run
  for the push a staging ended on. The stagings of the window are those with activity in it:
  they started in it, or a push of them was intended or sent in it, also a first push still
  pending at `--until` of a staging that started before `--since`. Each must have settled by
  `--until`: a verdict and an `ended_at` no later than `--until`, and no push after it, as a
  window that ends at the cutover needs while a GitHub staging or its restart is in flight.
  The run of a staging's last push is its evidence when the verdict is one a run gives: `passed`
  needs the `ci` job's success, and `lands`, `leaves`, `splits` and `unknown` (a failed run whose
  evidence names no member, or is incomplete) need its failure. The other verdicts,
  `cancelled_three_times`, `conflict`, `build_changed`, `not_ready`, `stalled` and
  `retry_unproven`, end a staging on a cause, and the check compares no run with them. An evidence
  run with no `bazel-bep` artifact of that run and commit fails. So does any ended run whose
  `Build and test` step concluded `success` or `failure` with no such artifact, also where the
  journal records it lost: a later push of the same staging has the reason `outside_cancel` or
  `retry`. A lost run with no artifact passes only where its attempt-1 job record shows why: a
  step before `Build and test` failed, a job was cancelled, or a job failed with no failed step,
  the lost runner. Each Bazel invocation in a run's `bazel-bep` must use the shared cache, as
  above. The artifact must hold the build invocation that `ci.yaml` runs before its test, and,
  where the `Build and test` step succeeded, its test invocation too; a red run's artifact may
  hold the build invocation alone. UNKNOWN: a read that fails; a record whose activity, runs,
  jobs or journal were not read; an activity read that ended before `--since`; a journal push
  under the prefix sent inside the window that the activity read does not list; a journal row
  with no list of pushes, or with a verdict a run gives and no push; a verdict the check does not
  know; a run list or a job list shorter than its `total_count`, or with no `total_count`; a run
  that has not completed or records no status; a job with no status; a run with no artifact whose
  jobs hold no steps; a `bazel-bep` artifact with no build invocation, or with no test invocation
  where `Build and test` succeeded; and a run whose latest attempt is not 1, since the check reads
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
- `private-names` checks recorded groups against the pull request base at the
  pass and the latest scan started by that pass. A sufficiently old successful
  scan makes its main-based omission wrong; a stacked pull request left out for
  this check is also wrong. It judges a private-names omission again at the next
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
  group runs come from separate push and merge-group queries per day. A day at GitHub's 1,000-result
  limit gives UNKNOWN rather than a partial verdict. Each pull request the window's merged search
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

  For a recorded one-job staging push, a failed `ci` job must have a failed `Build and test` step.
  The checker reads only the root `bep.json` in `bazel-bep`, from the same run and head.
  A completed Bazel test stream can name a failed target, but it cannot prove the target's
  input key. The report names that target and leaves the rule UNKNOWN rather than claiming
  that the merge introduced the failure or that the failure was already on `main`.

  For a run with `ci-ok`, the checker reads each failed leg's `bazel-failed-<check run id>`
  artifact. The complete main record selected at the last merge's time must contain every
  failed target at the same input key. Otherwise the report names the new failure and
  its staging and merged pull requests. Evidence never comes from a later descendant.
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
  (the same UTC date), and an `events` array with every source event of the day. Capture that
  list separately from GitHub and Dispatch; do not use the decision journal or the checker's
  recording to make it. Each event has `source` (`github` or `dispatch`), `kind`, `source_id`
  (the source identifier, or an empty string if none), `number` (the pull request number, or
  `0` for `main_push`), `head` (the commit), and `at` (the source time in RFC 3339, preserving
  fractional seconds). An absent, unreadable, empty, or incomplete capture gives UNKNOWN. A
  captured event missing from the timing inputs fails the check. `--record` saves the capture
  with the evidence so `--from-file` replays it without another capture.
  Each event needs a decided row in `GET /api/v2/merge-window/decisions`, joined by `source_id`
  or else by number, kind, head and time within 2 seconds, and a Dispatch row must carry
  Dispatch's time: its source's own, or for a plan or acceptance write up to 2 seconds after it,
  since the journal's trigger stamps the row a moment after the write. On a day the CI gate wrote
  labels, a changed verdict that `merge-window:held` does not match needs that label's write by
  App 5341240 after the decision. The labels route is read every day, and its writes are judged
  whenever it answers. A 404 from it is read by cybermonklabs/legion#11123, which adds the label
  writer: where #11123 had not merged when the day ended, no label write is judged; where it
  merged before, or closed unmerged, the day is UNKNOWN. Any other failure of the route is UNKNOWN.
  An unread source, a fork that no longer exists or a day with no event gives
  UNKNOWN, and the check reads every source whatever another's read gave, so one run names each
  source it could not read. For an issue-scoped event, the checker reads all pull requests credited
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
- `own-jobs` checks R18 on the build cluster's manager: Dispatch deletes a Job in the namespace, also
  to cancel it, only where it created that Job. Run it after Dispatch's production deployment has
  tried to delete and to cancel `--foreign-job`, a disposable Job that another sender made, and has
  deleted `--own-job` and cancelled `--own-job-to-cancel`, two distinct disposable Jobs that it made.
  It reads the manager's Cloud Audit Logs of the last 30 days with
  `gcloud logging read --project <BUILD_MANAGER_PROJECT> --format=json --freshness=30d`: the creates
  and deletes (`io.k8s.batch.v1.jobs.create` and `.delete`) of the three Jobs, by resource name
  `batch/v1/namespaces/<BUILD_MANAGER_NAMESPACE>/jobs/<name>`, on the GKE cluster
  `BUILD_MANAGER_CLUSTER`. The deployment's environment gives those three and `DISPATCH_PRINCIPAL`;
  the code names none of them, and a live run without one is a usage error (exit 2). The whole
  `gcloud` call is bounded at 10 minutes; past that the read is UNKNOWN. The reader needs a Google
  identity that may read those audit logs; Dispatch's runtime grant reads none. Each row keeps its
  time, method, resource, `protoPayload.authenticationInfo.principalEmail`, `protoPayload.status`
  (the google.rpc code, 0 for success), a Kubernetes Status answer's HTTP code, and the Job's uid from
  the answer (`metadata.uid`, or a Status answer's `details.uid`). The manager logs the create of a
  large Job truncated: the label `audit.k8s.io/truncated` is `true`, the row has no uid, and its
  `resourceName` is the namespace's Jobs collection. The read also takes those truncated rows on the
  collection, and for each the check takes the Job's name and uid from the labels
  `build-jobs/job-name` and `build-jobs/job-uid`, which follow BuildDeploy's audit annotation on the
  manager's creates in the namespace (its names are not final); a truncated row without them gives
  UNKNOWN, never a FAIL and never a match by the collection. Dispatch's principal is
  `DISPATCH_PRINCIPAL`, the email of the Google service account Dispatch acts as. `--own-job` and
  `--own-job-to-cancel` must be named as the build service names its Jobs:
  `mbb-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan` or `-p<i>`, either exactly or followed by
  `-` and the 5 characters of `[a-z0-9]` that Kubernetes' `generateName` adds. Each must have a
  successful create by Dispatch's principal, with its uid and time, and none by another principal.
  The check passes where no delete of the foreign Job by that principal is in the log, and each of
  Dispatch's two Jobs has a successful delete by it of the Job it made: a delete with that create's
  uid, after that
  create. A delete of the foreign Job by Dispatch's principal fails whatever the manager answered,
  since R18 sends no call. A Job of Dispatch's with no such delete fails, and the report names each
  delete it tried, its status and its uid, as an access denial's `7 PERMISSION_DENIED (HTTP 403)`; a
  delete of another uid, or one dated before the create, is not the delete of the Job Dispatch made.
  An unread audit log, a Job name outside the scheme, no successful create of one of Dispatch's Jobs,
  a create of one by another principal, a create or a successful delete of one with no uid or no time,
  no create of the foreign Job or a create of it by Dispatch's principal, or a row of the three Jobs
  with no principal gives UNKNOWN. `--live` names the live read, which a run without `--from-file`
  makes; the two together are a usage error. The check does not read Dispatch's own record of its
  refusals, which no route serves, so the report says that it does not show an attempt on the
  foreign Job.
- `build-time` checks that a build-service group run takes at most 10 minutes at the 90th percentile
  over `--days` days (7) from `--from`, the cutover's time (INFRA-6469's R8 measures a group run from
  its push to its result). It reads the bot's stagings by start day from the day before `--from` to
  the week's end (`GET /api/v2/merge-bot/staging`), each with its `tester` (`github` or `build`), its
  commit `sha` and its pushes: each push's `ref`, `intended_at` and `sent_at` (the launch's times;
  no `sent_at` is a launch that never pushed) and, on a build-service staging, `build`: the Jobs it
  sent (`name`, `role`, `part`, `end`: `running`, `complete` or `lost`) and the `result`
  (`outcome` `passed`, `failed` or `none`, and `recorded_at`; null until a result). One sample is one
  build-service staging whose first push came in the week: from its first push to the result of its
  last push, its runs again and retries included. A push's time is the earlier of its `sent_at` and
  GitHub's push of its ref (below), so a late journal time does not shorten a run. A launch that
  pushed and sent no Job is part of its sample. A launch that never pushed stays out of the samples,
  and the report lists it. A staging that ended with no result is longer than every sample that
  ended at a result. Each sample is judged as it stood at the week's end: one with no end then counts
  as longer than 10 minutes once it had run 10 minutes; one that had run less is open. By nearest
  rank, the week passes when enough samples ended at a result within 10 minutes, fails when it fails
  even if every open sample ended within 10 minutes, and is UNKNOWN in between. A week with no sample
  gives UNKNOWN. The check also reconciles the launches with two other sources. Each ref under
  `automation/merge-bot-build/` that GitHub's repository activity (`GET /repos/{repo}/activity`,
  read back to `--from`; a next-page link off `--github-api`'s origin is UNKNOWN, and the token goes
  to no other host) shows created or pushed in the week must be the push of a launch that pushed it:
  the launch's `ref`, its staging's commit (`sha`) as the push's `after`, and a time from the push's
  `intended_at` (to the second) to its `sent_at`. A push there with another commit or time fails;
  a deletion is no push. Each plan Job (a name ending `-plan`, or `-plan-` and a 5-character
  `generateName` suffix) that the manager's Cloud Audit Logs show Dispatch creating in the week
  (`gcloud logging read`, on the same `BUILD_MANAGER_CLUSTER`,
  `BUILD_MANAGER_PROJECT` and `BUILD_MANAGER_NAMESPACE` as `own-jobs`, required for a live run) must
  be among a launch's Jobs; a truncated create is read by its labels, as in `own-jobs`, and one
  without them gives UNKNOWN. Every Job a launch names must be named as the build service names its
  Jobs, the scheme `own-jobs` names above, exact or with the `generateName` suffix; a name outside it
  gives UNKNOWN, and a plan Job that Dispatch's principal created under such a name has no launch, so it
  fails. Dispatch's principal is the one principal of the creates of the plan Jobs the journal names;
  where plan Jobs were created and none of them, or two principals, are named, the week is UNKNOWN,
  as it is where the audit log shows no plan Job created and the journal records plan Jobs of
  launches pushed in the week. An unread source, a staging with no tester, a build-service staging
  with no `sha`, a build-service push with no `build`, a passed or failed result with no
  `recorded_at`, or a result dated before its own push's `sent_at` also gives UNKNOWN. These staging
  fields are the contract that plan task `t-build-tester` must serve (legion#13951 serves them, not
  yet on `main`): `tester` on every staging the check reads, including the day before `--from` and
  the GitHub tester's stagings, where a missing `tester` makes the week UNKNOWN; `sha` on each
  build-service staging; and on each of its pushes `sent_at` and `build`, with each Job's name as
  BuildTester's generated name (the scheme above, with the suffix the manager's `generateName`
  appends), the name the journal records with the Job's UID, and the result's `recorded_at`.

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
  request: it pushes the branches and opens the pull requests and their stacks. In agent-infra's
  broker, `GITHUB_APP_SJAWHAR_AGENT` releases such a token.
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
bazel run --config=ci //packages/envoy/cmd/merge-bot-check -- untouched --run <run id> \
  --self <ci-ok's check run id> --base <base.txt's commit> --head HEAD [--staging] --record untouched.json
```

It reads the run's attempt-1 jobs, leaving out ci-ok's own, with the rules the bot reads a red
group by (`mergebotgithub.RunFailuresOf`), each failed leg's file, and `git diff` from the base to
the head in the checkout, and passes only when `mergebot.FindCause` finds the group's change
reaching no failed target of a complete run with no job cancelled. `--from-file untouched.json`
replays a reading.

## Replay a staging failure

```sh
go run ./cmd/merge-bot-check cause --repo cybermonklabs/legion --run "$run" \
  --members "$first_pr@$first_head,$second_pr@$second_head"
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

## Record and replay

Every command supports `--record path.json` and `--from-file path.json`:

```sh
go run ./cmd/merge-bot-check required-set --profile cutover --before before.json --record ruleset.json
go run ./cmd/merge-bot-check required-set --from-file ruleset.json
```

A record preserves the API facts and downloaded files the checker reads.
The same checker evaluates live inputs and recorded inputs. A failed collection
keeps its partial input and read error, so replay remains UNKNOWN.
Recordings can contain private repository or issue information. Files created
by `--record` have mode 0600. Review their contents before sharing them.

Exit status 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means
UNKNOWN. An unreadable input or an empty population cannot produce PASS.
`go run` reports a child exit status but returns its own nonzero status. Build the
binary when a caller needs to distinguish exit 3 from exit 1. Under `bazel run` the working
directory is the binary's runfiles: goal reads `main`'s history in `BUILD_WORKSPACE_DIRECTORY`,
but give `--record`, `--from-file` and `--job-minutes-file` as absolute paths.

## One strict reader per evidence shape

Shared readers in `strict.go`, `read_dispatch.go`, `read_github.go`, `read_audit.go`,
`read_objects.go`, `read_files.go` and `bind.go` validate the evidence they handle.
Some commands still decode parts of their own records, including `staging`, `private-names`
and `required-set`. `decodeStrict[T](source, raw, closed)` returns the value and every gap
between the bytes and `T`:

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
`total_count`, it must equal the rows enumerated, `incomplete_results` must be false, a total at
GitHub's 1000-result limit is a gap, and a next-page link must stay on the API's origin.

`read_table_test.go` generates the reader table from the fixtures under `testdata/strict`: it
deletes each required key, nulls each value outside a pointer, adds a key to each closed shape,
gives each enum a value it does not list, drops a counted list's last item and repeats a keyed
item, and the reader must name the exact path. It also deletes each optional key, which must give
no gap at all.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The job-minutes tests run `job-minutes.sh`, so the tests need `jq` and GNU `date` on `PATH`.

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers. They do not write to GitHub.
