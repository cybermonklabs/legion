# Notes for the dispatch-two-builds job's steps

## The older-build proof

The check `dispatch-two-builds / unit dispatch-two-builds/older-build` proves both older-build browser pairings, independently of the producer's physical share name.
Its declaration in `.github/ci/stable-proofs.json#older-build` consumes the configured unit `dispatch-two-builds/browser` and requires these exact native Playwright cases:

| Target | Required passing case |
| --- | --- |
| `//packages/dispatch:e2e_cross_build_previous` | `cross-build.multiprocess.e2e.ts > a page of this tree's build (Dispatch A) works against the server of the previous build (Dispatch B)` |
| `//packages/dispatch:e2e_cross_build_first_rollout` | `cross-build.multiprocess.e2e.ts > a page of this tree's build (Dispatch A) works against the server of the first-rollout build (Dispatch B)` |

The producer's `older-build-plan` step calls `.github/actions/ci-unit-result` with `proof: older-build` and `mode: plan`.
It reads the immutable `configured-plan` artifact, not whichever tests finished.
An unreadable or invalid plan refuses the step and fails the producer.
A pull-request plan that selects neither target or only one leaves the proof absent; a selected full population that omits a required target is refused.
The job `unit-older-build` depends on `dispatch-two-builds` and runs only when the workflow is not cancelled and the producer's `older_build` output is `planned`.
An absent proof skips that job and supplies no passing proof.

The proof job keeps its five-minute limit and calls the same action in evaluate mode with the producer's result.
The evaluator `.github/scripts/ci_unit_results.py` requires that result to be `success`, every planned leg to have passing terminal Bazel evidence, and each required target's own `test.outputs/playwright-report.json` to report its declared case as passed.
It prefers the Playwright report over Bazel's stub `test.xml`.
Each case must contain tests whose expected status is `passed`, aggregate status is `expected` or `flaky`, and nonempty results end in an actual `passed` attempt.
Missing, skipped or failed cases refuse the proof, as do the test-name filters forbidden by the declaration's `refuse_name_filters` policy.
A passing share, a neighbouring unit or `ci-ok` cannot replace this fixed-case proof.

The leg artifacts must match the head, run, plan digest, plan-producer attempt, workflow, entry and configuration.
Each execution attempt must be between the plan-producer attempt and the evaluator's current attempt, inclusive; retained passing legs keep their original attempts.
Bazel-executed and Bazel-reused passing results remain supported, with the result recording which supplied the evidence.
The consumer runs no tests again and posts no separate check: its own Actions job check is the result.
The separate [shared Actions proof reader](../../docs/testing/shared-actions-proof-reader.md) documents executed-report profiles and their input bindings; those reports do not replace this declared proof.
