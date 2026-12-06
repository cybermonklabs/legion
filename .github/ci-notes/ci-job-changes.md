# Notes for the changes job's steps

The derivations of the parts of the `.github/workflows/ci.yaml#changes` job that keep a merge group's lost work replaceable: its limit, its output `base`, its cancel step, the base it keeps and the record of its outputs.
Each `# why:` line of ci.yaml that names this file names the section below that holds the derivation its key or step rests on.
The job's other sections, and the cancel act it runs, are .github/ci-notes/ci.md's.
A value's own arithmetic stays beside the value.

## The changes job's timeout-minutes

The job keeps its 40-minute limit, with `JOB_TIMEOUT_MINUTES: 40` for gh-read.sh, and that limit binds: the limits of the steps that run on an event may sum to more, and no setup limit is shortened to fund the cancel.
The limits of its steps: the filter generation's 9 (ci-filters-generate.sh stops this tree's run at 300 s and kills it 15 s later, and bounds the base's fetch at 65 s and its install at 125 s, so it ends within 505 s); 3 each for the two cache restores, the checkout, the Go install, Bun's setup and install, the merge base, the upload of the filters and the paths filter; 2 for the cancel; and 1 each for the ref, the scope, the upload of the base, the statement of what decided each slow suite and the record of the outputs.
The sums, read through ci_router_outputs.py's reader of each step's condition: a pull request 39, and an approval's `pull_request_review` run 40, where the output record runs.
A merge group 43: the base-finding step's 3, the cancel's 2, the base capture's 1 and the output record's 1 all run.
A scheduled run, a dispatch of main and an `every-job` dispatch each sum to 31.
A dispatch of another branch that selects by its diff sums to 41.
A queue dispatch that names `attempt` and no `replaces-run` skips the cancel, 41.
The router's harness holds that guard: a copy without the `replaces-run` term runs the cancel step there.
A replacement queue dispatch sums to 43: the base-finding step, the cancel, the base capture and the output record all run.
The output-record call has a 1-minute limit and `continue-on-error`, so a slow write or upload cannot consume the whole job.
No replacement run is made while ci.yaml declares no `replaces-run` or `job` input: WK1 refuses each dispatch (.github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states).
The captured merge-group job 144766717418 ran for 53 seconds, with 2 seconds each for Go and Bun setup, 6 for dependency installation and 30 for filter generation.
That one run is not evidence for shortening setup recovery: the Go installer alone allows about 45 seconds for its listing fetch and 105 for its archive fetch before unpacking.

## The changes job's output base

The changes job hands its base step's commit on as its output `base` for one reader, the record of a merge group's work that a replacement of the group's lost work reads (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
That output is no filter's verdict and selects no job, and `.github/scripts/check-ci-filters.sh` holds it to exactly `${{ steps.base.outputs.sha }}`; every other output of changes is a filter verdict or `ref_is_main`.
It is that step's commit on every run, and empty where the step is skipped.
The jobs lint, text-checks, priority-conflicts and pr-title run when the changes job failed too, so none of them can count on an output of changes, and each finds the commit for itself (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).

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

- The job declares `contents: read`, `actions: write` and `checks: write`, since a job's block replaces the workflow's.
  `gh run list` and the force-cancel need `actions: write`; a scope granted `write` grants its read.
  The step passes `GH_TOKEN` from `github.token` in its own `env:`, never the job's.
  The checkout keeps no credential (`persist-credentials: false`).
  Each step of `changes` that names the token must be a SHA-pinned action or precede the first install step.
  This hygiene rule permits an unpinned token reference before installation even without a pull-request condition; the cancel step's own condition is checked separately.
  The cancel step also precedes the Go install, Bun setup and dependency install.
  Three pinned actions receive the token by their own defaults: checkout, setup-bun's pinned action and paths-filter.
  Dependency code can still read a token from runner memory, so the order alone does not remove that risk.
  The job holds `actions: write` with that risk, since the force-cancel needs it.
  The grant is accepted for a bounded time (dispatch://INFRA-7845/comment/fc93febf-9894-446b-901b-62fe8a18c2bd): `actions: write` leaves `changes` once the cancel from GitHub's `merge_group` webhook (dispatch://INFRA-7879) passes its production check.

- Its limit is 2 minutes, with `STEP_TIMEOUT_MINUTES: 2` for gh-read.sh: the act is a handful of API calls.
  The job's limit, and what the limits of its steps sum to on each event, are in #the-changes-jobs-timeout-minutes.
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

The step right after the `base` step of `changes` uploads that step's sha as the artifact `changes-base`, kept one day, on each merge group and each dispatch whose `base` step found a sha.
It runs on no pull-request run: neither on `pull_request` nor on `pull_request_review`, the event a large pull request's approval calls ci.yaml under.
The `base` step writes the sha to `changes-base.txt` under the runner's temporary directory, beside its output `sha`.
The upload comes before every step that selects on that base: the cache restore keyed on it, the filter generation and the filter step.
Publication commits the base: once the run's artifact list holds `changes-base`, a lost `changes` leaves that base for the record even without `changes-outputs`, whose upload is its last step (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
The step has a 1-minute timeout and `continue-on-error: true`: its conclusion or position alone proves no publication, and a later step can use the base even if the upload failed before publishing.
For `changes` that did not succeed, a complete artifact list with no `changes-base` gives the record `base_source` `none`; the failed upload never fails `changes`.

## The changes job's step that uses ./.github/actions/changes-outputs

The last step of `changes`, after the slow-suite statement, calls .github/actions/changes-outputs on every event but `pull_request`.
Its environment is a YAML alias of the job's output map, so GitHub evaluates the same expressions over the same preceding steps.
The action writes every output as a string, including empty strings, to `changes-outputs.json` and uploads it as `changes-outputs` for one day.
A verdict that dispatches a replacement run of a merge group's work reads the artifact into the record of that group, and a replacement run's own copy is what the verdict judges a replaced `changes` by (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
The calling step has a 1-minute timeout and `continue-on-error: true`; a missing artifact refuses replacement (WK4), rather than failing the router or pretending it selected nothing.
