# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## Which steps run in the pool, and in which group

lint queues its twenty-seven independent check commands through the harness pool, longest first,
each multi-line script an exported shell function as in envoy-go-build, in two groups.
Twenty-three are queued after checkout, Setup Bun, `bun install`, the bun.lock check, the base step
and the base-commit fetch: the install gives them node_modules; the bun.lock check rewrites
bun.lock, which check-playwright-version.sh and the tree-wide scans read; on a merge group the base
step finds main's commit under the group and fetches it; and the fetch step fetches each base commit
the daemon API contract check, ShellCheck and the quality report compare with that the checkout
lacks. Those two steps are the job's only fetches with a depth, and they run one after the other, so
no pooled command fetches with a depth. Four are queued after setup-go and the `go-notices` restore,
since every command that runs `go` takes the PATH and cache they leave. The daemon API contract
check and ShellCheck share one pooled command: the contract check runs only while `JOB_STATUS` is
`success`, then ShellCheck whatever the contract check did, and the command fails when either
failed.

The steps after those four are queued are plain steps, and they run while the pool works.
The citation check's test and the check stay two steps of their own: the test is one of the
harnesses `.github/scripts/go_cpu_record.py#DIRECT_HARNESS_STEPS` judges by its step's
conclusion, and a pooled step's conclusion says only that it queued its command.
The boundary step, the quality report's build and the report's worktree step come next, and the
report runs in a second pool of its own (`$RUNNER_TEMP/harness-pool/quality`, `--minutes 15`) with
its own `continue-on-error` wait after the job pool's wait, so it overlaps the required checks
without entering their verdict.
The steps that ask Bazel about the tree come last: setup-bazel, the image trigger check, the
inventory cases of `.github/scripts/ci-bazel-jobs.test.sh`, the Gazelle diff and
`bazel/test-inventory.sh`.
One Bazel server runs one command at a time, and a second command waits for the first, so a
pooled Bazel command would run no sooner than a plain step does; as plain steps after every pooled
command is queued, they run one after another while both pools work.
Both waits come after them, before the quality-report upload and check-run post, and before
"Keep the bun test reports".

## The quality report in the lint job

The step "Post the quality-report check on the pull request's head" cites this section for what the report writes and when its check fails.
The report writes summary.md, the job summary, within 1,000,000 bytes, and check-summary.md within 65,000 bytes: GitHub refuses a check run's summary longer than 65,535 characters.
Both come from `tools/quality/internal/report/report.go#Summaries`: one past its budget stops at a whole line, closes an open details block, and after a blank line, outside the table, says that it stops there and how many rows of the tool table and findings it left out; report.json keeps every row and finding.
.github/scripts/post-check-run.sh cuts any summary it posts at 65,000 characters, a cut that changes nothing for check-summary.md, which the report keeps within 65,000 bytes.
On a runner (`GITHUB_ACTIONS=true`) the report leaves its worktrees and files for GitHub to discard, except for the tsc twins described below, which the adapter removes before returning.
No cleanup runs between the summary and its 15-minute bound.

The FAILED row of a side that a deadline ended names the report's deadline once the report's deadline has passed, and the side's own (`did not end within 6m0s`) otherwise.
Where a deadline stopped a command, the row names that command and its directory (`tools/quality/internal/tools/exec.go#ended`) when the tool returns within the wait that follows the deadline: up to 75 s after a side's own deadline, and up to 10 s after the report's.
The row retains the last 20 lines available from standard error and, when non-empty, standard output.

The report writes the conclusion into `conclusion` beside check-summary.md, and the post step (after the quality pool's wait) posts failure when the file is missing, as it is when the 15-minute bound ended the report.
Before reading the change, the report writes "The report did not finish." into both summary files, so an early failure or unfinished report still supplies the check summary.

The TypeScript adapter (`tools/quality/internal/tools/tsc.go#Run`) checks each side again at a
fresh sibling root with the same head compiler.
The snapshot (`tools/quality/internal/tools/tsc_identity.go#tscSnapshot`) copies the prepared
filesystem, including dirty, untracked and generated inputs and relative workspace links, but
omits `.git` and `.jj` administration.
It reuses the installed dependencies without another install.
The copy is a POSIX `cp -R -P -p`, which copies each symbolic link as a link with its text and
keeps mode and times; it makes no hard link that compiler writes
could follow back into the original.
Both roots run the same clean, declaration build and checks within the side's six-minute bound,
without increasing its four-process limit.
Their final cleans and twin removal share one independent minute
(`tools/quality/internal/tools/tsc.go#tscCleanTimeout`).
The declaration clean deletes files and compiles nothing, which takes seconds, so one minute is
ample.
The checks report their reached files with `--listFiles`, and the row compares their paths and
SHA-256 digests before pairing diagnostics and deduplicating them.
Only a root that changes to the corresponding twin root in that same-side output becomes
relative; literal and property values that contain the original root stay verbatim.
The compiler's own string escaping supplies the candidate path forms, and `--noErrorTruncation`
prevents ordinary type-message shortening from depending on root length.
A snapshot failure, changed input or unexplained diagnostic difference fails the row with its
cause rather than dropping a diagnostic or guessing its identity.

## Why the quality report reads a worktree of HEAD

The quality report's tools write the tree they read: on a change that reaches the dashboard's
composite TypeScript programs, tsc's adapter (`tools/quality/internal/tools/tsc.go#tscBuild`) cleans
and builds `packages/dispatch/.tsbuild/`, and `tools/quality/internal/tools/jsenv.go#PrepareJS` runs
`bun install --frozen-lockfile` and builds packages/contracts. In the job's checkout, which
`tools/quality/cmd/quality/report.go#headTree` takes for the head side when HEAD is the head, as on
a pull request, those writes would race the pooled required checks and the Bazel steps that read
the checkout: the Bazel graph's `glob(["**"])` of each package's `all_files` reads every file under
`packages/dispatch`, `packages/dispatch/.tsbuild/` among them once it exists. So the plain step
`quality-head` makes a worktree of HEAD under `$RUNNER_TEMP/quality-head` before the report is
queued, and the report reads it through `--repo`. The report takes the worktree for the head, since
its HEAD is the head, and reads its base, the head's first parent, from the object store the two
trees share. The step writes the worktree and `.git/worktrees/quality-head`, which no pooled command
reads. The cost is the worktree's checkout of the tree, in that step, and, when tsc,
dependency-cruiser or Knip run, an install into the worktree, in the report's pool.
When tsc runs, it also copies each prepared side, including installed dependencies, into a sibling
twin (`tools/quality/internal/tools/tsc_identity.go#tscSnapshot`).
An order that held the report behind the Bazel steps would cover only the readers named today,
and `.github/scripts/harness-pool.sh` holds no entry behind another.

## Why the boundary step ends before the quality report starts

The boundary step, "Dispatch reaches Envoy through public packages", installs golangci-lint into
`$RUNNER_TEMP/quality-cache/golangci-lint-<version>-<goversion>`, then runs it.
It reads `<goversion>` with `go env GOVERSION` and runs `go install` in a staging directory outside
the repository, both with `GOWORK=off` and an empty `GOFLAGS`.
This matches the quality report's cache key and Go context
(`tools/quality/internal/run/env.go#DefaultCache` and
`tools/quality/internal/tools/golangci.go#golangciInstall`), so the report reuses the binary.
A version-only directory, or one for another Go version, would not be reused.
Both installers rename a staging directory into place only after the build succeeds, so the
cached binary is complete.
If they ran at once, either could replace that directory before the other starts its binary.
Each golangci-lint run also takes a lock, `golangci-lint.lock` in the
temporary directory, and a second run that cannot take it within 5 seconds fails with "parallel
golangci-lint is running" (`acquireFileLock` in golangci-lint v2.15.0's `pkg/commands/run.go`):
neither the step nor the report passes `--allow-parallel-runners`. Run at once, the two could fail
the required step. So the step is a plain step after every pooled command is queued and before the
worktree and report steps, as the report's build is: it runs while the pool works, it ends before
the report starts, and the report finds the binary it left and builds none. The pool holds no entry
behind another (`.github/scripts/harness-pool.sh`), so a pooled step could not be held ahead of the
report. The cost falls on a pull request, where the report runs: the report starts later by the
step's time, 63 to 86 seconds in main's merge-group runs 47610493585, 47610495976 and 47607816069.
A merge group runs no report, and there the step only overlaps the pool.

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

The step runs in the lint job, which runs on every change (ci-ok's `always_run` class), so the check runs on every pull request and merge group, and no Bazel unit selects it.
On a change that touches neither file it costs two file reads.
The harness `.github/scripts/check-azure-cli-lock.test.sh` holds each refusal, and its target `//.github/scripts:check_azure_cli_lock_test` runs in the test job's unit.
It runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## The full-tree Gazelle check

Lint runs `bazel run --config=ci //:gazelle -- -mode=diff` once, over every Go package, on both pull requests and merge groups.
It does not filter packages by the changed paths and does not write into the checkout.
A difference or a failed Gazelle command fails lint and therefore ci-ok.
The fix is `bazel run //:gazelle` from the repository root, followed by committing the BUILD.bazel files it writes.
The step runs after setup-bazel, with the caches ci-caches.yaml fills, alongside the pooled non-Bazel checks and before their waits.
