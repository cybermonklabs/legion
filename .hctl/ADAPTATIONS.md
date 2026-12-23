# The map's drivers at 9d84ed87

This commit is 9d84ed87 (legion/LINUX-3826: c8b9bfb5 with main 5ce3ee68 merged) plus the branch's 25 e2e harness test files as they stood at 0d3f0fd6, the 29 helpers and fixtures under `packages/dispatch/e2e/__tests__/` that those files import or read, and this `.hctl/` directory. Its first build, at 68e93369 (5a35c899), lacked `fixtures/expert-path-single-9336.json` and `fixtures/expert-path-cross-9336.json`, which `expert-path-timing-inbox-open.test.ts` reads by a name it builds (`expert-path-${name}-9336.json`); both are here, byte for byte from 0d3f0fd6. It is a scratch commit for the runs of the coverage map's rows (ruling on the plan task's thread) and never goes to legion/LINUX-3826.

Every test file and helper is byte-for-byte the 0d3f0fd6 copy except `harness-postgres-diagnostics.test.ts`, which the architect ruled to change (below). No other assertion and no expected value changed.

## Adaptations

- `.hctl/launch-stream.patch` (the control of `timing-job-launch.test.ts -t "durable runner"`): its one removed line now reads `tar -xzOf - ...` where 0d3f0fd6's read `tar -xzO ...`, because 7a6cbd14 named tar's archive on that line (the reviewer's finding 5 of set 3). The control still turns the store stream back into the copy of the archive into the launch directory, with the same added lines.

- `e2e/__tests__/harness-postgres-diagnostics.test.ts`, on the architect's ruling:
  - Its sample reader is the helper `sampleRows`, which trims only the file's final newlines. The old reader trimmed all trailing whitespace, so a last row whose fields end empty (a backend still `starting`) lost its trailing tabs and read short. A new row, "the samples reader keeps the empty trailing fields of the file's last row", reads a made-up file whose last row ends in empty fields. Its control, `.hctl/reader-trim.patch`, puts the old trim back and fails that row.
  - The lock-wait row checks that every lock-wait sample is a relation wait and that at least one names the holder. It used to check that every one named the holder, and a sample taken as the holder released read `{}`. Its control, `.hctl/diag-holder.patch`, makes the sampler record no `blocked_by` and fails the row.
  - At this head the lock-wait row can still fail about 1 run in 10: the sampler writes psql's stderr into the sample file, and the stop's interrupt can make psql write "Cancel request sent" there. That is a harness defect, fixed in the issue's second pull request.

## Left out of `.hctl/files.txt`, each with its reason

- `e2e/__tests__/no-browser-rows.test.ts`: its subject, `e2e/no-browser-rows.ts`, is deleted at the head. main's #12128 (5fca2e0c) deleted it with the harness's own tests.
- `e2e/__tests__/visual-guard.test.ts`: it imports `isSeededReadMark` and `liveFrame` from `e2e/corpus-guard.ts` and `isShotView` from `e2e/visual-guard.ts`, none of which the head exports. The same #12128 removed those exports.

Neither file drives a row of the coverage map. Either could run only if main's deleted code came back, which this commit must not change.

## Running it

`.hctl/run.sh`, from the repository root inside a build Job, runs each file of `.hctl/files.txt` once at this commit, then each control of `.hctl/controls.tsv` with only its patch applied, and writes `/work/out/hctl-results.tsv` and `/work/out/hctl-logs/`. Before it, run `bun install --frozen-lockfile`, then in `packages/dispatch` `bun run build:contracts` and `bun ../contracts/scripts/gen-api.ts`: `gated-rows.test.ts` lists the Playwright rows, and that listing loads `e2e/visual-guard.ts`, which reads the API document that gen-api writes. This is the command of the one-off run at 0d3f0fd6 (20261223T102033Z-3cbdae2a3980-a60e).
