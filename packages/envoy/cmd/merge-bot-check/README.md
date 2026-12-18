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

## Measure a stack merged with no queue

`github-stack` writes too. It measures the route the merge bot uses to land a GitHub stack with no
merge queue. It needs a scratch repository whose `main` rules require `merge-bot` from App 5341240
and no other check, require linear history and hold no merge queue, and an installation token of
App 5341240.

```sh
go run ./cmd/merge-bot-check github-stack --repo owner/scratch --layers 3 --record stack.json
go run ./cmd/merge-bot-check github-stack --repo owner/scratch --layers 3 --top-layer-only --record top-only.json
go run ./cmd/merge-bot-check github-stack --repo owner/scratch --layers 3 --main-moves --record main-moves.json
go run ./cmd/merge-bot-check github-stack --from-file main-moves.json --layers 3 --main-moves
```

The command refuses `cybermonklabs/legion`. Before it reads anything else, it reads the repository
and refuses it unless GitHub answers it under the `--repo` name: GitHub answers a renamed
repository's old name with the repository it names now, and sends writes there too. It then reads
the rules GitHub applies to `main` (`GET /repos/<repo>/rules/branches/main`) and records them; any
rule above that is not met refuses the run before its first write, and a record of such rules gives
UNKNOWN.

It reads `main` (the tested main) and its tree, opens `--layers` one-file pull requests (2 through
30), each on the one below it and the first on `main`, makes them a native stack
(`POST /repos/<repo>/stacks`) and reads each layer's stack object back: a layer without one gives
UNKNOWN. The tested tree is `main`'s tree with every layer's file. For each layer, bottom first, it
reads `main` and posts `merge-bot` success at the layer's head only while `main` is still the tested
main: GitHub keeps a `merge-bot` success valid after `main` moves, so the post must follow the read.
After one more read that finds the tested main, it calls `PUT /repos/<repo>/pulls/<top layer>/merge-async`
with `merge_method` `squash` and `sha` at the top layer's head, and reads the request's result
until it reads `merged` or `failed`, for at most 5 minutes. It records every read of `main` and
every post with their times, the call's answer and its last result, each layer at the end with its
merge commit's parents and tree, and `main`'s head and tree at the end.

It passes when the request reads `merged`, every layer merged, `main` gained one squash commit per
layer in stack order, each with one parent and the first on the tested main, `main`'s tree is the
tested tree, and each post and the call followed a read of `main` that found the tested main. It
fails a merge commit with two parents, squash commits out of stack order, a layer left open after
`merged`, a call without `squash` or at another head, a post or call made after `main` moved or
without a read of `main` before it, a post from another App, a tree that differs, and a record of
`cybermonklabs/legion`. It gives UNKNOWN for a record with no call, no result or no reads of
`main`, a result that never ended, an unreadable layer or commit, `main` rules that are not the
route's, and a run whose guard found `main` moved, so it made no call.

`--top-layer-only` posts `merge-bot` on the top layer alone. It passes when GitHub refuses the stack
(the result reads `failed`, as GitHub answered `Required status check "merge-bot" was not set by the
expected GitHub app.`), every layer stays open and `main` stays at the tested main; it fails when a
layer merged or `main` moved. `--main-moves` moves `main` after the posts: it opens one plain
one-file pull request on `main`, posts `merge-bot` at its head and squash-merges it with
`PUT /repos/<repo>/pulls/<n>/merge` and `sha` pinned. It passes when the guard before the call
found `main` at that squash and made no call, and no layer merged; it fails when a call was made or
a layer merged. GitHub alone accepts a stale `merge-bot`, so this control tests the run's guard,
not GitHub. The two controls run apart. A replay needs the record's `--layers`, `--top-layer-only`
and `--main-moves`. On every exit the command keeps the pull requests and refs as evidence.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, including both scratch-queue outcomes. They
do not write to GitHub or prove GitHub's queue behavior.
