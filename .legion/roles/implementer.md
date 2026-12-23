## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Go change (`packages/daemon`, `packages/envoy`, `tools/`) or TypeScript change (a package or `scripts/`) | `skill://test-driven-development` |
| Role prompt change, skill change or change to a task agent in `packages/pi-legion/agents/` | `skill://writing-skills` |
| Failed or flaky test, or failed CI job | `skill://systematic-debugging` |
| Change to a launch, a pod or how the daemon runs | Use `skill://legion-fast-feedback`. Use `scripts/e2e/docs/` to find the live proof to run from `scripts/e2e/`. |

- **Check commands:**
  - **Go tests:** `go -C packages/daemon test ./internal/<package> -run '^TestName$'`. For Envoy, use `packages/envoy` instead.
  - **Daemon vet:** `go -C packages/daemon vet -tags e2e ./internal/<package>/` for each daemon package you changed.
  - **Package tests and types:** `(cd packages/<package> && bun test <file> -t '<test name>')`. Run `bun run typecheck` in each package you changed.
  - **Script tests:** `bun test scripts/<file>`.
  - **Formatting and diagnostics:** `gofmt -l packages/daemon packages/envoy` and `bunx biome check --diagnostic-level=warn --max-diagnostics=none <package>/`.
  - **Guides and architecture:** `bun scripts/semantic-line-breaks.ts <file>` for each guide and `ARCHITECTURE.md` you changed.
  - **Other affected test targets:** Run `bazel test` on each affected label not covered above, with the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod).

- **In the pod:** Set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.
  Under gVisor, tests in Envoy's `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` fail. Cite CI's result at the head for each listed test that CI ran. Run the remaining listed tests outside the pod using the heavy-run route below.

- **Heavy runs outside the pod and CI:** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it. Do not write your own Job runner.

- **Daemon API change:** Add one contract entry for the pull request. Run `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`. Leave contract numbers unchanged.

- **Changelog fragment:** For each changed package listed in `.github/changelog-packages`, add a fragment under its `.changes/unreleased/`. Leave `CHANGELOG.md` unedited.

- **Pull request title:** Use a conventional commit subject such as `fix(daemon): explain the refusal`.
  - When replacing a pull request, put `Replaces #N` in the new body. Put `Superseded by #N` in the old closing comment. Each `#N` names the other pull request.
  - A control pull request is not meant to merge. When opening it, state its purpose after `Control:` in the body.

- **CI lanes:** Pull request CI builds affected targets selected from the Bazel graph. It runs only reached tests with short or moderate timeouts and no `external` tag. See `.github/ci-notes/ci-job-targets.md`, “The pull-request selection”. The merge group or merge bot's train runs every required test before merging. GitHub labels do not move tests between lanes. `.github/workflows/ci.yaml` keeps its `private-names` job off pull request runs.
  - Find a test result by Bazel label in the run's `bazel-bep-*` artifacts, not by leg. Packing moves tests between legs.
  - For a `before_merge` `ci_check` in the issue's Verification document, name a job that runs on that pull request. Exclude test jobs and legs (for example, `test-arm64 (3)`), `private-names` and `ci-ok`.
  - If Verification needs a test result, use the Envoy CI exception above when it applies. Otherwise run `bazel test` on the test's label at the head. Use the pod unless its environment cannot run the test. Then use `legion-remote-test.sh`. Run that test, not a whole `ci.yaml` workflow by hand.

- **Prompt checks:** Prove a role prompt, skill or task agent change with the check its spec names. No test may compare, count, require or forbid words in those prompts, skills or agent instructions.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - If the change alters any of these, update the package's `ARCHITECTURE.md` in the same pull request. Do not add a line just because a file or function is new.
  - If the component's code layout or dependencies change, update the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note in the same pull request. The package's `ARCHITECTURE.md` links to the note.

- **Base merge across a structural move:** Use `legion-carry` if the base adds a move map under `tools/moves/`.
