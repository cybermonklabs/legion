# LINUX-3826 merge of the group head sg12 `57536fe5`: the e2e slice (visual guard, planted fault b6/lost-owed, and the e2e files git merged cleanly)

Base `ccd91893`. Ours is `6a9de271`. The group head is `57536fe5`.
The rules are the architect's for this merge (dispatch://LINUX-3826/comment/2e3e968f-4aee-45bc-94c5-ad842721e342): one implementation per job, the group head's code the base where it does the job, extended only where this change's requirements name something it lacks.
Workspace: `/legion/scratch/tmp/seedfix-ws.Shi4/ws`, working copy "wip: merge group head 57536fe5".

## The three conflicted files

### `packages/dispatch/e2e/visual-guard.ts`

- **Group** (#11046's squash, `f9bdaa7b`): the route table is the GET routes of both OpenAPI documents, `dispatch-openapi.json` (`/api/v1`) and `dispatch-openapi-v2.json` (`/api/v2`), read into one list (`OPENAPI_FILES.flatMap`). At import, a loop throws for each document whose version prefix (`/api/v1/` or `/api/v2/`) no route of the table carries. The comment calls the documents "committed".
- **Ours** (`16c1073f`, "match v2 routes in the visual guard"): the same two documents in one list. The throw is inside the `flatMap`: a document that names no GET route at all. The comment says each document is assembled from the entries the Go emitter commits (packages/contracts/README.md). It also says why one table of both versions keeps `routeOf`'s precedence: no route of one version matches a path of the other.
- **Agree?** Yes. Both do one job: read both documents and refuse a version that has no GET route. The checks give the same result for every real input. The group's check is also a little stricter: it refuses a v2 document whose GET routes all lie outside `/api/v2/`. That is not a disagreement.
- **Stays:** the group's code (the `flatMap` and the per-prefix loop) and this change's comment. Its "assembled from the entries" is the true one: on all three commits, `schemas/dispatch-openapi*.json` are the ignored files that `bun run gen:api` assembles, and only the entries are committed. Its precedence sentence says why one table is enough. The file's header (line 21) said "the OpenAPI document" on both sides, which became false once the guard read two documents, so it now says "documents".

### `packages/dispatch/e2e/__tests__/visual-guard.test.ts`

- **Group:** `routeOf` resolves `/api/v2/me/inbox`, `/api/v2/issues/CORE-1/references` → `/api/v2/issues/{key}/references`, and refuses `/api/v2/me/inboxX`. `unlistedShotReads` passes the Inbox's one read, `/api/v2/me/inbox`.
- **Ours:** `routeOf` resolves the block readiness path to `/api/v2/artifacts/{id}/blocks/{block_id}/readiness`. The listed set holds that read. The unlisted set adds `/api/v2/asks` (a route the list does not name) and a readiness path with an extra segment (no route).
- **Agree?** Yes. Each side tests its own v2 route.
- **Stays:** both sets of rows. The conflict was only the one hunk in the `routeOf` test: the group's three lines first, then this change's readiness line. The other two hunks of this change had merged cleanly. Both depend on `testdata/visual-shot-reads.json` listing both v2 routes, and that file, as merged by its owner, does.

### `packages/dispatch/e2e/planted-faults/b6/lost-owed.patch`

- **The fault** (`load-settled.e2e.ts` header): the refresh scheduler (`web/src/api/query-refresh.ts`) drops a read that the one-a-second rule holds back from what it owes, while a timer of its own still starts that read. The control is the `issue-page-threads.e2e.ts` row that opens two threads.
- **Group** (`2f3a500d`, rewritten for INFRA-9182's settle-aware wait): the same hunk, with context `Math.max(0, lastRead + MIN_REFETCH_INTERVAL_MS - Date.now())` at line 323. #11046's squash `f9bdaa7b` then replaced that inline wait with `refreshWait(state, hash, Date.now())`, so the group head's own patch no longer applies to the group head's `query-refresh.ts`. `git apply --check` fails at `:323`.
- **Ours:** the same hunk against this change's scheduler (record-based state; context `started + MIN_REFETCH_INTERVAL_MS` at line 630).
- **Agree?** Yes. Both sides plant the same fault with the same lines: `forgive(state, hash)`, plus a `window.setTimeout` that calls `query.fetch` in place of `driveAfter`. Neither side's context is in the merged file.
- **Stays:** the shared fault body, rewritten against the merged `drive()`. That code is this change's record-based state, plus the group's `refreshWait` and `focusPending`, as GroupMergeRefresh resolved it. The hunk is `@@ -645,7 +645,13 @@`, with context `}` / `const wait = refreshWait(state, hash, Date.now());` / `if (wait > 0) {` and, after the change, `return;` / `}` / `void query.fetch(…)`. The `index` line carries the merged file's blob (`bc5f111fcb81d`) and the patched blob (`22ad5152b5321`). The merged code's own fetch then records `driven`. The planted timer's fetch does not, which fits the fault's comment ("with no record of it").

## The files git merged cleanly

Each was checked against both sides and the merged text. Where nothing broke, the merged text stands.

### `packages/dispatch/BUILD.bazel`

- **Group:** `census_design` 2,500 MB (was 1,200), `//packages/design:contrast_inputs` in the typecheck data, and a new `browser_target_rows_reader` filegroup.
- **Ours:** the four on-demand Inbox two-process specs in `_ON_DEMAND_SPECS`, left out of `e2e_multiprocess`, and the comment on the `API_GENERATED` readers.
- **Agree?** Yes. The browser groups live in `browser-groups.bzl`, which only this change edits. The group adds five specs that are not named there (`inbox-compact-bar`, `inbox-filter-view`, `inbox-layout-widths`, `inbox-number-live`, `inbox-one-read`), so they join the group their path hashes to, by the file's own rule. In the merged tree, every spec that `browser-groups.bzl` or `BUILD.bazel` names exists, and none is named twice.
- **Fixed:** this change's comment said that `stub-recordings.test.ts` reads only `dispatch-openapi.json`. The group's `stub-recordings.test.ts` reads `dispatch-openapi-v2.json` too (the one Inbox read). The group head's own comment named only `dispatch-openapi.json`, for both tests. The comment now says that both tests read both documents.

### `biome.json`

- **Group:** two ignore lines (`deliveries-read-as-before.json`, `going/decision_models.json`) and one ignore line dropped.
- **Ours:** the `web/src/lib/**` override (no import from `features/` or the editor stack, and the agent-name and `fireEvent` rules repeated for it).
- **Agree?** Yes. The group changes one file under `lib/` (`model-aid-mark.ts`), which imports only `react`, `./rum` and `./timing-contract`. Biome loads the merged config: the check of the two `.ts` files above ran on it.

### `packages/dispatch/web/vite.config.ts`

- **Group:** the chunk sizes in the `chunkSizeWarningLimit` comment, measured again.
- **Ours:** the `__DISPATCH_E2E_DELAY__` define.
- **Agree?** Yes. They touch separate regions.

### `packages/dispatch/e2e/harness-listeners.ts`

- **Group:** in a mixed-build run, A runs the step migration (`DISPATCH_E2E_MIGRATE_STEP=1`) and the harness waits for its `/readyz`. B always has the step migration off. The comment describes that order.
- **Ours:** the RUM fixture per server (`rumOf(thisTree)`): A and the proxy always have it, and B only while it is this tree's.
- **Agree?** Yes. Both sets of keys sit in A's and B's `env`, and `harness-start.ts` reads `health`.

### `packages/dispatch/e2e/harness-postgres.ts`

- **Group:** `goOutput` for the connection count, and `--shm-size 1g` on the image provider's `docker run` (INFRA-3570).
- **Ours:** `shared_buffers=1GB`, the diagnosed run (`DISPATCH_E2E_PG_DIAG`) and the log path per stack.
- **Agree?** Yes. A 1 GB buffer pool is ordinary mmap shared memory and does not need the 1 GiB `/dev/shm`. The imports merge into one block.

### `packages/dispatch/e2e/cross-build.multiprocess.e2e.ts`, `two-builds.multiprocess.e2e.ts`

- **Group:** a new row per process: a page already loaded lazy-loads from its peer. The two-builds walk adds the project Delivery and Pipeline tabs, and `/pipeline` becomes the not-found page.
- **Ours:** `runtimeRum` and `startsRum` count A's page as starting RUM in a mixed run.
- **Agree?** Yes. Every helper the new row uses (`entryChunkOf`, `webDistOf`, `pinnedTo`, `pagePinCookie`, `splitContext`, `builds`) is imported or defined in the merged file. The new row looks only at `/assets/` requests, so A's RUM traffic does not reach it.

### `packages/dispatch/e2e/ask-body-today.e2e.ts`, `inbox-reading-pane.e2e.ts`, `inbox-search.stub.e2e.ts`, `shallow-layout.e2e.ts`

- `ask-body-today`: the group's shell reads `/api/v2/me/inbox` (not the v1 Inbox and waiting count), and the group's `me/replies` rule (Done's dismissed read only). This change's drawer thread reads, each by id. They agree. In the merged client, `GET /api/v1/inbox` and the waiting count are still in `client.ts`, but no page reads them.
- `inbox-reading-pane`: the group's `inboxRead` and `inboxAnswerAsks`. This change's placement row on the page clock, and the held readiness read. They agree, in separate tests.
- `inbox-search.stub`: the group's filter-fields panel. This change's comment points to `text-entry.ts`, which holds `TEXT_INPUT_TYPES` in the merged tree. They agree.
- `shallow-layout`: both sides repair the same failure. They differ in how: disagreement D1.

### `packages/dispatch/README.md`, `e2e/README.md`, `e2e/acceptance/README.md`

- **Group:** the `dev-postgres.sh` refusal names the shared memory size. The bus setup line, the search worker line and the sealed run logs line are new. The acceptance README has the A14 question limits, the `settings` scope notes, the parent pull request drivers and the outside path probe of the origin.
- **Ours:** the Inbox open timing and repair judge sections, `DISPATCH_E2E_PG_DIAG`, the proxy's test-hook routing, RUM per server, the gated two-process specs and the parity reopen row, and the pointer to `inbox-open-press.md`.
- **Agree?** Yes. Neither side's lines speak of the other's changes, and none of them is made false. `scripts/semantic-line-breaks.guides.test.ts` checks none of these three files, so `semantic-line-breaks.ts` was not run on them.

## The disagreements

### D1. A shallow layout pair whose head moved between its reads

- **Group** (`9134e44a`, then #10316's squash `af8aebad`): for the one corpus document `task-before-ask-reconciliation-control`, `seedView(…, { waitForOpenAsk: true })` waits until the document's settlement has opened its ask before either page loads. The header then already draws its turn chip, and only layout is compared.
- **Ours** (`2100a45a`, dispatch://INFRA-9413; PR body Known behaviour, `shallow-layout.e2e.ts:538`): in the default mode, `compareOnHead` reads the head again after the base and the 2 px control. A pair whose head moved, for any document, is read again on a fresh load, at most `PAIR_LOADS` (3) times. Otherwise it fails with its own message.
- **Touches:** the PR body's "a pair whose head moved is read again on a fresh load" (the row that failed once at `81b078c0` and passes with the fix, with the chip forced between the reads).
- **Proposed resolution:** keep both, which is the merged text as it stands. They do two jobs. The group's makes the seeded state complete before a page loads, so the one document known to move does not move. Ours decides whether a pair counts, whatever moved the head. With the group's seeding, the retry does not fire for that document. It still catches a document whose settlement opens an ask the seed did not wait for, and any other movement between the two reads. One alternative is to drop `waitForOpenAsk`, since the retry covers that document too, at the cost of a reload. Another is to drop `compareOnHead`, which leaves every other document unguarded. Neither is better than keeping both.

## The checks

- `bunx biome check --diagnostic-level=warn e2e/visual-guard.ts e2e/__tests__/visual-guard.test.ts`: "Checked 2 files … No fixes applied."
- `cd packages/dispatch && flock -o /legion/scratch/tmp/np-run.lock bun test e2e/__tests__/visual-guard.test.ts`: 10 pass, 0 fail. The run follows `bun run gen:api` in `packages/contracts`, under the lock: the assembled OpenAPI documents in the workspace were from before the merge and did not hold `/api/v2/me/inbox`.
- `e2e/__tests__/harness-signin.test.ts`: 7 pass, 0 fail (A's and B's listener order and the RUM fixture per server).
- `e2e/__tests__/dispatch-browser-target-rows.test.ts` (reads `browser-groups.bzl`): 16 pass, 0 fail.
- `e2e/__tests__/harness-postgres-diagnostics.test.ts` with `DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin`: 1 pass and 1 fail, on each of two runs, and the fail was at a different assertion each time. The first run failed at `:172` (a sampled lock wait whose `blocked_by` is not `{<holder pid>}`). The second failed at `:167` (a sample row whose column count is not the header's). The code this row runs is this change's: in the merged `harness-postgres.ts`, only the `goOutput` and `--shm-size` hunks differ from `6a9de271`, and this row reaches neither (it sets `DISPATCH_E2E_PG_CONNECTIONS` and uses the binaries provider). `psql.ts` and the test file are byte for byte this change's. So the merge does not cause the failure. It is this change's sampler row failing in this pod (gVisor, shared CPU). The build Jobs of the PR body ran it. Before these two runs, a run that named `/usr/lib/postgresql/18`, which holds no `initdb`, was refused with the harness's own message.
- b6/lost-owed: on a temporary copy of the merged `query-refresh.ts`, `git apply --check -p1` passes. Then the two `patch` steps of `e2e/tools/check-planted-fault.sh` both pass: `patch --batch --forward --fuzz=0 -p1` (the patched blob is `22ad5152…`) and `patch --batch --reverse --fuzz=0 -p1` (back to `bc5f111f…`). The script's `tsc -p web/tsconfig.app.json` step was not run, since this pod runs no whole-app typecheck. `//packages/dispatch:e2e_planted_fault_b6_lost-owed` runs all three steps, and `e2e/tools/planted-fault.ts` runs the browser row the fault must fail, in a Job.
- In the merged working copy itself, `git apply --check -p1` of `lost-owed.patch` passes, and `patch --dry-run --batch --forward --fuzz=0 -p1` passes for each of the 17 patches under `planted-faults/b6/`.
- Not run in the pod:
  - `e2e/__tests__/harness-postgres-buffers.test.ts`, which fills a 688 MB database.
  - `e2e/__tests__/gated-rows.test.ts`, which lists the whole full lane through Playwright.
  - The browser rows of the merged specs.
