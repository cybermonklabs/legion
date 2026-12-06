# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## Why every buildx step skips the builder's teardown

`.github/scripts/check-action-pins.sh` holds every `docker/setup-buildx-action` step of the repository to `cleanup: false` under `with:`.
With the default, `cleanup: true`, the action's Post step removes the builder it made (`docker buildx rm`) once every other step of the job has run.
Every job of this repository runs on a GitHub-hosted runner, which GitHub discards when the job ends, so that teardown spends time on a machine GitHub deletes.
With `cleanup: false` the builder goes with the runner.
The worker image's build measured the teardown at 57 s ([its section](ci-job-worker-image.md#why-the-builder-skips-its-teardown)).
The check holds every buildx step, so a new image build does not bring the teardown back.

The action reads the input with `core.getBooleanInput('cleanup')` ([its source at the pinned commit](https://github.com/docker/setup-buildx-action/blob/f87e5991a6d7451dcb8d9637bfbc97413f497069/src/context.ts)).
The check uses YAML 1.2 boolean literals.
The Actions runner's [YAML reader](https://github.com/actions/runner/blob/59540b3eb0fc69115cf94026fb3e68786b49af02/src/Sdk/DTPipelines/Pipelines/ObjectTemplating/YamlObjectReader.cs) also resolves plain scalars with that schema.
`getBooleanInput` accepts the strings `false`, `False` and `FALSE`, with surrounding whitespace trimmed.
The check accepts those quoted strings and their plain YAML 1.2 boolean forms.
It refuses missing `cleanup`, which takes the action's default `true`, and all other values.
In particular, `no` and `off` must not become accepted false values through PyYAML's YAML 1.1 resolver.

A refusal in a workflow names the job.
A step anchored in one job (`&name`) runs again in each job that aliases it (`*name`), so the check reads it once in each.
`.github/workflows/release-envoy-listener.yaml` runs its one builder step so, in the Envoy image's job and again in the merge-window image's job.

## Why the Azure CLI lock check reads two files on every change

`.github/scripts/check-azure-cli-lock.sh` holds `packages/daemon/docker/azure-cli/requirements.txt`, the lock the worker image installs azure-cli from, to `packages/daemon/docker/azure-cli/requirements.in` beside it.
The lock must pin each requirement at the version requirements.in names, and its header must record the compile command that requirements.in's comment gives.
The image installs the lock with `--require-hashes`, which proves that the image installs what the lock names, not that the lock matches requirements.in.
A pin raised in requirements.in with no new lock would still build the old azure-cli, and the hash check alone does not detect that mismatch.

The check compares the pins and the compile command that the two files already hold, as text, and reads no other file.
It resolves nothing from PyPI and starts no uv, pip or other program.
The check refuses the ways the two files drift apart: a pin edited in one file and not in the other, a requirement the lock does not pin, and a lock written by another compile command.
It does not resolve the lock's transitive dependencies again, as the compile command would.
Whether the lock is still what the compile command would write today is settled when a bump runs the command again.

The two commands are compared with each run of whitespace read as one space.
uv indents the command it records in the lock's header with spaces of its own (`#    uv pip compile`), and requirements.in's comment indents it with others.

The step runs in the lint job, which runs on every change (ci-ok's `always_run` class), so the check runs on every pull request and merge group and needs no path filter.
On a change that touches neither file it costs two file reads.
`.github/scripts/check-azure-cli-lock.test.sh`, in the test job, holds each refusal, and runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

The census and the ShellCheck error gate as a whole are in
.github/ci-notes/ci.md#the-census-of-file-classes-and-the-shellcheck-error-gate.

## Why the ShellCheck gate pulls its image first

Between the list step and the check, "Pull the actionlint image the ShellCheck gate runs" pulls
that image through .github/actions/pull-test-images only where the list step's `count` is neither
empty nor 0. A change with no `shell` file pulls nothing, and the check's xargs starts no
container; a list that failed wrote no count, so nothing is pulled, the check does not run, and
the list step fails the job. The check's `IMAGE` is a YAML alias of the pull step's `images:`
value, so the job writes the reference once. The action pulls again after a fault of the network
for up to 120 s and stops at once on a permanent answer; its 2-minute limit is that bound alone
(.github/ci-notes/step-limits.md#the-reading). Each `docker run` here passes `--pull=never`, so a
fault of ghcr.io fails the pull step, and a container then refuses to start (status 125) rather
than pull the image a second time with no retry.

## The merged base and boundary steps' limits

"Find main's commit under this merge group" was added after the reading's
2026-12-04T17:00:00Z end, so no run of the reading holds the step itself.
Its command is the same as that of ci.yaml's changes base step, so it takes that command's
longest successful run. The full reading and the supplementary reading hold different runs of
that command, and each gives 2 minutes: .github/ci-notes/step-limits.md#the-later-merges-acquisition-steps
names both runs and their arithmetic.
STEP_TIMEOUT_MINUTES is also 2: edited-migrations-base.sh fetches through gh-read.sh's gh_read,
which ends its attempts by the step's limit less 30 s, 90 s.

"Dispatch reaches Envoy through public packages" existed before that end on its own branch.
The supplementary reading includes that branch's runs, not only the two generic runs that hold
no version of this step.
The current command has seven successful samples; the longest is 75 s in run 47187005885,
job 144552265869, step 36.
Its limit is `ceil(1.5 × 75 / 60) = 2` minutes, below this job's unchanged 30 minutes less 1.
Older commands with the same display name are not samples of the current command.
