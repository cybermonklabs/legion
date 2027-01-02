**Outcome:** `/ws/live` no longer serves the live view `legion`, which pushed a project's whole Legion board. A page that asks for it is told `UNKNOWN_VIEW`, and its socket stays open. The view `legion_issue`, for one issue, stays as it is.

**Why:** INFRA-10462 deletes the addresses and views that no program needs. The page that showed the board is gone, and the web app opens only `legion_issue` (`packages/dispatch/web/src/api/legion-issue.ts`).

**Change:**

- A subscribe with `{"kind":"legion","project":"<KEY>"}` gets the error frame `UNKNOWN_VIEW`, as `timeline`, `measures` and `pipeline` do. `INVALID_FRAME` would make an old page close its socket and ask again without end.
- The hub of the live views keeps no board. An event of an issue marked only the board, so the hub now follows the event log for the visibility of projects alone. What the daemon reports, and a run of a role, still reach each open view of an issue.
- `GET /api/v1/projects/{key}/legion/board` and `GET /api/v2/projects/{key}/legion/board` still give the board. Their description no longer names the live view. They end in the next pull request.
- The log line of a recompute loses six times that only the board had: `compute_ms`, `read_cards_ms`, `read_priority_ms`, `read_telemetry_ms`, `read_wait_ms` and `read_other_ms`.
- The tool `legionbench` goes, because it only timed the live board and nothing else uses it. `packages/dispatch/e2e/delivery-live-probe.ts` loses `--compare` and `--read-within`.

**Proven by:**

- *Tests,* on the build cluster:
  - `20270102T103705Z-53d3db4f480d-792f` passed 36 of 36 at the head below: both `go vet`, Gazelle, the dead-code checks, the checks of the OpenAPI documents, the API's delivery and Legion tests, and what a reader may see live.
  - The runs below are of `f7cdc74d9fda`, before the last join with `main` and the last small changes.
  - `20270102T075545Z-f7cdc74d9fda-bb8b` passed 16 of 16: both `go vet`, Gazelle, the dead-code checks and the checks of the OpenAPI documents.
  - `20270102T075545Z-f7cdc74d9fda-9f71` passed 17 of 17: the API's delivery and Legion tests, what a reader may see live, and the repository checks.
  - `20270102T075551Z-f7cdc74d9fda-0dd3` passed 16 of 16: `packages/contracts`, the type checks of the web app, the site's build and the API's conversation tests.
  - `20270102T075549Z-f7cdc74d9fda-712e`, `20270102T075549Z-f7cdc74d9fda-3273` and `20270102T075551Z-f7cdc74d9fda-7792` passed 2 of 2, 12 of 12 and 11 of 11: the event tests and every shard of the program's own tests (`packages/envoy/cmd/dispatch`).
- *The tests of the rules fail when the rules are broken,* seen in three scratch runs, `20270102T022704Z-1f8c6152a83f-0757`, `20270102T022318Z-287628d43f66-301f` and `20270102T022320Z-87a7c2f18797-2eb4`. Each broke three or four rules at once and was stopped before its last tests. These failed there:

  |Test|Rule that it holds|
  |---|---|
  |`TestAReaderTakenOutOfAProjectIsRefusedItsOpenLegionViews`|a reader who loses a project loses its open view|
  |`TestALegionViewIsJudgedForEachCredentialOfOnePerson`|two credentials of one person do not share a view|
  |`TestABoardShowsNobodyTheNumbersOfAPrivateProject`|the board's numbers count no card of a private project|
  |`TestASubscriberWhoJoinsALegionViewWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead`|a reader who joins during a read is checked first|
  |`TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead`|a change during a read makes the view read again|
  |`TestAHubActsOnACommittedEventWhileALowerWriteIsOpen`, `TestAHubThatStartsInAResetLogShowsAnEventThatWasOpen`|the hub follows the event log past an open write and a reset|
  |`TestAPageThatHoldsARevisionOfEachFieldIsSentOnlyTheOnesThatMoved`|a page is sent only the fields that changed|

- *The second read of a view after a failed one.* Only a test of the live board held it, so `TestAnIssuesViewWhoseReadFailedIsReadAgainFiveSecondsLater` is new. It failed in the scratch run `20270102T100843Z-e7e5fa9f0778-d60d`, which took that second read out: no timer was set for it.
- *Two guards keep a live view from a reader who may not see its project,* and either one is enough. `holdSubsLocked` refuses the reader, and without it the view still reads as that reader, so row security gives the same `NOT_FOUND`. With the first guard alone taken out, `live_visibility_test` passed in that same run. With both taken out, in the scratch run `20270102T103704Z-81b7caa1aeac-df59`, `TestAReaderGetsTheLiveEventsItMayReadAndNoOther` and `TestAReaderTakenOutOfAProjectIsRefusedItsOpenLegionViews` failed: the reader was sent the hidden issue's state.
- *Two reds in the Full CI of `f7cdc74d9fda` were of time alone.* Shard 16 of `dispatch_twobuild_previous_test` ended on its limit: `TestTwoBuildsAnswerQuestionsInTurnAsTheOlderAlone` took 60.8 s, the limit is 60 s, and every case had passed. `checks:settle_stops_test` took 24.8 s where its own bound is 22 s (42.1 s for the whole test), and the same commit passed it on the build cluster in 19.6 s.

*Tests that moved.* A test of the live board whose rule `legion_issue` has too reads that view now: a change during a read, a reset event log, a page that resumes, a reader who loses a project, a reader who joins while a view is read, and two credentials of one person.

*Tests that go.* Those of the board's own content on the live view: its cards and columns, the parent without a card, and the card of a private project. The board's own tests through `GET` stay. `TestAHundredEventsReachEachActingReaderWithinASecond` and `TestARolledBackWriteGivesNoReaderWork` still hold the live feed and the outbox. They no longer watch the hub of the live views, because an event of an issue changes no live view now.

**Not proven:** the log does not say which view a socket asks for, so nobody can count who asked for `legion`. The search of the code is the only evidence.

## Contract change census

What changes: one live view answers an error frame. In `packages/contracts`, `DeliveryLiveView` loses the kind `legion` and `DeliveryLiveBody` loses `LegionBoardResponse`. The recorded frames in `packages/contracts/fixtures/live` are now those of `legion_issue`. In both OpenAPI documents, the description of the board's route loses one sentence. No route and no refusal code goes.

|Reader|What it does|Change|
|---|---|---|
|Web app|Opens `legion_issue` alone|None|
|A page of an older build|Can ask for `legion` again when it connects|It is told `UNKNOWN_VIEW`, and its other views stay open|
|`packages/dispatch/e2e/delivery-live-probe.ts`|Could watch the board and compare it with the route|It watches `legion_issue`|
|`packages/envoy/internal/dispatch/legion/legionbench`|Timed the board's recomputes|It goes|

Order of the rollout: none.

**Chain:** it stands on `main` and waits for no other pull request. The pull request that ends the Legion board stands after it.

**Checks:** `dispatch results --issue INFRA-10462`, at head `53d3db4f480d0e6f52d9beea7bdf2647448da62c`.
