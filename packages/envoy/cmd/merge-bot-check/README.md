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
ruleset may hold a `merge_queue` rule. A ruleset that does not hold all of these gives UNKNOWN
before any write, and its record replays as FAIL or UNKNOWN.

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

`--fault` plants one arm of `c-github-groups`, run alone, and the check must fail naming it:

- `other-app-success` (a): the first member's head carries `merge-bot` from GitHub Actions and
  none from the bot. GitHub must refuse its merge with 405, and the member stays open.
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

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, among them a stand-in for GitHub on the no-queue route.
They do not write to GitHub or prove GitHub's behavior.
