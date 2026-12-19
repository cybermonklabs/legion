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

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers, among them a stand-in for GitHub on the no-queue route and one
for `success-window` (`success_window_standin_test.go`). They do not write to GitHub or prove
GitHub's behavior.
