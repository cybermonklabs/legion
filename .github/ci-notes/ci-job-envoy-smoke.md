# Notes for the Envoy smoke job

## Candidate image source proof

`.github/workflows/ci-job-envoy-smoke.yaml` accepts the optional string `nats-source-candidate`, whose default is empty.
An empty value keeps the existing immutable configured-plan actions, downstream image prerequisites, smoke tests, Pulumi live tests and schema check.
A nonempty value runs only the named nonpublishing image proof after the existing runner setup.
The existing Worker Image manual entry supplies this value only with publication disabled.
There is no new workflow, runner or changed-path selector.

`nonworker-image-source-ci.sh envoy EVIDENCE_DIR` runs `//packages/envoy:smoke_image` and then `//packages/envoy/infra/host/heldportwrapper:heldport_image` with `--config=ci` and explicit `--test_env=NATS_IMAGE_SOURCE_JSON=<the supplied JSON bytes>`.
It passes the image tags as modeled test environment inputs too.
It does not send arbitrary arguments to `.github/actions/bazel-test` or fabricate a configured plan.
Both image targets declare the shared source helper and root workspace/module manifests in their data.
The smoke target also declares the existing complete Envoy context, which includes the compose recipe and its inputs.

For each target, `nats-image-source.py stage` makes a disposable candidate context and records the staging receipt in the Bazel undeclared outputs' `source/stage` directory.
The build still uses the original Dockerfile.
The ordinary Envoy recipe builds in its standalone Envoy module, and the held-port recipe builds its wrapper in the infra module with the adjacent Envoy module replacement.
Neither recipe starts reading the root workspace.
The held-port recipe still receives `BASE` as the actual candidate smoke image tag and copies the inherited listener to `/usr/local/libexec/envoy-listener`.

The smoke image inspection reads these final product files from a never-started container:

- `/usr/local/bin/envoy-listener`

- `/usr/local/bin/envoy-probe`

- `/usr/local/bin/envoy-dispatch`

- `/usr/local/bin/envoy-broker`

- `/usr/local/bin/agent-secrets`

The first four must contain the selected NATS dependency; `agent-secrets` must have none.
The held-port image inspection reads those same five paths and `/usr/local/libexec/envoy-listener`.
Its `/usr/local/bin/envoy-listener` is the wrapper and must have no NATS dependency; the inherited libexec listener and the other three NATS consumers must select the candidate.
These are assertions about actual final image BuildInfo, not results measured in this note.

The candidate smoke target also builds `packages/envoy/deploy/compose/buckets.Dockerfile` from that staged context and inspects its final `/usr/local/bin/envoy-infra`, requiring the candidate NATS dependency.
This is an infra module-mode build: there is no nested `packages/envoy/infra/go.work`.
The compose image is not built in ordinary configured smoke mode.
No recipe or production module pin changes for either mode.

Candidate and held-port receipts are retained in each target's `source/candidate`; the compose receipt is in the smoke target's `source/compose`.
Each includes the inspector's `report.json`, image identity, extracted binary hashes and raw/parsed `go version -m -json` output, plus `inspector.log` and `inspector.exit`.
The CI helper copies each target's complete testlogs directory beside its BEP file before removing the invocation's smoke and held-port images.
The compose image and staged contexts are removed by the image helper after evidence is written.
The workflow uploads the directories under `$RUNNER_TEMP/bazel-test/nats-source-${{ github.job }}` as `bazel-bep-nats-source-${{ github.job }}-1`, including when the proof fails.
No image is pushed, and candidate mode emits no configured-plan `ci-ok` report.

On a CI runner with Docker, the smallest complete Envoy-family invocation is:

```sh
NATS_IMAGE_SOURCE_JSON="$candidate_json" \
WORKFLOW_FILE=.github/workflows/ci-job-envoy-smoke.yaml \
ENVOY_SMOKE_IMAGE=legion-envoy-smoke:source-proof \
ENVOY_SMOKE_HELD_PORT_IMAGE=legion-envoy-smoke-heldport:source-proof \
bash .github/scripts/nonworker-image-source-ci.sh envoy "$RUNNER_TEMP/bazel-test/nats-source-envoy"
```

The proof's p90 and duration have not been measured.
It reuses the existing `ubuntu-24.04` job and its 20-minute deadline, adds no automatic event run, and adds the image work only when the manual caller supplies candidate JSON.
Standard hosted runners for this public repository have a net GitHub bill of $0; that is not a gross resource cost of $0.
Docker and infra-compute verification run in CI, not in an issue pod or public remote-test.
