**Outcome:** Dispatch no longer serves a project's Legion board. A request there gets a `410`, which names the route that gives one issue's Legion state.

**Why:** INFRA-10462 deletes the routes that no program needs. No page shows the board, and no program of this repository asks for it.

**Change:**

- `GET /api/v1/projects/{key}/legion/board` answers `410 API_V1_ENDED`, and `GET /api/v2/projects/{key}/legion/board` answers `410 API_ROUTE_ENDED`. Both name `GET /api/v2/issues/{key}?include=legion`, which gives one issue's Legion state. Its `read` is also the last read of the project's daemon, by the function that the board used: `at`, `ok` and `error`. A reader who does not see every project still gets a fixed sentence for the error.
- The rules that only the board used go with it: its columns, its cards, its waiting line and its numbers from the event store. The rules that the issue read uses stay, and so does the live view `legion_issue`.
- The refusal code `LEGION_NOT_CONFIGURED` goes. Only the board gave it.
- No route reads the event store now, so `DISPATCH_CLICKHOUSE_READ_USER` and `DISPATCH_CLICKHOUSE_READ_PASSWORD` can stay unset. The code that reads the store stays for now, and the `worker` role still applies the store's migrations. A later pull request removes the reading code.

**Proven by:**

- *Tests,* on the build cluster, at the head below:
  - `20270102T112904Z-02975d05d1b3-28d6` passed 177 of 177: both `go vet`, Gazelle, the dead-code checks, the routes' own tests and the checks of the OpenAPI documents.
  - `20270102T112905Z-02975d05d1b3-c4d7` passed 23 of 23: the API's delivery, Legion and request tests, and what a reader may see live.
  - `20270102T112908Z-02975d05d1b3-9e35` passed 19 of 19: `packages/contracts`, the type checks of the web app, the site's build and the API's conversation tests.
  - `20270102T112901Z-02975d05d1b3-381c` passed 20 of 21: the event tests of the program and the API's tests of issues, projects and access pass. `dispatch_twobuild_same_test` ended on the limit for one test's time, as it did in both earlier runs here. It has not run on `main` alone.
  - `20270102T112901Z-02975d05d1b3-29ea` passed 19 of 26: the walks over what a reader without access may see. Seven walks stopped at the time limit of their test binary, and none of them named a wrong row. Alone, in `20270102T115640Z-02975d05d1b3-4ce3`, five of the seven passed. Parts 1 and 7 (`sight_walk_1_test`, `sight_walk_7_test`) stopped at the limit again, so they are not proven here.
  - One test stays red until #21974 lands: `TestEachRouteRunsOnTheRequestPoolOrIsListed` names a file of the observations route, which #21974 deletes. It did not run at this head.
- *Three guards keep an issue's live view from a reader who may not see its project.* With `holdSubsLocked`, the refusal of `ReadLegionIssue` and the request pool all taken out, `live_visibility_test` failed in the scratch run `20270102T112907Z-394e69150ab3-2c8a`: the reader was sent the hidden issue's state.
- *The answers themselves,* from the real router: `GET /api/v1/projects/INFRA/legion/board` gives `410` with the code `API_V1_ENDED`: “use GET /api/v2/issues/{key}?include=legion in its place.” `GET /api/v2/projects/INFRA/legion/board` gives `410` as `application/problem+json`, of the type `#api_route_ended`: “Dispatch no longer serves GET /api/v2/projects/INFRA/legion/board. Use GET /api/v2/issues/{key}?include=legion in its place.” A `POST` there gives `404 NO_ROUTE`, as before. The scratch run `20270102T041538Z-b176bba1a8fb-f027` printed them.
- *The tests in this table fail when their rules are broken,* seen in the scratch runs `20270102T041538Z-a8de42091b45-f359`, `20270102T041538Z-b176bba1a8fb-f027`, `20270102T054510Z-3b94185832c9-fad5` and `20270102T054511Z-fe76fbfeef0b-a407`. Each broke one to five rules at once:

|Test|Rule that it holds|
|---|---|
|`TestALegionIssueReadHoldsItsIssueToTheGrantsOfItsOwnSnapshot`|a reader who loses the project during the read is refused|
|`TestAnIssueThatAHiddenIssueBlocksNamesOnlyItsVisibleBlockers`|a blocker that the reader cannot see is not named|
|`TestTheWordsOfAFailedReadReachOnlyAReaderOfEveryProject`|the daemon's own error reaches only a reader of every project|
|`TestAnIssuesLegionReadShowsAFailedWholeReadWhileTheReadIsOwed`|a failed read of the daemon shows while the next one is due|
|`TestAnIssuesLegionReadDropsWhatTheNewestReadNoLongerCarries`|an issue that the newest read lacks loses its old state|
|`TestAnIssuesLegionReadSaysWhetherAWorkerIsInATurn`|the role says whether its worker is in a turn|
|`TestPhaseWorkFollowsTheNewestTitleOfASession`|phase work follows the newest title of a session|
|`TestEachAppliedBatchWakesTheProjectsLegionViews`, `TestEachWholeReadIsAnnouncedToTheOpenLegionViews`|what a daemon reports reaches each open view|
|`TestEachEndedV2RouteNamesAServedSuccessor`|the `410` names an address that Dispatch serves|

Five more tests, which moved from the board to the issue read, were not seen to fail: `TestALegionIssueKeepsEqualDependencySpellings`, `TestARecordPostgresRefusesIsAFailedReadAndTheIssueKeepsTheLastGoodRead`, `TestAnIssuesLegionReadShowsTheStateOfADaemonWithNoStateSequence`, `TestEachProjectsDaemonAnswersItsOwnIssues` and `TestAPIOnlyBootWithTheReadLoginAloneServesAndDoesNoSchemaWork`.

*Tests that moved.* A test of the board whose rule the issue read has too reads `GET /api/v2/issues/{key}?include=legion` or the live view `legion_issue` now. Most are on what a reader may see of a private project: its title, key, session or blocker.

*Tests that go.* Those of the board's own content, and of its numbers from the event store.

**Not proven:** the production log covers one day. An agent can still have the old address in a note of its own, and the `410` tells it what to call.

## Contract change census

What changes: two requests that were answered get a `410`. Both OpenAPI documents lose the route and the schemas that only it used, and the refusal code `LEGION_NOT_CONFIGURED`.

|Reader|What it does|Change|
|---|---|---|
|Web app, `dispatch` command, daemon|Never called it|None|
|theorem-labs/agent-infra|A staging run saved the `/api/v1` board until [agent-infra#28163](https://github.com/theorem-labs/agent-infra/pull/28163) deleted that read on 1 January 2027. Its copy of the `/api/v2` document still names the route|None|
|sjawhar/dotfiles|A recorded list of routes still names the `/api/v2` board|None|

Calls in production's log, from 2026-12-31T14:45Z to 2027-01-01T14:46Z, all by agents' sessions:

|Address|Calls|Who|
|---|---|---|
|`GET /api/v1/projects/{key}/legion/board`|5 answered 200|The tester of INFRA-7332|
|the same|1 answered 400|This issue's session|
|`GET /api/v2/projects/{key}/legion/board`|5 answered 200|The testers of INFRA-7640 (2) and INFRA-7366 (2), and this issue's session (1)|

Order of the rollout: none.

**Chain:** it stands on `main` after two pull requests: the one that ends the live view `legion` (branch `INFRA-10462/drop-live-legion`) and #21974, which ends `GET /api/v2/projects/{key}/legion/observations`. Merge it after both. Until they merge, its diff shows their changes too.

**Checks:** `dispatch results --issue INFRA-10462`, at head `02975d05d1b3286b2995e16aab0f58ac616f9cc6`.
