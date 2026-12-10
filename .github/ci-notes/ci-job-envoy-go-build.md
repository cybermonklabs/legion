# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.

## Which steps run in the pool, and in what order

The job's tests, its service and helper builds and its darwin vet are the targets of its three Bazel units (`envoy-go-build`, `services` and `vet-darwin`), and each Bazel step runs its unit's reached targets beside each other.
Three commands are steps of no Bazel unit, and the job queues them through the harness pool, so that they run beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check and the pmdoc differential (the first two also have a Bazel target each, [below](#the-bazel-targets-of-four-plain-steps)).
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command.
The pack and the format check are queued right after the go-envoy and go-envoy-darwin-vet cache restores, longest first: the pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry, and no pooled command may write a path a restore extracts into.
The pmdoc differential (`--minutes 3`) is queued right after the plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
Every step that runs bazel stays a plain step, the OpenAPI check, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
The wait comes before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.

## The Bazel targets of four plain steps

Four of the job's plain or pooled steps also have a Bazel target each, which the `envoy-go-build` unit runs beside its tests:

- `//packages/envoy:pack_envoy_binaries` is "Pack envoy binaries": for each architecture that the `envoy` row of `.github/go-release-targets.json` lists, the host go builds `./cmd/listener`, the notices script (`scripts/go-third-party-notices.sh`) writes its `THIRD_PARTY_NOTICES`, and tar packs and lists the archive, which the target keeps among its test outputs.
- `//packages/envoy:gofmt` is "Check Go formatting": `gofmt -l packages/envoy` from the root, failing when it lists a file. Its scope holds `packages/envoy/infra`, so it also ports the format check of envoy-infra-build (`.github/workflows/ci-job-envoy-infra-go.yaml`).
- `//packages/envoy/cmd/dispatch:openapi_check` is "Check the OpenAPI document is generated from the route table": the dispatch binary's `openapi --check`, run over the committed entries of both documents.
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

The first two run in the checkout with the host tools (`step_test`); the last two run sandboxed in a copy of their runfiles (`//bazel/sh:harness.sh`), so a run whose inputs did not change reuses their result.
The steps stay until the job's checks run as Bazel targets alone.

## The stable proof names and what each one covers

A job named for a runner share (`<job>-share`) reads a result for whichever tests its change selected, so no check may name one as proof of a fixed set of tests.
Two native jobs give the OpenAPI comparison and the complete component-input tests a name that does not move.
Each job's display name is `unit <workflow>/<unit>`.
The canonical check name is `<ci.yaml caller> / unit <workflow>/<unit>`, without a `[n]` leg count.
Here `<workflow>/<unit>` names the proof subject, not necessarily a declared `BAZEL_UNIT`.

OpenAPI has no Bazel unit.
The component subject consumes the declared unit `envoy-infra-build/envoy-infra-build`.
`.github/scripts/ci_unit_results.py` decides each result as a step of that job.
The component job runs it through `.github/actions/ci-unit-result`, and the OpenAPI job runs its `openapi` subcommand after it downloads the receipt artifact.
Neither posts a check run: the job's own check is the result, in the suite of its own run.

| Check | It passes only when | Source command or targets |
| --- | --- | --- |
| `envoy-go-build / unit envoy-go-build/openapi` | completed, exit-zero receipts from this run and attempt establish `dispatch openapi --check` execution over both API versions | the step "Check the OpenAPI document is generated from the route table" of `ci-job-envoy-go-build.yaml`, which runs the `//packages/envoy/cmd/dispatch:dispatch` binary through `ci_unit_results.py record-openapi` |
| `envoy-infra-build / unit envoy-infra-build/component-inputs` | every planned leg of the unit `envoy-infra-build/envoy-infra-build` passed, and `//packages/envoy/infra/gcp:gcp_test` and `//packages/envoy/infra/provider:provider_test` each reported every case of `COMPONENT_CASES` as passed | the unit `.github/workflows/ci-job-envoy-infra-go.yaml#envoy-infra-build/envoy-infra-build` |

OpenAPI's `needs: envoy-go-build` waits until the producer can upload its receipt.
The producer's overall result is not native evidence.
A later, unrelated check can fail without invalidating a completed OpenAPI command.
Re-running only the OpenAPI consumer cannot use a receipt from an earlier attempt.
The producer must execute again in the consumer's attempt.
So when `unit envoy-go-build/openapi` fails while `envoy-go-build-share` passed, as when its download of `ci-unit-openapi` failed, "Re-run failed jobs" and `gh run rerun --failed` re-run only the consumer, which then refuses the earlier attempt's receipt.
To recover, re-run `envoy-go-build-share` together with the consumer, or the whole run.
`ci-ok` reads `needs.envoy-go-build.result`, the called workflow's combined result, so it stays red until then.
Both stable jobs skip cancelled workflows, but still evaluate evidence after a failed dependency.

A result has one of four states.
`proven`: the job succeeds.
`refused`: the job fails, naming why.

Evidence that is missing, unsuccessful or truncated is refused.
The result of the unit's producing job must be `success` whenever a leg is planned.
It is one value for the job's whole matrix, so a leg that failed, was cancelled or was skipped refuses the unit.
A selector that failed cannot prove a unit either.
A native receipt from another run or attempt is refused.
So are unfinished commands and receipts whose commands do not together check both API versions.

`absent`: the unit was not selected, or the selection omitted a required component target.
The component job is skipped when its plan is absent.
A skipped check carries no pass, and it fails nothing.

A plan step reports `planned` or `absent` without judging execution, and succeeds for both.
A failed selector, unreadable plan or repeated leg returns `refused` and fails the producer job.

The planned legs come from the selector's answer (`bazel_units` and the files of `bazel-reached`), never from whichever legs finished.
Each leg's evidence is the `bazel-bep-<job>-<unit>-<leg>` artifact that `.github/actions/bazel-test` uploads: its `targets.txt`, the BEP file and each target's `test.xml`.
The evaluator reads each from a directory of that artifact's name, and refuses a planned leg that has none, so one artifact never proves two planned legs.
How the action downloads them, and why one planned leg downloads by name, is the comment above `.github/actions/ci-unit-result/action.yml#download-leg`.
A successful whole-unit leg with an empty `targets.txt` and no BEP contributes no targets.
An empty non-whole leg, an empty leg with BEP, or a unit whose legs are all empty cannot prove a unit.
A target's result counts as the same pass whether Bazel executed it or reused it, and the result keeps which.

The component proof's guarantee is its case list: every case of `COMPONENT_CASES` must pass, so a test-name filter can drop only tests outside the list.
Its command-line check closes only the filter spellings it names.
They are `--test_filter`, a `--test_arg` whose flag is `test.run` or `test.skip` after its leading dashes, and a `--test_env` of `TESTBRIDGE_TEST_ONLY` alone or with a nonempty value, which rules_go's wrapper turns into `-test.run`.
A go_test's `args` attribute, where `bazel/go/defs.bzl#go_test_part` passes `-test.run` or `-test.skip`, never reaches the command line, so that check cannot see it.
The component proof also refuses `PRODUCTION_RENDER_OUT` because that setting skips the golden comparison.

Further logical-unit aggregation uses the same evaluator's `plan --unit <caller>/<unit>` and `evaluate --unit <caller>/<unit>` interface.
The composite action exposes it through `unit: <caller>/<unit>`.
Provide the selector answer with `--changes` and `--reached`, and execution artifacts with `--evidence`.
Provide the result of the unit's producing job, `needs.<job>.result`, with `--result`, the action's `result` input.
This interface evaluates every selected leg without adding the named proofs' command or assertion requirements.
It proves test units only: each nonempty leg must contain a successful Bazel `test` invocation, not a `build` invocation.
The action's `state` output reports the plan state in plan mode and the evaluation state in evaluate mode.
Evaluate mode succeeds only for `proven`.

What a result does not prove: a neighbouring unit, `ci-ok`, a physical share and a skipped check each prove neither name.
A new test of the component's packages is outside the proof until its name is added to `.github/scripts/ci_unit_results.py#COMPONENT_CASES`.
A listed test or subtest that is renamed or removed fails the proof, and so `ci-ok`, in each run that selects both targets, until its entry there is changed.
A change to the test files of only one of the two packages selects only that package's target, so the change's own run skips the proof and can pass, and the failure comes in the next run that selects both: a later pull request's or merge group's, or the daily scheduled run, which selects every job whole.
The refusal names the list and its file.
