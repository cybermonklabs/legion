---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-gates, .github/ci-images.yaml, .github/ci-tools.yaml, .github/ci-tools.schema.json, .github/actions, mise.toml, mise.lock, rules/conftest]
---
The cross-package automation no single package owns: the router `ci.yaml`, the pull-request and merge-queue gate that selects its jobs by the paths a change touched, most of whose jobs hold their steps in a called workflow of their own (`.github/workflows/ci-job-<job id>.yaml`), with the pull-request and merge-queue docs build and the merge-queue worker-image build among them and `ci-ok` condensing their results into one check, and whose Go caches `ci-caches.yaml` fills on a push to main; the docs site's build (`docs-site.yaml`), the reusable workflow that holds those build steps once for both its callers, which `ci.yaml`'s `docs` job calls for a pull request and a merge group and `docs-pages.yaml`'s `build` job calls for a push to main the router's docs filter selects, one at a time and, of those waiting, the newest alone, before its `deploy` job publishes the build to GitHub Pages; the PR-title check (`pr-title.yaml`); the bypass check (`main-bypass-check.yaml`), which dispatches a full `ci.yaml` run for a commit that reached main without a passing merge-group `ci-ok`, and the removed-group canceller (`merge-group-removed.yaml`), which stops the run of a group the queue removed when the queue deletes that group's branch; the code scan (`codeql.yaml`); the release workflows (`release.yaml` for the `legion` binary and the npm plugins, `release-envoy-listener.yaml` for the Envoy listener, `release-envoy-infra.yaml` for the `envoy-infra` Pulumi plugin); the image candidate promoter (`image-candidate.yaml`), which pushes a branch's Envoy listener images and its loadtest image as data once that branch's run of `release-envoy-listener.yaml` ends green, since that workflow pushes only on main, and whose loadtest leg pushes nothing and ends green for a run that holds no loadtest archive; and the worker-image build (`worker-image.yaml`) that publishes `ghcr.io/cybermonklabs/legion-worker` by digest for the Kubernetes runtime to pin. Each release publishes its own changelog entries: a release workflow's build job renders the fragments that release's tag first shipped (`release-push.sh fold-notes`) and its publish job writes them into that GitHub release's body under one `## Changelog` heading (`release-push.sh release-section`). Every container image a CI job fetches is a copy in one package this repository publishes, `ghcr.io/cybermonklabs/legion/ci`, named by digest: `.github/ci-images.yaml` holds one row per image, and `ci.yaml`'s `ci-images` job publishes the rows the package does not hold yet with the `crane` that `.github/actions/install-crane` installs, which keeps the digest. That job is the one copy path, on every event the router runs. `.github/scripts` holds the checks those workflows run and the version-bump and release-push scripts they call, with their shell tests. `check-ci-images.sh` is the gate on the images, and it takes one mode: its `tree` mode, which `lint` runs on every change, refuses a reference in CI's reach that names anything but a digest `.github/ci-images.yaml` holds, and names each file outside CI's reach that keeps the mirror CI read before, with the one ground that admits it; its `package` mode, which the `ci-images` job runs after the copy, reads ghcr.io and refuses a row the package does not hold. Every Postgres a workflow runs is that package's copy of the pgvector-on-PostgreSQL-18 image Envoy's `internal/testpg` pins, by the same digest: a job's `postgres:` service, and in the browser suite's `shard` and `alone` legs (`dispatch-browser.yaml`), which have none, a `docker run` of that digest per Playwright lane (`packages/dispatch/e2e/harness-postgres.ts`). `envoy-go` prints the server's version and pgvector's before its tests.

`.github/scripts/check-ci-filters.sh write` generates `docs-pages.yaml`'s `on.push.paths` from the CI router's `docs` filter.
The filter selects `packages/envoy/internal/dispatch/agentstream/*` for the docs build, not a recursive match of the test helpers beneath that package.

The `dispatch_ui` CI gate declares shared fixture inputs in `.github/ci-gates/dispatch-ui.py`, outside the generated TypeScript module lists for `packages/contracts/src`.

Every path that depends on the repository's own owner and name is derived from `$GITHUB_REPOSITORY` by one script, `.github/scripts/repo-paths.sh`, which answers `cybermonklabs/legion` off a runner, refuses anything that is not `<owner>/<name>`, and is tested by `.github/scripts/repo-paths.test.sh` in `ci.yaml`'s `test` job: the worker image `worker-image.yaml` pushes (`worker_image`), the Envoy image `release-envoy-listener.yaml` pushes, tags, attests and reads `latest` back from (`envoy_image`), the release download URL `release-envoy-infra.yaml` stamps into the `envoy-infra` plugin and asserts on in its schema (`plugin_download_url`), the `repository.url` `release.yaml`'s `pi_envoy_build` and `pi_legion_build` write into each plugin manifest before `bun pm pack` and read back out of the packed tarball, since npm refuses a publish with provenance whose url is not the publishing repository's (`repository_url`), and the site, base and edit links the docs build takes through the ten-line adapter `docs/site/repo-paths.ts` that `astro.config.mjs` and `generators/legion-skills.ts` import (`docs_site`, `docs_base`, `docs_edit_base`). A job holding a credential runs the script not at all: `.github/scripts/check-release-credentials.sh` refuses a `scripts/` path in a job holding `contents: write`, `packages: write`, `id-token: write`, `attestations: write`, `actions: write` or the deploy key, so such a job reads the value from the output of an upstream job that holds `contents: read` alone — `release-envoy-listener.yaml`'s `targets` job, whose `envoy_image` output `docker_push`, `merge_window_push`, `image_index`, `attest` and `release_publish` each name in their own `needs`, since `needs` carries no transitive output, and `worker-image.yaml`'s `build` job, whose `image` output its `attest` job takes, or, when that build job is skipped, the `image` input `release.yaml`'s `worker_image_attest` passes from the build-only call's output. `image-candidate.yaml` has no such job, so its one job writes the image paths out from `github.repository`: `envoy` as `repo-paths.sh`'s `envoy_image` derives it, and `envoy-merge-window` and `loadtest` beside it with no key of their own.

From the first `legion-envoy` release that carries pull request #4274 Dispatch serves `/api/v2` beside the deprecated `/api/v1`, so CI holds two committed OpenAPI documents. `ci_job_reads.py`'s `dispatch_api_types` declares `packages/contracts/schemas/dispatch-openapi-v2.json` as a read of the TypeScript typechecks that compile the generated API types, since that job's `bun install` renders `src/dispatch-api-v2.generated.ts` from it and removes both generated modules when that render fails; the Go tests that read it declare it with `//ci:reads`; and `.github/ci-gates/envoy-go-build.py` declares both documents as reads of the `envoy-go-build` job's `openapi --check` step. `ci_job_reads.py` puts `TestNoV2HandlerReadsTheRawQuery` among the API's static checks, which the `text-checks` job runs.

`docs-pages.yaml`'s `on.push.paths` equals the router's generated `docs` filter, which `.github/scripts/check-ci-filters.sh write` writes into it, so a change that adds a path the docs filter holds, such as the `packages/envoy/internal/dispatch/deliveryrank/` package, writes that path into the workflow too, and the `ci-filters` job refuses a change that leaves the two apart.

## Tool preparation and checks

The root `mise.toml` pins golangci-lint, ShellCheck, actionlint, Conftest, ORAS and jv through aqua release archives.
`mise.lock` holds their URLs and SHA-256 checksums for Linux and macOS on x64 and arm64.
No row-backed tool is compiled from its Go module.
The two Linux fallback rows per tool live in `.github/ci-tools.yaml`.
`install-mise` maps each archive to its actual executable and directory layout.
In particular, actionlint, Conftest, ORAS and jv have top-level executables, and jsonschema's executable is `jv`.
After verifying a fallback archive, the action registers it with `MISE_LOCKED=1 mise link` without resolving releases or rewriting the lock.

Preparation stays outside the check graph.
The action's `tools` input takes `none`, `rows` for all six row-backed tools, or a whitespace-separated list of their names, and refuses any other value before anything installs.
In CI, `install-mise` prepares only the tools the lint job's two pooled mise commands run: `shellcheck actionlint conftest jv` on every lint run, with `golangci-lint` added under the condition of the `ci:lint-go` command.
ORAS stays pinned in `mise.toml` and `mise.lock`, and the pin checks still read its entries, but lint neither installs nor runs it.
`mise run --continue-on-error ci:lint` runs the eight check tasks that load no Go package, `check:ci-tools` among them, on every lint run.
`mise run --continue-on-error ci:lint-go` runs `check:golangci-boundaries` alone, only when the `go_notices` filter, which holds every input of that task, matches or `changes` did not succeed.
A checkout follows `README.md`'s Development preparation, then runs all nine check tasks with `mise run check:fast`.
`check:ci-tools` is listed once in `ci:lint` and once in `check:fast`, with no separate pooled invocation.
No check installs or downloads a tool.
The census and tool-pin policies use Conftest under `rules/conftest`.
The pin policy compares twelve manifest rows with native combined TOML input from `mise.toml` and `mise.lock`.
`check:golangci-boundaries` checks Dispatch's public-package boundaries using the pinned golangci-lint and the Envoy module's configuration.

`mise run check:ci-tools` runs the manifest policy's self-tests and `.github/scripts/check-ci-tools.sh`.
`jv` validates the native manifest against `.github/ci-tools.schema.json`.
Conftest combines that manifest with the native worker Dockerfile and evaluates `rules/conftest/ci-tools` with `rules/conftest/quint-pairing`.
The separate checked `ci-tools-inputs.sh` process supplies original base64 file bytes, an original NUL-framed scan inventory and separate byte-copied load stream, successful repository-identity output and model-installer directory presence.
The checked discovery runs once; completeness compares that original snapshot, the load stream and encoded records in both directions before reducing them to a file map.
Bash lists the files it reads in source order, and one standard-library `python3` process encodes their bytes; a failed open, read, write or close stops the check and names the original path.
For each distinct consumed `pinned_in` spelling, after Unicode whitespace trimming, Bash's standard `-ef` test records whether it is the manifest's file.
The mandatory `ci_pin_is_manifest` object has exactly those paths as keys and boolean values, including an empty object when no pins are declared.
Rego refuses self-pins by file identity, including symlink, hardlink and parent-component aliases; independent pin paths retain their spelling and required reads.
Rego checks relationships, external pins, source declarations, scan reach and required input identities.
Required read/process failures, malformed reports, wrong namespaces and zero evaluated rules refuse the check.
Conftest's status must agree with its report: failures under status 0, or status 1 without failures, is an evaluation failure, not a policy denial.
The model installer queries that same `ci_tools.pairing` namespace before creating its target or downloading model payloads.
The composite action and public models commands first run `prepare-conftest.sh`, which uses the architecture's existing Conftest row through the shared fetcher.
It caches only a checksum-verified archive, rechecks it before reuse and atomically publishes an executable derived from those verified bytes.
Cold publication links the verified archive without overwriting an existing entry, accepting a concurrently published regular file only when its bytes match and refusing any other entry or link failure.
Only the installer receives the resulting `CI_TOOLS_CONFTEST` path; the action's environment output remains the ordered model-tool settings.
Direct script users prepare and pass that path explicitly.
The digest-pinned Debian model Job follows the public command's same self-contained route without mise.

## Fetching and publication

`.github/ci-tools.yaml` is the shared asset inventory, with versions, digests, source order and archive members.
The fetch helper tries the primary before the declared alternate.
An empty primary reads only its alternate.
Transfer failures, including HTTP and TLS failures, permit fallback.
Curl exit 23 and other local-write failures do not.
Once bytes arrive, a digest mismatch or extraction refusal stops without trying another source.
Where archive and member differ, both required digests are checked.
The two declared single-source installs remain single-source and retain their checksum refusals.

The helper transfers with curl, verifies with sha256sum on standard input so filename escaping cannot alter a digest and extracts members with tar or unzip.
It copies verified output to an adjacent temporary file, checks it there and atomically renames it beside its destination.
A different filesystem for RUNNER_TEMP cannot make publication non-atomic.
Callers retain responsibility for removing previously refused executables.
Registry pulls use the qualified curl path: token requests do not redirect, only the initial registry request receives the bearer, and store redirects require HTTPS without that bearer.
For local fetch evidence, set `CI_TOOLS_TEST_EVIDENCE_DIR` to an empty directory when running `bash .github/scripts/ci-tools.test.sh`.
The harness retains sanitized request paths and destination types, sizes and digests after each fixture fetch call, without fixture credentials or TLS keys.
Its separate real-manifest read-only helper calls retain no evidence.

## Copying and registry proofs

`bash .github/scripts/mirror-ci-tools.sh` fills tool copies in the manifest's configured package.
ORAS 1.4.0 constructs and uploads each OCI artifact with the exact verified payload as its layer.
Upload authentication uses `--password-stdin` and a private empty registry configuration.
There is no manual OCI config, manifest or upload implementation.
ORAS preparation is lazy at the first required push and uses `ci_tools_fetch`, not a host ORAS.
Held and unavailable-upstream cold rows therefore need no OCI client.
A held blob with no tag is verified and retagged without reading upstream.
A missing blob behind an existing tag, unexpected read state, failed upload or missing post-fill blob refuses the copy.

Prepare ORAS 1.4.0 on PATH and the pinned Distribution v3.0.0 executable before running the local registry proof.
`bash .github/scripts/ci-tools-proof.sh registry --registry-binary <prepared-executable>` starts Distribution with disposable storage.
The verb downloads nothing and verifies the executable's platform-specific hash, distinct from its release archive hash.
A loopback front supplies the fixture token and injects faults but forwards registry storage, manifests, tags and upload sessions to Distribution.
Missing and corrupted-byte controls alter only owned disposable state.
The matrix compares stored bytes through delivered and supported base consumers and scans captured surfaces for credential canaries.

The separate `registry-roundtrip` verb runs immediately after the tool copier in the packages-write ci-images job.
It uses that job's existing credential route and writes only a unique owned probe tag.
Its temporary manifest includes the probe and the real pinned ORAS bootstrap row, marked as needing no copy only in that fixture.
Bootstrap preparation uses the shared primary-then-verified-copy path before applying the origin seam.
No host-client bypass or deletion grant is needed.
Local Distribution evidence is not a credentialed GHCR pass.

## Installation evidence

The two tool-fallback workflows run the actual composite actions and scripts on x86-64 and arm64.
`ci-tools-proof.sh inventory` derives row/architecture/caller tuples from the merged manifest and locks.
Coverage includes Java and non-Java model actions, the built models CLI, the real Apalache child, baseline Bun, both single-source installs, zsh's timeout child and cold ORAS without an OCI client.
Verified payloads are staged once and reused.
Source records require this install's served route or refused primary, not an assumed healthy primary.
Single-source records require a receipt of the actual successful curl transfer of their exact declared URL.
Healthy Bun, mise and jj paths without source observations still receive byte/version checks, with their tuples proved under the fault.
Fresh fallback cases remove mise's download cache as well as installed tools so cached bytes cannot impersonate a download.
`matrix-report` refuses missing tuples, while integrity, nowhere and final-state controls retain their independent refusal bounds.
Installed version readings require both a successful version command and matching pinned text; a failed command writes no success record even if it prints the pin.
The final-state observer collects failed commands and version comparisons, checks the remaining tools and refused Bun paths, then fails at its summary.
The fallback jobs keep their 29/65-minute limits, 11-minute install steps and independent 600-second refusal bounds.
