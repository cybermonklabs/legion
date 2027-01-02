**Outcome:** our scripts read events, the whole event log and searches at addresses of `/api/v2`, and the agent of the command bar still learns the limits of Dispatch when the schema grows long.

**Why:** the old addresses `GET /api/v1/issues/{key}/events`, `GET /api/v1/events/log`, `GET /api/v1/search` and `GET /api/v1/search/results` end with INFRA-10462. Two reads of the schema had gaps of their own, which a review of an earlier change found.

**Change:**

- These ask the v2 addresses and read the `items` of the page: `count.py` of the coordination research, `scripts/dispatch/cross-project-basis-census.ts`, the driver of `scripts/e2e/dispatch-record-events`, `forward-count.ts`, `card_questions.py`, `going-smoke.sh`, `search-smoke.sh` and the revocation probe.
- The census reads the whole event log, and finds its newest event with `sort=-id&limit=1`. `GET /api/v2/events` refuses an `after` above the newest id, where the old address answered an empty list.
- The command bar's agent reads the schema for its limits without the bound that the answers of its own calls have, so a long schema is no longer cut into text that cannot be read. What it hands to the agent keeps its bound of 1 MiB: the limits, and a refusal of the schema, are cut there and marked as cut.
- `card_questions.py` saves each search in the form that the test server loads: the hits under `results`, and one project in the filters. So a corpus that was read before this change still works, and so does one that is read after it.
- The stand-in of Dispatch for the skill scenarios answers the lens kinds of a recorded schema when the whole answer fits the contract, and none when it does not.
- Two census tests share one local server and one way to run the program.
- The guide of `dispatch-record-events` names the address that the driver reads.
- Tests that only wait until the server answers ask `GET /api/v2`.

**Proven by:**

|Test|Red when|
|---|---|
|`cross-project-basis-census.test.ts`|The census asks an old address, or does not page the log to its end|
|`ReadCorpusTest` in `card_questions_launcher_test.py`|The saved search is not in the form that the server loads|
|`forward-count.test.ts`|The count asks the old address of an issue's events|
|`dispatch-v2.test.ts` of the skill scenarios|The stand-in leaves out lens kinds that are whole, or answers one whose source lacks a member|
|`TestARunFromTheCommandBarReadsWhatItsPersonSees`|A schema with more than 1 MiB of words hides the limits from the agent|
|`TestTheLimitsReadKeepsTheBoundOfACallsAnswer`|The limits or a refusal pass the bound of 1 MiB uncut|

With the old code under the new tests, each of them is red (the three control runs below). The command bar's test then says "run reads dispatch_limits {}: CALL_FAILED".

The control run `20270102T085035Z-f48022974751-e346` also gave both forms of a saved search to the server's own loader. It took the new form with its hit and its project. It refused the v2 answer as it is: "cannot unmarshal array into Go struct field goingFrozenLine.reads.0.answer.filters.project of type string".

**Not proven:**

- `count.py`, `going-smoke.sh`, `search-smoke.sh`, the revocation probe and the driver of `dispatch-record-events` have no test that runs them here. They were read, not run.
- No script ran against production.
- `card_questions.py` read a corpus from a stand-in of Dispatch in its test, not from a real server.

## Contract change census

No route, answer or refusal changes. What still calls the old addresses after this change:

|Caller|What moves it|
|---|---|
|The `dispatch` command|A change of its own|
|The daemon's tests|INFRA-10568|
|The browser tests, the acceptance scripts and the other scripts in `scripts/e2e`|A change of their own|
|`tools/instruction-analysis/pull.py`, which reads the log as it stood at a past time|A change of its own, when `GET /api/v2/events` takes `as_of`|
|`scripts/e2e/dispatch-historical-search-two-builds.sh`, which asks an older build|Nothing: that build has only the old address|

## Verification

|Check|Run|Result|
|---|---|---|
|Gazelle, `go vet`, the change fragments, the command bar's tests, the boot of the event store, and the tests, type checks and lint of the scripts and of the plugin|`20270102T090606Z-6e1cf3338262-c7d5`|`Executed 15 out of 15 tests: 15 tests pass.`|
|Control: the saved search, the lens kinds, the bound and the census as they were, under the new tests|`20270102T085035Z-f48022974751-e346`|`Executed 4 out of 4 tests: 4 fail locally.`|
|Control at the first head: the old code under the tests of the command bar, the census and the stand-in|`20270102T050725Z-ebf38a5a5e6d-0e9b`|`Executed 4 out of 4 tests: 4 fail locally.`|
|Control at the first head: the old `forward-count.ts`|`20270102T055331Z-ebf38a5a5e6d-959c`|`Executed 1 out of 1 test: 1 fails locally.`|

**Checks:** `dispatch results --issue INFRA-10462`, at head `6e1cf3338262b806c4d92407267887193559fecf`.
