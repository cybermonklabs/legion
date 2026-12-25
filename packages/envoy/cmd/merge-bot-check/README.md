# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --day YYYY-MM-DD --record private-names.json
go run ./cmd/merge-bot-check goal --from <the cutover time, RFC 3339> --days 7
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check build-shadow --since <the shadow's start> --until <the read's time> --baseline old-ci-runs.json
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
- `required-set` checks that ruleset 12331919 is active and matches `.github/workflows/ci.yaml`
  on `main`:
  - When `ci` is the only job that runs on pull requests, require GitHub Actions' `ci` (App 15368).
    The ruleset may also require `private-names` from App 15368 and `merge-bot` from App 5341240.
  - For a recorded split workflow, require `ci-ok` and `pr-title` from App 15368 and `merge-bot`
    from App 5341240.

  Either layout may require `Dispatch verification` from App 5341305. An unlisted required
  check fails, as does a check pinned to the wrong App or no App. Missing enforcement, rules
  or required checks give UNKNOWN.
  The ruleset must hold no `merge_queue` rule, set
  `strict_required_status_checks_policy` to false, keep its
  `required_linear_history` rule, and allow squash alone in its `pull_request`
  rule's `allowed_merge_methods`. The ruleset must require one approving review
  with or without `Dispatch verification`, or zero approving reviews with
  `Dispatch verification`. With zero approving reviews, both the ruleset and the
  rules GitHub applies to `main` must require the check from App 5341305.
  The `pull_request` rule must set `require_code_owner_review` to true even
  when it requires zero approving reviews. A missing `pull_request` rule or
  an explicit false fails. A record that lacks the policy, the merge methods,
  the review count or the code-owner review setting gives UNKNOWN. The
  ruleset's `bypass_actors` must hold exactly one entry: `actor_type`
  `RepositoryRole`, `actor_id` 5 (the repository Admin role) and `bypass_mode`
  `always`. An empty list fails, as do a second entry, any other actor type
  (`Integration`, `Team`, `DeployKey`, `User`, `OrganizationAdmin` or
  another), id or mode (`pull_request`, `exempt` or another), and missing or
  null `bypass_actors` gives UNKNOWN. It holds
  the rules GitHub applies to `main` (`GET /repos/{repo}/rules/branches/main`,
  every active ruleset at any level) to the same set, and fails a required
  check there from any ruleset but 12331919, and a `merge_queue` or
  `workflows` rule from any ruleset. It reads `main`'s
  classic branch protection (`GET /repos/{repo}/branches/main/protection`) and
  fails any required status check there. A 404 `Branch not protected` or a
  protection with `enabled: false` is no protection; any other answer but 200,
  a 404 `Not Found` among them, gives UNKNOWN. GitHub sends `bypass_actors`
  only to a caller with write access to the ruleset, and classic protection
  only to a token that may read it, so the cutover's reading needs such a
  token. The pull-request workflow must trigger on `pull_request` and on pushes to
  `automation/merge-bot/**`, with `branches: ['automation/merge-bot/**']` as the push trigger's
  whole filter. The merge bot tests a group by pushing it to `automation/merge-bot/<staging>/<n>`
  and judging that push's run, so a workflow with no such trigger fails, and so does a push
  trigger for any other branch, tag or path. GitHub lists a skipped job in a run, and the bot
  judges a staging run only when it lists `ci` alone, so `ci` is the workflow's one job:
  `main-cache` and `ci-ok` fail like any other job. `ci` waits for no job and runs on every staging
  push and every pull request that is not a draft, at each of its heads:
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

## Measure how the bot lands a stack

`github-stack` writes. It lands a group of one plain pull request and a native GitHub stack the
way the merge bot does, and runs three negative cases. It needs a scratch repository whose `main`
rules hold linear history, squash as the one merge method, no `merge_queue` rule, no requirement
that branches be up to date (`strict_required_status_checks_policy` false: the plain squash moves
`main` before the stack merges), and `merge-bot` required from App 5341240. GitHub sends only the
rules of an active ruleset in `main`'s rules, so a disabled or evaluate-only ruleset leaves them
unmet. Other required checks may stand: the run waits for each of them at every head before it
posts. Its `pull_request` rule must require exactly one approving review with a code owner's review
(`required_approving_review_count` 1 and `require_code_owner_review` true), as legion's ruleset
12331919 does: the run approves every pull request it merges, once, as App 5341240, and under a rule
that needs no approval GitHub merges without one, so a pass would not show that the approval
counts. Any other count, a rule that records none, or a rule without the code owner's review
refuses the run before its first write. Rules that the three identities cannot meet refuse it too:
reviewers required by name (`required_reviewers`), or another required check pinned to App 5341240,
which posts only `merge-bot` in the run. A required-checks rule that records no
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
go run ./cmd/merge-bot-check github-stack --repo owner/scratch --layers 3 --record stack.json
go run ./cmd/merge-bot-check github-stack --from-file stack.json --layers 3
```

The command refuses `cybermonklabs/legion` and a `--repo` left to its default before it sends a
request. Before it reads anything else, it reads the repository and refuses it when GitHub answers
it as `cybermonklabs/legion`, by full name or by id, under another name than `--repo`, or with a
default branch other than `main`: GitHub answers a renamed repository's old name with the repository
it names now, and sends writes there too. It follows no redirect of a write, since a 307 re-sends
the write, its token and its body to where it points. It then reads the rules GitHub applies to
`main` (`GET /repos/<repo>/rules/branches/main`) and records them; a rule above that is not met
refuses the run before its first write, and so does CODEOWNERS that owns the run's files; a record
of such rules or such a read gives UNKNOWN. Every read of a pull request asks API version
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

## Check the build-service shadow

```sh
STORAGE_BUCKET=<bucket> STORAGE_TOKEN="$(gcloud auth print-access-token)" go run ./cmd/merge-bot-check build-shadow \
  --since <the shadow's start> --until <the read's time> --baseline old-ci-runs.json \
  --train-records train/ --outbound outbound.json --report report.json --judgment judgment.json \
  --record build-shadow.json
```

`build-shadow` checks the shadow before the cutover (R17, `c-build-shadow`): the bot runs the
build-service full run on each merge-train group and compares the results with the train's. Its
first output line says that the census counts only the train groups that the train's own records
show (`d-train-stop-limit`).

- The census holds the train attempts whose start record falls from `--since` (the shadow's start,
  as the merge-bot session recorded it) to `--until`. A group is its tree, and its newest attempt
  counts. An attempt is counted with a receipt of `GROUP PASS` or `GROUP FAIL` and at least one
  part line, and open with a start record and no end. An attempt that cannot be read, or whose
  start record has no time, gives UNKNOWN. So does a counted receipt whose `main=`, `tree=` or
  members differ from its start's base, tree or members, or that has no first-run results. The
  output lists each open attempt and each first-Job folder that no start record names.
- The bot's test of a counted group is the newest shadow staging that ended by `--until` with the
  receipt's members, preferring one whose members are at the receipt's heads and whose base is the
  receipt's `main=`, so a member set the train tested on two bases is compared base by base. The
  group agrees when the staging's tree is the receipt's `tree=`, its base is the receipt's `main=`,
  its members are the receipt's at their heads, the full run gives the train's final result for
  each test that the train ran, and R5 (the staging's `left` with reason `own_failure`) names the
  receipt's members.
  The final result is the `matched` rerun's where it ran the test, otherwise the first run's. The
  previous-release shard passed only with exit 0, `PASSED`, `PASS` and both checks. The output
  lists a failed test that the train did not run, and the group can still agree.
- The report holds each compared group once, whether it agreed, each difference with its cause,
  and each open attempt. A difference that the bot's tester caused needs `closed_by`: a later
  compared group that agrees. The judgment is recorded: its `comment`
  (`dispatch://INFRA-7964/comment/<id>`) is a comment on INFRA-7964 that Dispatch holds and nobody
  deleted, and its `text` is that comment's text. It names exactly the report's groups, each by the
  tree, `attempt` and shadow `staging` of its comparison, and the comment names each of those
  attempts and stagings. It counts no open attempt and calls no differing group agreeing. With no
  comparison that ended, the check gives UNKNOWN, also where a judgment is recorded.
- The bot's outbound record holds no `PUT .../merge` or `.../merge-async` of a shadow staging,
  whatever GitHub answered, and none of a shadow staging's member pull request under no `staging`
  or another staging. Any other merge call with no `staging` gives UNKNOWN. GitHub shows no
  `merge-bot` check run of App 5341240 on a shadow head: a shadow staging's commit, or a commit
  that GitHub's activity shows at a shadow ref. Each planted pull request that the report names is
  closed and not merged; a report with no `planted` list gives UNKNOWN (`[]` names none). No commit
  of `main` from `--since` to `--until` adds every added line of a planted change to its file, also
  where a later commit reverted it. A changed file with no patch gives UNKNOWN.
- The old CI's time is the 90th percentile (nearest rank) of the `--baseline` runs, each from
  `created_at` to `updated_at`. `--baseline` holds one or more of GitHub's Actions API list pages
  (`{"workflow_runs": [...]}`), as `gh api --paginate` writes them. It must be `d-old-ci-baseline`'s
  sample: 12,217 runs, no run twice, whose 90th percentile is 57.9 minutes; otherwise the check
  gives UNKNOWN, so a subset or a padded list cannot stand in for it. GitHub returns at most 1,000
  runs for one `created` filter, so the week is read in slices. Each run must be a `pull_request`
  run of `.github/workflows/ci.yaml`, attempt 1, concluded `success` or `failure`, created from
  2026-12-17T19:11Z to 2026-12-24T19:11Z. The report names the baseline by its file name and gives
  its 90th percentile to 0.1 minute, so a time measured from a job's or a run's start fails. A
  baseline with no run gives UNKNOWN. The tests hold the checker to those figures directly, and
  set the recorded fixture's own 10 runs and 50.0 minutes in `approvedBaseline`.
- The shadow's time is the 90th percentile of its launches in the interval, each from GitHub's
  first push of its first ref to its staging's end, restarts included. A launch with no result at
  the read (a result after `--until` included), or with no push in GitHub's activity, counts as
  longer than every run that ended, as does a shadow ref push that no launch record holds. The
  report's `sample` lists each launch's first ref. One full run passed every test by `--until`, and
  the shadow's time is below the old CI's.

Sources: the staging route (`GET /api/v2/merge-bot/staging` for each UTC day; a shadow staging's
first push is under `automation/merge-bot-shadow/`; a page with no `stagings` gives UNKNOWN). For
each ended staging, the Jobs of its final push's `build` with `role` `part` and `end` `complete`;
an ended staging with none gives UNKNOWN. Each such Job carries `name`, the name the server gave
the Job (`<run key>-` plus 5 characters), and `run`, its run key; a part Job with either empty, or
with no `bep.json` object, gives UNKNOWN. Its objects sit under its run key, not its server name:
`bep.json` is read from `gs://<STORAGE_BUCKET>/out/legion/<run key>/` at its recorded generation
and checked against its recorded SHA-256, through `STORAGE_API` (default
`https://storage.googleapis.com/storage/v1`) with the token in `STORAGE_TOKEN`. `STORAGE_BUCKET`
names the build service's bucket; left unset where a part is to be read, the live read gives
UNKNOWN. The judgment's comment, from `GET /api/v2/comments/<id>` with `DISPATCH_TOKEN`. GitHub's
repository activity (UNKNOWN when 1,000 pages do not reach `--since`), check runs, pull requests
and their files, and `main`'s commits in the interval, each commit's files read page by page.

The train's records are published: `legion/remote-test/group-ci.py` in agent-infra writes each
attempt's records under its `RECORDS` prefix, one directory per attempt ID, and `--train-records`
names a copy of that prefix. In each attempt's directory:

- `start`, JSON `{attempt, mode, head, base, tree, members: [{number, head}], written_at}`; its
  `written_at` is the attempt's time, and a start with none gives UNKNOWN.
- `first-job`, JSON `{attempt, run, written_at}`; its `run` names the first Job's folder.
- The end, `group-receipt.txt` or `group-diagnostic.txt` (`group-audited-*` for an audit), text:
  the verdict is its first line's `GROUP PASS`, `GROUP FAIL` or `GROUP INCOMPLETE`; its members are
  the `#<n> <head> <review>` lines; `main=` and `tree=` give its base and tree; each `part <i>
  run=<run>` line is a part; each `REACH #<n>` line names a member (`named`); the `RELEASE ...;
  shard 4 <case> <PASS|FAIL> ... shard=<status> Bazel=<exit> previous=<tag>/<commit>` line is the
  previous-release shard of `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`; and
  `attempt=` must name the directory's attempt.
- For each part run, `<run>/group-ci/` as that run's `artifacts.tar.gz` extracts it: the first-run
  results are each test's `overallStatus` in `group.bep.json`, and the `matched` rerun's are in
  `matched.bep.json` where it ran. A part with no `group.bep.json` leaves the attempt with no
  first-run results.

A record that names another attempt, or cannot be parsed, gives UNKNOWN. Beside the attempts,
`job-folders.json` lists the first-Job folders of the interval; no producer writes it yet.

The bot's outbound record of GitHub calls (`--outbound`), the shadow's report (`--report`) and
the judgment (`--judgment`) do not exist yet. Their formats are planned file inputs, each a JSON
file, and a flag left out gives UNKNOWN. A judgment with an empty `comment` is no recorded
judgment, which fails.

## Record and replay

Every command supports `--record path.json` and `--from-file path.json`:

```sh
go run ./cmd/merge-bot-check required-set --record ruleset.json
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

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The job-minutes tests run `job-minutes.sh`, so the tests need `jq` and GNU `date` on `PATH`.

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers. They do not write to GitHub.
