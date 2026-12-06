# Notes for the envoy-go-checks job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “The harness pool” copied from ci.md](ci.md#the-harness-pool)
[Source context for “The CPU time of each envoy-go test binary” copied from ci.md](ci-job-envoy-go.md#the-cpu-time-of-each-envoy-go-test-binary)

The derivations and the history of the `envoy-go-checks` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## envoy_go_checks: envoy's script tests (envoy-go-checks) and the scripts they drive

envoy's script tests (envoy-go-checks): each step runs a bash harness under packages/envoy
(scripts/, loadtest/ and deploy/scripts/) over fakes, and the harness runs, sources and reads
the scripts, fixtures and compose files beside it, so the filter names that tree whole, with the
workspace install the job's Bun step reads and .github/actions/install-helm, the helm the
cluster suite's render of nats.yaml runs. No step's `run:` starts a go command, so the
workspace's module files are not on it.

## The router: every check a pull request or the merge queue runs
  * envoy-go-checks, whose script tests drive this image's own Compose plugin and its en_US.UTF-8
    locale, which the job generates only where the image lacks it, and have run on no other image;

## The harness pool
In envoy-go-checks they are queued right after the Go cache restore and the helm install
(the cluster test's nats.yaml render runs that helm, and a pooled harness takes the PATH of the
step that queued it), longest first. Two plain steps stand after the fourth harness's step, when
the first four hold every slot: the one that generates en_US.UTF-8 where the runner lacks it, and
the one that pulls the Compose 2.12.2 image the deploy tests take. envoy-go-checks also keeps the runner's load beside that record. Its step "Sample the runner's load
while the harnesses run" starts .github/scripts/runner-load.sh before the first harness is queued,
and the step "Stop sampling the runner's load" stops it before the upload: one line a second of
/proc/stat's processor ticks, forks and run queue and the kernel's pressure stall totals, which the
same artifact carries as `runner-load.tsv`. So an entry whose CPU is far below its wall is read
against what the runner did over its interval, never guessed at. The sampler decides nothing
either: its stop step has `continue-on-error: true`.

## envoy-go-checks: envoy's script tests, in the merge queue only

envoy's script tests: each step runs one bash harness of packages/envoy (scripts/, loadtest/
and deploy/scripts/) over fakes. They shared a job with envoy-go-build's steps, and took 15.8
minutes of its 21.5 at the median over the 695 pull-request runs of 2026-11-22; split out, they
are a slow suite the merge queue runs, and the build and checks beside them stay on the pull request.
The job keeps the setup they ran under there (Bun, the workspace install, Go and the go-envoy
restore), so no harness loses a tool it reads. Each step queues its harness through the harness
pool (ci.md#the-harness-pool), so they run beside each other, and the job's last step but the ci-ok
report is their verdict. The minter check's harness
(packages/envoy/infra/scripts/operator-token-minters.test.sh) runs as one pool entry for each of
its row files, all queued by one step from the harness's own list of them (`--parts`). Each part
runs under OPERATOR_MINTERS_TEST_SLOTS=1, one row file and one item at a time, so it keeps about
one core busy (rows (cy) and (cz) pin their overlapping review calls to one CPU).

## The CPU time of each envoy-go test binary
envoy-go-checks, which runs no go
test, runs the same two steps, its report printing the usage line alone (`rows: "false"`, with no
Postgres and no upload).
