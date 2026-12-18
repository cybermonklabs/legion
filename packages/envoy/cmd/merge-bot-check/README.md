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

## Measure how the bot lands a stack

`github-stack` writes too. It lands a group of one plain pull request and a native GitHub stack the
way the merge bot does, and runs four negative cases. It needs a scratch repository whose `main`
rules hold linear history, squash as the one merge method, no `merge_queue` rule, no requirement
that branches be up to date (`strict_required_status_checks_policy` off: the plain squash moves
`main` before the stack merges), and `merge-bot` required from App 5341240. Other required checks
may stand: the run waits for each of them at every head before it posts, as `github-groups` does.
A rule that requires an approving review stands too, since the run approves every pull request it
merges. The run's files sit under `merge-bot-stack-<nonce>/`, so a code-owner rule asks for no code
owner's review where `.github/CODEOWNERS` owns no such path, as legion's owns none.

It acts as three identities, as production's common case does, and reads each one's token from the
environment; no flag takes a token, and none reaches the record:

- `GH_AUTHOR_TOKEN`, an agent profile's token, opens every pull request: it pushes the branches and
  opens the pull requests and their stacks. In agent-infra's broker, `GITHUB_APP_SJAWHAR_AGENT`
  releases such a token.
- `GH_REVIEW_TOKEN`, App 5341240's token from its `GITHUB_LEGION_REVIEWER` profile, approves each
  pull request. GitHub refuses an author's approval of its own pull request, and counts this one
  because App 5341240 is not the author.
- `GH_TOKEN`, App 5341240's installation token, posts `merge-bot`, commits the staging ref and
  merges.

The run refuses before any write when one of the three is empty.

```sh
go run ./cmd/merge-bot-check github-stack --repo owner/scratch --layers 3 --record stack.json
go run ./cmd/merge-bot-check github-stack --from-file stack.json --layers 3
```

The command refuses `cybermonklabs/legion`. Before it reads anything else, it reads the repository
and refuses it unless GitHub answers it under the `--repo` name: GitHub answers a renamed
repository's old name with the repository it names now, and sends writes there too. It then reads
the rules GitHub applies to `main` (`GET /repos/<repo>/rules/branches/main`) and records them; a
rule above that is not met refuses the run before its first write, and a record of such rules gives
UNKNOWN.

The group: it reads `main` (the tested main), and with the author's token opens one plain one-file
pull request on `main` and `--layers` one-file layers (2 through 30), each on the one below it and
the first on `main`, makes the layers a native stack (`POST /repos/<repo>/stacks`) and reads each
layer's stack object and author back. With the bot's token it commits the staging tree, `main`'s
tree with every file of the group, on the tested main, and pushes it to a staging ref. With
`GH_REVIEW_TOKEN` it approves the plain pull request and every layer at its tested head
(`POST /repos/<repo>/pulls/<n>/reviews`, `event` `APPROVE`, `commit_id` the head), and records each
review's id, login, `commit_id` and time. It then reads `main` and posts
`merge-bot` success on the plain pull request's head, and squash-merges it with
`PUT /repos/<repo>/pulls/<n>/merge` and `sha` pinned. It posts `merge-bot` on every layer's head,
each after a read of `main` that finds the plain pull request's squash, and calls
`PUT /repos/<repo>/pulls/<top layer>/merge-async` once, with `merge_method` `squash` and `sha` at the
top layer's tested head. It reads the request's result until it reads `merged` or `failed`, for at
most 5 minutes. A read of `main` that finds another commit stops the run. GitHub keeps a `merge-bot`
success valid after `main` moves, so each post follows its read.

It passes when `main` took the plain pull request's squash commit and then one squash commit per
layer in stack order, each with one parent and the first on the tested main; every pull request was
opened by a login other than App 5341240's, reads merged by that App (`merged_by` is `<slug>[bot]`,
the slug read from the App's own check run), and has an approval from that same login at its merged
head; each pull request has App 5341240's `merge-bot` success at its head, posted before its merge
call and after a read of `main` that found the main it was tested on (the tested main for the plain
pull request, the plain pull request's squash for each layer); the plain merge named its tested head
and `squash`; GitHub closed the stack (`GET /repos/<repo>/stacks/<n>` answers `open: false`); and
`main`'s tree is the staging tree. It fails a pull request opened by App 5341240, left open, merged
by another login or merged with no such approval, a `merge-bot` post from another App or not a
success, a stack left open, the plain pull request merged after a layer, squash commits out of stack
order, a merge commit with two parents, a tree that differs, a group call not on the top layer at its
tested head or without `squash`, more or fewer than one recorded `merge-async` call on the top
layer, a recorded merge call for any layer, an unstack call or a GraphQL write, and a record of
`cybermonklabs/legion`.

The negative cases each run on their own fresh two-layer stack, with pull requests and a stack number
of their own, and the check needs all four. Each approves both layers at their tested heads first, so
that a missing approval refuses none of them:

- `no-merge-method` posts on every layer and calls `merge-async` with no `merge_method`. GitHub must
  refuse it, or leave no merge commit; a merge commit on `main` fails.
- `lower-layer-unchecked` posts on the top layer only and calls with `squash`. GitHub must refuse
  the stack whole, for the missing `merge-bot`: a refusal that does not name `merge-bot` is UNKNOWN,
  and a layer that merges fails.
- `merge-queue-action` posts on every layer and calls with `merge_action` `merge_queue`. GitHub must
  refuse it; a merge fails.
- `moved-head` pushes one commit to the top layer's branch after its test, reads the pull request
  until GitHub answers the moved head (GitHub's read of a pull request can lag a push), approves the
  moved head, posts on every layer's current head, the moved top included, and calls with `sha` at
  the tested top head. GitHub must refuse it by the pinned `sha`: a refusal that names `merge-bot` is
  UNKNOWN, and a merge fails. Without the read, a call made while GitHub still answered the tested
  head would be refused for its missing `merge-bot`, and the check could not tell that refusal from
  the pin's.

A refusal is an answer to the call that GitHub judged (an HTTP 4xx other than 401, 403, 404 or 429,
and for `merge-async` other than 400 and 409 too) or a result that reads `failed`, and the record
keeps GitHub's message. For `merge-async`, GitHub answers 400 after only its basic pull request
checks, with no rule run, and 409 when another request is already pending, so neither speaks to the
case. After a refused call, or a result that reads `failed`, the run posts `merge-bot` failure on
each head where it posted success, so no success stands on a head it did not merge.

It gives UNKNOWN for unreadable stack state (a stack object, the stack's `open`) or `main` history
(a merge commit, its parents, `main`'s tree), an author or a review it cannot read, a missing
`merge-bot` post or read of `main`, a request whose result never ended, an answer GitHub did not
judge (none, 401, 403, 404, 429 or 5xx, and for `merge-async` 400 and 409) to the plain merge or to
`merge-async`, a stack number or pull request number that appears twice, a negative case whose
outcome cannot be read or that did not test what it names (its approvals, its posts, its call, and
for `moved-head` the read of the moved head before the first post), and a record with no writes. A
replay needs the record's `--layers`. On every exit the command keeps the pull requests and refs as
evidence.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, including both scratch-queue outcomes. They
do not write to GitHub or prove GitHub's queue behavior.
