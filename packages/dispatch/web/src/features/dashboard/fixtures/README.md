# Dashboard's captured fixtures

Each file here is an answer a real server gave, saved with the command that read it.
Each test reads a file through its route's schema (`capturedAnswer`, `web/src/__tests__/captured-answers.ts`, whose table names each file's route), and never a body written by hand.
A capture the head's document has outgrown is replaced by a typed builder that holds the capture's values, and its row in that table names the builder (see "The reads of one Dashboard seed").
The `-v2` in a name is the version of the route that answered: every read is `/api/v2`, as the web client sends it, and no `/api/v1` capture of these reads is kept.

## `handoffs-v2.json`

The handoffs list of `GET /api/v2/issues/{key}/handoffs`, which `api.listHandoffs` reads whole (every page, `items`), which `round-counts.test.ts` counts by phase and which `issue-page/waiting-walk.test.tsx` answers that read with.
Read from production on INFRA-4097 at 2026-11-30T20:22Z, both pages of the list (`limit` 50):

```sh
auth() { printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")"; }
auth | curl -sS -f -H @- "$DISPATCH_URL/api/v2/issues/INFRA-4097/handoffs" -o handoffs-raw-v2.json
auth | curl -sS -f -H @- "$DISPATCH_URL/api/v2/issues/INFRA-4097/handoffs?offset=50" -o handoffs-raw-v2-2.json
```

The two pages held 76 rows (`total` 76): `implement` 39, `plan` 2, `review` 13 and `test` 22.
This file is the `items` of both pages, in the answer's order, keeping ten of them so that each phase is present: both `plan` rows, the first three `implement` rows, the first three `test` rows and the first two `review` rows.
Each row's `author.origin` is left out, because it names the deployment's machine and its paths; every other member is as the server wrote it.

## `serves-forms.txt`

The `serves` attributes that real Verification documents write, which the met tile matches to statements.
Read at 2026-11-25T13:08Z:

```sh
for K in INFRA-5702 INFRA-1196 INFRA-4097 INFRA-1150; do
  echo "# $K"
  dispatch doc-read --issue "$K" --artifact verification-md | grep -o -E 'serves="[^"]*"'
done
```

Every reference is a full `dispatch://<KEY>/spec#b-<id>`, of the issue's own spec or of an ancestor's.

## `legion-issue/`

The `legion` member of `GET /api/v2/issues/{key}?include=legion` for each case of the plan's phase table, which `phase-track.test.ts`, `role-words.test.ts` and `api/legion-issue.test.ts` read: the body the live socket's `legion_issue` view sends as its snapshot (`legionIssueQuery`).
Each body is the answer of the server at this branch's head: the end-to-end harness's stack, started with `bun e2e/harness-up.ts` from `packages/dispatch` with `DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin`, which builds the Go server of `packages/envoy` at that head and runs it on a Postgres of its own.
Production serves the route too, but its issues hold the phases they are in, and the table needs one of each.
Captured at 2026-12-01T05:17:46Z (`date -u +%FT%TZ`, before the first seed), at `7c35fd07b483`, the head of `legion/INFRA-4771`, with the working copy as it held it.

Each case is one issue of the project `ACME` whose Legion state `seedLegionState` (`e2e/dashboard-seed.ts`) wrote as the sampler writes a read of the daemon that answered: the project's daemon setting, `legion_observations` rows for `phase` and for `claim.<role>` of each role, a `legion_reads` row, and the notification.
`configured-false` is captured first, before the daemon setting exists; every other case is configured.

| File | `phase` | Claims |
| --- | --- | --- |
| `planning.json` | `planning` | one role per claim state of `LEGION_CLAIM_STATES`, and `role-unlisted` in `unknown_state` |
| `awaiting_person.json`, `held.json`, `integrating.json`, `awaiting_merge.json` | the file's name | `architect` working, `planner` idle |
| `another.json` | `unknown_state`, which no list holds | the same |
| `admitted.json`, `implementing.json`, `testing.json`, `reviewing.json`, `accepting.json`, `retro.json`, `merging.json` | the file's name | the same |
| `done.json`, `unrecorded.json` | the file's name | the same |
| `state-null.json` | none written, so `state` is null | the same |
| `configured-false.json` | `planning`, under a project with no daemon setting | the same |

The commands, from `packages/dispatch`, with the harness's exports applied as its header says:

```sh
COOKIE=$(mktemp)
curl -sS -c "$COOKIE" -o /dev/null "http://127.0.0.1:$DISPATCH_E2E_PORT/auth/_dev/signin?login=alice"
# For each case, in the order below, an issue of ACME and `seedLegionState(key, {configured, phase, roles})`, then at once:
curl -sS -b "$COOKIE" "http://127.0.0.1:$DISPATCH_E2E_PORT/api/v2/issues/<KEY>?include=legion" | jq -c .legion > legion-issue/<case>.json
```

The order is `configured-false` (`ACME-1`), `planning`, `awaiting_person`, `held`, `integrating`, `awaiting_merge`, `another`, `admitted`, `implementing`, `testing`, `reviewing`, `accepting`, `retro`, `merging`, `done`, `unrecorded` and `state-null` (`ACME-17`).
Each issue is made by `createIssue({ force: true, project: "ACME", title: "Draw the phase track" })` (`e2e/api.ts`), the project once, after `resetDatabase()` (`e2e/seed.ts`).
Each file is the `legion` member as the server wrote it, formatted by `bunx biome format --write legion-issue`.
The `phase` of `another.json` and the `state` of `role-unlisted` in `planning.json` are `unknown_state`, the word the seed's `UNLISTED` (`e2e/dashboard-seed.ts`) writes for a value no list holds; it is not a phase or a role state that the daemon names, and no value is changed by hand.
A read's `at` is an hour after the phase's `phase_since`, as the seed dates it (`READ_AHEAD` in `e2e/legion-state-seed.ts`).
Every `read.ok` is true: no read of the sampler's own, which fails against the address nothing answers, came between a seed and its capture.

## The reads of one Dashboard seed

`issue-v2.json`, `asks-open-v2.json`, `decisions-v2.json`, `coverage-v2.json`, `results-v2.json`, `my-replies-v2.json` and `changes-v2.json` are the reads Dashboard makes (R8), of the one issue that `seedDashboard` (`e2e/dashboard-seed.ts`) seeds, as the web client sends them to `/api/v2` and the server at this branch's working copy (INFRA-4771, on `87fb020d`) answered the person the seed signs in as, `alice`.
`tiles.test.ts`, `waiting-items.test.ts`, `waiting-timing.test.tsx`, `WaitingList.test.tsx`, `ThreadItem.test.tsx`, `draft-matrix.thread-item.test.tsx` and `issue-page/waiting-walk.test.tsx` read them.
The stack is the end-to-end harness's, started with `bun e2e/harness-up.ts` from `packages/dispatch` with `DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin`, as for `legion-issue/` above.

The seed's fake GitHub helper calls Playwright's `test.skip`, so the seed runs inside a Playwright test: one spec file outside the repository whose one test calls `resetDatabase()` (`e2e/seed.ts`) and then `seedDashboard(await mainHolds())`, run with `bunx playwright test --config <its own config>` under the harness's exports, at 2026-11-30T20:21:08Z.
The seed made the issue `ACME-1` on the path of a `main` without INFRA-1150 and INFRA-1253.
`mainHolds()` answered `decisionsAreNodes: false` and `treeRead: false`, so the decisions document is `decisions.md`.

The reads, at 2026-11-30T20:21:13Z, each with `Dispatch-Trees: 1`, which the web client sends on every read (`api/client.ts`), so each body carries the display trees the page reads:

```sh
COOKIE=$(mktemp)
BASE="http://127.0.0.1:$DISPATCH_E2E_PORT"
curl -sS -c "$COOKIE" -o /dev/null "$BASE/auth/_dev/signin?login=alice"
get() { curl -sS -b "$COOKIE" -H 'Dispatch-Trees: 1' "$BASE$1"; }
get '/api/v2/issues/ACME-1?include=open_asks&include=children&include=progress&include=design_gates&include=reach&include=referenced_by_count' > issue-v2.json
get '/api/v2/issues/ACME-1/asks?state=open' > asks-open-v2.json
get '/api/v2/issues/ACME-1/decisions?include=open_questions' > decisions-v2.json
get /api/v2/issues/ACME-1/coverage > coverage-v2.json
get /api/v2/issues/ACME-1/checks > results-v2.json
get '/api/v2/me/threads?issue=ACME-1&state=unread' > my-replies-v2.json
```

`issue-v2.json` and `asks-open-v2.json` are no longer kept: they predate the issue's `due_date` and each ask's `resolved_priority` and `priority_from`, which the head's document requires.
Each is replaced by a typed builder of `web/src/__tests__/fake-answers/dashboard-seed.ts`, `seededIssue` and `seededOpenAsks`, whose default value is the captured body with those members added, each with the value a real server gives for the seeded issue: `null`, since `ACME-1` has no due date and no priority on its parent chain, and an ask's two priority members are its issue's.
They are not captured again because production cannot serve this selection (the seeded issue `ACME-1` exists only in the harness), and a capture from the end-to-end harness builds the Go server, which the pod's rules send to a builds Job.
The two `get` lines above are how the builders' values were captured.

`changes-v2.json` is the comments of the decisions document, the read Dashboard finds a Change in, after one Change.
At 2026-11-30T20:21:13Z that read answered no comment.
The reader then wrote a comment anchored on the second decision's words, as the decision card's Change writes one, and the read was made again:

```sh
DOC=<the decisions document's id: the seed's decisionsDocumentId>
curl -sS -f -b "$COOKIE" -H "Origin: $BASE" -H 'Content-Type: application/json' \
  -H "Idempotency-Key: $(cat /proc/sys/kernel/random/uuid)" \
  --data "{\"anchor\":{\"artifact\":\"$DOC\",\"quote\":\"Chosen so the count and the list agree.\"},\"body\":\"Count the threads apart.\"}" \
  "$BASE/api/v2/issues/ACME-1/comments"
get "/api/v2/issues/ACME-1/comments?artifact=$DOC" > changes-v2.json
```

Each file is the answer as the server wrote it, formatted by `bunx biome format --write`.
Each list answered one page, its `total` rows within its `limit`, so each is the whole list `api` reads.
Where a row of the item table needs a case the seed does not hold (an approval by another person, a request on a plan), `waiting-items.test.ts` changes one member of a captured body.
Rows V1 and V2 give node states in the shape of dispatch://INFRA-1253's tree read (a node's `id`, `block_id` and `state`), which no server of this `main` answers.
