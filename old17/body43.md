**Outcome:** Dispatch no longer serves 14 old `/api/v1` routes. Each answers `410 API_V1_ENDED`, and its `/api/v2` route stays as it is.

**Why:** the routes of `/api/v1` go one by one (INFRA-10470). No program in the code searched below calls one of these 14, and the web page calls their `/api/v2` routes.

**Change:**
- The handlers of the 14 routes and what only they used are gone. `GET /repositories/{owner}/{repo}/snippet` was one row for both versions, and that row is now for `/api/v2` alone.
- The file of each moves from `testdata/v1-routes/` to `testdata/v1-ended/`.
- The `410` names the new route of each of the 14, also where that has another path: a file in `packages/envoy/internal/dispatch/routes/v1/ended/` names it, seven for these routes. Six routes that ended earlier get such a file too, since their `410` said only that `GET /api/v2` lists every route: `GET /signins`, `POST /signins/{id}/revoke`, `POST /machine-logins/{id}/revoke`, `GET /search/coverage`, `GET /projects/{key}/related` and `GET /issues/{key}/legion`.
- Four refusal codes belong to `/api/v2` alone now, since no `/api/v1` route answers them: `AGENT_TOKEN_INPUT`, `TOKEN_SCOPES_INPUT`, `TOKEN_PROJECTS_INPUT` and `PROJECTS_REQUIRED`. Nothing answers `TOKEN_ID_INPUT`, so that code is gone, and the `/api/v2` document no longer lists it.
- Six of the 14 had a file in `testdata/owner-pool-routes/`, main's list of the routes that do not run on the request pool yet. Those files go, and `TestEachV1RouteNamesAServedSuccessor` no longer reads `Successor.None`, which only `GET /settings/architecture-sources` had.
- The Go tests, the browser tests and the recorder of the page's requests use the `/api/v2` addresses. `writer-refusals.sh` no longer checks the old `GET /users`.
- The `/api/v1` OpenAPI document loses the routes and the 18 schemas that no other route uses. The web page and `@legion/contracts` take those types from the `/api/v2` document.
- `GET /settings/architecture-sources` was the only route whose `Link` named another address for an answer with no row. That part of the successor rule goes with it.

**Four old routes are not in here**, since commands that are still in use call them: `GET /people/{login}/nodes`, `GET /settings/delivery`, `GET /settings/new-issue` and `GET /settings/project-default-assignees`. Several callers loop over the first with an older command, and the `dispatch api` of that command refuses every `/api/v2` path. Their end moves to #19546.

**The SQL that goes with three of them:**
- `GET /users`: `select email from people order by email`, with `signedInUsers`, `dispatchUser` and `listUsersResponse`. Nothing else called it. `GET /api/v2/users` keeps its own statement, which the web page reads.
- `GET /people`: `select name, email from people order by email`, with `listPeople`. The row type `core.DirectoryPerson` stays: the command bar's `GoingPeople` fills it from `GET /api/v2/users`.
- `GET /settings/architecture-sources`: the read of every project's sources, with `listArchitectureSources`. `querySources` stays for the sources of one project.
- No migration, table or column goes.

**Proven by:**
The head is `7035bd41b89a`, which has main `378f70814524` joined. The last column says why a run at another commit still counts.

| Run | What it tests | At | Result | Why it counts for the head |
| --- | --- | --- | --- | --- |
| `m48a` | both `go vet`, the type checks of the web page and of `envoy-client`, and the tests that the last join changed by hand | `7035bd41b89a` | **RESULT OPEN (m48a)** | it is the head |
| `m48b` to `m48i` | the targets of every other test file that main and this branch both changed; the whole sight walk; 22 targets of `tests/search`; the browser tests of GitHub lines and accounts; the three tests that ran out of time in `m46g` | `7035bd41b89a` | **RESULT OPEN (m48rest)** | it is the head |
| `m46c` | the four caller targets `caller_reads` 2, 4, 7 and 9, and `read_class_drive_test` | `f5eb1bb6055a` | 5 of 5 tests pass | carries |
| `m46w` | six parts of the sight walk, and `checks:settle_stops_test` | `f5eb1bb6055a` | 7 of 7 tests pass | carries |
| `m46t`, `m46v`, `m47g` | `tests/search`, 69 of its 83 targets; the 14 others are in `m48d` and `m48g` | `f5eb1bb6055a` | 67 of 69 targets pass; the two others are below | carries |
| `m46g` | small packages that import edited code, and the tests of `cmd/dispatch` that start the server and that this change edits | `f5eb1bb6055a` | 104 of 107 tests pass; the three others are below | carries |
| `m47g`, `m47h` | the API test packages with no edited file | `f5eb1bb6055a` | all 77 targets pass: 39 in `m47g`, 38 in `m47h` | carries |
| `m45n` | `first_commits` 2 and 6, three parts of the sight walk, `caller_reads_4_test`, `read_class_drive_test` | `2a5027a13d0d` | 6 of 7 tests pass; the other is below | carries |
| `m45a` | `tests/checks`, `tests/rest:rest_test`, the caller table, three type checks, the lint and both `go vet` | `2a5027a13d0d` | 51 of 54 tests pass; the three others are below | carries |
| `m45r` | the sight walk, `tests/sight:sight_test`, and tests in `routes`, `requests`, `asks` and `conversations` that main changed too | `2a5027a13d0d` | 16 of 27 tests pass; the 11 others are below | carries |
| `m45x` | the smaller packages with an edited file | `2a5027a13d0d` | 68 of 69 tests pass; the other is below | carries |
| `m43b` | `tests/routes`, 40 targets | `d0c51968931c` | 40 of 40 tests pass | carries |
| `m43s`, `m43s2` | `tests/search`, 25 targets | `d0c51968931c` | 25 of 25 tests pass: 21 in `m43s`, and the four that ran out of time there pass in `m43s2`, alone | carries |
| `m42a` | the files that the joins before the last changed by hand, the browser tests of GitHub lines and accounts, types, format, dead code, the changelog check | `d0c51968931c` | 51 of 52 tests pass; the other is below | carries |
| `m39h` | `tests/sight`, 35 targets | `c57127059262` | 36 of 36 tests pass | carries |
| `m39a` | 58 targets: access, requests, asks, rest, writes, issues, routes, GitHub, the OpenAPI checks | `c57127059262` | 146 of 148 tests pass; the two others are below | carries |

*Carries* means: since that commit, this branch changed by hand only what a later run in this table tests. `2a5027a13d0d` is a scratch commit that is not in this branch: `f5eb1bb6055a` and one commit more, which moved four marker files of the caller test and no code. The caller targets that it moved them between ran again at `f5eb1bb6055a`, in `m46c`. Main's own commits came in between, and a run that carries does not test those together with this change.

**The failures above:**
- Out of time, with no wrong answer: `caller_reads_9_test` in `m39a` and `m42a`; `caller_reads_4_test`, `read_class_drive_test` and `checks:settle_stops_test` in `m45a`; `first_commits_2_test` and the parts 1, 2, 3, 5, 6, 8, 9, 10 and 11 of the sight walk in `m45r`; `outbox_role_orders_messages_test`, `outbox_role_orders_ended_route_lost_test` and one of the 19 parts of `dispatch_twobuild_same_test` in `m46g`; `one_list_main_issues_test` and `cut_copies_answers_test` in `m46t` and `m47g`. Each shared 16 CPUs with many other heavy tests. **RESULT OPEN (later)**
- `tests/routes:first_commits_6_test`, in `m45r` and `m45n`: main's own failure. At main `cdfe8c97f2a1`, without this change, the same line fails: a stop that withdraws a message also marks `event_recipients_written`. #22157 repaired main. At the head: **RESULT OPEN (fc6)**.
- `tests/legion:legion_test`, part 2, in `m45x`: `TestASyncThatADeposedDaemonStartedAnswersNoOtherCaller` counted the mark that each sync writes on `architecture_sources` since #15120. #22215 repaired main. At the head: **RESULT OPEN (legion)**.
- `tests/rest:rest_test`, part 2, in `m39a`: main's own failure. `TestEachCodeKeepsItsRenderedBytes` missed three files of the `MILESTONE_*` codes, which main had added without them. #22014 repaired main. Since then it passes (`m45a`).

**What single tests hold:**
- Each of the 14 answers 410 with the exact words for its row, and so do the six routes that ended earlier: `TestAnAPIV1AddressNoRouteServesSaysWhereToGo`. Each file of `routes/v1/ended/` names a route that Dispatch serves: `TestEachFileOfAnEndedAPIV1RouteIsTold`.
- Control: without the file of `GET /people`, the first of these tests fails on `GET /api/v1/people` and on no other address (scratch commit `d40efcb09379`).
- A token that may only approve sends the secrets broker its person as the approver, for `approved` and for `denied` on `/api/v2`: `TestAnApproveOnlyTokenDecidesACredentialRequestAndDismissesNone`. Before, it checked this for the `/api/v1` addresses alone. Control, a server that names no approver (scratch commit `9324e013cacd`): 5 of 6 tests pass, only this test fails, and only on `/api/v2`.

**Not run here:** 55 targets of `cmd/dispatch`, 42 of `loadtest` and 24 of `cmd/cipherd`, counted at `c57127059262`. Their packages import code that this change edits. None of them holds an edited test file or calls one of the 14. `go_vet_linux` compiles them.

**Not proven:**
- That no new test or program on main calls one of the 14 by the time this lands. Three changes of tests did within a day (#21671, #17374 and #21877), and git reported no conflict for their Go lines. All ask `/api/v2` here. The search over main's added lines runs again right before the landing.
- `packages/envoy/cmd/dispatch/unreadable_rows_tester_e2e_test.go` and `packages/dispatch/e2e/acceptance/writer-refusals.sh` have no test target. The first is compiled and the syntax of the second is checked. Nobody ran either.
- Whether a program outside the repositories below still calls one of the 14.

## Contract change census

**Producer:** `packages/envoy/internal/dispatch/api`, one row for each route. Under `/api/v1`, each answers `410 API_V1_ENDED` now.

| Old route | The route that its 410 names | Readers found, all moved here |
| --- | --- | --- |
| `GET /credential-grants` | `GET /api/v2/credential-grants` | Go tests |
| `POST /credential-grants/{id}/revoke` | `DELETE /api/v2/credential-grants/{id}` | Go tests |
| `POST /credential-requests/machine-lookup` | `POST /api/v2/machine-login-lookups` | Go tests, a pattern in `e2e/stub/recording.ts` |
| `POST /credential-requests/{id}/deny` | `PUT /api/v2/credential-requests/{id}/state`, `denied`. It refuses `scopes` with 400, where the old route ignored them | Go tests, a pattern in `e2e/stub/recording.ts` |
| `POST /credential-requests/{id}/dismiss` | `PUT /api/v2/credential-requests/{id}/state`, `dismissed`. It refuses `scopes` with 400 too | Go tests |
| `GET /credentials/capabilities` | `GET /api/v2/settings/credential-broker` | Go tests |
| `GET /me/agent-tokens` | `GET /api/v2/me/agent-tokens`, a page | Go tests, `recordings-contract.test.ts` |
| `POST /me/agent-tokens` | `POST /api/v2/me/agent-tokens` | Go tests, a pattern in `e2e/stub/recording.ts` |
| `PATCH /me/agent-tokens/{id}` | `PATCH /api/v2/me/agent-tokens/{id}` | Go tests, `recordings-contract.test.ts` |
| `DELETE /me/agent-tokens/{id}` | `DELETE /api/v2/tokens/{id}` | Go tests |
| `GET /people` | `GET /api/v2/users`, a page with `login` in place of `email` | Go tests |
| `GET /users` | `GET /api/v2/users`, a page | Go tests, `writer-refusals.sh` |
| `GET /repositories/{owner}/{repo}/snippet` | `GET /api/v2/snippets`. The web page reads there since #21877, and the browser tests ask it. The Go tests moved here ask the route of the same path in `/api/v2`, which is to end later | Go tests, three browser test files and their two helpers |
| `GET /settings/architecture-sources` | `GET /api/v2/projects/{key}/architecture-sources`, the sources of one project. No route lists those of every project | Go tests |

Every `/api/v2` address in this table is served today. Most are to end later too: a file in `packages/envoy/internal/dispatch/routes/v2/going/` names what is to follow each of those.

**What the 410 says.** #21666 lets it name a route of `/api/v2`. Each of the 14 names the new route in the table. Seven have a route of the same path in `/api/v2`, and #21666 finds it. Two of those are to end as well, and the route that follows each is served already, so the 410 names that one: `DELETE /api/v2/tokens/{id}` and `GET /api/v2/snippets`. The other seven have a new route of another path, so each has a file in `packages/envoy/internal/dispatch/routes/v1/ended/` that names it, and the 410 reads that folder first. An old address that ends and whose new route has another path gets a file there. The six routes named above have theirs now. A file that names a route that Dispatch does not serve is not told to a caller, and `TestEachFileOfAnEndedAPIV1RouteIsTold` fails for it.
`TestAnAPIV1AddressNoRouteServesSaysWhereToGo` holds the exact words for each of the 14.

**Who reads that text:** a person or an agent who typed the address, through `dispatch api`. No program of this repository reads it: its words stand only in the code and the tests of `packages/envoy/internal/dispatch/routes`. Programs read the code `API_V1_ENDED`: the web page (`web/src/api/client.ts`) and the browser check of two builds (`e2e/two-builds-answers.ts`). A page gets another text, which tells it to reload.

**The searches**, each for the address as text (with any prefix or variable before it), as a list of its parts, and in the table of settings that `dispatch config` reads (`DISPATCH_SETTINGS`):
- this repository at `d8278861ef6b`, every tracked file (62,862 files), then what each later join of main brought, up to main `378f70814524`;
- theorem-labs/agent-infra at `76e8758cee04`, every tracked file (31,941 files);
- the dotfiles repository of one user at `7a3f2ef70a70`, every tracked file (1,066 files);
- theorem-labs/proof-evals at `1056ab9bd500`, every tracked file (8,837 files);
- the published npm package `pi-dispatch` 1.1.34.

No program in that code calls one of the 14. What still names them in this repository: their files in `testdata/v1-ended/`, seven of the thirteen files in `routes/v1/ended/`, `routes/v2/going-allowed.txt`, the 410 test, the table that answers a skill scenario's `/api/v2` reads from calls recorded under `/api/v1` (`packages/pi-legion/scripts/skill-scenarios/dispatch-v2-reads.ts`), one sample in `request-keys.test.ts`, and the record of a past capture (`packages/daemon/internal/intake/testdata/dispatch-readback/README`).

**What production's log shows:** eleven of the 14 had no request in the 24 hours before 2 January 2027, 03:38Z. Three had some. Each was written by hand with `dispatch api`; none of our programs makes these calls.

| Requests | Route | Who asked | When |
| --- | --- | --- | --- |
| 30 | `GET /repositories/{owner}/{repo}/snippet` | one agent | within 7 seconds, 1 January 20:45Z to 20:46Z |
| 8 | `GET /people` | 6 agents, one call at a time | over the day, the last on 1 January 23:19Z |
| 1 | `GET /users` | one caller | 2 January 01:12Z |

Such a call gets the 410 now.

**Who notices:**
- A page that has been open since before the update shows an error where it asks, until it is loaded again. The 410 tells a page to reload.
- Whoever calls one of the 14 with `dispatch api` gets the 410's text. It says to use the `/api/v2` route, and gives the command that installs the newest `dispatch`, since an older `dispatch api` refuses `/api/v2`.

**Rollout:** none. The build that ends these routes serves every `/api/v2` route in the first table.

## Verification

Checks: `dispatch results --issue INFRA-10470` at 7035bd41b89ad22e11e6d245877b32d47bd5c5f6
