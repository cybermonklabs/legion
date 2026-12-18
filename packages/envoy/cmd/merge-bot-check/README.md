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

## Measure how the bot lands a stack

`github-stack` writes too. It lands a group of one plain pull request and a native GitHub stack the
way the merge bot does, and runs three negative cases. It needs a scratch repository whose `main`
rules hold linear history, squash as the one merge method, no `merge_queue` rule, no requirement
that branches be up to date (`strict_required_status_checks_policy` off: the plain squash moves
`main` before the stack merges), and `merge-bot` required from App 5341240. Other required checks
may stand: the run waits for each of them at every head before it posts, as `github-groups` does.
A rule that requires one approving review stands too, since the run approves every pull request it
merges, once, as App 5341240. Rules that the three identities cannot meet refuse the run: more than
one approving review (`required_approving_review_count` above 1), reviewers required by name
(`required_reviewers`), or another required check pinned to App 5341240, which posts only
`merge-bot` in the run.

A rule that requires a code owner's review (`require_code_owner_review`) stands only while no code
owner owns the run's files, which all sit under `merge-bot-stack-<nonce>/`. A code owner is a user
or a team, never an App, so App 5341240's approval cannot be a code owner's review, and GitHub would
refuse every merge. Under such a rule the run reads CODEOWNERS at `main`'s head before its first
write, from `.github/CODEOWNERS`, `CODEOWNERS` and `docs/CODEOWNERS` in that order, and judges the
first one GitHub finds, as GitHub does. A line owns a file when it is the last line whose pattern
matches that file and it names an owner; a later line with no owner leaves the file unowned. The
patterns follow gitignore's rules as GitHub keeps them: `*` and `/` match every file, a pattern
ending in `/*` matches only the files directly in its directory, and `!`, `[ ]` and `\` are plain
characters. A line that owns any of the run's files refuses the run before its first write, naming
the file and the pattern, and so does a CODEOWNERS place it cannot read. The record keeps the read:
`main`'s head, the files the run writes, and each place's HTTP status and text. legion's
`.github/CODEOWNERS` owns none of those paths.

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

The command refuses `cybermonklabs/legion`. Before it reads anything else, it reads the repository
and refuses it unless GitHub answers it under the `--repo` name: GitHub answers a renamed
repository's old name with the repository it names now, and sends writes there too. It then reads
the rules GitHub applies to `main` (`GET /repos/<repo>/rules/branches/main`) and records them; a
rule above that is not met refuses the run before its first write, and so does CODEOWNERS that owns
the run's files; a record of such rules or such a read gives UNKNOWN.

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
and for `merge-async` other than 400 and 409 too, except in `moved-head`) or a result that reads
`failed`, and the record keeps GitHub's message. For `merge-async`, GitHub answers 400 after only
its basic pull request checks, with no rule run, and 409 when another request is already pending,
so neither speaks to the other cases. GitHub answers `PUT .../merge` at a sha that is not the head
with 409 `Head branch was modified`, and may answer `merge-async` the same way, so in `moved-head`
the text decides. After a refused call, or a result that reads `failed`, the run posts `merge-bot`
failure on each head where it posted success, so no success stands on a head it did not merge.

It gives UNKNOWN for unreadable stack state (a stack object, the stack's `open`) or `main` history
(a merge commit, its parents, `main`'s tree), an author or a review it cannot read, a missing
`merge-bot` post or read of `main`, a request whose result never ended, an answer GitHub did not
judge (none, 401, 403, 404, 429 or 5xx, and for `merge-async` 400 and 409) to the plain merge or to
`merge-async`, a stack number or pull request number that appears twice, a negative case whose
outcome cannot be read or that did not test what it names (its approvals, each submitted no later
than its call; its posts, each App 5341240's success posted before its call and right after a read
of the case's tested main; its call; and for `moved-head` the read of the moved head before the
first post), a record with no writes, a missing read of `current_user_can_bypass` on a ruleset of
the route's rules or one that is not `never`, and, under a code-owner rule, a missing or unreadable
read of CODEOWNERS or one whose file owns the run's files. A replay needs the record's `--layers`.
On every exit the command keeps the pull requests and refs as evidence.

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
