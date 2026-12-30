# Held-role native Codex resume fixture

`host-records-codex-role-resume.ts` exports `codexLoadedRoleResume(scenarios: CodexScenarios, dir: string): Promise<void>`.
This is source-only work for the third repair probe in [approved spec50](dispatch://INFRA-8612/spec@v50), Verification42 and the [approved resume amendment](dispatch://INFRA-8612/comment/75bdfc95-e264-4c41-bf08-d14dd10d11be).
The [in-force decision](dispatch://INFRA-8612/comment/0d29a36b-a1a3-45dc-a8d1-f58f0a69e99b) is recorded in `spec50-approved-source.json`.
The [approved retained-SOURCE setup](dispatch://INFRA-8612/comment/de899979-0ae6-42ff-b8a8-aaa7c1102b70) adds one native `/fork` with an unprompted child before the preparatory `/resume LEFT`.

No fixture execution, build, type check, lint, host, CI job or test ran for this fixture.
There is no runtime pass or final D pass.
The parent owns integration, runner qualification, independent review and the host run after the actual duplicate repair.

## Integration contract

Copy this module beside the existing host-records helpers in the composed driver's `scripts/e2e/lib`.
Register `handled/loaded-role-resume` with host `codex`, placement `["local"]` and the file store.
Add the corresponding `CodexScenarios.run` case calling `await codexLoadedRoleResume(this, dir)`.
Do not add a base product, product mutation, proof patch, hook injection or pod layout.
`HOST_RECORDS_CODEX_LAYOUT_FILE` must be unset.

The parent must export these existing declarations without changing their behavior:

| Module | Required exports |
| --- | --- |
| `host-records-codex-fork-topics.ts` | `nativeFork`, `nativeResume`, `ownFollows` |
| `host-records-codex-role-new.ts` | type `Message`, `find`, `engineOf`, `stopped` |
| `host-records-codex-pod.ts` | `AFTER_THE_RUN_SECS`, `unloadThreadsAfter`, `isQueued`, `QUEUE_LOOK_MS`, `shownOnce`, `threadsThatShow` |

`nativeFork` keeps its existing behavior: type native `/fork`, observe its lineage-backed child rollout, set `host.thread` to that child and compare the Codex PID/start.
The fixture sends no prompt to the child and never waits for child tools.
`nativeResume` keeps its existing optional callbacks: `(host, thread, anchor, leaving, beforePrompt?, afterPrompt?) => Promise<void>`.
It types actual native `/resume <thread>` in the existing terminal, verifies the source anchor replaced the leaving anchor, and calls `beforePrompt` before its human prompt.
It then sends its unique `HOST-RECORDS-after-native-resume-` prompt, waits for that whole prompt turn to end, calls `afterPrompt(prompt)`, awaits registration, and compares PID/start.
If the prompt was shown but the wait for its turn end failed, the helper calls `afterPrompt(prompt)` and then rethrows.
The fixture uses that callback and prompt marker to qualify the cut before judging adoption or registration as product behavior.
It therefore judges adoption after the first prompt turn, and cannot tell adoption at the prompt from adoption later in that turn.
Other helper callers keep their behavior; the wire script only exports the existing helpers.
It does not use `host.resume()`, kill/relaunch or a manually edited session identity to perform the switch.

`find` and its `Message` type are the exact role-new helpers, not a new record matcher.
Its result must retain `waiting`, `queued`, `attempts`, `runs`, `inQueue`, `rows` and listener `frames` with answers.
The existing `engineOf` rejects pod session environment names on both Codex and its plugins.
`stopped` compares both queue PID and process start time and requires process state `T`.
`AFTER_THE_RUN_SECS` sets the existing idle-unload delay to 3,600 seconds.
That delay does not prevent native `/resume` from replacing a loaded thread for a settings mismatch.
The independent server and SessionStart guards below decide whether SOURCE was actually retained.
The queue-run limit remains the product's existing 30,000 milliseconds.

Use the host helper with native declared-hook approval from `resume-probe-host-records-codex-host.ts`.
Its installer must compare the installed hook declarations with `hooks/list`, approve their actual current hashes through Codex `config/batchWrite`, and confirm the same hashes remain trusted and enabled.
The fixture requires `declared-hook-bindings.jsonl` and complete native approval of every installed declaration, including startup hooks.
An untrusted, disabled or unbound installed declaration refuses either arm.
The ready note records `promptHookDeclared` without requiring it: the exact pre-resume-repair parent has no prompt hook and must reach the measured switch.
Missing SOURCE adoption after the qualified prompt is a product failure even when the candidate itself declares no prompt hook.
The binding artifact records declaration and referenced bundle hashes; the fixture does not write a replacement declaration or invoke a hook itself.
The host's existing `awaitRegistered` verifies the served executable hash and no-daemon mode.
The fixture separately requires reported Codex `0.171.0`.

The function follows `codexLoadedNewResume`'s lifecycle: `finally { await endHost(host, failed); }` saves the final capture and kills the host.
The enclosing runner must still call `CodexScenarios.close()` to dispose the registered host, stop its queue watcher and remove its owned temporary home, and `stop()` to stop the model server.
The fixture does not call `dispose()` early, which would remove the home before enclosing evidence collection.

Suggested runner selection after qualification:

```sh
bash scripts/e2e/host-records-relay.sh --host codex --case handled --schedule loaded-role-resume --evidence-dir <new-directory>
```

## Setup and route distinction

LEFT is the initial native thread, and SOURCE is the later thread that the measured `/resume` will load.
Only LEFT follows a unique team topic, and LEFT claims a unique real role through `claimedRole` and the model's `envoy_role_set` call while its real tool server owns the session.
LEFT then handles one unique direct screen anchor.
Native `/new` creates SOURCE with its real first prompt in the same Codex process.
The role must automatically move to SOURCE, both at the listener and in the plugin's saved role file.
SOURCE handles its unique real direct anchor without calling the source thread's standby Envoy tools.
That handled message is the retained-source baseline.
SOURCE must have its own empty topic list.

While SOURCE is still current, native `/fork` creates a genuine reference-backed child and retains SOURCE's TUI subscription.
The child remains unprompted.
Immediately after the fork, and again just before leaving it, the fixture requires no child human-prompt row, no child per-thread session record, no child follow-change rows or topics, and no child role file.
The legacy `codex-sessions/<CodexPID>.json` must still name SOURCE.
A real listener read must still name SOURCE as role holder.
The child cannot become an unmeasured plugin identity or move the role before the cut.

An unmeasured native `/resume LEFT` with a real human prompt returns to the original LEFT thread ID.
LEFT was not retained by a fork and may cold-reload during this preparation.
That is intentional: preparation must not require the very held-thread resume repair that the exact-parent arm is meant to lack.
The actual role and saved role must move back to LEFT, and LEFT must restore its own topic at both the record and listener.
Only after that does the fixture establish one handled LEFT baseline for each topic, role and direct route, in that order.
The final direct baseline is the latest unique shown LEFT anchor.
The earlier LEFT anchor is retained as an additional no-move baseline.

After `/new`, exactly one plugin server must be new, and every original LEFT plugin server must still be alive with the same PID/start.
The new server is the retained SOURCE witness.
The fixture saves SOURCE's rollout paths, byte floors and nonempty native hook-context rows before its initial human prompt.
SOURCE's server must survive setup, every measured cut look, both primary row checks and the final completion observation with the same PID/start.
From the ready-before-freezing snapshot onward, no additional plugin server may appear.
SOURCE's rollout paths must remain unchanged and their byte sizes must not shrink.

Before freezing, the fixture reads numeric entries from `codex-servers/<CodexPID>/`, filters them by live PID/start and selects the lowest live sequence.
That entry must match SOURCE's original server PID/start and must have no stopping marker.
The same entry is required at each cut observation and after the measured prompt.
The stopped LEFT queue child's actual parent must be that original SOURCE owner.
After the measured prompt, `codex-sessions/<CodexPID>.json` must name SOURCE while the owner entry remains unchanged.
This connects the retained SOURCE server to the actual legacy runtime, not merely to a process that happened to start near `/new`.

At each loaded-source observation, a later hook row fails qualification if it starts at or beyond its saved file's byte floor and contains any complete initial startup-context text.
The row predicate is `route === "hook" && start >= savedFloor && startupContext.some(context => text.includes(context.text))`.
A new rollout path uses floor zero and is separately refused.
This catches SessionStart text repeated before the resumed human prompt even when Codex keeps its PID and reuses SOURCE's rollout file.
The same check runs after the prompt because cold-resume SessionStart context can remain pending until that first turn.
`loaded-source-qualification` records the observed server identities, rollout sizes and offending row offsets/ordinals before any refusal.
Only after these checks and the unique human-prompt check does the fixture record `held-source-first-prompt-qualified`.

A dead or replaced SOURCE server, an additional plugin server, replaced/truncated rollout or repeated startup context is a `Refusal`.
Delivery through such a reload earns no held-thread repair credit, even if all mail arrives once.
The listener's actual role holder, saved LEFT role, source and LEFT own follow records, same Codex PID/start, native hook approval artifact and setup capture are also obtained before the freeze.
The fixture never writes a host record, inbox entry, role record, follow record or session binding.
It adds no pending mail addressed to SOURCE, so source-own pending mail cannot substitute for moved LEFT mail.

This setup exercises one role-bearing `/new`, one native `/fork` with no child prompt, and one preparatory native `/resume` before the measured resume.
Preparation failures refuse this probe.
The parent may run it only after the duplicate-message repair and independent source review.
The measured claim is limited to a SOURCE whose TUI subscription was retained by the native fork.
It does not prove that plain navigation keeps an idle, unsubscribed SOURCE loaded.
A passing cold `loaded-new-resume` diagnostic supplies no held-thread repair credit.
SOURCE must not unload or reload; no direct hook call, record edit or relaunch may substitute for the measured `/resume`.

## Actual stopped-queue cut

`QueueWatch.freezeNext = 1` stops the next real native `codex queue` child of the plugin for a direct message to LEFT.
The direct message must have one saved LEFT attempt, one observed run with that exact PID, no Codex queue row, no rollout row and no model request containing its words.
The same process must still be stopped under the same plugin at every cut observation.

While that run is stopped, the fixture sends additional topic, role and direct messages to LEFT, not SOURCE.
The topic post uses LEFT's unique followed subject.
Direct mail uses LEFT's direct subject.
The role publish uses the real claimed role, whose delivered frame has `Envoy-Subject: notifications.agent.LEFT` and whose envelope `topic` is `notifications.role.<role>`.
The fixture checks those two role-route facts separately rather than expecting a role subject in `Envoy-Subject`.
Each original frame must name LEFT and its expected actual subject.
The plugin must answer `received` for every original frame.

After a two-second observation, each later message must still have no waiting or queued file, no saved attempt, no queue process, no Codex queue row, no eligible rollout row and no model request containing its words.
Before the human prompt, no pending-message frame may have `done` or `nak`; either one refuses, because the mail was not held at the switch.
After the switch, the cut checks no longer judge `done` or `nak`.
A held message that the plugin answers `done` and never shows is lost mail, so it must reach the final row check and fail there, not refuse here.
The cut looks still record every answer.
This is evidence that the additional messages remain with the plugin, rather than already being in Codex or merely still waiting in the listener.

The complete cut is required before typing `/resume`, immediately before its human prompt, in the helper's callback after the prompt turn, and after SOURCE registration.
The callback requires the original SOURCE owner and loaded-thread guards, the same stopped queue child, the unchanged 30-second bound, the full held-mail checks and one actual SOURCE human-prompt row.
Only then is the measured prompt qualified.
The callback next asserts that the legacy session record names SOURCE.
The measured `nativeResume` call is not wrapped in `asSetup`.
A missing SOURCE adoption after that qualified prompt while SOURCE remains held under the same owner is a product failure.
After adoption, only a `DeadlineError` from the `Codex plugin registration for SOURCE` wait counts as a product registration failure; deadlines for the process, NATS monitor or registry bucket refuse instead.
The failure note records the observed prompt, session record and original error.
A helper failure before a qualified prompt, an unrelated helper failure after successful adoption, a reload or owner change still refuses.

The fixture judges actual role movement separately, after the qualified prompt, SOURCE session record and SOURCE registration:

1. Fewer than 3 seconds remaining in the unchanged 30-second cut refuses; that is too short to judge.
2. Otherwise the role deadline is at most 10 seconds, shortened when necessary to leave 1 second for the final cut recheck. The poll requires both the listener holder and SOURCE's saved role file to name the role. A 404 means no holder yet. A listener that never answers, or fails before the deadline, refuses.
3. Once the listener has answered, any failed role read at or after the role deadline, not only an aborted one, keeps the last answer rather than turning missing role movement into a transport refusal. If either role observation is still missing at that deadline, the fixture rechecks the complete cut, original owner PID/start and no-repeated-SessionStart guards. When those checks hold, it reports a product failure naming role movement and the missing saved file/holder evidence.
4. If the cut expires first, SOURCE reloads or the owner changes, the observation refuses instead. The fixture never extends the 30-second cut.

The same original Codex PID/start must serve LEFT, SOURCE, the unprompted child and resumed SOURCE.
A missing, continued, replaced or timed-out queue process, an elapsed 30-second window, or pending mail that already has a file, attempt, queue row, rollout row or model request at a required cut observation makes that observation a `Refusal`, not a pass.
A `done` or `nak` refuses only before the human prompt.
Expiration after the observed prompt does not retroactively erase a previously qualified adoption failure.
The driver does not continue or kill the queue child to create success; the product's unchanged queue-run timeout eventually releases the lane.

## Primary result without replay

After the valid cut, fresh role mail must show once in SOURCE.
Every pending message must show in SOURCE after its recorded human prompt, never in LEFT or any other thread.
The fixture checks the real eligible rollout rows across every thread, not terminal text echoes or the test's source code.
It also counts literal occurrences of each unique message marker within those rows, so one hook row holding two copies cannot pass the exact-once check.

The topic post is the decisive plugin-held-move witness.
The source must retain an empty own saved topic list and must not follow LEFT's topic at the listener.
There must be no source-addressed listener frame for that topic post, both at initial arrival and at final settlement.
Its arrival therefore cannot be explained by subscribing the source to LEFT's topic.
Direct and role listener copies alone could hide a missing plugin move.

The fixture waits up to 60 seconds for source-addressed native listener copies of the unread direct and role messages, including the stopped direct run's message.
It requires an observed answered copy for each before granting copy-path coverage; a missing copy refuses this strict probe rather than claiming that an unexercised copy route did not duplicate.
It then allows up to 180 seconds for every observed SOURCE copy of the pending direct, role and stopped-run messages to settle, the last SOURCE copy of each to answer `done`, and the queues to clear.
An earlier SOURCE copy may settle with `nak` only after its own `refused:startup_deferral`; any other `nak` on those copies fails.
These frame checks do not cover the topic post, which must have no SOURCE frame, or the fresh role mail, which is judged by its row, its marker count and the role holder.
The fixture does not require `done` on LEFT's original topic frame.
A correct switch can answer that frame `received`, `refused:switch`, `nak`, as recorded in `ev-d9564-early-rows/tester-new-thread-role/evidence/handled-new-thread-role-held/relay.jsonl` for a `/new` role switch.
The exact 69d9 source's `finishClosedHandoff` (`envoy-channel-server.ts:3018-3035`) gives the frame back with the switch refusal when no close-reply callback is installed.
Requiring `done` there would fail a correct product, and nothing else in the fixture supplies a SOURCE topic frame to judge.
The topic post is judged by its one SOURCE row.
Every pending message still needs exactly one displayed row and marker occurrence.
Each copy must use SOURCE's actual direct subject; direct envelope topics name SOURCE, and role envelope topics still name the claimed role.
After idle, two existing ten-second queue observation intervals and idle again, each pending message must have exactly one row and one marker occurrence globally.
There is no replay anywhere in this fixture.

The retained source message must remain exactly once in SOURCE.
Every already-handled LEFT baseline must remain exactly once in LEFT, with no copied or moved row in SOURCE.
Fresh role mail must still have exactly one SOURCE row and one marker occurrence, and the listener's actual role holder must still be SOURCE.
The retained source message and each handled LEFT baseline also require one marker occurrence, not only one row.
`role-resume.jsonl` records setup, all cut looks, the prompt location, route frames, model observations and the no-replay result.
The existing native-resume helper also records its own terminal and registration evidence in `fork-topics.jsonl` and captures.

## Duplicate-path assertion and interpretation

The intended sensitivity to the reported duplicate69d9 path is the final exact-one-row-and-occurrence assertion:

> The resumed source showed pending mail more than once

It runs only after pending mail has arrived through the required routes, native listener copies have been observed and settled, and the extra queue observation interval has ended.
If the plugin-held direct or role input and the listener's source copy both produce rows, the count exceeds one even when both rows are in SOURCE.
If both copies share one hook-context row, their marker occurrence count exceeds one instead.
The earlier zero-LEFT assertion catches an old-thread delivery separately.
The no-source-topic-frame assertion prevents listener subscription from being mistaken for a plugin move.
The retained-message and handled-baseline assertions catch a switch that discards the source's history or moves previously handled LEFT mail along with the unread messages.
These are intended source-level failure sensitivities, not an observed failure or pass on69d9 or on the later repair.

## Exact69d9 setup and handover evidence

The setup was traced against product `69d9ef35ecc3aa0529586c9cc6156883116324de`, bound by `resume69d9-product-source/binding.json`.
This is source evidence, not a run of this fixture or proof of the later repair.

- `codex-session-record.ts:478-480,539-544,594-601` classifies only `agents` and `app-server` subcommands as shared.
  The actual existing no-daemon launch artifact names only `[codex, --no-daemon]`, so this probe uses the legacy path rather than shared per-thread tool forwarding.
- `codex-server.ts:847-857,885-939` forwards tools only on the shared branch; a non-owning legacy server has no `legacy` runtime and reports the standby note.
  Keeping the original SOURCE loaded and trying to follow or claim through the new LEFT tools was therefore an invalid setup.
  The initial-LEFT sequence avoids standby-tool calls.
  The preparatory LEFT cold reload can end its original owner server, so before freezing the fixture must prove that the surviving SOURCE server has become the lowest-sequence live owner.
- `envoy-channel-server.ts:4017-4074` adopts a real handoff by deregistering the previous session, clearing user topics for a nonfork, changing the identity and recording the role transfer source.
  `restoreRole` at `3870-3905` claims from the prior saved session and then writes the new saved role file.
  The setup observes each automatic role transition and its real handled direct messages before freezing.
- The listener's exact `role_handover.go:316-334` pauses an earlier handover while its previous session is live.
  Thus the setup LEFT-to-SOURCE handover cannot take later LEFT mail while restored LEFT is live.
  The measured resume deregisters LEFT, making that handover eligible again.
- `role_takeover.go:432-469,485-503` also pauses while the previous session holds the role and resets the scan position when it is live again.
  `role_takeover.go:513-641` retains an unfinished handover for later mail until its lifetime ends; the initial setup handover is not a one-shot copy that permanently finishes after its first empty scan.
  `role_handover.go:462-474` forwards direct mail onto SOURCE's actual direct subject with the same event ID.
  These rules let the probe retain natural listener-copy coverage after the preparatory round trip.
- `envoy-channel-server.ts:3005-3006,3341-3365,4059-4064` closes LEFT's relay with a switch refusal after changing identity.
  Before the first prompt, settlement still refuses the cut; after the switch these replies remain evidence for the final row and frame oracles rather than a setup-refusal trigger.

The preparatory round trip creates handover records in both directions.
While SOURCE is live during the measured result, the source-to-LEFT handover is paused by the same live-session fence.
The primary assertions still require LEFT's later direct and role mail to arrive only at SOURCE and its already-handled baselines to remain only at LEFT.

## Pinned Codex source and reload risk

The [release tag reference](https://api.github.com/repos/openai/codex/git/ref/tags/rust-v0.171.0) names annotated tag `295eca93394bb83a6ec8e0841033f3997f97fcbd`.
The [tag object](https://api.github.com/repos/openai/codex/git/tags/295eca93394bb83a6ec8e0841033f3997f97fcbd) names commit `ccf9be8cc458bd6b8336fe84d68d8893f2691a5e` and release `0.171.0`.
The following local files under `/legion/scratch/tmp/infra8612.qSP3vY/codex-notes/codex-src` were byte-compared with the same paths under `codex-rs/` at that release tag.
Each comparison matched; the table records Git blob IDs, not a runtime trace.

| File | Matching Git blob ID |
| --- | --- |
| `app-server/src/request_processors/thread_processor.rs` | `333c1c70bcdadafd0be25db74493f752dab62319` |
| `tui/src/app_server_session.rs` | `3c98fb3aaeec70e4d489e09a91fbaa23e4fc76bd` |
| `tui/src/app_server_session/rollout_history.rs` | `ce014c5761b590dcc5ad4d8850109e36033c442f` |
| `tui/src/app/config_persistence.rs` | `9a0fba459b5656aa9f38f065ef55d38776f25b8e` |
| `tui/src/app/startup.rs` | `a5664d2c2223482ec76733146ba85d0994a25818` |
| `tui/src/app/event_dispatch.rs` | `d63fffd5ff660785876787c11c65e87383b9ffa7` |
| `tui/src/app/thread_routing.rs` | `f1a0b5fc6abd89ee56e55fe85e6c28591548c6e4` |
| `tui/src/app/voice_owner.rs` | `e72cd69ca0f54b1bb6713bb6e8b109cd42f4ace4` |
| `tui/src/app/agents_overview_threads.rs` | `019b01589c9f45c0af051094f62fb6412faf783f` |

The pinned [running-thread resume code](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/app-server/src/request_processors/thread_processor.rs#L4787-L4930) shuts down and removes an eligible loaded thread when its request has a mismatch, it has no subscribers, and it is idle with no running or active turn.
This path returns `NotRunning(None)` for a cold resume independently of the idle-unload timer.
The mismatch collector at lines 254–280 treats the presence of `permissions`, `config`, `base_instructions` or `developer_instructions` as a mismatch without comparing their values.
The [TUI resume builder](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/tui/src/app_server_session.rs#L2802-L2891) and [navigation request path](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/tui/src/app_server_session/rollout_history.rs#L217-L256) can supply those fields.
The navigation path calls `configure_mcp(&mut params.config)` for client-owned settings even when restoring saved settings.
The pinned [task-tool transport](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/tui/src/dynamic_tools_mcp.rs#L89-L97) makes that field present when its MCP server exists.
The pinned startup path at `tui/src/app/startup.rs:546-561` normally attempts that server for an embedded local TUI.

The original `/new SOURCE` then `/resume LEFT` sequence left SOURCE idle and unsubscribed.
The pinned TUI removes the blank-session exemption at SOURCE's first turn (`agents_overview_threads.rs:105-117`) and later navigation unsubscribes nonexempt threads (`voice_owner.rs:123-157`).
The approved native-fork addition calls `retain_thread_subscriptions` while SOURCE is displayed (`event_dispatch.rs:819`).
That method records SOURCE in `dispatched_requests` (`thread_routing.rs:169-188`), which the navigation loop skips.
The measured resume can therefore rejoin a still-subscribed SOURCE rather than meet the no-subscriber shutdown gate.
The runtime guards must still prove that it did.

The source permits a nonempty resume override solely from the normal TUI task-tool transport, not only from an actual settings change.
Which fields a particular recorded run sent, whether that MCP startup succeeded, and the complete shutdown-gate state remain unobserved here.
Do not call this source path the established runtime cause without the run's native logs.
The parent-owned next host capture must preserve `logs_*.sqlite` and any corresponding SQLite sidecar files before removing the host home.
This fixture does not change that shared capture helper.

The independently read `ev-d69d9-resume15-signal-fixed` candidate and exact-parent `loaded-new-resume` runs both delivered successfully through a reload.
Both repeated the two initial SessionStart texts before the resume prompt and replaced SOURCE's plugin server despite an unchanged Codex PID and a 600-second idle-unload setting.
Those runs earn reload-regression coverage only, not still-held-thread repair or red-control credit.
The strict guards in this fixture reject that signature rather than silently accepting it.
No qualifying held-role run or runtime pass is claimed.


## Bounds, risks and strongest alternative

All install, hook approval, topic and role setup, baseline handling and setup capture finish before freezing.
The only fixed pre-prompt observation added by this fixture is two seconds.
Its zero-attempt/file/run/queue/model/row checks are stronger evidence of this particular stopped-lane cut than waiting for an assumed queue-to-row delay.

The inherited `nativeResume` helper still performs screen checks, diagnostic HTTP reads, captures, its human prompt and turn, and registration reads inside the 30-second queue-run window.
Its own waits can exceed that window.
The post-registration check refuses such a run even if the visible resume looked correct.
There is no runtime evidence yet that this stricter resume cut fits the limit on the target runner.
An existing SOURCE registration does not waive the retained-server, no-new-server, unchanged-owner or no-repeated-SessionStart guards.
The callback after the first prompt turn qualifies the adoption result under the cut before any longer registration wait.
The separate role deadline follows the four rules above, not registration ordering inferred from source.
Each role read checks the stopped process before and after its HTTP request; success and deadline expiry both require the complete cut check.
A cut expiry refuses that observation. A live-cut role deadline is a product failure, and a later expiry cannot erase an already recorded qualified adoption failure.

The strict listener-copy requirement can also refuse a correct implementation that settles original LEFT mail before a source copy is produced.
Such a refusal supplies no duplicate-path credit and must not be relabeled as a product failure.
If the repair intentionally changes whether copies are owed, the parent must review that routing contract rather than silently remove this probe's copy-path requirement.

The stopped-run message is direct only.
Its LEFT attempt is already admitted to the plugin's queue-run path, unlike the three later plugin-only messages.
Its source arrival can be explained by the native listener's unread direct copy and does not prove that the plugin moved an admitted run.
This fixture does not cover a stopped topic or role queue run.
It also does not cover person-mode mail, older Codex, denied hook approval, source-own pending mail, or a separately unloaded source.

The strongest targeted alternative, if the unmodified diagnostic-heavy helper repeatedly exhausts the cut, is to preserve native `/resume` and its screen-anchor and PID/start checks but move its diagnostic captures outside the stopped window and expose an after-registration callback at the earliest actual source registration.
That callback would run the same cut assertions without waiting for a full diagnostic capture or unrelated turn-end work.
It would require its own source review and remote qualification.
It must not extend the product's 30-second timeout, inject frames directly into the host, write records, replace `/resume` with a relaunch, or weaken the LEFT topic and actual holder distinction.
An explicit replay can be a separate check after the primary result, but it cannot replace natural listener-copy coverage or the no-replay duplicate count.
