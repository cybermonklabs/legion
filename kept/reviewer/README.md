# Probes of the INFRA-8612 reviewer, kept over a pod replacement

Not for a merge. They print what they see and assert little.

- `c/`: part C (#16358), older probes. The current ones stand on the branches `scratch/INFRA-8612-review-c-stop` and `scratch/INFRA-8612-review-c-fork`, under `packages/pi-envoy`.
- `d/`: part D. `zz-review3`, `zz-review4` and `zz-review5` go to `packages/claude-envoy/tests/`; `probe3.sh` shows the command. `repro/` holds the first review's tests.
- `n1/`: #16300. `probe*.test.ts` go to `packages/envoy-client/src/host/`.
- `n3/`: #16332. They go to `packages/envoy-client/src/`.
