**Outcome:** What a person wrote or pressed on the Dispatch page before this change is sent once after it, and the page sends its comments and messages to `/api/v2` alone.

**Why:** The old `/api/v1` addresses of comments and messages are going away, and an open tab keeps writes that name them (INFRA-10574).

**Change:**
- A new comment, an edit in the outline, Resolve, Reopen, Accept, Reject and the Retry of a delivery go to their `/api/v2` addresses.
- A write that an earlier page kept goes to the new address under the key it had, in the composer, in Pending changes and in the outline. One table, `features/writes/moved-address.ts`, holds each old address and its new one.
- Where the first try was stored at the old address and its answer was lost, the page reads what happened: the state of the thread or the suggestion, the outline, or the agent's conversation. It asks nobody.
- A comment, a message on an issue, a new line of the outline and a second try of a delivery cannot be read back that way. The page then says that it may have been sent, and keeps the words readable. A message from Threads that is in that state now shows its words in Pending changes.

**Proven by:** `packages/dispatch/e2e/kept-at-earlier-address.e2e.ts`, against a real Dispatch server in Chromium: each kind of kept write, with the first try never arrived and with its answer lost. Label: `//packages/dispatch:e2e_full_shard_1045`.

- At the head, `9e89e14b335e`: 84 passed, 0 failed, 43 of them from that file.
- Broken on purpose so that the page never reads what became of a write, 12 fail, all where the first try was stored. They are the four acts, the direct messages and each form of an outline edit.
- Broken on purpose so that each send has a fresh `Idempotency-Key`, 12 end with a double on the server, 10 with a second copy of the text and 2 with a third delivery attempt. Both ran on top of `4f96a057f0b8`, whose page source is the head's.

The 65 browser groups that hold a spec or a helper changed here pass at `d2c6a4560d5b`. The head differs from it only in `kept-at-earlier-address.e2e.ts`, the module rules' list of public files and a test of `packages/pi-legion`. Dispatch's unit tests and type checks pass there too; its lint and module rules, and the type check of the browser tests, pass at the head.

**Not proven:** that the page finds a direct message in production, since the read it uses there is not deployed yet (see Rollout).

**Red for a reason that `main` has:** `the reads the skills name are answered from the addresses a recording holds`, in `//packages/pi-legion:bun_test`, fails on `main` too. #22642 repairs it.

## Contract change census

The server's routes do not change; both address versions stand. What changes is which one the page calls.

- **Producers:** the API client (`web/src/api/client.ts`), the outline (`tree-lines.ts`), and the writes that a browser kept (`sessionStorage` `dispatch.write:*`, `localStorage` `dispatch.tree-lines.v2:*`).
- **Readers of the kept form:** `write-kind.ts` and `tree-lines.ts`, both through `moved-address.ts`. A kept write of each old address stays readable.
- **Readers of the address:** the timing header's list of routes (`packages/contracts/src/dispatch-api-limits.ts` and its Go copy), and the timing report (`scripts/expert-path`), which reads the earlier reports as format 8 and writes format 9.
- **A line of the outline** is kept in four forms: as today, without the name of its tab, and, by earlier pages, without the revision of the words that it was made over, with or without the time of the typing. All four move, and each is a row of the test. An edit goes out with its revision or without it. Dispatch refuses the first where the words changed; the page holds the second back unless the tree still shows the old words.
- **Not in the table:** the stop of an agent's turn. The page already sends it to `/api/v2`, and its old address still answers a kept one.
- **Searches:** `rg "v1\\?/(issues|artifacts|agents)\\?/[^ ]*(comments|messages)|v1\\?/(comments|messages)"`, which also finds addresses inside a glob or an escaped pattern, over `packages/dispatch/web/src`, `packages/dispatch/e2e`, `packages/dispatch/scripts` and `packages/contracts/src`. What is left is reads, calls that a test makes itself, and the old addresses in the table and its tests. The test helpers in `packages/dispatch/e2e/api.ts` moved too: `rg "@legion/dispatch-e2e"` finds their importers in `packages/pi-legion/scripts/skill-scenarios`, whose seed test now expects the new addresses, and in `docs/site/media`, which names none.
- **Rollout:** the server first. Production's `/api/v2/openapi` lists each address that a write moves to. One read came only with #11493: `GET /api/v2/agents/{session_id}/comments`, where the page looks for a direct message that an earlier page sent. It is checked on production before this merges. A page of an earlier build keeps working on the old addresses.
- **`POST /api/v2/agents/{session_id}/messages` and `POST /api/v2/issues/{key}/messages`** stay in the page only to send again what an earlier page kept. `main` has no fallback for an older server left. This code can go once no browser can hold such a write.

Checks: `dispatch results --issue INFRA-10574` at 9e89e14b335e33d48536b9d02e6a5f2a54b211fb
