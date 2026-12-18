# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set
go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --day YYYY-MM-DD --record private-names.json
go run ./cmd/merge-bot-check goal --from <the cutover time, RFC 3339> --days 7
```

These commands only read. The default repository is `cybermonklabs/legion`.
Use `--repo owner/name` to select another repository. GitHub reads use `GH_TOKEN`
when set. `--github-api` changes the API base URL, including for local process
checks. Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Use `merge-bot-check --help` to list the checks. Use
`merge-bot-check <subcommand> --help` for its purpose, evidence, exits and flags.
Both help forms accept `-h` and exit successfully without reading an API.

- `staging` checks a push run's SHA, two-level staging ref, selection, job set,
  shared-cache reads and native Bazel writes. It reads attempt 1 only. The run,
  the staging gates and every selected leg must pass. Each
  non-empty leg supplies its log and `bazel-bep-<job>-<leg>` archive.
  The archive's `attempt.json` must identify the same run, attempt, job, leg,
  check run and head; the checker reads invocation options only from
  `ordinary/bep.json`. Each invocation must name a remote cache and enable
  `--remote_upload_local_results`. Disabled cache reads or test-result reuse
  fail the check. Unreadable or replaced evidence gives UNKNOWN.
  Recorded cache endpoints retain only scheme and host, not credentials or URL suffixes.
  Without `--sha`, it finds the staging whose push names the run.
- `required-set` checks that ruleset 12331919 is active and requires exactly
  `pr-title` from App 15368 and `merge-bot` from App 5341240, with
  `Legion verification` from App 5341240 once it is required. Another ruleset,
  any enforcement but `active`, any other required check (`ci-ok` among them), a
  check pinned to another App and a check that names no App fail; a record with
  no enforcement, no rules or no required checks gives UNKNOWN. The ruleset's
  `bypass_actors` must be empty, or hold only entries of `actor_type`
  `RepositoryRole`, `actor_id` 5 (the repository Admin role) and `bypass_mode`
  `pull_request`. Any other actor type (`Integration`, `Team`, `DeployKey`,
  `User`, `OrganizationAdmin` or another), id or mode (`always`, `exempt` or
  another) fails, and missing or null `bypass_actors` gives UNKNOWN. It holds
  the rules GitHub applies to `main` (`GET /repos/{repo}/rules/branches/main`,
  every active ruleset at any level) to the same set, and fails a required
  check there from any ruleset but 12331919, a `workflows` rule from any
  ruleset, or no `merge_queue` rule from ruleset 12331919. It reads `main`'s
  classic branch protection (`GET /repos/{repo}/branches/main/protection`) and
  fails any required status check there. A 404 `Branch not protected` or a
  protection with `enabled: false` is no protection; any other answer but 200,
  a 404 `Not Found` among them, gives UNKNOWN. GitHub sends `bypass_actors`
  only to a caller with write access to the ruleset, and classic protection
  only to a token that may read it, so the cutover's reading needs such a
  token; the GitHub App token reads neither today. It also reads
  `.github/workflows/ci.yaml` on `main`, aliases resolved, and fails while its
  `on:` key names `merge_group`, or when a record holds another file or ref, or
  text whose git blob hash is not its `sha`. A live read whose text and `sha`
  differ gives UNKNOWN, and so does a file it cannot read whole: not one YAML
  document, a repeated or merge (`<<`) key, no `on:` key, or an event that is
  not a non-empty string or is a block scalar.
- `writer` matches every queue addition and removal with a confirmed journal
  entry. A manual removal needs `dequeue`. Every other removal needs `removed`
  with the same reason. The ruleset's bypass list must pass the same rule as in
  `required-set`: empty, or only `RepositoryRole` 5 in mode `pull_request`.
  Missing or null `bypass_actors` gives UNKNOWN. Recorded queue reads bind
  event heads. A removal's `beforeCommit` is not a pull-request head. A missing
  or conflicting binding gives UNKNOWN. The journal route must exist.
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
  request is ready at a time when the latest recorded group at or before it lists the pull
  request as a member or leaves it out `beyond_size`, `waits_for_cap` or `stack_not_proven`, or
  when it is a member of a staging in flight then. The latest group at or before a time is, in the
  order Dispatch's own lookup orders groups, the highest of the groups whose `pass_at` is at or
  before it: the highest `judgement`, then the latest `pass_at` and the highest id, since `pass_at`
  is a pod's clock; a group with no judgement gives UNKNOWN. Where no staging in flight holds a pull
  request and the latest group leaves it out `fact_not_read` or `not_judged`, that group made no
  readiness judgement of the pull request, so its readiness then is unknown, never "not ready". A
  pull request ready at no time in the window whose readiness is unknown at one gives UNKNOWN, and
  so does one with a record of unknown readiness before its first ready record. An hourly reading
  is UNKNOWN when one of the
  top-ranked 10% whose readiness there is unknown has waited over 4 hours and none that is ready
  has; the backlog rule is UNKNOWN when the unknown readiness at the start or the end could change
  its answer. The population is every pull request ready
  and not merged at any time in the window. Each one's first ready record, read back to its
  creation, gives its first ready time and its delivery rank; a left-out row recorded before the
  groups read answered ranks takes the rank of the pull request's earliest record that has one,
  and the report counts those. A rank not read, redacted or never recorded gives UNKNOWN, so use
  a Dispatch token that sees every project. A wait runs from the first ready time to GitHub's
  `merged_at`, or to the window's end. The check fails when the top-ranked 10% (rounded up, by
  `mergewindow.CompareRank`) wait over 2 hours at the median; when, at any hourly reading, the
  oldest of them ready and not merged has waited over 4 hours; when merges a day fall below the
  floor, the smaller of the week before's merges a day and the window's newly ready pull requests
  a day, which is 0 after a week before with no merges, so the floor cannot fail then; when more
  pull requests are ready and not merged at the end than at the start;
  when 20% or more of group runs are cancelled; or when a commit the bot merged adds a failed test
  not on `main`'s record. A window with no ready pull request gives UNKNOWN. The report also
  prints the median wait of the merged pull requests and the runner job-minutes of both weeks,
  from `--job-minutes-file` (below); these gate nothing.
  Merged pull requests come from one GitHub search per day, `is:merged base:main`, so merges a day
  count merges into `main`; group runs come from separate push and merge-group queries per day. A
  day at GitHub's 1,000-result limit gives UNKNOWN rather than a partial verdict.
  Each pull request the window's merged search lists must have a `merged_at` inside the window and
  base `main` in its own facts, and each whose `merged_at` is inside it and whose base is `main`
  must be in the search; any other gives UNKNOWN naming it, and so does a merge in the window whose
  base was not read. A pull request merged in the window into another branch, a stacked one, landed
  nothing on `main`: the report lists it outside the count, it needs no landed evidence, and it
  waits no longer. A number that the merged search of the window or of the week before lists more
  than once, which a recorded file can hold, also gives UNKNOWN.
  Both merged searches are held to main's own first-parent history, which goal reads with `git log
  --first-parent` at `--main-ref` (`origin/main` by default) in the checkout it runs in, at no
  GitHub cost; fetch the ref first. The bot squash-merges, so each landed pull request is one
  commit whose subject ends `(#N)`. `main` moves forward through its first-parent commits in
  order, so a pull request merges no earlier than its commit's committer date and no later than
  the merge of any commit `main` reached after it; the merge queue committed a group before `main`
  moved to it, and on cybermonklabs/legion a merge came up to 9 hours after its commit. Each such commit
  committed in the week before or the window, by committer date, that `main` reached no later than
  the newest merge a search lists (or, when the searches list none, committed before the window)
  must be listed by a merged search, or its own facts must merge it after the window's end. Any
  other gives UNKNOWN naming it, so a short or broken week-before search over merges `main` shows
  is never read as a floor of 0, while a genuinely empty week, its history empty too, keeps the
  floor of 0. A commit `main` reached after the newest searched merge may have merged after the
  window's end; the report counts it and does not judge it. History that cannot be read (no such
  ref, git fails) or whose
  tip is older than the window's end gives UNKNOWN. Commits with no `(#N)`, direct pushes, are
  listed in the report and counted nowhere. goal records the history, so `--from-file` replays it.
  The bot's merges are read from its merge journal (`GET /api/v2/merge-bot/journal`, one row per
  unit: its staging, action, `main_before`, the times of its intent, post and confirmation, its
  refusal, and its ordered layers, each the pull request, its tested head and its squash commit),
  over the same days as the groups and stagings, and recorded. A receipt is a confirmed row whose
  action is `merge` or `found_done`: the bot's own landing of those layers, whatever `merged_by`
  reads, since a member another token merged at the tested head onto the commit the bot read is the
  bot's own merge. The receipts bind first: each pull request merged into `main` in the window
  binds to the receipt layer whose commit is its squash commit, at its number and merged head, and
  that receipt to its staging, of which it must be a member.
  A merge that matches no receipt leaves the failed-test rule when a person merged it, the admin
  bypass: the report names it, and it counts for the floor and the waits as every merge does. One
  that App 5341240 merged, one whose identity was not read, one that two receipts hold, and one
  whose receipt names another head or a staging the record lacks, give UNKNOWN naming it.
  `main`'s first-parent history orders a staging's merges. A group whose members all merged is held
  to the tested tree: its last commit's tree, the staging commit's tree and the tree of the
  staging's last push's run are one. A group the bot stopped part way is judged on that run's
  failed targets alone, since its tree held each merged member, and the report names it partial
  with its merged members. Where any merge the bot counts as its own has no readable evidence, the
  week's failed-test rule is UNKNOWN, naming the staging, its merges and the reason, and the waits,
  the floor, the backlog and the cancellation rule are still judged and reported. Failed targets of
  the run must occur at the same input key in the complete main record selected at the last merge's
  time, else the check fails naming the last commit or the run, the staging and its merged pull
  requests. Evidence never comes from a later descendant.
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
  `GH_TOKEN`, for the first token, again after each wait for a reset, and once on a 401, when it
  sends the refused request again, since a GitHub App installation token lasts an hour. A command
  that fails, or a second 401, makes the collection UNKNOWN, naming the command's exit. goal never
  logs, records or prints the token or anything else the command prints.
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
  or not loaded whole; or when it counts no run. c-goal runs with the cybermonklabs App
  installation:

  ```sh
  cmd/merge-bot-check/job-minutes.sh --dataset <spend dataset> --from <cutover> --days 7 > job-minutes.json
  go run ./cmd/merge-bot-check goal --repo cybermonklabs/legion --from <cutover> --days 7 \
    --job-minutes-file job-minutes.json \
    --github-token-command 'gh-app-token agent --owner cybermonklabs --repo legion' --record <file>
  ```

  The merged searches spend GitHub's search budget instead, 30 calls a minute that every session on
  the identity shares, whose calls left never hold the core reads. Each search page carries the
  search's total, so no count request is sent. A search waits for that budget's reset when the last
  search response said no call was left, and a search GitHub refuses because another session spent
  the budget is sent again after the reset.

## In ci.yaml: a failure the group did not cause

Two commands run inside ci.yaml's own runs, on a merge group and on the bot's staging run. Only a
merge group lands on their pass: the bot still splits a staging group whose run concluded failure
(`dispatchFailed` in `internal/dispatch/mergebot/staging.go`).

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
binary when a caller needs to distinguish exit 3 from exit 1.

## Measure a scratch merge queue

`github-groups` writes. Use an explicitly named scratch repository whose queue:

- Builds and merges up to 50 entries with `HEADGREEN` grouping and `SQUASH` merges.
- Has a minimum group size of 1 and a minimum-size wait of 0 minutes.
- Has a recorded positive check-response timeout.
- Requires `pr-title` and `merge-bot`, in a ruleset whose enforcement is `active`.

The recording must retain all these settings. An absent setting, or a ruleset that is not
active, gives UNKNOWN.
Use an installation token in `GH_TOKEN` that can create refs, commits, pull
requests and check runs, and enqueue pull requests.
For each pull request, retain the head check made with that same enqueue token.
Its `app.id` must identify GitHub App 5341240 and its head must match the pull request.
Missing, different or unbound App identity gives UNKNOWN, before any queue entry.
Before it enters any pull request, the checker waits up to 10 minutes for every required
check other than `merge-bot` to succeed at each pull request's head, from the pinned App if the
ruleset names one. It does not post `pr-title` itself: the scratch repository's Actions workflow
must post that check. Missing, unfinished or failed checks give UNKNOWN on timeout, naming the
pull request and check; no entry is attempted.

```sh
go run ./cmd/merge-bot-check github-groups --repo owner/scratch --entries 10 --record groups.json
go run ./cmd/merge-bot-check github-groups --repo owner/scratch --entries 10 --last-group-differs --record different.json
go run ./cmd/merge-bot-check github-groups --from-file different.json --last-group-differs
```

Before any write the command reads the repository's own name and id from GitHub
(`scratch_repository.go`, the guard every scratch check shares). It refuses
`cybermonklabs/legion` by name or by id, any name GitHub answers as another repository (a
renamed repository's old name, such as `sjawhar/legion`, resolves to its new one), and a
default branch other than `main`. It never follows a redirect of a write, since a 307 would
re-send the write to the repository the old name now names. It creates one-file pull requests,
posts checks and enqueues them. It records the merge groups, their trees, check
results, merge times and queue timeline. Every earlier prefix group must have a
recorded failure. Missing earlier-group evidence gives UNKNOWN. The normal case
needs every pull request to merge together after the final group's check, at most 5 minutes
after the last entry: the latest `AddedToMergeQueueEvent` of the timeline. An entry with no
recorded time gives UNKNOWN. The different-tree control keeps failing every newly formed merge
group, including rebuilt groups, until every entry has left the queue, and passes only when none
merged. Its recording includes the final queue; an unreadable or missing final queue gives UNKNOWN.
If the measurement deadline expires, the command reports UNKNOWN with the timeout, including when
an in-flight GitHub request is interrupted.
On every exit the command dequeues its own entries still queued, including after a timeout or
partial enqueue; it does not dequeue unrelated entries. It retains the scratch refs and pull
requests as evidence and does not alter a repository's rulesets.

## Prove the handover in a scratch repository

`handover` plays the cutover and its rollback ("The handover" in the merge bot's design) in an
explicitly named scratch repository with ruleset 12331919's queue settings, and checks that each
required check has a producer on each merge group GitHub builds. It refuses `cybermonklabs/legion`.
It needs two tokens: `GH_TOKEN`, the merge bot's App 5341240, for every commit, pull request,
check run, entry and removal, and `GH_RULESET_TOKEN`, used only to read and write the scratch
ruleset's required checks and queue sizes.

```sh
go run ./cmd/merge-bot-check handover --repo owner/scratch --record handover.json
go run ./cmd/merge-bot-check handover --repo owner/scratch --wrong-order --record wrong-order.json
go run ./cmd/merge-bot-check handover --repo owner/scratch --keep-settings=build --record keep-build.json
go run ./cmd/merge-bot-check handover --from-file handover.json
```

The run, in order:

1. It requires `ci-ok` and `pr-title` from App 15368, sets the queue to 5 entries to build and 10
   to merge, as ruleset 12331919 stands, and makes a mirror of `ci.yaml` main's only workflow
   (removing every other workflow, which would be a second producer): `ci-ok` and `pr-title` on
   pull requests and merge groups, each merge-group job held for two minutes so entries stay queued
   while the run acts.
2. Then two cycles. Each enters three pull requests as the bot, in land mode, and a fourth outside
   the bot's journal, which the bot removes once its merge group has its checks, before the
   ruleset changes.
3. With the bot's entries queued, it requires `pr-title` (App 15368) and `merge-bot` (App
   5341240), then raises the queue sizes one at a time: the first cycle `max_entries_to_build` to
   50, the second both to 50. The cutover pull request, which removes ci.yaml's `merge_group`
   trigger and moves the merge-group `pr-title` into a workflow of its own, enters through the bot
   and must merge with `pr-title` and `merge-bot` passed on its merge group.
4. Rollback: the bot removes its three entries from the tail, one per queue read, then goes to
   stage mode on an empty queue. While a rollback is open, any entry (by any writer), any rise of a
   queue size and a second rollback step each fail.
5. It requires `ci-ok` and `pr-title` again with the queue back at 5 and 10. The revert is the only
   entry: it leaves once unmerged, enters again, and must merge with `ci-ok` and `pr-title` passed
   on its merge group.

The record holds every ruleset write as read back (required checks and queue sizes), every mode
change, entry, removal and queue read in order (the steps `by: bot` are the bot's journal), and
every check run on each merge group. The check fails when a merge group lacks a check that was
required while it was queued, and names the order that caused it; a group GitHub builds for an
entry already queued during a rollback is a rebuild, whichever read shows it. The controls each
exit 1 naming their failure:

- `--wrong-order` enters the cutover pull request while `ci-ok` is required;
- `--entry-ahead` puts an entry ahead of the revert;
- `--drain-from-head` goes to stage mode with entries queued and removes the head;
- `--keep-settings=build` and `--keep-settings=merge` return `ci-ok` with that size left at 50.

A GitHub that merges a guarded entry anyway gets its own message (`GitHub merged #N though ...`).
A record with no entry, no merge group or no queue read is UNKNOWN. On every exit the run removes
what it left queued, from the tail. The fixtures under `testdata/handover` are the GitHub
stand-in's recordings of each order: `HANDOVER_RECORD_FIXTURES=1 go test -run TestHandoverStandIn
./cmd/merge-bot-check/` writes them again, and Biome formats them.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The job-minutes tests run `job-minutes.sh`, so the tests need `jq` and GNU `date` on `PATH`.

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, including both scratch-queue outcomes. They
do not write to GitHub or prove GitHub's queue behavior.
