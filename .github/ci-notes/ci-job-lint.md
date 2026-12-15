# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## Which steps run in the pool, and in which group

lint queues its four independent check commands through the harness pool, longest first,
each multi-line script an exported shell function as in envoy-go-build, in two groups.
One is queued after checkout, the base step, the base-commit fetch and setup-bazel. On a merge group
the base step finds main's commit under the group and fetches it; the fetch step fetches each base commit
the daemon API contract check and ShellCheck compare with that the checkout lacks; and
setup-bazel puts bazel on the PATH. The two fetch steps are the job's only fetches with a depth, and they run one after the other, so
no pooled command fetches with a depth. Three are queued after setup-go and the `go-notices` restore,
since every command that runs `go` takes the PATH and cache they leave. The daemon API contract
check and ShellCheck share one pooled command: the contract check runs only while `JOB_STATUS` is
`success`, then ShellCheck whatever the contract check did, and the command fails when either
failed.

lint-fast pools its commands the same way, in two groups: twenty-seven on a pull request,
twenty-six in a merge group, which skips the Gazelle diff, and twenty-five on the daily run, which
skips the Gazelle diff and the comment citation check.
On a pull request, twenty-five are queued after checkout, Setup Bun, `bun install`, the bun.lock check and setup-bazel — the Gazelle diff among them, which a merge group and the daily run skip:
the install gives them node_modules, the bun.lock check rewrites bun.lock, which
check-playwright-version.sh and the tree-wide scans read, and setup-bazel puts bazel on the PATH.
The first of them runs the image trigger check and then `bazel/test-inventory.sh`, both bazel query,
and fails when either failed; the test inventory's bound, 2 minutes, is a `timeout` from its own
start. The Gazelle diff is a second Bazel command, queued after setup-bazel and run on every pull
request (`if: github.event_name == 'pull_request'`): `bazel run //:gazelle -- -mode=diff` executes
an action, so on a pull request lint-fast reads and writes the remote cache, reusing the Gazelle
binary's build rather than compiling it locally; setup-bazel takes the cache secrets only on a pull
request, so a merge group, where `lint` runs the diff, starts no remote cache. The diff's bound, 4
minutes, is a `timeout` from its own start. The ignored-directories case reads tracked paths and
`REPO.bazel` without Bazel.
On a pull request and a merge group, a plain step after the Gazelle diff is queued fetches the commit the change lands onto, one commit deep without blobs.
The comment citation check and gofmt are queued after setup-go, since each takes the PATH setup-go leaves: the check compares the change with that commit, and runs its Go helper with `go run`.
The check reads Go through go/scanner and TypeScript and JavaScript through the TypeScript parser; it reads no shell, because no program here tells a shell comment from here-document text, quoting and line continuations reliably, and a shell comment that cites an issue is rare.
Its wait comes before "Keep the bun test reports", since the worker tar test runs in its pool.

The Gazelle diff and the inventory cases of `.github/scripts/ci-bazel-jobs.test.sh` are lint's one
command that asks Bazel about the tree, queued after the restore: the Go name lists case runs go
through `.github/scripts/go_build_tags.py`, which can fetch a toolchain into the module cache the
restore extracts into.
Each check's bound (4 minutes for the Gazelle diff, 10 for the inventory cases) is a `timeout` from
that check's own start.
The command fails when either check failed, and runs the inventory cases after a failed Gazelle diff.
Both jobs name their inventory commands by the harness's path. The retained-case reader requires a
base run to hold both the ignored-directories case and the other inventory cases, combines the head
run's cases, and refuses a failed report (`.github/scripts/go_cpu_record.py#compare_harness_cases`).
Before the pool, the four Bazel checks ran as plain steps after the boundary step, after every
other step: on 40 pull-request runs they took 3.4 minutes at the median, the image trigger check
198 seconds of it.

The steps after the commands that run go are queued are plain steps, and they run while the pool works.
The boundary step comes next, and the pool's wait after it.

## Which checks run on a pull request

A job whose pull-request time at the 90th percentile exceeds 10 minutes runs in the merge group only, and a faster job runs on both (dispatch://INFRA-6469, R4).
`lint` is above that line, so `.github/ci/pull-request-held-back.json` holds it back and its own `if:` skips a pull request.
The measure: the last 200 runs of `ci.yaml` on a pull request created before 2026-12-11, when `lint` still ran on every pull request (created 2026-12-10 21:42Z to 23:59Z).
144 of them had a `lint / lint` job that a runner held, and 129 of those ended in success or failure; the other 15 were cancelled by a newer push.
Each job's time is its `completed_at` less its `started_at`.
Over those 129, by nearest rank, the median is 11.2 minutes and the 90th percentile 13.3 minutes, and 71% took more than 10.

With `lint` in the merge group only, a fault one of its checks finds fails a merge group and every pull request in it, and the group is built again.
So the checks that end in seconds and read the checkout alone run in lint-fast, which has no `if:` of its own and runs on the pull request and in the merge group, and so do the image trigger check and the test inventory; the Gazelle diff runs in lint-fast on a pull request.
Each check but the Gazelle diff is in one of the two jobs; the Gazelle diff runs in `lint` on a merge group and in `lint-fast` on a pull request, so a merge group still runs each check once.
Two of them failed merge groups after the hold: the tree half of `.github/scripts/check-ci-images.sh` refused a Postgres image no row named (group 71, run 49239033676), and `.github/scripts/check-ci-tools.sh` refused release URLs no row named (group 72, run 49263173890).
The image trigger check failed `lint` in merge-group runs 49038972667, 49142183603 and 49143973464, each time on a path the worker image reads that its trigger did not cover; it took 169 s at the median and 278 s at most in lint's pull-request runs of 2026-12-10, and the test inventory 10 s and 16 s.
In the harness pool of 11 green pull-request runs of `lint` on 2026-12-10, each other command lint-fast ran took at most 25 seconds: the slowest were the image build inputs check (21 s at the median, 25 s at most), the names census (17 s, 18 s), the worker tar test (14 s, 15 s) and gofmt (7 s, 22 s).
The whole-tree Biome check and the ignored-directories case also run in lint-fast; Biome took 50.8 s in pull-request job 152141103799, and the ignored-directories case took 0.077 s in group run 49411796916.

These stay in `lint`: the daemon API contract check and ShellCheck, which compare with a base commit (41 s at the median, 310 s at most); the inventory cases, which load Bazel's graph and run go after the `go-notices` restore (181 s); the release notices and the release-path check, which read Go's module cache (the notices 261 s, 918 s); and the boundary step (179 s). The Gazelle diff runs in `lint` on a merge group and in `lint-fast` on a pull request.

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

The step runs in the lint-fast job, which runs on every pull request and merge group (its caller, `lint`, is in ci-ok's `always_run` class, and the job has no `if:` of its own), and no Bazel unit selects it.
On a change that touches neither file it costs two file reads.
The harness `.github/scripts/check-azure-cli-lock.test.sh` holds each refusal, and its target `//.github/scripts:check_azure_cli_lock_test` runs in the test job's unit.
It runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## The full-tree Gazelle check

`lint` runs `bazel run --config=ci //:gazelle -- -mode=diff` once, over every Go package, in the merge group and on the daily run; its `if:` skips a pull request ([which checks run on a pull request](#which-checks-run-on-a-pull-request)).
`lint-fast` runs the same diff on every pull request (`if: github.event_name == 'pull_request'`), so the drift a merge group used to find first fails a pull request's own run; lint-fast reads and writes the remote cache for it, reusing the Gazelle binary's build rather than compiling it locally, and takes the cache secrets only on a pull request.
Neither filters packages by the changed paths, and neither writes into the checkout.
A difference or a failed Gazelle command fails its job and therefore ci-ok.
The fix is `bazel run //:gazelle` from the repository root, followed by committing the BUILD.bazel files it writes.
In `lint` it runs in the pool, first in the command queued after the `go-notices` restore and before the inventory cases; in `lint-fast` it runs in the pool as its own command, each before the pool's wait.
