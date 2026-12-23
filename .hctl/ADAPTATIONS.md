# The map's drivers at c8b9bfb5

This commit is c8b9bfb5 (legion/LINUX-3826: the merges of main 7fb61a0d and bfffe66b, and a test-only commit after them) plus the branch's 25 e2e harness test files as they stood at 0d3f0fd6, the 29 helpers and fixtures under `packages/dispatch/e2e/__tests__/` that those files import or read, and this `.hctl/` directory. Its first build, at 68e93369 (5a35c899), lacked `fixtures/expert-path-single-9336.json` and `fixtures/expert-path-cross-9336.json`, which `expert-path-timing-inbox-open.test.ts` reads by a name it builds (`expert-path-${name}-9336.json`); both are here, byte for byte from 0d3f0fd6. It is a scratch commit for the runs of the coverage map's rows (ruling on the plan task's thread) and never goes to legion/LINUX-3826.

No assertion and no expected value changed. Every test file and helper is byte-for-byte the 0d3f0fd6 copy.

## Adaptations

- `.hctl/launch-stream.patch` (the control of `timing-job-launch.test.ts -t "durable runner"`): its one removed line now reads `tar -xzOf - ...` where 0d3f0fd6's read `tar -xzO ...`, because 7a6cbd14 named tar's archive on that line (the reviewer's finding 5 of set 3). The control still turns the store stream back into the copy of the archive into the launch directory, with the same added lines.

## Left out of `.hctl/files.txt`, each with its reason

- `e2e/__tests__/no-browser-rows.test.ts`: its subject, `e2e/no-browser-rows.ts`, is deleted at the head. main's #12128 (5fca2e0c) deleted it with the harness's own tests.
- `e2e/__tests__/visual-guard.test.ts`: it imports `isSeededReadMark` and `liveFrame` from `e2e/corpus-guard.ts` and `isShotView` from `e2e/visual-guard.ts`, none of which the head exports. The same #12128 removed those exports.

Neither file drives a row of the coverage map. Either could run only if main's deleted code came back, which this commit must not change.

## Running it

`.hctl/run.sh`, from the repository root inside a build Job, runs each file of `.hctl/files.txt` once at this commit, then each control of `.hctl/controls.tsv` with only its patch applied, and writes `/work/out/hctl-results.tsv` and `/work/out/hctl-logs/`. Before it, run `bun install --frozen-lockfile`, then in `packages/dispatch` `bun run build:contracts` and `bun ../contracts/scripts/gen-api.ts`: `gated-rows.test.ts` lists the Playwright rows, and that listing loads `e2e/visual-guard.ts`, which reads the API document that gen-api writes. This is the command of the one-off run at 0d3f0fd6 (20261223T102033Z-3cbdae2a3980-a60e).
