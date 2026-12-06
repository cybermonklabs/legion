# Notes for the lint job's steps

Derivations of `.github/workflows/ci-job-lint.yaml`.
The citations that point here name the sections below.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Which steps run in the pool, and in which group

lint queues its twenty-nine independent check commands through the harness pool, longest first, each
multi-line script an exported shell function as in envoy-go-build, in two groups. Twenty-four are
queued after checkout, the `ci-filters` download, Setup Bun, `bun install`, the bun.lock check, the
base step and the base-commit fetch: the install gives them node_modules; the bun.lock check rewrites
bun.lock, which check-playwright-version.sh and the tree-wide scans read; on a merge group the base
step finds main's commit under the group and fetches it; and the fetch step fetches each base commit
the daemon API contract check, ShellCheck and the quality report compare with that the checkout
lacks. Those two steps are the job's only fetches with a depth, and they run one after the other, so
no pooled command fetches with a depth. Five are queued after setup-go and the `go-notices` restore,
since every command that runs `go` takes the PATH and cache they leave. The daemon API contract
check and ShellCheck share one pooled command: the contract check runs only while `JOB_STATUS` is
`success`, then ShellCheck whatever the contract check did, and the command fails when either
failed. The citation check's test and check share one command (`&&`, so the check runs only when its
test passes). The quality report's build, the boundary step and the report's worktree step stay
plain steps after those five are queued, and the report runs in a second pool of its own
(`$RUNNER_TEMP/harness-pool/quality`, `--minutes 15`) with its own `continue-on-error` wait after
the job pool's wait, so it overlaps the required checks without entering their verdict. Both waits
come before the quality-report upload and check-run post, and before "Keep the bun test reports".

## Why the quality report reads a worktree of HEAD

The quality report's tools write the tree they read: on a change that reaches the dashboard's
composite TypeScript programs, tsc's adapter (`tools/quality/internal/tools/tsc.go#tscBuild`) cleans
and builds `packages/dispatch/.tsbuild/`, and `tools/quality/internal/tools/jsenv.go#PrepareJS` runs
`bun install --frozen-lockfile` and builds packages/contracts. In the job's checkout, which
`tools/quality/cmd/quality/report.go#headTree` takes for the head side when HEAD is the head, as on
a pull request, those writes would race the pooled required checks that read the checkout:
`check-ts-filters` lists `packages/dispatch/.tsbuild/` when it exists. So the plain step
`quality-head` makes a worktree of HEAD under `$RUNNER_TEMP/quality-head` before the report is
queued, and the report reads it through `--repo`. The report takes the worktree for the head, since
its HEAD is the head, and reads its base, the head's first parent, from the object store the two
trees share. The step writes the worktree and `.git/worktrees/quality-head`, which no pooled command
reads. The cost is the worktree's checkout of the tree, in that step, and, when tsc,
dependency-cruiser or Knip run, an install into the worktree, in the report's pool. An order that
held the report behind `check-ts-filters` would cover only the readers named today, and
`.github/scripts/harness-pool.sh` holds no entry behind another.

## Why the boundary step ends before the quality report starts

The boundary step, "Dispatch reaches Envoy through public packages", installs golangci-lint with
`GOBIN="$RUNNER_TEMP/quality-cache/golangci-lint-<version>" go install`, which writes the binary into
that directory, and runs it. The quality report runs golangci-lint from the same directory
(`tools/quality/internal/run/env.go#DefaultCache`), and where no binary is there it builds one in a
staging directory, deletes the directory and renames the staging directory onto it
(`tools/quality/internal/tools/golangci.go#golangciInstall`). So a report that started during the
step's install could delete or replace the binary the step then runs, or run one the install had
not finished writing. Each golangci-lint run also takes a lock, `golangci-lint.lock` in the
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
