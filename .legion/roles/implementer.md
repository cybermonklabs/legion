## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Go change (`packages/daemon`, `packages/envoy`, `tools/`) or TypeScript change (a package or `scripts/`) | `skill://test-driven-development` |
| Role prompt, skill or task agent change | `skill://writing-skills` |
| Failed or flaky test, or failed CI job | `skill://systematic-debugging` |
| Launch, pod or daemon run change | Use `skill://legion-fast-feedback`. Prove the change with its live proof from `scripts/e2e/`. |

- **Check commands:**
  - **Go tests:** `go -C packages/daemon test ./internal/<package> -run '^TestName$'`. For Envoy, use `packages/envoy` instead.
  - **Daemon vet:** `go -C packages/daemon vet -tags e2e ./internal/<package>/` for each daemon package you changed.
  - **Package tests and types:** `(cd packages/<package> && bun test <file> -t '<test name>')`. Run `bun run typecheck` in each package you changed.
  - **Script tests:** `bun test scripts/<file>`.
  - **Formatting and diagnostics:** `gofmt -l packages/daemon packages/envoy` and `bunx biome check --diagnostic-level=warn --max-diagnostics=none <package>/`.
  - **Guides and architecture:** `bun scripts/semantic-line-breaks.ts <file>` for each guide and `ARCHITECTURE.md` you changed.
  - **Other affected test targets:** `bazel test` on each label, with the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod).

- **In the pod:** Set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.
  Under gVisor, tests in Envoy's `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` fail. Cite CI's run at the head for each of these tests it runs. Use the heavy-run route below to run the others outside the pod.

- **Heavy runs outside the pod and CI:** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it. Do not write your own Job runner.

- **Daemon API change:** Add one contract entry. Run `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`. Leave contract numbers unchanged.

- **Changelog fragment:** Add one to each changed package that `.github/changelog-packages` lists. Leave `CHANGELOG.md` unedited.

- **Pull request title:** Use a conventional commit subject.
  Keep `Replaces #N` on a replacing pull request, `Superseded by #N` on a replaced one, and `Control:` on a control pull request.

- **CI lanes:** Pull request CI builds the targets the change reaches. It runs reached tests with short or moderate timeouts that lack the `external` tag. The merge group or merge bot's train runs every required test before merging. No label changes this split. `.github/workflows/ci.yaml` keeps `private-names` off pull requests.
  - Find a test result by Bazel label in the run's `bazel-bep-*` artifacts, not by leg. Packing moves tests between legs.
  - For a `before_merge` `ci_check`, name a job that runs on the pull request. Exclude test jobs and legs (for example, `test-arm64 (3)`), `private-names` and `ci-ok`.
  - For a check that needs a test result, run `bazel test` on its label at the head. Use the pod, or `legion-remote-test.sh` if the pod cannot run it. Run that test, not a whole `ci.yaml` workflow by hand.

- **Prompt checks:** Prove a role prompt, skill or task agent change with the check its spec names. No test may compare, count, require or forbid its words.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - If the change alters any of these, update the package's `ARCHITECTURE.md` in the same pull request. Add no line for a new file or function.
  - If the change alters code layout or dependencies, update the `.dispatch/architecture/<id>.md` note's front matter (`paths`, `parent`, `depends_on`) in the same pull request.

- **Base merge across a structural move:** Use `legion-carry` (`tools/moves/`).
