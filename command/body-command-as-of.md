**Outcome:** `dispatch read`, `dispatch doc-read` and `dispatch search` call no `/api/v1` address for events or for search any more, also with `--as-of` or a token that carries a past time. They print what they printed before.

**Why:** Dispatch's `/api/v1` routes go away (INFRA-10462). #22712 moved these reads for the present, and left those at a past time on `/api/v1`, because the three `/api/v2` routes did not take a past time yet. Now they do.

**Change:**

- `DispatchClient.getIssueEvents`, `getArtifactEvents` and `search` no longer choose an address by `read.asOf`. They ask `GET /api/v2/issues/{key}/events`, `GET /api/v2/artifacts/{id}/events` and `GET /api/v2/search-results`, and add `as_of` where the caller gave a time.
- A server that does not take `as_of` at one of these routes refuses it with `400 QUERY_KEY_UNKNOWN`. The client then says that the server is older than the past-time read, and that it read nothing. It does not fall back to `/api/v1`.
- `search` sends no `project` for one of white space only. `/api/v2` refuses such a project.
- `everyBuildReadsSearch` and `SEARCH_MEMBERS_EVERY_BUILD_READS` go out of `packages/contracts`: they helped to choose between two search addresses, and there is one now.
- From the review of #22712: one type for a search answer in `search-answer.ts`, one repeated test block less, and a clearer name in the live test.

**The server that it needs:** one with #23250, which gives the three routes `as_of`. An older server answers reads of the present as before. It refuses a past-time read of events or of search, and the command says in words that the server is older and that it read nothing. So this command goes into a release only when production runs a server with #23250. These three commands have no `--json`.

**Proven by:** `log-and-search.live.test.ts`, which runs the client and the command against a real Dispatch server with Postgres. Its new part reads an issue's log, a document's log and a search at a time before the last comment. It compares each answer with that of `/api/v1` at the same time, and checks that the later comment is in none of them and that the client asked the three `/api/v2` addresses alone.

Control: with the old client under the new tests, 41 tests are red, the new part of the live test among them (run `20270102T104753Z-8b4afde17204-58f8`). Most of them fail because the old client asks `/api/v1` at a past time.

**Not proven:** the new command did not ask production or staging themselves.

## Contract change census

No route changes here. Searched for `getIssueEvents`, `getArtifactEvents`, `.search(`, `everyBuildReadsSearch`, `/events` and `/search` in `packages`, `plugins`, `scripts` and `skills`:

|Caller|What changes for it|
|---|---|
|`dispatch read`, with an issue or its `/log`, and the tool `dispatch_read`|With a past time it reads `/api/v2/issues/{key}/events`, until now `/api/v1`|
|`dispatch search` and the tool `dispatch_search`|With a past time it reads `/api/v2/search-results`, until now `/api/v1/search/results`|
|`dispatch doc-read --version` with a past time, which looks for the review of that version in the log|It reads `/api/v2/issues/{key}/events` or `/api/v2/artifacts/{id}/events`, until now `/api/v1`|
|`scripts/dispatch/ask-census.ts` and `meaning-search-check.ts`, which call the client directly|With `DISPATCH_TOKEN_BROKER_AS_OF` set they are answered again. Since #22712 they stopped with `403 AS_OF_TOKEN_NOT_SERVED`|
|`packages/pi-envoy`, `packages/claude-envoy` and `plugins/pi-dispatch`, which ship the command|A fragment each|
|The skill scenarios' replay, `packages/pi-legion/scripts/skill-scenarios`|The command that runs in a replay reads at a past time, so the replay now answers its event reads from the `/api/v2` form. The recorded logs in `rebuild.test.ts` lacked members that each event has, and were empty where the issue said that it had events. They are whole now. No code of the replay changed|

These call `/api/v1` for events or for search without the client, and this pull request leaves them: `scripts/e2e/dispatch-historical-search-two-builds.sh` and the other scripts that #22712 names, and the web client of `packages/dispatch`.

- Rollout: the command and the plugins alone, no server and no migration of its own.

## Verification

|Check|Run|Result|
|---|---|---|
@@RUNS@@

**Checks:** `dispatch results --issue INFRA-10462`, at head `be9645ade7650e6d6ea3958e0dea3ec061279444`.
