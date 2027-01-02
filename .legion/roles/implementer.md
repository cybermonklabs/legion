## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Go change (`packages/daemon`, `packages/envoy`, `tools/`) or TypeScript change (a package or `scripts/`) | `skill://test-driven-development` |
| Role prompt change, skill change or change to a task agent in `packages/pi-legion/agents/` | `skill://writing-skills` |
| Failed or flaky test, or failed CI job | `skill://systematic-debugging` |
| Change to a launch, a pod or how the daemon runs | Use `skill://legion-fast-feedback`. Use `scripts/e2e/docs/` to find the live proof to run from `scripts/e2e/`. |

Test prompt, skill and task-agent behavior, not their wording.

- **Check commands:**
  - **Go tests:** `go -C packages/daemon test ./internal/<package> -run '^TestName$'`. For Envoy, `go -C packages/envoy test -tags testhooks ./internal/<package> -run '^TestName$'`.
    A run without the tag leaves out the tests in files constrained by `testhooks`, and still prints `ok`.
  - **Daemon vet:** `go -C packages/daemon vet -tags e2e ./internal/<package>/` for each daemon package you changed.
  - **Envoy vet:** `go -C packages/envoy vet -tags testhooks ./internal/<package>/` for each Envoy package you changed.
    After each merge of `main`, and before you push it, run it on each package whose code or tests your branch changes, also where Git reported no conflict: `main` can have removed a name that they use.
    Then search the merged tree for each SQL text, SQL function or column that your branch replaced: `main` can have added a reader of the old one, and vet does not read SQL.
  - **Package tests and types:** `(cd packages/<package> && bun test <file> -t '<test name>')`. Run `bun run typecheck` in each package you changed.
  - **Script tests:** `bun test scripts/<file>`.
  - **Formatting and diagnostics:** `gofmt -l packages/daemon packages/envoy` and `bunx biome check --diagnostic-level=warn --max-diagnostics=none <package>/`.
  - **Guides and architecture:** `bun scripts/semantic-line-breaks.ts <file>` for each guide and `ARCHITECTURE.md` you changed.
  - **Other affected test targets:** Run `bazel test` on each affected label not covered above.

- **In the pod:** Set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.
  Under gVisor, tests in Envoy's `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` fail. Cite CI's result at the head for each listed test that CI ran.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **Daemon API change:** Add one contract entry for the pull request. Run `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`. Leave contract numbers unchanged.

- **Changelog fragment:** Add the fragments that `CONTRIBUTING.md` asks for. Leave `CHANGELOG.md` unedited.

- When replacing a pull request, put `Replaces #N` in the new body. Put `Superseded by #N` in the old closing comment.

- A control pull request is not meant to merge. When opening it, state its purpose after `Control:` in the body.

- **CI lanes:** On a pull request, `ci` runs the vets of the changed Go modules, the small, non-manual tests of each changed Bazel package, and the tests of other packages that `.github/scripts/ci-required.py` selects. It runs no other test that the change reaches, so a green run does not show that those pass, whatever their size. No pull request label changes these filters.
  - Find a test result by Bazel label in the run's `bazel-bep` artifact, or in `bazel-bep-<part>` for a package part, not by leg.
  - For a `before_merge` `ci_check` in the issue's Verification document that names a job, name a job that runs on that pull request. Exclude test jobs and legs (for example, `test-arm64 (3)`) and `ci-ok`.
  - If Verification needs the result of a named test that `ci` runs on the pull request, the check names `ci_check="bazel://<package>:<target>#<TestCase>"` and no `run`.
    Dispatch takes its result at each head from that head's own `ci` run, so record no hand result for it.
    A medium test first goes into a small part (a `test_membership/<group>/<TestName>` file or a small `go_test_part`).
    For a check that no test in `ci` can prove, run `bazel test` on the test's label at the head.
    If the pod cannot run it, use `"$LEGION_REMOTE_TEST"` as described above.

- **Architecture records:** purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - If the change alters any of these, update the package's `ARCHITECTURE.md` in the same pull request.
  - If the component's code layout or dependencies change, update the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note in the same pull request. The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.

- **Base merge across a structural move:** Use `legion-carry` if the base adds a move map under `tools/moves/`.

- **Do two open pull requests conflict with each other?**
  This repository squash-merges, so land the first on `main` as one commit whose only parent is `main`, then merge the second head onto that commit.
  `<first>` and `<second>` are the full head commits of the pull request that lands first and of the other:

  ```bash
  git fetch origin
  tree=$(git merge-tree --write-tree origin/main <first>) &&
    landed=$(git commit-tree "$tree" -p origin/main -m first) &&
    git merge-tree --write-tree "$landed" <second>
  ```

  They conflict in that order when this exits 1 and names the files.
  When it exits 1 and prints nothing, `<first>` conflicts with `main` itself, and `echo "$tree"` names the files: solve that before you compare.
  When it prints an error, such as an unknown commit, it says nothing about a conflict.
  Run both orders, and answer from these results alone.
  A merge of one head into the other, or onto a commit that also has the first head as a parent, uses another merge base: it can name conflicts that never come, and miss conflicts that do.

- **Another open pull request adds lines at the same place:** Move yours, so that the two can land in either order.
  Keep the base's lines whole and put your statement after them, and put a new test beside the test that it belongs with, not at the end of the file.

- **An approved pull request changes your lines and lands before yours:** Do not wait for it to land.
  Now, on a scratch branch, merge `main`, its head and yours, solve the conflicts, and give the reviewer that commit to read.
  After it has landed, make the real merge and compare it with the scratch commit.
  Only the difference is then new to read.
