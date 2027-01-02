**Outcome:** Dispatch's server no longer reads or writes the delivery record: it sends no statement to one of its eleven tables, so the next release can delete them.

**Why:** Nobody uses the record that Dispatch keeps of merges and deploy runs, and only a deployment that saved the delivery settings ever filled it (INFRA-10519). What other parts took from its code, they still get.

**Change:**

- **The routes of the delivery settings end.** `GET` and `PUT /api/v2/settings/delivery` answer `410 API_ROUTE_ENDED`, and `GET /api/v1/settings/delivery` answers `410 API_V1_ENDED`. An older `dispatch config list` shows that refusal in the row `delivery` and lists the other settings as before.
- **A deploy is stored only when somebody reports it,** with `dispatch deploy` or `POST /api/v2/deploys`. A run of a deploy workflow is no deploy any more. `DISPATCH_DEPLOY_RECORDER_ROWS` can now name the program `delivery`, so a token that can only record deploys can take over.
- **A merged pull request is no event of its issue when it goes live.** Nothing writes `issue.deployed`. The stored ones are still shown.
- **The head of a pull request (`pull_request_heads`) is the only row that says which issue it belongs to.** It keeps its own two duties: a reopened pull request, and a new commit on it. When only an issue or a project changed, Dispatch no longer judges each merged pull request again. Such a change reaches it the next time Dispatch judges it, for example at its next event on GitHub, or when an issue adds or removes a link to it. To move it to another issue, link it from that issue. If an issue links it already, remove that link first. A pull request of a Legion task stays with the issue of that task, whatever links it.
- **Kept events of GitHub are still replayed by each pass,** also where no settings are saved. A kept `workflow` event, which only the record used, is deleted and not applied.
- **The timeline of an issue shows a pull request only where Dispatch stores its head.** `GET /api/v2/issues/{key}?include=timeline` (#21476, which landed on `main` during this work) also read pull requests from the record. In a deployment that saved the settings, a merged pull request with only a row of the record leaves the timeline, and a task with such a pull request and no recorded pass then counts as not done. In production no issue loses a pull request by this. `delivery_pull_requests` held no row when it was counted on 1 January 2027 between 04:27 and 04:34 UTC, and had no insert since PostgreSQL's counters began on 28 October. The worker logged at 23:35 UTC of the same day that no delivery settings are saved, and only saved settings fill that table.

The changelog fragment lists each difference for a deployment that saved the settings, with what to do, and how to export the tables before the next release.

**Proven by:** the runs under "Verification".

**Carried from #22486:** the new number of the migration `meaning_vectors_fill_runs_by_itself`, with its check (six files). Without it, no Dispatch of `main` migrates since #22036. Once #22486 is on `main`, these files leave this diff.

**Not proven:** No deployment that saved the delivery settings was tried. What changes for one is read from the code and listed in the changelog fragment.

## Verification

The tests ran on the build cluster. Each line names the commit of its run. What the head adds to that commit is merges of `main`, and with them the timeline of an issue, which read the record. It also adds the review's repairs: a pass replays kept pushes and checks in a batch of their own, and the rest is tests, documents, texts and code that nothing reached.

- **Two builds** (`dispatch_twobuild_previous_test` and `dispatch_twobuild_previous_documents_test`, run `20270102T014252Z-41610e7bd309-b26b`). The servers of `41610e7bd309` and of `legion-envoy-v102.5.0` run side by side on one database: 105 and 1 cases pass, none is skipped. The older server answers each request, and its writes to the eleven tables hurt nothing. No log names one of the eleven tables as missing (SQLSTATE 42P01). `fd88eea572f2`, an earlier head of this branch, also passes beside `legion-envoy-v93.1.0`. `TestTwoBuildsPassMessagesBothWays` checks too that this build adds nothing to the record.
- **A running server without the eleven tables** (the programs of `1e6e755514b5`). On a stack from `packages/envoy/scripts/dev-stack.sh`, the tables were renamed away, and the two triggers that write `delivery_changes_pending` were disabled. The settings, a merged pull request, three closes that the check refuses and the close after the right deploy gave the same answers as before. A second server process started on that database, was ready after 4 s, and each process ran a pass of the delivery reconcile. In the five and a half minutes of the run, neither process logged 42P01. The programs of `main` at `9ca285b5417a` logged it 25 times in the same steps, never recorded the merged pull request and let its issue close without a deploy.
- **The same server with the tables** (the programs of `706c9705bc99`, and again those of `41610e7bd309`, after #21896 rewrote the write of an issue's fields). Over all steps, the eleven tables got no row, and PostgreSQL counted no further scan of them (`pg_stat_user_tables`, before and after). On `main`, the steps add 4 scans of `delivery_pull_requests` and 3 of `delivery_settings`.
- **An older command** (again at `41610e7bd309`). `dispatch` of `@sjawhar/pi-envoy` 44.0.0 lists the nine settings, with the refusal in the row `delivery`, and saves `new-issue`.
- **The migration.** `20270102011700_events_deployed_not_judged` replaces the function `events_row_security_stamp`. Against the one that `20270102002730_events_milestone_judged` made (#20827), it differs by `'issue.deployed'` alone, and the down file puts that one back. No migration of `main` changes its text. `TestContentRowSecurityMigrationMatchesRegistry` and `TestTheDatabaseHoldsWhatTheGeneratorRenders` hold the files and the database to the generator.
- **The Go tests, on the build cluster with Bazel.** At `41610e7bd309`: `store_test` with its shards 61 of 61 (`20270102T014115Z-41610e7bd309-4067`), `workflow_test` 9 of 9 (`…-367a`), `requests_test` 3 of 3 (`…-406e`), the vets of Linux and Darwin (`…-07f2`), and 80 of the 81 targets of `routes` (`…-2801`): `route_tour_test` ran into the 300 seconds of its binary. At `ebd4067d712d`: `legion_test` 6 of 6 (`20270102T013141Z-ebd4067d712d-c62a`). At `02e8ceada253`: 181 of the 182 targets of `cmd/dispatch`, and the last one ran out of time (`20270102T004304Z-02e8ceada253-4aec`).
- **The same packages with plain `go test`.** `store`, `mergebotstore` (124 tests), `workflow` (564), `issues` (574) and `documents` (409) pass, and 1,177 tests of `delivery`, at `ebd4067d712d` (`20270102T010127Z-ebd4067d712d-f779`), and `documents` again at `41610e7bd309`. Four tests fail there, because they need a tool that only Bazel gives them: the two model tests of `outbox` need `quint`, `TestTheCIIntakeWritesALineForEachAnswerToItsDurable` needs DuckDB, and one test of `storetest` needs PostgreSQL 18.7. They fail the same way on `main`.
- **Telemetry** (at `4ccb3dd55b29`). Each of its 162 targets passes. In the run of all of them together, 13 ran out of time; those 13 pass in a run of their own. They cover a stored `issue.deployed` in the views over `events.dispatch_events`.
- **The web app, the contracts and the clients** (at `4ccb3dd55b29`). `bun_test` and `typecheck` of `packages/contracts`, `packages/envoy-client`, `packages/pi-legion` and `packages/pi-shared`, the web app's tests and types, `verification_results_test` of `scripts`, `edited_migrations` and `squawk_migrations` pass.
- **Everything compiles** (at `0f645886df3e`). In `packages/envoy`, `go build ./...` and `go vet ./...` with each of the seven tag sets end with exit 0. `//bazel/go:check_go_work_sum` passes. `dispatch openapi` writes the document that is committed.
- **The tests of `internal/dispatch/delivery`** again (at `c7cde42dd13e`, on the build cluster): 1187 pass, 2 skip, and the one that needs DuckDB fails as above.
- **The Legion daemon** (at `4ccb3dd55b29`). `daemon_test` and `daemon_kept_property_test` pass.
- **A moved merge beside a write of its issue.** `TestAMovedMergeEndsBesideAWriteOfItsIssueAndTheWaiter` stays, and now moves the merged pull request with the head write of an `edited` event, since the pass that moved it before is gone. It passes three times in a row. The control takes both protections of that write away: it locks the credited issue before it reads which issues become ready, and it runs outside `InBackground`. Then both cases end in `deadlock detected (SQLSTATE 40P01)`.

Checks: `dispatch results --issue INFRA-10519`, at the head `817d9cc4b5823778c209df7a793eac9fdb05f125`.

## Contract change census

| Contract | Who uses it | What changes for them |
|---|---|---|
| `GET`, `PUT /api/v2/settings/delivery`, `GET /api/v1/settings/delivery`, and the refusal codes `DELIVERY_SETTINGS_ACCESS` and `DELIVERY_SETTINGS_INPUT` | the `dispatch` command and the web app up to the releases before #20209 (`@sjawhar/pi-envoy` 44.0.0 and older) | `config list` shows the refusal in the row `delivery`, and every other setting works. No page and no command of this repository calls the routes. |
| the setting `delivery` of `DISPATCH_SETTINGS` | `packages/contracts`, `packages/envoy-client`, and the fields of `packages/pi-legion/scripts/skill-scenarios` | gone here, with their tests |
| the event type `issue.deployed` | producer: the record, gone here. Readers: the web app's activity, the Legion daemon's intake, the row rules of `events` (`events_row_security_stamp`), and the view `events.issue_deploys` | Each reads a stored one as an event of an unknown type. The view keeps its branch, because the stored events stay. |
| rows of `deploys` with the source `delivery_run` | the routes of deploys, the results of a check, the view of deploys | The stored ones stay and are still read. Where a project is private, only a reader who sees every project sees them, once Dispatch applies its row rules to `deploys`. |
| `DISPATCH_DEPLOY_RECORDER_ROWS` | the operator | It now takes the program `delivery`. A server of the release before does not start with that value. |
| the value `deploy_run` of the label `part` of `envoy_dispatch_delivery_unapplied_total` | the operator. A code search of `theorem-labs/agent-infra` finds no dashboard, alert or query that names the series | gone here |
| the values `deployed-event` and `stored-attribution` of the label `step` of `envoy_dispatch_background_*` | the operator. A code search of `theorem-labs` finds neither value | They stay at zero, because nothing runs these steps any more. The two names go with the tables. |
| the channel `dispatch_delivery_settings` | the cache of the settings, gone here | The trigger still notifies it until the tables go. Nobody listens. |
| the eleven tables | the release before this one, during a roll, and the triggers of `issue_facts` and `issue_filings`, which write `delivery_changes_pending` until the tables go | no statement of this server |

**Searches.** In this repository, a search of each tracked file for the names of the eleven tables, the two routes, the setting, the event, the channel, the label's value and the deleted Go names. Outside the tests, only these still name a table, and no program of a deployment among them sends it a statement:

- the migrations, the row rules (`row_security_classes.go`, `row_security_relationships.go`), the indexes that go (`retired_indexes.go`), the names of migrations (`migrationid.go`) and the descriptions in `table_statements.txt`;
- the reset of the browser tests' database (`packages/dispatch/e2e/harness-postgres.ts`, `reset.ts`), which reads and empties all eleven until they go;
- texts: `background-loops.md`, which says that the server sends the tables no statement, the test data `standing_tables.txt`, and a patch of the move tool (`tools/moves/cmd/legion-carry/native_clock_compatibility.diff`).

Outside it, GitHub's code search over `theorem-labs` and `cybermonklabs` for the same names. Two files read one of them for Dispatch: `legion/key-fill.sh` and its test in `theorem-labs/agent-infra` name a step of #17696, which is not merged.

**Left for the change that deletes the tables** (task `drop-tables` of INFRA-10519):

- the texts beside the tables: the two `README.md` of `store` and `table_statements.txt`, and the two names in `BackgroundStepNames`;
- the branches for GitHub's rate limit in `owed_deliveries.go`;
- the parameters `$8` to `$10` of `insertHeadForAttribution`;
- the template `/actions/workflows/{workflow}` in `githubapp/request_counter.go`, which no request of Dispatch's GitHub client matches any more;
- `TestListWorkflowRunsAsksAgainWithinTheCallOnlyForGitHubsOwnTimeouts`, which the review found weak; it stays as it is here;
- the rows that tests still seed into the eleven tables, and each name of a table in the list above;
- the smaller repairs that the review names as its point 19, such as `delivery/windowed.go`, which has one caller left.

**Order of the rollout.** The release before this one has to carry #20229 and #20209, so that without saved settings nothing of it that still runs reads what this one stops writing. With saved settings, its reconcile still judges its own record, and can give a merged pull request back to its earlier issue, or to none, if somebody edited the title or body in the meantime. The changelog says how an operator prevents that. `DISPATCH_DEPLOY_RECORDER_ROWS` may name `delivery` only once every server runs this release, because the release before does not start with it. `legion-envoy-v93.1.0` and each release after it hold both, and production runs one of them (`legion-envoy-v102.2.0` by #21923). The tables go one release later, once production runs this one.
