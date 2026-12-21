# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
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
  with no such artifact, or unreadable or replaced evidence, gives UNKNOWN. Recorded cache
  endpoints retain only scheme and host, not credentials or URL suffixes.
  Without `--sha`, it finds the staging whose push names the run.
- `required-set` checks that ruleset 12331919 is active and requires exactly
  `ci-ok`, `pr-title` and `private-names` from App 15368 and `merge-bot` from
  App 5341240, with `Legion verification` from App 5341240 once it is
  required. Another ruleset, any enforcement but `active`, any other required
  check, a check pinned to another App and a check that names no App fail; a
  record with no enforcement, no rules or no required checks gives UNKNOWN.
  The ruleset must hold no `merge_queue` rule, set
  `strict_required_status_checks_policy` to false, keep its
  `required_linear_history` rule, and allow squash alone in its `pull_request`
  rule's `allowed_merge_methods`. That rule's `required_approving_review_count`
  must be at least 1 while `Legion verification` is not required, since the
  approving review goes only when that check becomes required. A ruleset with
  no `pull_request` rule fails, and a record that lacks the policy, the merge
  methods or the review count gives UNKNOWN. The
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
binary when a caller needs to distinguish exit 3 from exit 1.

## Local tests

```sh
go test -count=1 ./cmd/merge-bot-check/
go test -race -count=1 ./cmd/merge-bot-check/
go vet ./cmd/merge-bot-check/
```

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers. They do not write to GitHub.

## The one carrier of each required check

`required_check_carriers_test.go`, the Bazel test `required_check_carriers_test`, reads
every workflow file that runs on more than `workflow_call`. It holds each name of the
required-check list in force (the ruleset's, `cutoverChecks`, with `ci-ok` and
`private-names`) to the jobs it pins by file, job id, `name:` and `if:`. It fails a second
job that can carry one of those names, by its id or a literal of its `name:`; any job of a
name an App posts (`merge-bot`, `Legion verification`); a carrier whose `name:` or `if:`
differs from its pin; a carrier that is gone; and a workflow it cannot read. A change to a
carrier changes its pin in the same pull request.
