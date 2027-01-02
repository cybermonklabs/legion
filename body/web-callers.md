**Outcome:** the page no longer calls an old address of ours: it reads the events of an issue at `GET /api/v2/issues/{key}/events`.

**Why:** `GET /api/v1/issues/{key}/events` ends with INFRA-10462. It was the last of this issue's `/api/v1` addresses that the page called.

**Change:**

- `getIssueEvents` in `packages/dispatch/web/src/api/client.ts` asks the v2 address and gives its callers the `items` of the page, so they still get a list of events.
- Newest first is `sort=-seq` there, not `order=desc`. Activity, the Conversation tab, the history of an issue, its read mark and the events of its threads ask it so.
- The fake server of the stub browser tests answers the v2 address as the server does: the page with its exact `total`, and the same refusals. It now sends each refusal of a v2 address as a problem document, as the contract says.
- Six browser tests that build the address from parts, wait for it by a pattern, or read its answer, take the new one: `live-socket`, `ask-body-today`, `failed-read-retry`, `refetch-budget`, `question-map-load` and the shared answers of the conversation tree's tests. Each line of `packages/dispatch` that holds `/events` was read for this, after the join with main.
- The stub recordings of 16 browser tests name the new address and hold the new answer. A script rewrote them; they were not recorded again. It wraps each recorded list as `items`, adds `total`, `limit` and `offset`, and takes out the headers that only the old address sends.

One case differs. The v2 address refuses an `after` above the last event of the issue with 400 `POSITION_INVALID`, where the old one answered an empty list. The page asks so only when a person's read mark stands above the issue's last event, which the server does not forbid. The page then shows no boundary of unread events, as it does for an empty list.

**Proven by:**

|Test|Red when|
|---|---|
|`client.test.ts`, `argument-refusal.test.ts`, `read-purpose-kept.test.tsx`|The client asks the old address, or gives the page itself to its callers|
|`ActivityTab.test.tsx`|Activity asks for the newest events in another way than `sort=-seq`|
|`IssueReadMark.test.tsx`, `ThreadsView.live.test.tsx`|The page reads the events at the old address|
|`fake/issues.test.ts`|The fake server's page, its order or its refusals differ from the contract. The first head was red here, for the missing problem document|
|`recordings-contract.test.ts`|A recording holds another shape than the contract names|
|`live-socket.e2e.ts`, `ask-body-today.e2e.ts`|The page reads the events at another address than the tests wait for. Both were red at the first head, which had not changed them (run `20270102T065731Z-896066971eb3-f3d3`)|

With the page's old code under the new tests, all five parts that hold the page's tests above are red (run `20270102T052041Z-40160f85f7df-017a`), for example "ActivityTab mounts one window of its events" and "getIssueEvents rejects the argument it refuses, and sends no request".

**Not proven:** the page against production. A pull request's `ci` runs the small tests alone, and no browser test is one of them. So the browser groups below were run by hand; the groups that are not named there were not run.

## Contract change census

No route, answer or refusal changes. Searched for `/events` of an issue in `packages/dispatch`:

|Caller|After this change|
|---|---|
|The page: `getIssueEvents` and its eight callers|The v2 address|
|The fake server and the recordings of the stub browser tests|The v2 address|
|The helper of the browser tests that run against a real server, `packages/dispatch/e2e/api.ts`|The old address, until a change of its own|

- The old route stays in this change: the `dispatch` command, some scripts and tests still call it. So no order of release matters: a page of this build works with each server that has the v2 address, which production has.

## Verification

|Check|Run|Result|
|---|---|---|
|The build of the page, its type checks, lint, the fake server, the stub recordings, the change fragments|`20270102T073347Z-1aaf52224726-5aa3`|`Executed 13 out of 13 tests: 13 tests pass.`|
|The page's own tests: the client, Activity, agents, the conversation, the dashboard, issues, the issue page, its threads, the margin, the Inbox|`20270102T073346Z-1aaf52224726-5162`|`Executed 14 out of 14 tests: 14 tests pass.`|
|The page's own tests of the threads, the conversation tree, the views, the first paint of the tree, its row edits, sign-out and a send from the Inbox|`20270102T073345Z-1aaf52224726-f3ba`|`Executed 8 out of 8 tests: 8 tests pass.`|
|Browser groups 1001, 1014, 1020, 1032, 1039, 1049, 2010 to 2012 and the stub groups 3001 to 3004, among them `live-socket`, `ask-body-today`, `failed-read-retry` and `refetch-budget`|`20270102T073348Z-1aaf52224726-5039`|`Executed 13 out of 13 tests: 13 tests pass.`|
|Browser groups 2076 to 2083 and 2090 to 2094, at the first head|`20270102T061430Z-896066971eb3-88c5`, `20270102T061520Z-896066971eb3-7360`|`Executed 8 out of 8 tests: 8 tests pass.`, and `Executed 12 out of 12 tests: 12 tests pass.`|
|Control: the old page under the new tests, at the first head|`20270102T052041Z-40160f85f7df-017a`|`Executed 5 out of 5 tests: 5 fail locally.`|
|At the head: the lint, the type check of the browser tests, the fake server, the stub recordings, the modules, the stub browser tests in WebKit and in the groups 3001 to 3004, and the group 1051 (`question-map-load`)|`20270102T103308Z-4ff9cbd6e339-a39e`|`Executed 11 out of 11 tests: 11 tests pass.`|
|One commit before the head: the browser groups 2076 to 2083 (`issue-page-m`), 2093 and 2094 (`issue-page-threads`)|`20270102T100958Z-95ff7dd25c94-c241`|`Executed 10 out of 10 tests: 10 tests pass.`|
|One commit before the head: the groups 1001 (`activity`, `reference-list-place`), 1039 (`attention`), 1051, 2090 to 2092 and 3004, and the lint|`20270102T100958Z-95ff7dd25c94-6d5e`|`Executed 11 out of 11 tests: 8 tests pass and 3 fail locally.` The red ones were 3001 to 3003: that commit made the stub tests load the whole contract. The head takes this back.|
|A trial copy of the commit before the head, which differs from it by one line break: the build and the three type checks. The head changes nothing that the page is built from|`20270102T095044Z-3af60b20f542-8723`|`Executed 13 out of 13 tests: 12 tests pass and 1 fails locally.` The red one was the lint, for one line break.|

The first four rows are of `1aaf52224726f6241e48f4428465f52980c44095`, two commits before the head.

**Checks:** `dispatch results --issue INFRA-10462`, at head `4ff9cbd6e33952da16d6e282444f08008edd1f6f`.
