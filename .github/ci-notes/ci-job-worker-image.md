# Notes for the worker-image job

The derivations and the history of the `.github/workflows/ci.yaml#worker-image` job and of
`.github/workflows/worker-image.yaml`, which point into this file. Each `# why:` line of those two
names the section below that holds the derivation or the record its job or step rests on. A
value's own arithmetic stays beside the value.

## Why the job runs on merge groups only

The job calls worker-image.yaml, which builds packages/daemon/docker/worker.Dockerfile; the
Dockerfile's last step runs `legion probe-image` on the image it built, so a build that ends is a
probed image. Its `if:` is
`github.event_name == 'merge_group' && github.run_attempt == '1' && needs.changes.outputs.worker_image == 'true'`:
it runs on the first attempt of a merge group whose change reaches the build, and on no other run.
It needs `changes` alone, and no job but `ci-ok` needs it, so the build runs beside the suites and
adds nothing to a group's wait but its own time. The `worker_image` output stays the filter's
verdict, behind the every-job term every output carries.

Why the merge group. The merge group tests the tree that lands: its commit is the one main gets
when the group merges. A pull request's head is not that tree, and a later push replaces it, so a
build on each push of a pull request was waste.

Why an event term in the job's `if:`, and not an output that is false on a pull request. Such a
narrowed output is refused by check-image-trigger-paths.sh for a job whose called workflow
publishes an image, and worker-image.yaml publishes: `release.yaml` calls it to push main's image,
and a dispatch of it pushes a branch's. It would also build on the daily run and on a dispatch of
main or with every-job, whose every-job term sets the output true whatever changed, and on the
large pull request's approval run
(.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head), whose
event is pull_request_review and whose output is the filter's verdict: three builds no merge waits
for. check-image-trigger-paths.sh reads an event term
(`.github/scripts/check-image-trigger-paths.sh#gate_outputs`): an `if:` that admits merge_group
alone drops the router's pull_request trigger from what it checks, and holds its merge_group
trigger to the build's inputs.

The re-run term. `github.run_attempt == '1'` is the form rule 12 of check-ci-filters.sh gives a
merge-group-only job (`.github/scripts/ci_workflow_rules.py#check_rerun_guard`): beside the event
term, the disjunction every other job carries,
`(github.event_name != 'merge_group' || github.run_attempt == '1')`, reads the same and costs the
router's file more bytes. A re-run attempt of a merge-group run skips the job, as it skips every
job but `ci-ok` and `pr-title`: a group is tested once
(.github/ci-notes/ci.md#what-the-changes-job-selects-and-the-two-terms-every-job-carries).

ci-ok's class. `.github/scripts/ci-ok-classes.jq` reads the job into `selected_by`, by its
`worker_image` output, and into `merge_group_only`, the class of a job whose `if:` also holds
`github.event_name == 'merge_group'`. That is the test rule 12 reads a merge-group-only job by
(`.github/scripts/ci_workflow_rules.py#MERGE_GROUP_ONLY`); the disjunction above holds
`github.event_name != 'merge_group'`, which does not pass it, so a job that carries only the
disjunction is not in the class. The verdict step hands the class to ci-ok.sh as MERGE_GROUP_ONLY,
and `.github/scripts/ci-ok.jq#selection` reads the job as selected only on a merge group whose
`worker_image` output is true: there a skip, a cancellation or a failure of it fails ci-ok, as any
selected job's does. On every other run it is not selected, whatever its output, and its line
says `it runs only on merge_group, and this run is <event>`. Its skip there passes with no "not
run at this head" line: that line names a job a pull request held back, and no pull request runs
this one. ci-router-outputs.test.sh holds the job across the events and changes, its `if:` and
ci-ok's verdict on each; ci-ok.test.sh and ci-ok-report.test.sh hold the class.

The runs that skip it. A pull request, the approval run and a dispatch of a branch skip it,
whatever their change. The daily run, every job a merge group can run
(.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), skips it too,
as it did while the job ran on pull requests: its every-job term sets the output true, and the
event term holds the job back. Main's image is `release.yaml`'s: its call of worker-image.yaml
builds and probes the image on each push to main whose paths reach the build.
