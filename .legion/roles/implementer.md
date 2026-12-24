## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A change to Go (`packages/daemon`, `packages/envoy`, `tools/`) or to TypeScript (a package or `scripts/`) | `skill://test-driven-development` |
| A change to a role prompt, a skill or a task agent | `skill://writing-skills` |
| A test that fails, a flaky test or a CI job that fails | `skill://systematic-debugging` |
| A change to a launch, a pod or the daemon's run | `skill://legion-fast-feedback`, and prove it with its live proof of `scripts/e2e/` |

- **The commands of your checks:**

  - `go -C packages/daemon test ./internal/<package> -run '^TestName$'`.

  - `go -C packages/envoy test -tags testhooks ./internal/<package> -run '^TestName$'`.
    The module's test hooks build only under `testhooks`; a test that uses one builds only under that tag, skips without it, or runs untagged against a production twin that does nothing; so run the module's tests with the tag.
    Without the tag such a run still prints `ok`.

  - `go -C packages/daemon vet -tags e2e ./internal/<package>/` for each daemon package that you touched.

  - `(cd packages/<package> && bun test <file> -t '<test name>')` and `bun run typecheck` in each package that you touched.

  - `bun test scripts/<file>` for a script.

  - `gofmt -l packages/daemon packages/envoy`, and `bunx biome check --diagnostic-level=warn --max-diagnostics=none <package>/`.

  - `bun scripts/semantic-line-breaks.ts <file>` for each guide and `ARCHITECTURE.md` that you changed.

  - `bazel test` on the label of each other test target that the change reaches, with the pod's Bazel bounds.

- **In the pod**, set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.
  Under gVisor the tests of `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` in `packages/envoy` fail: cite CI's run at the head for each one it runs, and run the others outside the pod, as the next item says.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **A change to the daemon API** adds one contract entry: `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`.
  It edits no contract number.

- **A changelog fragment** goes to each changed package that `.github/changelog-packages` lists.
  Never edit a `CHANGELOG.md`.

- **The pull request's title** is a conventional commit subject.
  Keep `Replaces #N` on a replacing pull request, `Superseded by #N` on a replaced one, and `Control:` on a control pull request.

- **CI lanes.**
  A pull request's run builds the targets the change reaches and runs the reached tests whose timeout is short or moderate and that are not tagged `external`; the merge group or the merge bot's train runs every required test before the merge, the others among them, `.github/workflows/ci.yaml` keeps `private-names` off pull requests, and no label changes that.
  A test's result is found by its Bazel label in the run's `bazel-bep-*` artifacts, never by a leg: packing moves a test between legs from run to run.
  So a `before_merge` `ci_check` names no test job or leg, such as `test-arm64 (3)`, and not `private-names`: it names only a job, other than `ci-ok`, that runs on the pull request.
  For a test result, run `bazel test` on its label at the head or use `"$LEGION_REMOTE_TEST"` when the pod cannot run it, without starting a whole `ci.yaml` run by hand.

- **The architecture records.**
  An `ARCHITECTURE.md` records what the code cannot show: a component's purpose, its boundaries and what crosses them, its invariants and the decisions behind them, and how it is built and run.
  When a change alters one of those, update its package's `ARCHITECTURE.md` in the same pull request; add no line for a new file or function.
  When its code layout or dependencies change, update the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note there too.
  The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
