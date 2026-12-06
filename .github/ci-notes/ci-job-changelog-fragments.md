# Notes for the changelog-fragments job

This note says why the `changelog-fragments` job of `.github/workflows/ci.yaml` holds its cancel
step and the grant it needs.

## The cancel of older heads

A pull request's run of `ci.yaml` is in a concurrency group of its pull request and its head,
`ci-<number>-<head sha>`, which never cancels on `pull_request`
(.github/ci-notes/ci.md#what-a-newer-push-cancels-and-what-is-never-cancelled). So a push of a new
head starts its run beside the older head's, and this job's step "Cancel the runs of this pull
request's older heads" (id `cancel-older-heads`) is what cancels the older one: it runs
`.github/scripts/ci-pull-request-runs.sh cancel`, whose header says what it reads, in what order,
and which runs it cancels. It cancels a run only when three reads of the pull request's head, ten
seconds and a list apart, all give this run's own head, and then only a run of another head created
before this run; it never cancels a run created after it, and cancels itself only on attempt 1,
when the reads give a fast-forward descendant of its head that is not the event's `before`. A run
these rules spare runs to its end, which costs runner time and changes no verdict (decision 5 of the
plan of INFRA-7844, and its departure 6). It logs each run of its lists with what it decided, and
each spared run with its reason.

The step is here because this job runs on every `pull_request` event, a draft's included, needs no
job, checks out only `.github` and installs nothing, so the cancel starts within seconds of the
run. The job holds `actions: write` for the force-cancel, which no other job of a pull-request run
needs. A fork's pull request gets a read-only token, so there GitHub refuses the cancel, the step
warns, and the older head's run runs to its end. Any other refused read or cancel, a missing grant
among them, fails the step once every cancel it decided was asked.

The job has `continue-on-error: true`, so a failed cancel step fails neither the job's result nor
the run; the step's own conclusion is what the checks of INFRA-7844 read, since the jobs API names
a step by its name. The warning step after it carries `if: ${{ !cancelled() }}`, so a failed cancel
step does not take the changelog warning away.
