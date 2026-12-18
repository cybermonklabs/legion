# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set
go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --day YYYY-MM-DD --record private-names.json
go run ./cmd/merge-bot-check goal --from YYYY-MM-DD --days 7
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --record verdict-time.json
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
- `required-set` checks ruleset 12331919 for `pr-title` and `merge-bot`, allowing
  `legion-verdict` and `private-names` as they join. Other required checks fail.
- `writer` matches every queue addition and removal with a confirmed journal
  entry. A manual removal needs `dequeue`. Every other removal needs `removed`
  with the same reason. The ruleset must explicitly list no bypass actor. Missing
  or null `bypass_actors` gives UNKNOWN. Recorded queue reads bind event heads.
  A removal's `beforeCommit` is not a pull-request head. A missing or conflicting
  binding gives UNKNOWN. The journal route must exist.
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
- `verdict-time` checks that Dispatch decides each event that can change a pull request's
  verdict within 30 seconds at the 95th percentile. It reads each event of the UTC day from its
  own source: GitHub's repository activity (and a fork's, for a pull request whose head is in
  one), each pull request's issue events, reviews (approvals and requests for changes) and
  required check runs at the heads it held, and Dispatch's event log, its writes of issues' plans
  and acceptance runs (`GET /api/v2/workflow-changes`), design-gate changes and stagings by start
  and by end day. Each event needs a decided row in `GET /api/v2/merge-window/decisions`, joined
  by `source_id` or else by number, kind, head and time within 2 seconds, and a Dispatch row must
  carry Dispatch's time: its source's own, or for a plan or acceptance write up to 2 seconds after
  it, since the journal's trigger stamps the row a moment after the write. On a
  day the CI gate wrote labels, a changed verdict that `merge-window:held` does not match needs that
  label's write by App 5341240 after the decision. An unread source, a fork that no longer exists
  or a day with no event gives UNKNOWN. An issue's pull request is the one
  `GET /api/v2/issues/{key}` names, so a change of an issue that holds several open pull requests
  is checked against that one.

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
- Requires `pr-title` and `merge-bot`.

The recording must retain all these settings. An absent setting gives UNKNOWN.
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

The command refuses `cybermonklabs/legion`. It creates one-file pull requests,
posts checks and enqueues them. It records the merge groups, their trees, check
results, merge times and queue timeline. Every earlier prefix group must have a
recorded failure. Missing earlier-group evidence gives UNKNOWN. The normal case
needs every pull request to merge together after the final group's check. The
different-tree control keeps failing every newly formed merge group, including rebuilt groups,
until every entry has left the queue, and passes only when none merged. Its recording includes
the final queue; an unreadable or missing final queue gives UNKNOWN.
If the measurement deadline expires, the command reports UNKNOWN with the timeout, including when
an in-flight GitHub request is interrupted.
On every exit the command dequeues its own entries still queued, including after a timeout or
partial enqueue; it does not dequeue unrelated entries. It retains the scratch refs and pull
requests as evidence and does not alter a repository's rulesets.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, including both scratch-queue outcomes. They
do not write to GitHub or prove GitHub's queue behavior.
