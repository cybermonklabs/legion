# Notes for the changes job's steps

The derivations of the parts of the `.github/workflows/ci.yaml#changes` job that keep a merge group's lost work replaceable: its output `base`, its cancel step, the base it keeps and the record of its outputs.
Each `# why:` line of ci.yaml that names this file names the section below that holds the derivation its key or step rests on.
The job's other sections, and the cancel act it runs, are .github/ci-notes/ci.md's.
A value's own arithmetic stays beside the value.

## The changes job's output base

The changes job hands its base step's commit on as its output `base` for one reader, the record of a merge group's work that a replacement of the group's lost work reads (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
That output selects no job, as no output of changes does (.github/ci-notes/ci.md#ci-oks-classes-are-read-off-each-jobs-if); the others are `ref_is_main` and the plan's matrices `shard`, `browser` and `lint`.
It is that step's commit on every run, since the step runs on every run of changes and fails the job where it finds no commit.
The jobs priority-conflicts, pr-title and changelog-fragments run when the changes job failed too, or need no output of it, so none of them can count on an output of changes, and each finds the commit for itself (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).

## Cancel replaced runs

The cancel step of `changes`, right after its checkout, runs the merge queue's cancel act (.github/ci-notes/ci.md#the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top): it cancels the groups of the same pull request the queue has replaced, which test a tree that will not land.
It is a step of `changes` and no job of its own, so a group starts no job for it and the cancel waits for no runner beyond the one `changes` already needs.
It does not shorten the wait before `changes` starts.
A concurrency key cannot replace this act: the event names the pull request inside its queue ref, `gh-readonly-queue/<base>/pr-<n>-<parent sha>`, which GitHub's expressions cannot split.
The full head message can exceed GitHub's 400-character bound for a concurrency key.
The script .github/scripts/merge-group-cancels.sh decides from the ref and run list which runs to cancel.
It makes no GitHub call and prints one `cancel <run id>` line per run to force-cancel, in the order to act on them.
In the started mode only an unfinished older run of the same pull request is cancelled, and nothing is cancelled until the list holds the asking run.

The step follows these rules:

- The step requires a `refs/heads/gh-readonly-queue/` ref.
  On `workflow_dispatch` it also requires both a non-empty `attempt` and a non-empty `replaces-run`.
  Pull requests, reviews, schedules, ordinary branch dispatches and queue dispatches missing either replacement input skip it.
  The script chooses the started act on a merge group or the replacement's own check on a dispatch that names `replaces-run` (#the-cancel-step-on-a-replacement-run).

- The job's block adds `actions: write` to the `contents: read`, `packages: write` and `id-token: write` its other steps hold, since the router's own block is empty (.github/ci-notes/ci.md#why-the-routers-permissions-block-is-empty).
  `gh run list` and the force-cancel need `actions: write`; a scope granted `write` grants its read.
  The step passes `GH_TOKEN` from `github.token` in its own `env:`, never the job's.
  The checkout keeps no credential (`persist-credentials: false`).
  The cancel step precedes every install of the job: the crane install, the registry login, the image copy, the tool fill and Bazel's setup.
  Beside the cancel step, the checkout receives the token by its own default, and the registry login and the tool fill name it for their pushes into ghcr.io.
  Dependency code can still read a token from runner memory, so the order alone does not remove that risk.
  The job holds `actions: write` with that risk, since the force-cancel needs it.
  The grant is accepted for a bounded time (dispatch://INFRA-7845/comment/fc93febf-9894-446b-901b-62fe8a18c2bd): `actions: write` leaves `changes` once the cancel from GitHub's `merge_group` webhook (dispatch://INFRA-7879) passes its production check.

- Its limit is 2 minutes, with `STEP_TIMEOUT_MINUTES: 2` for gh-read.sh: the act is a handful of API calls.
  The job's limit adds those 2 minutes, in the arithmetic ci.yaml writes beside the job's `timeout-minutes`; .github/ci-notes/ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan says what the rest of it holds.
  `continue-on-error: true` keeps a refused list, a refused force-cancel or the step's limit from failing `changes`, so the cancel never fails the verdict.
  It runs the checkout's own scripts before installing dependencies.
  A merge-group run checks out the queued tree, so the script it runs is the queued change's copy, which that change's review has read.
  A successful force-cancel writes `cancelled <run id>` into the newer run's `changes` log.

## The cancel step on a replacement run

On a replacement run, a `workflow_dispatch` of a queue branch that names `attempt` and `replaces-run`, the cancel step runs the replacement's own check, `.github/scripts/cancel-started-act.sh#replacement_act`, in place of the started act.
GitHub can list a run some seconds after it accepted its dispatch, so a replacement dispatched just before the queue deleted its branch can be missing from every list the removal act reads (.github/ci-notes/merge-group-removed.md#what-the-job-does-and-what-it-holds).
At its start, the cancel step of its own `changes` reads its own run by id and the merge-group run its title names, then reads its queue branch once.
A replacement is force-cancelled only after the script verifies the bot actor, its replacement title and the named merge-group run at the same branch and head, then finds that branch gone or moved.
If that branch is gone or names another head, it force-cancels its own run, including its `always()` steps.
If the branch names its head, it runs on.
A refused read or force-cancel warns and exits 0, so that fault does not fail `changes` and the group (WK12c, .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states).

## Keep the base this run measures against

The step right after the `base` step of `changes` uploads that step's sha as the artifact `changes-base`, kept one day, on every run that is no pull request's: each merge group, each dispatch and the daily run, since the `base` step runs on every run and finds a sha or fails `changes`.
It runs on no pull-request run: neither on `pull_request` nor on `pull_request_review`, the event a large pull request's approval calls ci.yaml under.
The `base` step writes the sha to `changes-base.txt` under the runner's temporary directory, beside its output `sha`.
The upload comes before every step that reads that base: the plan, which takes it as `--base`.
Publication commits the base: once the run's artifact list holds `changes-base`, a lost `changes` leaves that base for the record even without `changes-outputs`, whose upload is its last step (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
The step has a 1-minute timeout and `continue-on-error: true`: its conclusion or position alone proves no publication, and a later step can use the base even if the upload failed before publishing.
For `changes` that did not succeed, a complete artifact list with no `changes-base` gives the record `base_source` `none`; the failed upload never fails `changes`.

## The changes job's step that uses ./.github/actions/changes-outputs

The last step of `changes`, after the uploads of its invocation results and cache, calls .github/actions/changes-outputs on every event but `pull_request`.
Its environment is a YAML alias of the job's output map, so GitHub evaluates the same expressions over the same preceding steps.
The action writes every output as a string, including empty strings, to `changes-outputs.json` and uploads it as `changes-outputs` for one day.
A verdict that dispatches a replacement run of a merge group's work reads the artifact into the record of that group, and a replacement run's own copy is what the verdict judges a replaced `changes` by (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
The calling step has a 1-minute timeout and `continue-on-error: true`; a missing artifact refuses replacement (WK4), rather than failing the router or pretending it selected nothing.
