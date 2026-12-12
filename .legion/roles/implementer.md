## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A change to Go (`packages/daemon`, `packages/envoy`, `tools/`) or to TypeScript (a package or `scripts/`) | `skill://test-driven-development` |
| A change to a role prompt, a skill or a task agent | `skill://writing-skills` |
| A test that fails, a flaky test or a CI job that fails | `skill://systematic-debugging` |
| A change to a launch, a pod or the daemon's run | `skill://legion-fast-feedback`, and prove it with its live proof of `scripts/e2e/` |

- **Your own checks before each push** are targeted:

  - `go -C packages/daemon test ./internal/<package> -run '^TestName$'`, and the same in `packages/envoy`.

  - `go -C packages/daemon vet -tags e2e ./internal/<package>/` for each daemon package that you touched.

  - `(cd packages/<package> && bun test <file> -t '<test name>')` and `bun run typecheck` in each package that you touched.

  - `bun test scripts/<file>` for a script.

  - `gofmt -l packages/daemon packages/envoy`, and `bunx biome check --diagnostic-level=warn --max-diagnostics=none <package>/`.

  - `bun scripts/semantic-line-breaks.ts <file>` for each guide and `ARCHITECTURE.md` that you changed.

  Finish each fix batch completely before you push it.

- **In the pod**, set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.
  Under gVisor the tests of `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` in `packages/envoy` fail: cite CI's run at the head for them.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **A change to the daemon API** adds one contract entry: `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`.
  It edits no contract number.

- **A changelog fragment** goes to each changed package that `.github/changelog-packages` lists.
  Never edit a `CHANGELOG.md`.

- **The pull request's title** is a conventional commit subject.
  Keep `Replaces #N` on a replacing pull request, `Superseded by #N` on a replaced one, and `Control:` on a control pull request.

- **Held jobs.**
  A pull request runs every job that its change reaches, except a job that `.github/ci/pull-request-held-back.json` holds.
  A hold stands only while an open issue makes its job fast.
  The pull request that closes that issue removes the hold.
  The merge queue runs each held job that the change reaches.
  A held job has no run at the pull request's head, so a `ci_check` that names it has no pass until a run of that one job at the head answers it.
  Run that one job at a head only for a need that the pull request body names; otherwise the merge group's run is its proof.

- **No test of a prompt's words.**
  The size test of `packages/daemon/internal/prompts` reads sizes only: a change that grows a composed role text raises its ceiling there, in the same change.

- **The architecture records.**
  When a component's responsibilities or dependencies change, update its package's `ARCHITECTURE.md` in the same pull request.
  When its code layout or dependencies change, update the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note there too.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
