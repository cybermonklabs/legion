# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set
go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --day YYYY-MM-DD --record private-names.json
go run ./cmd/merge-bot-check goal --from YYYY-MM-DD --days 7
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
- `goal` checks the first-ready-to-merge median and cancellation fraction. It
  reads readiness across heads and days, including days before the window.
  Workflow runs use separate push and merge-group queries for each UTC day.
  A daily slice at GitHub's 1,000-result limit gives UNKNOWN rather than a partial verdict.
  Failed targets must occur at the same input key in the complete main record
  selected at the landed commit's merge time. Evidence comes from the exact
  tree's bound staging run or its own CI run, never a later descendant.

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
  token merged while `merge-bot` was required;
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
  request as the pause starts. The run waits for its own entries alone and writes with that entry
  standing. The check fails as it does for `--entry-left`.

An unreadable ruleset or workflow-run listing is UNKNOWN, and so is a record that does not show
the measured run, or whose main's `ci.yaml` at the start is not the mirror. On every exit the run
removes the entries of its own it left queued, leaving any other's, and writes the captured rules
back, after its `end` step. The fixtures under `testdata/handover` are the GitHub stand-in's
recordings of the run and each order: `HANDOVER_RECORD_FIXTURES=1 go test -run TestHandoverStandIn
./cmd/merge-bot-check/` writes them again, and Biome formats them.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, including both scratch-queue outcomes. They
do not write to GitHub or prove GitHub's queue behavior.
