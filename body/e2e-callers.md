**Outcome:** the browser tests, the acceptance scripts of Dispatch and the end-to-end scripts read events and searches at addresses of `/api/v2`, so they keep working when the old addresses go.

**Why:** `GET /api/v1/issues/{key}/events`, `GET /api/v1/events/log` and `GET /api/v1/search` end with INFRA-10462. Only tests and scripts for a test deployment change here; no program that we release does.

**Change:**

- `getIssueEvents` and `getEventLog` of `packages/dispatch/e2e/api.ts` ask `/api/v2/issues/{key}/events` and `/api/v2/events`, and give their callers the `items`. A caller that wants the newest events first asks `sort=-seq`, not `order=desc`.
- `ask-card-define.e2e.ts` takes the newest event of the log with `sort=-id&limit=1`. It took the last event of the first page before, which is the newest one only in a short log.
- The acceptance scripts `document-delete.sh`, `lens-invocation.sh`, `node-visibility.sh` and `writer-refusals.sh` read `.items` of the same two addresses.
- In `scripts/e2e`: `leading-mark-reads.sh` searches at `/api/v2/search-results`; `multi-repo-acceptance.sh` and its two `jq` filters, and the check of a staging stop and resume, read a page of events. That check now refuses a bare list of events as evidence.

These still ask an old address on purpose, and go with the deletion of its route:

- two checks of `document-delete.sh` that compare the old and the new address of a read, and its search at a past time;
- the check in `dispatch-record-events` that both versions give the same events;
- `dispatch-historical-search-two-builds.sh`, which asks an older build.

**Proven by:**

|Test|Red when|
|---|---|
|`staging-stop-resume-check.test.ts`, `staging-stop-resume-evidence.test.ts`|The check takes events from another address, or a bare list|
|The type check of the browser tests|A caller still asks with `order`, or reads the page as a list|
|The browser groups 1001, 1014, 1033, 1040, 1068 and 2072 to 2075, which call the two helpers or read the two addresses|A helper asks an address that the server does not have, or returns the page itself|

With the old check, the old evidence reader and the old helpers under the new tests, both parts that read them are red (the control run below).

**Not proven:** the acceptance scripts, `leading-mark-reads.sh` and `multi-repo-acceptance.sh`. They need a deployment, and no test here runs them. Their filters were read against the contract alone.

## Contract change census

No route, answer or refusal changes, and no released program.

## Verification

|Check|Run|Result|
|---|---|---|
|The type check and lint of the browser tests, the fake server, the stub recordings, the check of a staging stop and its type check, the change fragments|`20270102T084457Z-7f94db7696a6-fbb3`|`Executed 10 out of 10 tests: 10 tests pass.`|
|The browser groups 1001, 1014, 1033, 1040, 1068 and 2072 to 2075|`20270102T084500Z-7f94db7696a6-2414`|`Executed 9 out of 9 tests: 9 tests pass.`|
|The check of a staging stop, its type check, and the lint of the browser tests, at the head|`20270102T091620Z-a7c1be353f7a-7307`|`Executed 3 out of 3 tests: 3 tests pass.`|
|Control: the old reads under the new tests|`20270102T091627Z-6335461a82be-af0a`|`Executed 2 out of 2 tests: 2 fail locally.`|

The first two runs are of `7f94db7696a60f7d64709ce74af3a89cfe0b1631`. The head has one commit more, which changes only the line breaks and the order of one import in two files of `scripts/e2e/lib`, as Biome asks.

**Checks:** `dispatch results --issue INFRA-10462`, at head `a7c1be353f7ae442472ee202842482578af51b59`.
