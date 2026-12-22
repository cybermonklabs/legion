# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --day YYYY-MM-DD --record private-names.json
go run ./cmd/merge-bot-check goal --from <the cutover time, RFC 3339> --days 7
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --record verdict-time.json
```

These commands only read. The default repository is `cybermonklabs/legion`.
Use `--repo owner/name` to select another repository. GitHub reads use `GH_TOKEN`
when set. `--github-api` changes the API base URL, including for local process
checks. Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Use `merge-bot-check --help` to list the checks. Use
`merge-bot-check <subcommand> --help` for its purpose, evidence, exits and flags.
Both help forms accept `-h` and exit successfully without reading an API.

- `staging` checks the merge bot's staging push run of `.github/workflows/ci.yaml`: a `push`
  run on a two-level staging ref `automation/merge-bot/<staging>/<n>`, at the staging's SHA. It
  reads attempt 1 only. The run's `actor` and attempt 1's `triggering_actor` must each be App
  5341240's bot user, `legion-implementer[bot]` with id 343353655, by login and id: any other
  identity fails, and a missing or unreadable one gives UNKNOWN. A re-run, by anyone, is caught
  by the later-attempt rule below. The run and its job `ci-ok` must pass: `ci-ok` is ci.yaml's
  own verdict over every job the run's graph route started, and it decides a staging as main's
  ruleset decides a merge group. A `pr-title` job, which does not run on that push, or a verdict
  job under a `(dispatch)` or `(staging)` name fails the check. Each `bazel-bep-<job>-<leg>`
  artifact the run's test legs uploaded must be this run's at this head, as GitHub's artifact
  listing names them, and the run must have no later attempt, whose legs would replace the
  artifacts. Each holds the leg's ordinary Bazel run's BEP at `ordinary/bep.json`, from which the
  checker reads invocation options only, or `empty-part` for a leg that ran no test. Each
  invocation must name a remote cache and enable
  `--remote_upload_local_results`. Disabled cache reads or test-result reuse fail the check. A run
  with no such artifact, or unreadable or replaced evidence, gives UNKNOWN. An archive can also hold
  the leg's test logs, so the checker downloads each to a temporary file that it unlinks at once,
  and reads only `ordinary/bep.json` from it. An archive over 2 GiB is UNKNOWN: the refusal names
  the size GitHub declares, or says the download passed 2 GiB. Recorded cache endpoints retain only
  scheme and host, not credentials or URL suffixes.
  Without `--sha`, it finds the staging whose push names the run.
- `required-set` checks that ruleset 12331919 is active and requires `ci-ok`
  and `pr-title` from App 15368 and `merge-bot` from App 5341240. It accepts
  `Dispatch verification` from App 5341305, the App named by `DISPATCH_APP_ID`.
  Another ruleset, any enforcement but `active`,
  any other required check, a check pinned to another App and a check that
  names no App fail. A record with no enforcement, no rules or no required
  checks gives UNKNOWN.
  `private-names` is one such other check: `private-names.yaml` posts it on
  pull requests into `main` as an advisory check, which the ruleset must not
  require.
  The ruleset must hold no `merge_queue` rule, set
  `strict_required_status_checks_policy` to false, keep its
  `required_linear_history` rule, and allow squash alone in its `pull_request`
  rule's `allowed_merge_methods`. The ruleset must require one approving review
  with or without `Dispatch verification`, or zero approving reviews with
  `Dispatch verification`. With zero approving reviews, both the ruleset and the
  rules GitHub applies to `main` must require the check from App 5341305.
  A ruleset with no `pull_request` rule fails. A record that lacks the policy,
  the merge methods or the review count gives UNKNOWN. The
  ruleset's `bypass_actors` must be empty, or hold only entries of `actor_type`
  `RepositoryRole`, `actor_id` 5 (the repository Admin role) and `bypass_mode`
  `pull_request`. Any other actor type (`Integration`, `Team`, `DeployKey`,
  `User`, `OrganizationAdmin` or another), id or mode (`always`, `exempt` or
  another) fails, and missing or null `bypass_actors` gives UNKNOWN. It holds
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
  token; the GitHub App token reads neither today. It also reads
  `.github/workflows/ci.yaml` on `main`, aliases resolved, and fails when its
  `on:` key does not name `merge_group`, which the rollback to GitHub's merge
  queue needs, or when a record holds another file or ref, or
  text whose git blob hash is not its `sha`. A live read whose text and `sha`
  differ gives UNKNOWN, and so does a file it cannot read whole: not one YAML
  document, a repeated or merge (`<<`) key, no `on:` key, or an event that is
  not a non-empty string or is a block scalar.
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
  bot judged, since the bot judges its staging push run at attempt 1 alone. A run whose
  `run_attempt` (`GET /actions/runs/<run>`) is not 1 leaves
  the week's failed-test rule UNKNOWN, since GitHub deletes a re-run job's earlier artifacts and
  attempt 1's failed-target files may be gone. A group the bot stopped part way is judged on that
  run's failed targets alone, since its tree held each merged member, and the report names it
  partial with its merged members. Where any merge the bot counts as its own has no readable
  evidence (its staging run, jobs, failed-target files, trees or the main records cannot be read),
  the week's failed-test rule is UNKNOWN, naming the staging, its merges
  and the reason; the collection goes on, and the waits, the floor, the backlog and the
  cancellation rule are still judged and reported. Failed targets of the run must occur at the same
  input key in the complete main record selected at the last merge's time, else the check fails
  naming the last commit or the run, the staging and its merged pull requests. Evidence never comes
  from a later descendant.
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
  source it could not read. A Dispatch change of an issue is checked for the one pull request
  `GET /api/v1/issues/{key}` names, the issue's newest open one, else its newest merged or closed
  one (`GET /api/v2/issues/{key}` names none): where the issue holds other open pull requests, or
  a pull request only its links name, the journal's rows of those go unchecked. The required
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

## In ci.yaml: a failure the group did not cause

Two commands run inside ci.yaml's own runs, on a merge group and on the bot's staging push. Only a
merge group lands on their pass: the bot still splits a staging group whose run concluded failure
(`internal/dispatch/mergebot/staging.go`).

`failed-targets` runs in a test leg whose verdict failed (`.github/scripts/leg-failed-targets.sh`).
It writes the leg's failed-target file, the format `internal/dispatch/mergebot/cause.go` defines,
from `bazel-cache verdict`'s report (each target's status and the packages the command deleted),
one `bazel query` file per failed target and ci.yaml's executed files, following every symlink
those paths cross or hold. The leg uploads it as `bazel-failed-<check run id>`. It exits 0 once the
file is written, complete or not: a file that cannot show every failed target and the files it
reads says why, and nothing lands on it.

`untouched` runs in ci-ok (`.github/scripts/ci-ok-untouched.sh`):

```sh
bazel run --config=ci //packages/envoy/cmd/merge-bot-check -- untouched --run <run id> \
  --self <ci-ok's check run id> --base <base.txt's commit> --head HEAD [--staging] --record untouched.json
```

It reads the run's attempt-1 jobs, leaving out ci-ok's own, with the rules the bot reads a red
group by (`mergebotgithub.RunFailuresOf`), each failed leg's file, and `git diff` from the base to
the head in the checkout, and passes only when `mergebot.FindCause` finds the group's change
reaching no failed target of a complete run with no job cancelled. ci-ok then passes the run with
the test legs still failed. `--from-file untouched.json` replays a reading.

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

## The one carrier of each required check

`required_check_carriers_test.go`, the Bazel test `required_check_carriers_test`, reads
every workflow file that runs on more than `workflow_call`. It holds each name of the
required-check list in force (the ruleset's, `cutoverChecks`, with `ci-ok` and
`private-names`) to the jobs it pins by file, job id, `name:` and `if:`. It fails a second
job that can carry one of those names, by its id or a literal of its `name:`; any job of a
name an App posts (`merge-bot`, `Dispatch verification`); a carrier whose `name:` or `if:`
differs from its pin; a carrier that is gone; and a workflow it cannot read. A change to a
carrier changes its pin in the same pull request.
