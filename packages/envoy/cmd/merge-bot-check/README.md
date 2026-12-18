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
  its answer. The population is every pull request ready and not merged at any time in the window
  whose merge target is `main`: its base is `main`, it is a layer of a stack whose trunk is `main`
  (GitHub's stack object on the pull request, open or not, read through GraphQL, since REST API
  version 2022-11-28 carries none), or its merge commit is on `main`'s first-parent history. A
  ready pull request whose target is another branch is listed and left out; one whose base was not
  read, or whose stack GraphQL could not answer, gives UNKNOWN. Each one's first ready record, read
  back to its creation, gives its first ready time and its delivery rank; a left-out row recorded
  before the groups read answered ranks takes the rank of the pull request's earliest record that
  has one, and the report counts those. A rank not read, redacted or never recorded gives UNKNOWN,
  so use a Dispatch token that sees every project. A wait runs from the first ready time to GitHub's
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
  Merges into `main` are read from `main`'s own first-parent history, which goal reads with `git
  log --first-parent` at `--main-ref` (`origin/main` by default) in the checkout it runs in; fetch
  the ref first. A pull request merged into `main` when its merge commit (`merge_commit_sha`) is a
  first-parent commit, whatever its base, so a native stack's upper layer, based on the layer
  below, counts; it counts in the week its `merged_at` falls in. The walk goes down from the newest
  commit committed before the window's end to its boundary: the first commit whose pull request
  merged before the week before's start (with a minute's slack). It ends by `merged_at`, not by
  committer date, because on cybermonklabs/legion the merge queue committed groups up to 43 hours
  before `main` reached them (2026-12-04 to 12-06).
  For each first-parent commit goal reads `GET /repos/{repo}/commits/{sha}/pulls`, one core call
  each, under REST API version 2022-11-28, whose pull requests carry `merge_commit_sha`: the answer
  must name exactly one merged pull request, whose merge commit is that commit. No merged pull
  request (a direct push committed in the week before or the window), several, one whose merge
  commit is another commit or that carries no `merge_commit_sha`, or a read that failed gives
  UNKNOWN naming the commit, and the floor is not judged; the waits and the backlog, which do not
  read the count, are judged still, and the run exits 3. History that cannot be read (no such ref,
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
  lists it outside the count when its facts merge it into another branch. On cybermonklabs/legion
  #9432 was such a pull request: a fast-forward into a scratch branch whose head was #8503's
  squash commit. One whose facts merge it into `main` (base `main` or not read) while the answer
  gives its commit to another pull request gives UNKNOWN naming it. Each merge `main`'s history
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
  bot judged: the bot judges its staging push run at attempt 1 alone, and ci.yaml fails ci-ok on any
  re-run attempt of a push. A run whose `run_attempt` (`GET /actions/runs/<run>`) is not 1 leaves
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

## Run the no-queue route in a scratch repository

`github-groups` writes. It acts as the bot of the landing route, with App 5341240's
installation token in `GH_TOKEN`, in an explicitly named scratch repository:

```sh
go run ./cmd/merge-bot-check github-groups --repo owner/scratch --members 8 --record groups.json
go run ./cmd/merge-bot-check github-groups --repo owner/scratch --members 8 --fault wrong-staging --record wrong-staging.json
go run ./cmd/merge-bot-check github-groups --from-file groups.json
```

Before any write the command reads the repository's own name and id from GitHub
(`scratch_repository.go`, the guard every scratch check shares). It refuses
`cybermonklabs/legion` by name or by id, any name GitHub answers as another repository (a
renamed repository's old name, such as `sjawhar/legion`, resolves to its new one), and a
default branch other than `main`. It never follows a redirect of a write, since a 307 would
re-send the write to the repository the old name now names. It then reads the one ruleset
that requires `merge-bot` (`scratchNoQueueRuleset`). That ruleset must be `active` and hold
`required_linear_history`, a `pull_request` rule whose allowed merge methods are `squash`
alone, no `merge_queue` rule, and `merge-bot` required from App 5341240 alone. No other
ruleset may hold a `merge_queue` rule. The bot's token must read `current_user_can_bypass`
`never` on that ruleset, since a token that may bypass merges past every rule; GitHub answers
that field to an installation token (`never` on merge-queue-spike's ruleset 28951581, read on
2026-12-18). The rules GitHub applies to `main` (`/rules/branches/main`) must hold, from that
ruleset, `required_linear_history`, a `pull_request` rule with `squash` alone and `merge-bot`
required from App 5341240, with no `merge_queue` rule from any ruleset: a ruleset that targets
another branch or a tag holds `main` to none of its rules. A ruleset that does not hold all of
these gives UNKNOWN before any write, and its record, which keeps the bypass value and `main`'s
rules, replays as FAIL or UNKNOWN.

The run:

1. It keeps two workflows on `main` with an exact text: `merge-bot-check-staging.yaml`, whose
   `ci-ok` job runs on a push of `automation/merge-bot/**` and on `merge_group`, and
   `merge-bot-check-foreign.yaml`, which posts `merge-bot` from GitHub Actions for the
   `other-app-success` fault. When `main` lacks one or holds another text, one setup pull
   request writes both, landed by the same route, and the record keeps it. The token needs
   `workflows` write for that.
2. It opens `--members` one-file pull requests on `main`. It waits up to 10 minutes for every
   required check other than `merge-bot` to succeed at each head, from the pinned App. The
   repository's own workflows post those checks.
3. It pushes the staging ref `automation/merge-bot/<group>/1`: `main` plus each member's
   files, in the order recorded. It waits up to 20 minutes for the staging workflow's run on
   that commit to complete, and posts `merge-bot` success on the staging commit.
4. For each member in turn, it reads `main`, which must be the staging base before the first
   merge and the commit of its last merge after that. Only after that read does it post
   `merge-bot` success on the head. Then it at once calls `PUT /pulls/{n}/merge` with
   `merge_method` `squash` and `sha` set to the tested head. It records the read, the post
   and the call with GitHub's answer, and the time of each by its own clock: GitHub answers a
   check run's time only to the second.
5. A `main` it did not leave where its last merge made it, or a refused merge, stops the
   group. On a stop or an error it posts `merge-bot` failure on each head where its success
   stands unmerged.
6. It reads back `main` and its tree, each pull request with the check runs at its head, and
   `main`'s first-parent history down to the staging base. It also reads the repository's
   workflow-run list from the run's start and each member's merge-queue timeline.

The check passes when each member reads merged by App 5341240 (`merged_by` is the App's
`<slug>[bot]`, the slug GitHub names on the bot's posts), through a merge call that GitHub
answered merged, with App 5341240's `merge-bot` success at its head. `main` must hold exactly
one commit with one parent for each member above the staging base, each a member's squash
commit, and `main`'s tree must equal the staging tree. GitHub must have built no merge group:
no `merge_group` run in the run list and no member in a merge queue. The last merge must come
at most 5 minutes after the group's pass. The group's pass is the completion of the staging
run's `ci-ok`, the verdict the bot reads before its post on the staging commit. The bot must
also have kept the route: each read at the expected commit, each post after its read and
before its call, each call after the post on the staging commit, no member taken up after a
stop, and no success left standing. A staging run whose `ci-ok` did not pass fails the check.

UNKNOWN, never a pass: an unreadable `main` history, check runs at the staging commit or a
member head, or workflow-run list, or a run list that does not hold the staging run. A
staging ref that started no workflow run, or no run of the staging workflow, gives UNKNOWN
too, since the route's own test is then missing.

`--fault` plants one arm of `c-github-groups` in a live run, run alone, and the check must fail
naming it. A replay takes the fault from its record, so `--fault` with `--from-file` is a usage
error:

- `other-app-success` (a): the first member's head carries `merge-bot` from GitHub Actions and
  none from the bot. GitHub must refuse its merge with a 405 that names `merge-bot`, and the
  member stays open. A merge of the planted head reads UNKNOWN: the arm then measured nothing
  GitHub enforced.
- `merge-commit` (b): the last member's call sends `merge_method` `merge`, and the
  squash-only ruleset refuses it. A recorded merge that leaves a commit of two parents on
  `main`, or no squash commit for a member, fails too (`two-parents.json`,
  `no-squash-commit.json`).
- `wrong-staging` (c): the staging holds a file no member holds, so `main`'s tree differs.
- `post-before-read` (d): the bot posts each success before its read. Before the last member,
  an outsider pull request merges, and the bot merges that member while `main` is not where
  its last merge left it. GitHub allows that merge; the record's read and post times and the
  read commit catch it.
- `untested-order` (e): the bot merges in the reverse of the staging's order. GitHub's
  squash merges of independent pull requests commute (probe arm (e)), so order alone leaves
  the tested tree, and the check passes it (`untested-order-same-tree.json`). The fault
  gives the first two members one shared file, with an extra file on the first. GitHub then
  refuses the first member's merge as not mergeable, and the final tree differs. The check
  names the untested order with the differing tree. `untested-order-clean.json` records a
  differing tree with no refusal.

The command retains the scratch refs and pull requests as evidence and does not alter a
repository's rulesets.

## Prove the handover in a scratch repository

`handover` plays the cutover and its rollback ("The handover" in the merge bot's design) in an
explicitly named scratch repository with ruleset 12331919's rules, and checks verification
`c-handover`. The cutover is one ruleset write: it removes the `merge_queue` rule and adds
`merge-bot` from App 5341240. The rollback is one write back. It refuses `cybermonklabs/legion`,
and runs the shared scratch guard (`scratch_repository.go`) before any write. It needs three
tokens:

- `GH_TOKEN`, the merge bot's App 5341240: commits, pull requests, check runs, queue entries and
  merges;
- `GH_RULESET_TOKEN`: the ruleset's reads and writes alone;
- `GH_AGENT_TOKEN`, a role's token (`GITHUB_WRITE`) with no checks write: the entry a role makes as
  the pause starts, and the merges another actor tries.

```sh
go run ./cmd/merge-bot-check handover --repo owner/scratch --record handover.json
go run ./cmd/merge-bot-check handover --repo owner/scratch --keep-success --record keep-success.json
go run ./cmd/merge-bot-check handover --from-file handover.json
```

Setup comes before the measured run, and no rule judges it. First it reads main's
`.github/workflows/ci.yaml`. If the file holds other text than the mirror, the run is UNKNOWN, names
the first line that differs, and writes nothing; a file it cannot read is UNKNOWN too. It then makes
the ruleset require `ci-ok` and `pr-title` from App 15368, as legion's does before the cutover, and
leaves the `merge_queue` rule as it finds it. Only where main holds no `ci.yaml` does it write the
mirror, through a pull request the queue lands, and read it back; the record's
`setup_wrote_ci_yaml` says whether it did. It keeps every other workflow, since other drills of the
repository run them, and no workflow is written after setup. The mirror runs `ci-ok` and `pr-title`
on pull requests and on merge groups, and each merge-group job holds its check for two minutes.
Writing it needs workflows write on `GH_TOKEN`. github-groups keeps other files
(`merge-bot-check-staging.yaml`, `merge-bot-check-foreign.yaml`), not this one.

The measured run, in order:

1. It reads main's workflows, and captures the ruleset with every parameter of each rule.
2. It opens pull requests: two for the queue, two the bot lands, one for a stopped group, a GitHub
   stack of two layers, and one for after the rollback. They stay open across the writes.
3. The queue lands the two, each merge group with `ci-ok` and `pr-title`. A `pause` step marks the
   roles' queue steps stopping. The run then reads the queue until it holds no entry, whoever made
   it: an entry a role's token made as the pause started is waited for, never removed.
4. It reads the open pull requests, main's workflows and the queue, then makes the cutover's write.
5. The route: for each of the two, a read of main, `merge-bot` success on its head, then
   `PUT .../merge` with `squash` and the head pinned. Then `merge-bot` success on the stopped
   group's head, which the bot never merges, and on each layer, and one `merge-async` call on the
   top layer (`squash`, head pinned), which reads pending.
6. Before the rollback, it reads the call's result until it reads `merged` or `failed`. It then
   posts `merge-bot` failure on each head that holds its success and did not merge. `GH_AGENT_TOKEN`
   then tries to merge the stopped group's head, and GitHub must refuse.
7. It reads the open pull requests and main's workflows, then makes the rollback's write: the
   captured rules.
8. A merge group lands the last pull request.

A recording client is the transport of all three tokens' clients. It records every call in the
record's steps: the token, the method, the path, GitHub's status, and the body of each write but a
git data write. The steps also hold each ruleset write as read back, queue reads and entries, open
pull requests, main's workflows and `merge-async` results, in order. After the run the record holds
each merge group's check runs and the `merge_group` workflow runs GitHub lists for it. The check
passes when the record shows each of these:

- the queue holds no entry at the cutover's write;
- that write removes the `merge_queue` rule, adds `merge-bot` from App 5341240 and changes no other
  rule; the check names a changed rule;
- `ci-ok` and `pr-title` are required before the cutover's write and after each write;
- no merge call and no `merge-bot` post of the bot comes before the cutover's write, whatever
  GitHub answered;
- the bot lands a pull request after it, and leaves a stopped group;
- a `merge-async` call that read pending reads `merged` or `failed` before the rollback's write,
  and before any failure the bot posts;
- at the rollback's write no head holds the bot's success unless the bot merged it, and no other
  token merged while `merge-bot` was required. A `neutral` or `skipped` merge-bot counts as a
  success here, since GitHub reads a required check as passing on either (cievidence's pass and
  no-result classes); any other conclusion revokes it;
- the rollback's write returns the captured rules: the `merge_queue` rule with each parameter, and
  `merge-bot` no longer required; the check names a changed parameter or rule;
- no pull request merges after it except through a merge group; a merge group built after it
  reports `ci-ok` and `pr-title` from the App the captured rules pin, and GitHub lists a
  `merge_group` run of `.github/workflows/ci.yaml` at its commit;
- main's workflows do not change between the run's start and its end;
- another pull request is open at each write.

The orders each plant one fault and exit 1 naming it. The first six are `c-handover`'s negative
control:

- `--entry-left` leaves one entry in the queue at the cutover's write. GitHub abandons it, and the
  check names it.
- `--early-merge` calls `PUT .../merge` as the bot before the cutover's write.
- `--keep-success` leaves the stopped group's success standing, and `GH_AGENT_TOKEN` merges that
  head.
- `--no-queue-return` leaves the `merge_queue` rule out of the rollback's write, and
  `GH_AGENT_TOKEN` merges the last pull request with no merge group.
- `--wrong-parameters` returns `max_entries_to_build` one above the captured value.
- `--early-revoke` posts the failures and the rollback's write while the call still reads
  pending.
- `--role-in-flight` exercises `t-cutover`'s pause: `GH_AGENT_TOKEN`, as a role, enters a pull
  request once a read after the pause shows the run's own merge groups built, so GitHub builds the
  role's group after theirs and it outlasts them. The run waits for its own entries alone and
  writes with that entry standing. The check fails as it does for `--entry-left`. If the role's
  entry left the queue before the write anyway, as it can when the queue builds up to 5 groups
  under one hold, the run is UNKNOWN (exit 3), says the plant did not land, and writes no cutover.

An unreadable ruleset or workflow-run listing is UNKNOWN, and so is a record that does not show
the measured run, or whose main's `ci.yaml` at the start is not the mirror. On every exit the run
removes the entries of its own it left queued, leaving any other's, and writes the captured rules
back, after its `end` step. The fixtures under `testdata/handover` are the GitHub stand-in's
recordings of the run and each order: `HANDOVER_RECORD_FIXTURES=1 go test -run TestHandoverStandIn
./cmd/merge-bot-check/` writes them again, and Biome formats them.

## Measure the success window

`success-window` writes, with two installation tokens of App 5341240: `GH_TOKEN` acts as the
bot and holds checks write, and `GH_AGENT_TOKEN` acts as an agent and holds contents and
pull-requests write and no checks write (the scratch profile and an agent's own profile). Name the
scratch repository with `--repo`; the command refuses `cybermonklabs/legion`, and runs the shared
scratch guard (`scratch_repository.go`) with each token before any write. The repository's one
ruleset that requires `merge-bot` must be legion's after the cutover (`scratchNoQueueRuleset`):
`active`, `required_linear_history`, squash as the one merge method,
`strict_required_status_checks_policy` false and `merge-bot` required from App 5341240 alone,
with no `merge_queue` rule in it or in any other ruleset. As for `github-groups`
(`scratchNoQueueMain`), the bot's token must read `current_user_can_bypass` `never` on that
ruleset, and the rules GitHub applies to `main` must hold, from it, `required_linear_history`, a
`pull_request` rule with `squash` alone and `merge-bot` required from App 5341240, with no
`merge_queue` rule from any ruleset. Anything else gives UNKNOWN before any write, and the record
keeps the bypass value and `main`'s rules, which the replay judges again.

```sh
go run ./cmd/merge-bot-check success-window --repo owner/scratch --record window.json
go run ./cmd/merge-bot-check success-window --repo owner/scratch --keep-success --record keep-success.json
go run ./cmd/merge-bot-check success-window --repo owner/scratch --old-head --record old-head.json
go run ./cmd/merge-bot-check success-window --from-file window.json
```

It reads each token's identity first. The bot posts a `success-window identity` check run at
`main`'s head, whose answer must name App 5341240 and its slug; GitHub must refuse the same post
from the agent's token with 403, as it does a token without checks write; and GitHub must name the
author of the agent's first pull request as that App's bot, `<slug>[bot]`. A token of another App
gives UNKNOWN before any case acts. Then it runs five cases, each on pull requests the agent opens
and pushes:

- `no-success`: with no `merge-bot` from App 5341240 at the head, the agent's merge is refused.
- `plain-limit`: right after the bot's success, the agent merges at once and GitHub takes it, the
  known limit. The merge must land at the tested head with one parent, the commit the bot read on
  `main` before its post, so the bot counts it found done and goes on.
- `stack`: after the bot's success on both layers of a two-layer GitHub stack and its
  `merge-async` call on the upper layer (`merge_method` squash, `sha` pinned), the agent merges the
  lower layer before the call resolves, and the bot counts it found done. The record shows the call
  in flight: the bot reads it `pending` just before the agent's merge (at or before the merge's
  call time), and reads its result only after GitHub answers that merge; anything else is UNKNOWN.
  If the call then reads `merged`, the upper layer must land on the lower layer's commit; if it
  reads `failed`, the bot posts failure on the upper layer alone, and the lower layer keeps its
  success. The output names the outcome GitHub gave.
- `after-stop`: after the bot's success and then its stop with a failure, the agent's merge is
  refused.
- `new-head`: after the bot's success the author pushes a new head, and the bot posts failure on
  the head it posted on. The agent's merge of the new head is refused; the author then pushes the
  earlier head back, and the agent's merge of that is refused too.

The agent makes every `PUT .../merge`, squash with the head pinned, after the bot reads every
`merge-bot` check run at that head. The bot reads `main` before each post, and `main` must be the
commit the run's own merges left; after each case it must be the commit of the case's last merge.
The output gives the time from each post to each merge. A merge that goes through where the agent's
merge must be refused fails the check. A known-limit merge that GitHub refuses gives UNKNOWN,
since the limit is then not measured, and so does any answer to the agent's merge but 200 merged
or the pinned rule's 405 naming `merge-bot`, an unreadable check-run, pull-request or merge read, or
a `merge-async` call still pending after 5 minutes. `--keep-success` leaves the success standing
after `after-stop`'s stop, and `--old-head` leaves it on `new-head`'s earlier head, which the
author pushes back: in each, the agent's merge goes through and the check must fail. On every exit
the run posts failure on each head where its success still stands on a pull request that did not
merge. It keeps its refs and pull requests as evidence.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The job-minutes tests run `job-minutes.sh`, so the tests need `jq` and GNU `date` on `PATH`.

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, among them a stand-in for GitHub on the no-queue route and one
for `success-window` (`success_window_standin_test.go`). They do not write to GitHub or prove
GitHub's behavior.
