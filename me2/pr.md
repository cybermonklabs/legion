**Outcome:** The `dispatch` command asks who its credential acts for at `GET /api/v2/me`, and it lists, sets and removes the spec sources of a project at `/api/v2/projects/{key}/spec-sources`. It sends no request to an `/api/v1` address of INFRA-10470 any more.

**Why:** In the 40 minutes before 00:34Z on 2 January 2027, Dispatch answered 7,604 calls of `GET /api/v1/whoami`, from 21 builds of the command, and the newest build still sent it. Each new session keeps the old address in use, so the address can go only after builds without the call have replaced the others.

**Change:** This pull request holds both halves of #19177, on the main of today. Replaces #19177.

- **Who the credential acts for.** `whoami()` in `packages/envoy-client/src/dispatch-http.ts` reads `GET /api/v2/me`. The commands take their facts from that answer: `dispatch whoami`, `dispatch inbox`, each read that a token's cut holds to a past time, and each command that recognises a dashboard link by the origins of Dispatch.
- **The spec sources.** `dispatch spec-source` reads every page of `GET /api/v2/projects/{key}/spec-sources`. `dispatch config` gets, sets and removes `spec-sources` on the routes of `/api/v2` too, because `packages/contracts/src/dispatch-api-core.ts` names them there.
- **What the command prints changes in two cases**, both of the spec sources:
  - For a project that does not exist, `dispatch spec-source` and `dispatch config` of `spec-sources` print `PROJECT_NOT_FOUND: project not found`. Before, it was `NOT_FOUND: not found`, and for `dispatch config unset` `SOURCE_NOT_FOUND`.
  - `dispatch config set` of a source to the branch that it has already writes nothing on `/api/v2`. The command then prints the `updated_at` of the last real change and no event id. On `/api/v1` the same call wrote again, with a new time and an event.
- **The session hook of Claude Code.** `packages/claude-envoy/hooks/session-hook.ts` signs a proof for `/api/v2/me` in place of `/api/v1/whoami`. It sends no request to either.
- **The replay of recorded runs.** A recording of a skill scenario keeps its answer of `GET /api/v1/whoami`, and the replay answers `GET /api/v2/me` from it. It now also hands on `origins` and `project_lost`, and gives null where the recording has no `scopes`.
- **Tests, acceptance scripts and documents that now ask `/api/v2/me`:** 4 files in `scripts/e2e`, 9 in `packages/dispatch/e2e`, two pages of the documents and the README of `envoy-client`. The live tests of the daemon stay on the old address, as the census says.
- **Two tests go** from `dispatch-execute.test.ts`: "dispatch_whoami reads an omitted session as an older Dispatch, not as none" and "dispatch_whoami tells a service-only caller of a Dispatch that answers no sign_in_required its writes need a sign-in". Each gave the command an answer without `session` or `sign_in_required`. `GET /api/v2/me` always has both.
- **No Go file, route or schema changes.** Dispatch still serves `GET /api/v1/whoami` and the spec-source routes of `/api/v1`.

**Proven by:**

- **Who the caller is, the same output byte for byte.** Dispatch's own handlers answered 42 callers at both addresses. Main's program printed from the old answer and the new one from the new: 9 command lines for each caller, 576 runs, and none differs. Among the callers are a person's sign-in, a person's tokens, a session's token with and without an owner, a job's, the daemon's, a read-only one, one with a cut, and tokens held to one project or that lost it. 36 of the 42 get an answer; the other 6 get the same refusal at both addresses. None of the 42 persons has a capital letter outside A to Z, which the server leaves as it is; "dispatch_whoami names an agent's person as the server writes it" in `dispatch-execute.test.ts` holds that case.
- **Control:** with one member of the new answer altered, the output differs: for `person`, `session`, `project_lost`, `scopes`, `cut` and `origins` with each of the 36 callers, for `project` with 30, `service` with 13 and `sign_in_required` with 11. `project_scope` is not printed; `dispatch-execute.test.ts` holds it in the details of the tool.
- **The spec sources:** 17 runs in the same way. The lists, a blank branch, a repository that the app cannot read and the removal of an absent source print the same. Besides the two cases under Change, nothing differs but the event number, the time and the branch of writes that were made one after the other on one server.
- **A Dispatch without `GET /api/v2/me`:** `dispatch whoami`, `inbox` and `read` say after four tries what `dispatch limits` says without its route: "The Dispatch process that answered does not offer this action yet, because a new release of Dispatch is in progress. Try again in one minute."
- **No call to an `/api/v1` address of INFRA-10470:** none in those runs. The commands of them still ask `/api/v1` for an issue's events, coverage and results, and for open asks, which are not of this issue. A search of `packages/envoy-client/src` finds none either. The `/api/v1` patterns in `dispatch-commands/api.ts` recognise an address that somebody typed in `dispatch api`, and send nothing of their own.
- `GET /api/v2/me holds every member of the recorded whoami answer` in `dispatch-v2.test.ts`: three recorded answers through the replay.
- `spec-source prints each of 201 sources once` in `dispatch-command-execute.test.ts`: a list of more than one page.

**Not proven:**

- No run against the Dispatch of production. Both routes are in the release that production runs (102.2.0), and up to this commit they differ only in how the code declares their refusals.
- A read-only token with the name of a job and a cut. Dispatch refuses a job's own token with a cut, at both addresses alike; a cut stands only on a token that is narrowed to reading. The comparison has one of those, of a session with an owner.
- The output of `dispatch config set` for a new source, compared. The recording has the old answer of that case and not the new one.

## Contract change census

No route, type, status or refusal of Dispatch changes. What changes is which route each program asks.

Who reads the answer about the caller, all in `packages/envoy-client/src`:

|Reader|What it takes|
|---|---|
|`dispatch-commands/session.ts`, `dispatch whoami`|Each member but `admin`, `member_kind` and `origins`|
|`dispatch-commands/as-of.ts`, each read that can be held to a past time, `dispatch inbox` included. It asks only where the token may carry a past time (#22206).|`cut`|
|`dispatch-commands/check.ts`, a `--ref` that is a dashboard link|`origins`|

Who reads or writes the spec sources:

|Reader or writer|Route|
|---|---|
|`dispatch-commands/spec-source.ts`, `dispatch spec-source list`|`GET` of the list, every page|
|`dispatch config get`, `set` and `unset` of `spec-sources`, by the table in `dispatch-api-core.ts`|`GET` of the list, `PUT` and `DELETE` of one source|

No other program asks a spec-source route: not the Dashboard, the daemon, a plugin or a script. (`fetch-spec-sources.ts` of the skill scenarios reads documents of issues.)

Who else names `GET /api/v1/whoami`:

|Where|What happens|
|---|---|
|Go outside tests|No program sends it. Dispatch serves it, and its refusals and comments name it.|
|Go tests and rigs under `packages/envoy` and `packages/daemon`|Stay: they test the address that Dispatch still serves.|
|Two of them, `issue_create_production_kind_live_test.go` and `issue_create_scope_live_test.go` in `packages/daemon/internal/daemon`, have a session run `dispatch api --path /api/v1/whoami`|Stay until whoami is deleted.|
|`packages/dispatch/web`|The Dashboard does not ask it. Four test files have it as a made-up path.|
|`packages/cipher-client/src/__tests__/person-route.test.ts`|Stays: a made-up address in a proof.|
|`packages/pi-legion/scripts/skill-scenarios`|Stays in the recordings, and in what the replay reads from them.|
|`skills`, `plugins`|None names it.|

What the release needs:

- **The release starts by itself.** A `refactor` title gives a patch release. The changed files are in the release paths of `pi-envoy`, `pi-dispatch`, `pi-legion`, `claude-envoy`, `codex-envoy`, `claude-code-dispatch` and `codex-dispatch`, and of `legion-envoy` by `packages/contracts`. `legion` has none of them, so this change alone starts no `legion-v` release.
- **A changelog fragment** is in `packages/pi-envoy`, `packages/claude-envoy` and `plugins/pi-dispatch`.
- **Dispatch first.** The new command needs a Dispatch that serves both routes: `legion-envoy-v79.0.0` or later. Production runs 102.2.0.
- **When a pod has it.** The Release Packages run of the merge publishes a worker image tagged `sha-<first 12 digits of the merge commit>`. A deployment has the command in new pods once `runtime.kubernetes.image` in its `legion.yaml` names the digest of that image and its daemon is restarted. A pod that runs keeps its image until it is replaced.

## Verification

Checks: `dispatch results --issue INFRA-10470` at `5ac3edac70451cf1221901f1f3fbb5cb651053ad`.

`5ac3edac7045` joins `f894f595e5bd` with main `be922da58872`. Two files had a conflict, and only they differ from a plain merge: the type imports of `dispatch-http.ts`, which keep `SpecSource` and `StepTask`, and the constants at the head of `dispatch-api.test.ts`, where those of #22440 now stand before ours. The lines that this pull request adds and removes are the same before and after the join. Main brought no new caller of `GET /api/v1/whoami` or of the spec sources.

At this head ran the targets of the files that both sides changed (me2/a1j, me2/a1k and me2/a1m). The passes of `bun_test_dispatch_subcommands`, `bun_test_dispatch_cli` and `bun_test` of `envoy-client`, and of the type check of `pi-envoy`, are from `f894f595e5bd` and did not run again, because the lines of this pull request did not change. No target here runs `graph-store.sh`, which both sides changed too: `acceptance_sign_in_files_test` of `packages/dispatch` takes it as an input, but does not name it. A person runs that script against a Dispatch.

`f894f595e5bd` joins `fe919846769d` with main `29e322df4b52`. Main had changed who asks for the caller (#22206: a read asks only where its token may carry a past time), and this join sends that one question to `GET /api/v2/me`. Four files differ from a plain merge: `as-of.ts`, its stand-in server, `dispatch-as-of.test.ts` and `ARCHITECTURE.md` of `envoy-client`.

|Run|Commit|Targets|Result|
|---|---|---|---|
|Before the join with main|`448b102b6f8a`|108: the Bun tests of `envoy-client`, `claude-envoy`, `pi-envoy` and `contracts` that use the changed code, those of `pi-legion` with the replay, type checks, lints, the changelog check and the scripts that moved|105 of 108 pass. The other three are below.|
|The pairs of the comparison|`0e0bd266af53`, the same piece with two tests that print what both addresses answer|`api/tests/access` and `api/tests/checks`|Both tests printed all their pairs. They end red on purpose, so that their logs are kept.|
|The piece on main (me2/a1d)|`dc5e51620ceb`|15: the three targets below, the targets of `dispatch-execute.test.ts`, the type checks, the replay, the lint of `envoy-client` and the changelog check|15 of 15 pass|
|The head but for one recorded line (me2/a1e)|`69a93cd1ec99`|7: the Bun tests, the type checks and the lint that the last commit touches, in `envoy-client` and `contracts`|6 of 7 pass. `bun_test_dispatch` failed at one line of `fixtures/command-surface.json`, the recorded output of `dispatch whoami`: the stand-in now names a scope, and the command prints it.|
|Before the second join with main (me2/a1f)|`5a6c712a54e2`|2: `bun_test_dispatch` and the lint of `envoy-client`, with that line recorded anew|2 of 2 pass|
|Before the third join with main (me2/a1g)|`fe919846769dc18330245abf30d5e91ab706222a`|8: `bun_test_dispatch`, `bun_test_dispatch_io`, the type check and the lint of `envoy-client`, the type checks of `claude-envoy`, `pi-envoy` and `pi-legion`, and the replay|8 of 8 pass|
|Before the fourth join with main (me2/a1h)|`f894f595e5bd84570a0ec177bf44d9510c92ba34`|5: `bun_test_dispatch`, the type check and the lint of `envoy-client`, the type checks of `claude-envoy` and `pi-envoy`|5 of 5 pass|
|Before the fourth join with main (me2/a1i)|`f894f595e5bd84570a0ec177bf44d9510c92ba34`|4 of `envoy-client`: `bun_test_dispatch_subcommands`, `bun_test_dispatch_cli`, `bun_test_dispatch_io` and `bun_test`, for the tests of a cut and of the Inbox that `bun_test_dispatch` does not hold|4 of 4 pass|
|Head, joined with main (me2/a1j)|`5ac3edac70451cf1221901f1f3fbb5cb651053ad`|4 of `envoy-client`: `bun_test_dispatch`, `bun_test_dispatch_io`, the type check and the lint|4 of 4 pass|
|Head (me2/a1k)|`5ac3edac70451cf1221901f1f3fbb5cb651053ad`|10: in `claude-envoy` the two targets of `codex-dispatch-tool.test.ts`, `bun_test_codex_shared`, `bun_test_channel` and the type check; in `contracts` `bun_test` and the type check; in `pi-legion` `bun_test`, the replay and the type check|9 of 10 pass. `bun_test` of `pi-legion` failed in one test, "the reads the skills name are answered from the addresses a recording holds": the stand-in did not answer `GET /api/v2/me/answers`, a read that no line of this pull request touches. The recorded rows have no `labels`, which #22032 made required in `MyAnswerRow` of `/api/v2`, so the replay refuses its own answer. #22642 repairs it. main be922da58872: <result>|
|Head (me2/a1m)|`5ac3edac70451cf1221901f1f3fbb5cb651053ad`|1: `bun_test_dispatch_config_cli` of `envoy-client`|1 of 1 passes|

- `claude-envoy:bun_test_codex` ran out of its time, and it also had a real fault: one stand-in server of `codex-dispatch-tool.test.ts` still gave the answer of the old address, so the rows "the hook and the tool agree" failed where the credential signs. `dc5e51620ceb` repairs that stand-in.
- `pi-envoy:bun_test_envoy` and `envoy-client:bun_test_issue_blocker` ran out of their time beside the other 106. Run with fewer targets beside them, both pass at the same commit (me2/a1c).
- All three pass at `dc5e51620ceb`.

`dc5e51620ceb` is the piece of `448b102b6f8a` joined with main at `48feaa14f019`, with that repair and the text of the changelog fragments. The join had one conflict, an import line of `dispatch-execute.test.ts`. The next commit, `5a6c712a54e2`, changes how `dispatch whoami` prints the name of an agent's person and four stand-ins of tests, which now answer as Dispatch does, and it removes a type without a reader.

`fe919846769d` joins that commit with main at `fcb281e9559d`. Two files had a conflict: the type imports of `dispatch-http.ts`, and the table of `dispatch-as-of-calls.test.ts`, where each side had moved a different read to `/api/v2`. In the other 16 files that both sides changed, `fe919846769d` differs from that main only in the lines of this pull request. Main brought no new caller of `GET /api/v1/whoami` or of the spec sources.
