# The tester's runs, and what is open

Runs by INFRA-8612's tester, each on GitHub's machines with packed plugins, real hosts, real NATS and an isolated Dispatch. The schedules and scripts are preserved on `scratch/INFRA-8612-tester-files`. The current approved documents are [spec v50 and Verification v42](dispatch://INFRA-8612/comment/0d29a36b-a1a3-45dc-a8d1-f58f0a69e99b). C, D and E still need their final product candidates; results on D `dec5ec71` do not carry automatically to its repair.

## Part B, the launcher and the bridge (#15760): done

| What was run | Commit | Result |
| --- | --- | --- |
| Six pod schedules around the kept volume | `4e45b393` | [green](https://github.com/cybermonklabs/legion/actions/runs/52451503122) |
| Three pod schedules around the release | `4e45b393` | [green](https://github.com/cybermonklabs/legion/actions/runs/52451677168) |
| Stop with the real Claude Code and today's plugin | `4e45b393` | [green](https://github.com/cybermonklabs/legion/actions/runs/52451979175) |
| The same Stop | `14c6c9e9` | [green](https://github.com/cybermonklabs/legion/actions/runs/52456409217) |
| A new pod takes the session while the old one writes, with `taskScope` beside the claim | `14c6c9e9` | [green](https://github.com/cybermonklabs/legion/actions/runs/52456194804) |
| Notice of a new workspace after 0, 1 and 2 failed starts | `c3fcea6f` | [green](https://github.com/cybermonklabs/legion/actions/runs/52450136609) |

**Before the final commit:**

- The torn file loses a saved line on `b7c966fe` ([red](https://github.com/cybermonklabs/legion/actions/runs/52445886726)) and keeps it on `4c1c6a48` ([green, six of six](https://github.com/cybermonklabs/legion/actions/runs/52444713799)).
- The three release schedules on `4c1c6a48`: [green](https://github.com/cybermonklabs/legion/actions/runs/52444833910).
- A start on 80 MB of which almost nothing is saved, on `b7c966fe`: 20 s, and 34 s at 5 MB/s to the database ([green](https://github.com/cybermonklabs/legion/actions/runs/52436037130)). On `ae580aa1` the slow one did not start ([red](https://github.com/cybermonklabs/legion/actions/runs/52430141087)).

## The new runs of Verification v33

| Run | Oh My Pi | Codex, `9b8f8ab8` | Claude Code at the terminal, `ca108716` |
| --- | --- | --- | --- |
| Retry in the other mode after the upgrade | [green, `fef5c46a`](https://github.com/cybermonklabs/legion/actions/runs/52451342111) | [green, its control red](https://github.com/cybermonklabs/legion/actions/runs/52445517345) | [green](https://github.com/cybermonklabs/legion/actions/runs/52459352301) |
| Corrected words | [green, `fef5c46a`](https://github.com/cybermonklabs/legion/actions/runs/52451342111) | [green](https://github.com/cybermonklabs/legion/actions/runs/52452454901) | red: the second time as the person's own words, and no card |
| Late message while Dispatch is away | [green, `fef5c46a`](https://github.com/cybermonklabs/legion/actions/runs/52451342111) | [green](https://github.com/cybermonklabs/legion/actions/runs/52447749133) | red: once, but as the person's own words |
| Side question while another session is open | [green, `fef5c46a`](https://github.com/cybermonklabs/legion/actions/runs/52451342111) | counts only with a later change | the same |
| Retry with a key of its own | [green, `36822e42`](https://github.com/cybermonklabs/legion/actions/runs/52450358530) | [green](https://github.com/cybermonklabs/legion/actions/runs/52449898943) | [green](https://github.com/cybermonklabs/legion/actions/runs/52459352301) |
| Kill before Dispatch gave the turn, the update, eight orders of a Retry | [green, `849cd135`](https://github.com/cybermonklabs/legion/actions/runs/52460096076) | [green, `9538ad36`](https://github.com/cybermonklabs/legion/actions/runs/52459041204) | [green](https://github.com/cybermonklabs/legion/actions/runs/52459352301) |

The two Claude Code terminal failures remain product defects: the [architect's decision](dispatch://INFRA-8612/comment/0f2c2dd6-d731-4e97-affd-5884b912c3e4) requires a card after 150 seconds and on the second showing of corrected words. The same schedules pass through the bridge, including the real issue-post edits ([run 52463186494](https://github.com/cybermonklabs/legion/actions/runs/52463186494)).

## Faults that stand

1. **Oh My Pi: Dispatch says "taken back" of an attempt that the agent had.** Any Retry in another mode, then a Stop: as Aside, as Send, and as a side question that was answered. `main` does it too ([run](https://github.com/cybermonklabs/legion/actions/runs/52457907711)). Part C repairs it.
2. **Oh My Pi: a `!` command runs after a Stop** where it waited behind a message whose picture still loads. `main` does it too ([run](https://github.com/cybermonklabs/legion/actions/runs/52458859717)). Part C repairs it.
3. **Codex: a message was lost without a word** after a kill during a tool call and an upgrade, in all eight orders ([original run](https://github.com/cybermonklabs/legion/actions/runs/52458399637)). The same schedule was red on first repair `9538ad36`, with no line and no card ([run](https://github.com/cybermonklabs/legion/actions/runs/52459041204)). It passed all eight orders on D `dec5ec71` ([run 52485107021](https://github.com/cybermonklabs/legion/actions/runs/52485107021)). This is one schedule's result, not a verdict on D.
4. **Claude Code: a message that nobody saw is hidden after the upgrade.** `upgrade/killed-after-the-note`, both at the terminal and through the bridge, fail on `ca108716` ([run 52467326358](https://github.com/cybermonklabs/legion/actions/runs/52467326358)). Both modes are affected when the original frame is absent from the stream. Sent to the implementer.
5. **Claude Code: an accepted command becomes a card after a short restart**, at the terminal and through the bridge, on `ca108716` ([finding](dispatch://INFRA-8612/comment/4a93e0a4-d591-4067-a6fd-d70134ec9a40)). It must run once. The implementer has it.
6. **Codex: native Escape leaves a taken PostToolUse message pending.** The real hook took the batch, its output was dropped, the original turn aborted and a later real tool turn completed. The message still had zero rows, completions and `done` replies after 120 seconds. The same passive-wrapper/no-Escape control passed. [Run 52499473387](https://github.com/cybermonklabs/legion/actions/runs/52499473387), [observed finding](dispatch://INFRA-8612/comment/4e878262-3cf5-4070-9a8c-e9bed925ba41). This is R2, not the approved limit after Escape. Final D also gets a child-hook-death variant without Escape.

`main`'s new rule for a Stop while Dispatch is asked holds in my schedule on `main`, four of four ([run](https://github.com/cybermonklabs/legion/actions/runs/52457907711)). Part C has to pass it.

## What is open for the tester

- **Revised scratch fixture qualification:** driver `b4e3df62897ad297f678c8d00716bc85ec9746ea` on C `a284c746` bundled, selected all 120 local schedules without a host, and had no strict host-driver type diagnostics. Six unrelated script diagnostics remain. It includes revised fork, container and held-boundary sources, but not DueProofs' seven pending driver repairs. This is no behavior result.
- **Receipt proof instrumentation:** the old patch serialized confirmations, unlike the product. DueProofs supplied patch SHA-256 `88be0d234cf07f42a5855b5a2ce3a21764c531921ac21ba5dab02e9f32bde0d9`; an independent reader found the queue objection removed by source. Apply, types and real timing remain unobserved. Prepared `1b2b2e6d` receipt fixtures must not launch.
- **Same-process fork topics:** the [recorded decision](dispatch://INFRA-8612/comment/18336295-d62b-4533-8ba5-bb1ade4aa470) requires real Codex and Claude Code fork mail on the current topics, excluding ended follows, and no inherited topics after `/new` or `/clear`. New fixtures are being prepared. Forks in a new process on those two hosts still begin with no topics.

* **Additional completed trials:** corrected words and late mail on Oh My Pi `849cd135` ([green](https://github.com/cybermonklabs/legion/actions/runs/52464946738)) and Codex `9538ad36` ([green](https://github.com/cybermonklabs/legion/actions/runs/52466780595)). These trials preceded the new `/compact` coverage and do not qualify it.
* **New driver work:** 150-second late mail with counted command and real `/compact`, for `401`, `503` and silence; commands accepted in time, then delayed by a real kill or store lock for 120 seconds; and the ten-minute running-turn case on Claude Code. No final-candidate evidence for these additions exists yet.
* **Completed fixture trial, not final evidence:** [run 52481302378](https://github.com/cybermonklabs/legion/actions/runs/52481302378), pinned Claude Code on `ca108716`. The bridge passed late mail and real Dispatch `/compact`; the terminal failed the known 150-second-late-card requirement. The driver read `command_outcome` from a message thread that omits it. The corrected lookup uses agent answers. Store and turn short controls have counted shell effects and `ran` replies; the two restart controls instead exposed the accepted-command-as-card defect above. No long delay ran. Reader findings about outcome checks, repeated notices, reply counts and replay results are repaired.
* **Late-command cards on Pi:** the earlier `849cd135` evidence had no command effect but also no card when Dispatch never accepted the command in time. The older proof only recorded this. The final-C proof now requires exactly one card before and after replay; no old-head rerun was started.
* **Coverage:** [the coverage map](dispatch://INFRA-8612/artifact/tester-coverage-v36-md) uses the approved v37 words. Same-directory Codex `pod-*` identity runs do not count as replacement containers.
* **Oh My Pi's ten-minute self-wait fixture is removed.** Its registered commands start immediately. The [recorded decision](dispatch://INFRA-8612/comment/968231fb-9cca-4cd8-ab5c-cfe54503eb39) excludes that fixture, distinguishes a late accepted command (`not_sent`, no card) from a command that was never accepted in time (a card), and requires no manufactured Dispatch result for a silent command.
* **D's first complete list** on `dec5ec71`: [plain run](https://github.com/cybermonklabs/legion/actions/runs/52489874714) completed with 38 passes, four missing-proof refusals, one unload-boundary failure and three unexercised expiry setups. [Control run](https://github.com/cybermonklabs/legion/actions/runs/52490447544) has two wrongly green controls and five setup-unqualified controls; [the classification](dispatch://INFRA-8612/comment/fa2cf332-6f37-4797-8856-0dc2596f6ea7) counts 22 intended rejections. Its side-answer row remains qualified solely on the independent missing-notice branch. [The held run](https://github.com/cybermonklabs/legion/actions/runs/52489938903) completed: nine passes, eight unrecognized proof-boundary events missing sender/wordsDigest, and one fixture-oracle failure. The latter wrongly rejects the identical saved answer after killing the host before its response and reopening the gate before recovery; later refusal cuts were not reached. [The separate expiry setup](https://github.com/cybermonklabs/legion/actions/runs/52490793471) lacked `calloutd` and reached no host. No old-D result carries to repaired D. DueProofs supplied a driver repair for the busy-unload setup and the two green controls.
* **On part C's next cut:** `stop/retried-then-stopped`, `stop/stopped-while-asking`, `stop/corrected-then-stopped`, `stop/behind-a-picture`.
* **One complete closed-list pass per final candidate**, as each is ready. Current C selectors have 42 plain/14 held file schedules and 49 plain/13 held SQL schedules; Pi fork and independent-container fence preparation continues. D has 47 plain/33 held, plus real containers, eleven unchanged MAIN Claude suites and both-version first-half upgrade proofs. E pinned has 2 deciding/51 other plain/17 held; 2.1.358 has 2 deciding/54 other plain/17 held. E lists are disjoint. Measured receipts use only the private heavy route. Static qualification is no runtime result.
* **Codex code mode:** [the architect's current decision](dispatch://INFRA-8612/comment/9cf425b2-89ed-46d8-b2b2-5ccf2d8652f7) withdraws the rollout-only rule. The real-program list must add dropped-hook and its no-Escape control in both modes, a yielding outer `exec` while the inner hook still lives, and code mode for all other hook-during-tool cases. Earlier stand-in runs exercised direct mode only. The new fixture is being prepared, not passed.
* **C requires another head:** C candidate `a284c746e1291d489bf8e5fdcd6be17253790366` finished its three tester lists: [file/plain](https://github.com/cybermonklabs/legion/actions/runs/52517042835), 36 passes and 7 failures; [SQL/plain](https://github.com/cybermonklabs/legion/actions/runs/52517701110), 37 passes and 13 failures; [file/held](https://github.com/cybermonklabs/legion/actions/runs/52518113771), 9 passes and 4 failures. SQL/held did not run. These are schedule outcomes, not Verification passes. Both stores exposed [the late unaccepted command defect](dispatch://INFRA-8612/comment/c1f3cf96-7f26-4c5a-af66-0ab6801b16ce): no card and no execution, although Dispatch had never accepted it. The [architect's ruling](dispatch://INFRA-8612/comment/2210f96f-e3f3-45c2-b19b-f1e616669419) includes its repair in C's one push. No additional old-C list starts.
* **Current scope and placement:** [the recorded decisions](dispatch://INFRA-8612/comment/471a0031-aae4-48f0-9a0a-82cad9c2f641) require Pi fork in both stores and an old/replacement container pair sharing only the test database. Claude/Codex side questions with another open session move wholly to the following relay change. [Codex cutoff](dispatch://INFRA-8612/comment/cf9e622c-2388-43e8-8e03-329a9703dfd6) tests both starter types and distinguishes saved lines from still-queued messages.

## Extra listener trial

[Run 52466726768](https://github.com/cybermonklabs/legion/actions/runs/52466726768), at listener `39c8373e`, passed Codex's lost-mail, current-plugin/expiry and owed-notice runs. Its deliberately broken listener `d0888a85` failed restart, reconnect and current-plugin restart for the intended missing notices (job `162308419232`: zero notices where one or two were required). `second-third` uses an obsolete expectation: the approved rule tells subsequent losses together after the session takes a message. Claude Code jobs stopped before host startup because the driver passed `--reads` to an older plugin builder that does not accept it. Neither is evidence of a new product defect.

[Run 52482067716](https://github.com/cybermonklabs/legion/actions/runs/52482067716) passed the repaired Claude Code restart/reconnect cases and Codex's second/third-loss case on listener `e93ae7ad`. The broken-listener control failed at zero notices where one was required. The workflow is red only for that control. The workflow and patched listener are preserved as `6063ff91` and `3a7ca6e5`. No previously green Codex schedule was repeated. These extra listener runs hold no plugin merge.

The two `cmd-*-bridge` jobs of run 52467326358 also stopped during released-plugin setup after a Stop, before any upgrade or command effect. They do not judge part B.

## Coverage decisions and new fixtures

The [architect's coverage decision](dispatch://INFRA-8612/comment/ba79a1aa-92bc-4a48-b748-e01ce746cc35) assigns the tester the same-event/two-Pi-session fixture, Stop before the person's message leaves Envoy, and a real old-Pi exclusive-SQL lease-loss fixture. All are written and type-qualified; final C must drive them. The old Pi must save no line, confirm no message and exit. DueProofs supplied the intermediate nonconfirming build and the 73-hour start. A move of profile is the transport move and belongs to the native change.

The exact measured receipt input is recovered: `receipt-day/replay-workload.json`, SHA-256 `7ec8f0b5693dcea8c39bbd2f05e79f550325f7395ac1d94b4127f203d89955d6`, with its extraction record and query. Verification v37 retains the 12,536-copy replay and quiet continuation until at least 100 qualifying receipts. No retained-volume scaling or new production query is part of it.

## Listener early return: natural comparison qualified

[Candidate 1b38c3b6](https://github.com/cybermonklabs/legion/actions/runs/52495093882) and [base 2241f3a0](https://github.com/cybermonklabs/legion/actions/runs/52495136067) were driven with released plugin `442ad5d6` on all three real pinned hosts. After an actual stream replacement, the base skips the offline topic post; the candidate shows it once. The repeated old topic post stays one conversation line. Each actual copy gets one `received` and `done`; nonempty old/new stream IDs and consumer start positions were checked independently. [Evidence and limits](dispatch://INFRA-8612/comment/84801cfd-b720-405b-8b72-77528506c54f).

Synthetic resume-only loss and actual missing replay files completed as [candidate 52500937265](https://github.com/cybermonklabs/legion/actions/runs/52500937265) and [base 52501010522](https://github.com/cybermonklabs/legion/actions/runs/52501010522). All eight subcases per arm match the expected conversation counts and per-copy `received`/`done` arrays; an independent reader confirmed the raw copies. Deleting Claude Code's or Codex's whole replay file leaves one repeated old direct and skips the offline topic post on both listeners. These comparisons are no C/D/E plugin-check passes. The reader found that they had stored the new direct before registration, so an exact pair now uses driver `9ce4f057`: both listeners stop, P is stored, both start, the session registers with no direct mail, and only then D1 is stored. Candidate branch `scratch/INFRA-8612-tester-early-exact-candidate-9ce4f057` and base branch `scratch/INFRA-8612-tester-early-exact-base-9ce4f057` await results. The lost place remains synthetic.

## C first-head failure classification

| C schedules that failed | Classification | What must run on repaired C |
| --- | --- | --- |
| Late mail while Dispatch is away, both stores | Product defect: unaccepted late command becomes a refusal with no card. Later `/compact`, 503, silence and replay assertions were not reached. | Complete late-mail schedule, both stores |
| Four held boundaries; three ended-role cases per store | Driver faults: wrong production hold or expected topic removal while owed mail drains. | Corrected boundary and role-end oracles |
| Burst admission, both stores | Plain product exposes no `findRow` proof event. | Held product and explicit capability guard |
| Two-losses quiet control and reconnect losses, both stores | No real handled message separates named losses; listener's notice stays latched. | Real handled message between losses; retain quiet control |
| SQL retention and legacy takeover | Length-changing journal mutations use an equal-length-only helper. Retention load never began. | Transactional stopped-journal rewrite |
| SQL database recovery | Incorrect `progress` demand on a person's unclaimed first-handling frame. Ordinary frames did progress; pending Send was retained and resent. Post-release recovery was not reached. | Correct pending-Send oracle and all recovery assertions |
| SQL kill-in-save, corrected words and retry-at-row | None of the requested cut points was reached. | Deterministic real SQL boundary cuts |

`expiry/unread-losses` passed in both stores, but its revised no-restart oracle has no result yet. Invalid fixture results cannot carry. The repaired head needs an explicit run/carry list against each qualifying earlier result and an independent review of that list. Forks, real replacement containers, pods, receipt measurements and candidate-matched controls remain unrun at repaired C.

## D observations on efafa944; final-head evidence remains open

Current authority: [spec v47 and Verification v42](dispatch://INFRA-8612/comment/de23f007-1d33-4bd3-bd48-94dc2b6213c4). None of the seven mixed checks is passed here.

| Surface at D `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed` | Tester observation | Evidence and limit |
| --- | --- | --- |
| Claude Code first halves of `upgrade/legacy-takeover`, `upgrade/return-and-back`, `upgrade/cut-command`, `upgrade/pasted-card`, both 2.1.311 and 2.1.358 | All eight reached `complete: true`, `setupComplete: true`, `endsHere: true`; no host-record files. Expected messages each have one counted row (the plugin prompt quoting unread notes is excluded) and `done` without `nak`, named in real legacy files. | [Run 52558899325](https://github.com/cybermonklabs/legion/actions/runs/52558899325), driver `a97a1d9a`, workflow `03c12f9c`, tested commit `af6dbb6ff97c208f53bac557a52de7106fc41d63` (one driver commit on exact D). Raw `first-half.json`, transcripts, legacy files and relay answers are retained in its artifacts. No E upgrade is claimed. The main reference baseline and records-on negative control are not qualified; row, `done` and own-file naming rules have no negative control here. |
| Eleven unchanged main Claude suites, main tests `0d96bd3e0125782a022e0cae9ad1ede678e35a84` | 112 pass, 0 fail, 316 expect calls; 112 tests across 11 files, 12.92 seconds on the GitHub runner. | [Run 52562391000](https://github.com/cybermonklabs/legion/actions/runs/52562391000), workflow `a872e43b`; manifest binds D product tree `9cafdc72cc5e3aa8cb29b0bcfd6a28e7b49f1888`. Package compatibility evidence only, not a real-host check. Earlier run 52559196522 failed because the tester preparer removed production daemon-contract fixtures; it is not a product failure. |
| Codex first repaired-driver batch, plain and held | Eighteen schedule outcomes passed; two fork-topic rows timed out before registration and one new-process fork row rejected the actual `change` follow record. | [Held run 52554834647](https://github.com/cybermonklabs/legion/actions/runs/52554834647), [plain run 52555467327](https://github.com/cybermonklabs/legion/actions/runs/52555467327), driver `a97a1d9a`. Fork driver defects are repaired but unrun: missing `change` schema branch; registration proxy signed a disallowed origin [INFERENCE from listener/client source, not an observed HTTP401]. These Codex results will not carry. |

The eighteen Codex schedule outcomes comprise all six dropped-hook rows (code mode 0/1, Escape/child kill/no-Escape control; recorded `ending` and `natural` agree), three code-mode rows, queued-before-next, effect-before-record, record-before-answer, cut-off-turn, source-collisions and four interrupted-turn rows.

The [architect's run order](dispatch://INFRA-8612/comment/67c06297-3bb1-4e34-94a8-91050379d5a5) requires everything with Codex to run on repaired D. Claude observations can carry only after checking the final diff, including shared files; no carry is recorded yet. `/clear`, same-process forks, both new Codex fixtures, replacement-container cuts and candidate-matched negative controls remain open.

## Main reference first halves

[Run 52567952525](https://github.com/cybermonklabs/legion/actions/runs/52567952525), workflow `e2a43f760e3f0d3629740cb6934f885a328c2815`, ran all four Claude first halves on 2.1.311 and 2.1.358 with packed main `e513b78e3ce5e4e8634d380a7c1c4c6afdd88197` and D's reviewed driver runtime. All eight receipts are complete first-half-only results; 10 sessions are generation 1, record-file lists and snapshots are empty, and all 20 message observations have one counted row, `received`/`done` without `nak`, and their identity in actual legacy files.

`reference-source-binding.json` binds tested commit `dddef0db0a9fb33b69149e612f9329c5c5c202a5` to sole parent D `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`, unchanged product packages and the reviewed driver `a97a1d9a` on the four critical stack/boundary/scenario/entrypoint paths. The stack archives `HOST_RECORDS_BASE` to build `/stack/base/plugin`; configured session entry points and generation match. Packed output was not retained, so no independent package-hash rebuild is claimed.

The tester's reader completed with exit 0; an independent reader checked all reports and receipts plus all 20 identities in legacy files. This is a main reference baseline, not a negative control, no E upgrade, and no restart/kill recovery evidence. A copied paired-run report cannot get green first-half credit, even with an explicit rig; that negative reader control exited 1.

## Claude first-half no-records control

The [`records-on` negative control, run 52566286199](https://github.com/cybermonklabs/legion/actions/runs/52566286199), failed for the intended reason on both Claude Code 2.1.311 and 2.1.358. Its packed base is `ca10871684dcb8448c7228ff380c0e92161795f7`, tested driver commit `a80b5f8c8fb55e271040a0939a51e038d1f6a8cd` (single parent exactly that base), workflow `0f50682f47d283b2e4d7f569660f4cfd404a9662`. Both `upgrade/return-and-back` first halves completed ordinary setup before the assertion `The base release kept host records for Claude Code` failed with actual nonempty record-file lists; stack exit was 0, `setupComplete: true`, `complete: false` and no schedule was omitted. The tester ran `d-upgrade-boundary.py read-control` on these artifacts: exit 0, both expected failures qualified. The same reader with the wrong rig parent exited 1 at its immutable-parent guard.

This qualifies only the local `return-and-back` first-half absence-of-host-records oracle with one session. Both messages had `named: false`; the separate own-file naming assertion was never reached. It passes no D behavior or Verification check and does not control row counts, acknowledgements or legacy-file naming. The separate main `reference` baseline qualified all eight first halves in run 52567952525 on the reviewed D runtime; `reference-source-binding.json` binds the exact source. It is not a negative control. The redundant corrected records-on run 52568324349 was cancelled after the original artifacts proved the intended failure; it contributes no result.

## Claude fork run: inherited mail loss; E proof required

Run [52569188215](https://github.com/cybermonklabs/legion/actions/runs/52569188215), product `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`, tested `2ec7ad19020947f0575f6a9a3e7b2288d3d69d93`, used reviewed fixture SHA-256 `94c1820a432211229b71b62c4a3301cdde54849298d064fbe96d1f3987cf17a2`. All eight positive reports said pass, but independent raw-evidence review found a false green in `clear-after-fork` on both 2.1.311 and 2.1.358: after resuming the original session, three owed B-topic posts got `received` and `done` and the consumer advanced past them, without any row or replay entry in that original session.

The tester independently bound the six lost identities to each source session using `programs.jsonl` and checked relay acknowledgements, final transcript and resumed ledger. [The defect and reproduction are recorded here](dispatch://INFRA-8612/comment/33a664d1-cd5f-4dd0-a41f-0e51e2c63c3e). [The architect places this inherited main fault in E](dispatch://INFRA-8612/comment/5bb49c88-ec6e-4ed0-9112-00930cd66a61): the program-wide event-only `createDeliveryDedupe` guard suppresses A's copy after F shows it; session records in E bypass that guard. This cause is the architect's source reading, not a tester runtime diagnosis. D deliberately leaves this Claude path unchanged.

The two main controls and one withdrawn-D control reached their named failures on 2.1.311 (clear leaks B; absent saved B before held registration and loss after restart/purge; same-process fork loses B). Other positive observations showed local fork B inheritance and clear isolation. The old `clear-after-fork` green counts for nobody; its repaired held-mail oracle must pass on E on both versions, with the captured D loss as its control. The inherited loss is not a D regression or an additional D merge blocker. No final-D carry, E result, pod/SQL result or mixed Verification pass is claimed.

## Candidate D qualification and fixed Stop control

D candidate `8f5c304362c44c4b17773c30b19cf9a40c3676d9` is not frozen. Its main join changes Claude Code's running and shared code, including delivery, session hooks, Stop admission and the common consumer. None of D `efafa944`'s observations carries automatically. Every Codex row runs again, as do Claude's four first halves on both versions and the main compatibility suites. The [architect's D/E placement decision](dispatch://INFRA-8612/comment/67c06297-3bb1-4e34-94a8-91050379d5a5) still governs the split between D and E; the known inherited source-session mail loss remains E's repair.

The tester qualified held driver `3a2a240aacdc9fc2c78dd4954dbedd73dfa35622` on held candidate `2f38584a2929a12742be6e1734abd93c86f9c56f`: 35 selections and no driver type diagnostics. Plain driver `8f2c16b948ca4625c742f71b19f7e234f80b3165` qualifies 51 selections on plain D. Both bundle and preserve all product packages unchanged. Ten unrelated dependency type diagnostics remain, so this is not a whole-tree type pass or a host result.

[Run 52583753645](https://github.com/cybermonklabs/legion/actions/runs/52583753645) is running the additional old-C wrong-outcome control at `4c52249713cc42f7b4675ac6a397fbeb20d3c684`, with driver `72db99c95b0987e366adbec7e2344e99dfa65d43`, tested commit `542e055de1b7d1401564df01389208b159df117c`. It selects four file/steer rows: both histories, each with Stop and its no-Stop companion. It must show the submitted message falsely named withdrawn and the durable `stop-not-known` mismatch while its picture is held; unrelated failures or a refused cut do not qualify. SQL, aside, the genuine older control and final C remain unrun for this repaired fixture.

The repaired Claude `clear-after-fork` fixture passed independent source review. A qualifying E run must show all three owed source-session posts and the fork's one owed last-return post once in their own transcripts, on both versions, before any listener-row purge. The old captured D loss is its control; source review itself passes no behavior.

Current tester sources are preserved as 435 files at `46bc21840d2d37df136f06420a13c5da01061eb3` on `scratch/INFRA-8612-tester-files`. Later local preparations are not included in that snapshot. No mixed Verification check is passed.

## Fixed Pi own-picture Stop control: file/steer qualified

[Run 52583753645](https://github.com/cybermonklabs/legion/actions/runs/52583753645) used the real packed Pi pin `18.18.6-sami.20261226-233647`, product `4c52249713cc42f7b4675ac6a397fbeb20d3c684`, driver `72db99c95b0987e366adbec7e2344e99dfa65d43`, and tested commit `542e055de1b7d1401564df01389208b159df117c`.

The submitted-before-kill Stop row failed for both required reasons: its withdrawn list falsely named the submitted message, and its confirmed record and Dispatch both said `withdrawn` where the fixed expectation is `stop-not-known`, while the own picture was still held. The same mismatch remained after the picture opened and after restart/replay. The cut retained the same original/returned identity, one real typed submission and distinct killed/resumed process ids. Rows, model requests and effects stayed zero at all three stages. Both other messages survived; the fresh counter and the real Retry each gave one row and one effect.

The submitted no-Stop companion passed with one pictured card and its repeat warning. The real-age never-submitted path reached `ACCEPT_STALE`, had no typed submission, and passed its Stop as `withdrawn`; its no-Stop companion passed with one pictured card and no repeat warning. Each companion's independent counter ran once. This qualifies only the file/steer wrong-outcome negative control, not repaired C or any mixed Verification check. The genuine `a284c746` missing-outcome/card-escape control is still separate.

[Run 52588602355](https://github.com/cybermonklabs/legion/actions/runs/52588602355) is queued for the remaining twelve rows: file/aside and exclusive-SQL steer/aside, each history with Stop and its companion. It uses the same driver on tested commit `416464e717586f0849c7e5e1f441e7867b876d3e`; no outcome is claimed.

## Additional candidate D qualification

The [recorded placement](dispatch://INFRA-8612/comment/060ab97a-eccf-4216-8cfb-7687cec7c499) adds only paired outside-pod Codex `/new` rows with and without a held role, and one early/late Claude Stop regression on 2.1.311. The full `c-take-back` gate remains C/E, not D. Those scratch fixtures are being prepared and independently reviewed.

[Run 52585722079](https://github.com/cybermonklabs/legion/actions/runs/52585722079) is running only the new lost-controller-lane and torn-`sent` fixtures on unfrozen D `8f5c3043`; it is not the final D list. [Container run 52586997691](https://github.com/cybermonklabs/legion/actions/runs/52586997691) ended green for one unmodified held `record-before-answer` direct-message cut. That is not qualified evidence yet: its raw archive is being downloaded, decrypted and reviewed.

D's source controls now all compose at `8f5c`: 29 active pairs, with the two already-invalid pairings still excluded. One patch required a context-only rebase; independent reading confirmed its exact behavior mutation was unchanged. This gives no runtime control credit.

## Native Codex resume failure and remaining candidate proof

The [actual-host fork run52590606710](https://github.com/cybermonklabs/legion/actions/runs/52590606710) tested `72dab7f4d318a8b9b7910e554737bfd74c900a12` on held D `2f38584a2929a12742be6e1734abd93c86f9c56f` (plain `8f5c304362c44c4b17773c30b19cf9a40c3676d9`). The save-before-register and separate-process rows passed. In `follows/fork-topics`, the source followed A/B and ended A, and the same-process fork correctly kept B without A. Native `/resume` then wrote the diagnostic prompt into the source rollout, while the plugin session record and handoff still named the child. The native PID/start remained16282/48442 and source registration stayed HTTP404 for90seconds. The [recorded finding](dispatch://INFRA-8612/comment/dd7dec72-22f8-4ce0-a266-213cda71da4e) is with the implementer and reviewer. A missing loaded-thread switch notification is a hypothesis. Restarting the process does not test the required same-process behavior.

The [replacement-container run52586997691](https://github.com/cybermonklabs/legion/actions/runs/52586997691) now has an independent raw-evidence crosscheck for exactly one unmodified positive: `record-before-answer` / `direct` on held D `2f38584a`. Before removal, the actual user row and completion were confirmed and only `received` had been answered. The old live container was removed; the replacement inherited the issue volume alone, with fresh home, `/tmp` and `/run/legion`. It reconfirmed the same saved completion on the new rollout inode and still had one target row and one completion after recovery and replay. The full saved record has one completion and one `display-confirmed` naming it; the other replacement appends are relay positions. All three replacement frames got `received` and `done`. The last frame was a direct harness injection, not a JetStream redelivery.

The replacement made two native model turns: its resume prompt before receipts and its final barrier after the last `done`. No receipt started a model turn. The fixture did not measure target-containing request counts for direct messages, so zero-count claims from that accessor are removed. Deleting a container tests neither power loss nor the necessity of the saved record while the copied card also exists. Other cuts, kinds and genuine controls remain unrun. No final-D or mixed-check pass follows from this cut.

The current D join changed again to `08a5e8911ce826f89cd210f707768a08ace357b4`. Its delta from `9564e8757c78b993e64c3e8beeeca6236896ba44` changes Codex transcript, history and agent-stream runtime behavior. It is not a fixture-only delta. The tester has launched no full old-head list and will assess the final frozen head before any carry. Candidate D9564 driver `6c07505b278063ea0354636ec15b061c318fba18` qualified the six added role/Claude-Stop selections, with no driver type diagnostics; ten unrelated dependency diagnostics remain. No added role or Claude-Stop actual-host run has started.

The Pi own-picture Retry oracle is corrected by the predetermined history, not the observed outcome: a previously taken attempt retries as one card, read by the model, with at most one counted tool effect; a never-taken attempt retries as the person's own turn with exactly one effect. R2 does not fix the repeat line on the former card. Existing4c52 controls actually observed one effect and retain that observation. The correction awaits independent source qualification and host use; it changes no product code. The genuinea284 missing-outcome/card-escape control is still separate and unrun.

No pass is recorded for `c-handled`, `c-receipt-time`, `c-origin`, `c-follows`, `c-gaps`, `c-take-back` or `c-lost-record`.

## Current authority: spec49, Verification42

[Approved spec49 is in force](dispatch://INFRA-8612/comment/c8126863-e4a5-4c11-9950-28e79bdcf9b8); Verification42 is unchanged. Version48 was not in force alone. The new native loss ambiguity, times and topic rules remain with native work. An older conversation used by native `c-gaps` must retain a handled message from the session's own mailbox to demand the precise rollback/copied notice; role-only history instead permits the new ambiguous lost-record/rollback/copied notice. Its repeated-start suppression must be driven on the applicable native head. The subagent restart one-copy condition remains in the small change after C. No C/D/E behavior is waived, no extra C/D/E check is invented and no mixed result is recorded.

The seven-row [narrow D9564 fixture run52595892909](https://github.com/cybermonklabs/legion/actions/runs/52595892909) is running, not passed. It tests product9564 with driver6c07505b, tested commit5a34e7b4 and workflowed813f77: Codex role-held/absent, repaired lost controller lane and Claude2.1.311 early/late Stop on candidate and joined-main host reference. It is not a full old-head list or a final-D verdict. All final-head run/carry decisions remain open.

The remaining12 old4c52 Stop rows now have an independent raw crosscheck and immutable product/driver-entry binding at tested416464e7. Together with the earlier file/steer crosscheck, all four store/mode submitted Stop negatives show the required wrong-withdrawn outcome. The parent additionally bound the remaining-run Pi scenarios and gate, and the seven other e2e differences do not replace the host fixture. Companion before-Stop counts are labelled as such; both post-Stop stages show the two companions once. This qualifies the old4c52 control only, not genuinea284 missing-outcome/card-escape or finalC.

Both old-D torn-sent positive upgrade orders have an independent raw read. The tested7b6a0a786fa08d90817c20d02a8c6495e31ca135 packages equal8f5c. Base-D tears one file byte; base-D-base-D tears one byte at each of two stops and has three warnings in total, with two at its last D visit. Target/sibling rows remain once, but intact old ledger/turns/taken metadata can also suppress replay; that is not causal proof of import. Actual valid sibling import rows and exact-path warnings are observed. Direct injected replays generate rig stream-recreated notices, so this is not R3 evidence. Genuine malformed-file-isolation controls still need the same final product and fixture; none ran.

## Narrow candidate diagnostics and genuine old-Pi control

The [seven-row D9564 run52595892909](https://github.com/cybermonklabs/legion/actions/runs/52595892909) completed. An independent raw reader confirmed a product fault in held-role Codex `/new`: the direct and role events each reached two actual user rows and model turns in the new session. The held path has no harness replay at all. Its stopped queue process remained stopped at both required looks, later mail was not in Codex's queue, the native PID stayed unchanged and the actual role moved. Topic mail moved without the new session following that topic. The no-role companion passed. [The finding](dispatch://INFRA-8612/comment/44b746af-a7f1-45e0-8179-cdbbf6de646f) is with the implementer and reviewer. The tested packages equal9564 and the fixture/helper blobs equal driver6c07505b. The causal take-rule mutation has not run.

The same run's four Claude2.1.311 bridge Stop rows have an independent raw read: early and late on candidate9564, plus both on joined-main `a8c6bf7f` packed host/bridge using D services. Stop named the exact running turn and withdrew nothing. Early target mail remained in Envoy with no saved row or request until explicit release. Late mail already had its actual saved row and current request. Each target retained one original UUID and one target request through fresh work and45seconds. Whole request inspection found target counts0,0,1,1; the final request contained it only as old history. This is narrow preservation evidence, not a causal control or E/`c-take-back` result. It does not cover terminal placement,2.1.358, crash, Retry or positive “outcome not known” wording. Main bridge source identity rests on exact base-build receipts; different path-dependent binary hashes do not independently prove source.

The lost-controller-lane row hit a fixture false red after its heartbeat phase. A topic frame arrived while its host was stopped and got no answer; the real redelivery got `received` and `done`, one row and one completion. The fixture waited on the first frame's dead reply. Its repair selects the existing settled frame after the floor while retaining the exact subject, completion and model checks, and rejects `nak` on any matching copy. Heartbeat stale-lane refusal and independent-topic delivery were driven. Restart stale-lane assertions have not yet run. No product failure is claimed from this timeout.

The [genuine old-Pi control52598708944](https://github.com/cybermonklabs/legion/actions/runs/52598708944) ran all four submitted-history store/mode pairs at unmodified `a284c746`, tested74dc66aa with driver2881663c. All four no-Stop companions passed. Each Stop row observed both original defects: no durable Stop outcome while the own picture was held, then the returned card escaped into one row after release and remained after restart/replay. Dispatch still had no Stop outcome; the saved record instead said conversation/confirmed. The independent raw control qualification is pending. This is separate from old4c52's wrong-withdrawn control and proves no final-C pass.

The requested loaded-thread resume repair69d9 and exact parent08a5 have byte-identical focused probe drivers composed without local build/type work. Each runner must first qualify bundle, both selections and driver types, including a deliberate incompatible-assignment control. Hook approval checks bind every installed declaration to Codex's discovered enabled event/command/timeout and trusted hash, with hook bundle bytes saved. These probes are not yet run or passed. The architect's pending spec-sentence approval and requested two-second hook wait remain separate; no final-D verdict follows from the diagnostics.

No pass is recorded for any of the seven mixed checks.

## Spec50: approved loaded-thread resume probes

[Spec50 is in force with Verification42 unchanged](dispatch://INFRA-8612/comment/0d29a36b-a1a3-45dc-a8d1-f58f0a69e99b). The [approved longer text](dispatch://INFRA-8612/comment/75bdfc95-e264-4c41-bf08-d14dd10d11be) changes the two Codex probes before they run: after actual native `/resume` but before its first human prompt, source direct mail and a B topic post must wait, then show once on the source and never in the thread left behind. The `/new` then `/resume` no-role probe also sends its source direct mail before the prompt. Both approve the real installed hook through Codex. A third held-role resume must prove role movement and unseen left-thread mail once after the duplicate repair. C, E and native placement do not change.

Neither earlier69d9/08a5 probe workflow was pushed. Their pre-amendment compositions are obsolete. Both candidate and exact-parent controls are being recomposed with byte-identical amended fixture files; the runner must qualify bundle, selectors and driver types before any host starts. No check pass is carried.

The genuinea284 Stop control now has an independent raw qualification for all four submitted store/mode Stop rows and four no-Stop companions. The exact packages are unchanged from genuinea284 and six critical driver files match2881663c in the tested74dc66aa tree. Each Stop row has the two required signs of the original fault: no durable outcome while the picture is held, then a returned card that escapes after release. The same saved row remains after restart; it does not escape a second time. Other session mail and the comment each show once, and every counter gives one row and one effect. Retry is correctly skipped once the card has escaped. First-attempt acceptance and one typed submission are saved in all8rows; pre-kill unseen counts were asserted by the fixture, not stored as frozen-snapshot count fields. FinalC still needs the same driver, or an independent qualification of its fixture delta; no finalC or mixed pass is recorded.

## Spec50 diagnostic workflows launched

The [candidate69d9 run52603807717](https://github.com/cybermonklabs/legion/actions/runs/52603807717), testeded108e9f, and [exact-parent08a5 control52604577139](https://github.com/cybermonklabs/legion/actions/runs/52604577139), tested3f0ac024, launched with byte-identical focused host, scenario and fixture files. Each tested tree preserves its product packages. Fixture54c02c08 observes source-addressed direct mail and B post for15seconds after actual native `/resume` and before the first human prompt; fork C-only topics distinguish the source's own B. The no-role `/new`/`resume` direct case also stores mail before the prompt. Every installed declared hook is matched to Codex's discovered event/command/timeout and approved hash. Bundle, both selectors and driver types are qualified on the runner before any host starts.

The candidate workflow completed/failure; evidence is being collected before classifying it. The parent control is still running from Envoy's last event. A workflow conclusion is not a product failure or a valid negative control by itself. No mixed check or final-D verdict is recorded. The held-role resume fixture is in preparation and awaits the duplicate repair.

The old4c52 wrong-outcome and genuinea284 original-escape controls retain qualification across the reviewed Retry-only fixture correction. The change is after the Stop outcome stages and counter; no-Stop companions never call it, the saved Retry rows satisfy the corrected assertions, and the effect/relay/runtime/scenario/gate helper blobs are identical. The products intentionally differ; this is not product equivalence and carries nothing to finalC.

## Resume qualification stopped before either host

Candidate run52603807717 and exact-parent control52604577139 both stopped at the runner driver-type gate, before any actual host started. Bundle construction and both selector checks passed. The driver declared `QueueExit.signal` as `string | null`, but the runner's Bun declaration permits `number | Signals | null`, producing TS2322 at `host-records-codex-host.ts:928`.

The correction widens only that scratch return-field type to `string | number | null`. Its wire requires the original exact declaration once; the returned runtime value remains `child.signalCode`. An independent reader confirmed the change is type-only and neither loaded-resume probe calls this queue helper. Corrected candidate and parent drivers are being composed without local build/type work. Their runner gates must pass before either host can start.

These runs are neither observed resume failures nor qualified negative controls. The type-gate negative control did not run after the original type failure. No product change, final-D verdict or mixed-check result follows.

## Resume15 runs: reload observations, not loaded-thread repair proof

[Candidate run 52606381185](https://github.com/cybermonklabs/legion/actions/runs/52606381185) used product `69d9ef35ecc3aa0529586c9cc6156883116324de`, driver `8a05b71cd2ce70bc3594d8ab8fbb0eff0d5132bf` and tested tree `b576cfebf4db49179019b7796a649f836b868b88`. [Exact-parent run 52606598585](https://github.com/cybermonklabs/legion/actions/runs/52606598585) used product `08a5e8911ce826f89cd210f707768a08ace357b4`, driver `c004550c54a8d5ccc2c031589fb965b5eef475e5` and tested tree `6d3fa1b855b3a06aa10a6095db76f9c25c33414e`. The recorded binding preserves each product's packages and matches the focused fixture, host and scenario bytes between arms. Both runners passed bundle, two selectors and driver types; the deliberate TS2322 control was rejected in each job.

Both `loaded-new-resume` logs say PASS. Independent raw reading narrows that to the reload route: Codex kept its own PID/start but replaced SOURCE's plugin server at `/resume`, and SOURCE's rollout gained SessionStart text before its prompt (ordinals 28–29). Thus neither run drove a still-loaded SOURCE, and the parent is not a negative control. These rows will not be repeated or used as proof of the prompt-hook repair.

On each reload route, the direct event stored after visible `/resume` remained absent from both threads for 15,001 ms, then appeared once in SOURCE after the first person's prompt. Candidate event `d96e37ad-8295-48db-b094-1bbb59dd3cca` was durably completed before `done`; the parent event was `d2b8d3d3…`. Fresh direct mail and replay each left one row. All installed hooks were enabled with matching native trust hashes: seven in the candidate, including `userPromptSubmit`, six in the parent. This is a delivery observation, not proof that the prompt hook was needed.

Both `loaded-fork-resume` rows stopped before `/resume`: the child inherited B, but its actual `envoy_unsubscribe` call returned `Envoy is not ready` while the older plugin server lived. Under `codex --no-daemon`, the default legacy owner serves the tools; shared forwarding is for `agents` or `app-server`. These are fixture setup failures, not product failures or negative controls.

The [architect's recorded setup decision](dispatch://INFRA-8612/comment/41ee5d75-5a59-4e48-8918-30fc7da20e18) permits preparatory native unloads/resumes to give CHILD a distinct C-only list, but the measured `/resume SOURCE` still has to keep SOURCE loaded. Its original plugin PID/start must survive and its rollout must gain no SessionStart text. The parent must fail after reaching that switch. The unchanged original `follows/fork-topics` row also runs on candidate and parent. If the new setup fails again, the recorded fallback keeps B on the child; only the source direct message must stay out of it. The held-role probe uses the same loaded-thread guards and counts for D only after the duplicate repair.

No mixed-check pass or final-D verdict is recorded. The listener-only all-handled-then-expired proof is owned by the implementer on exact `2c983514`; its result is still pending and is not a `c-gaps` result.

## Listener-only concurrent answers, then expiry and return

The implementer's build-service run `20261229T204305Z-2c9835146c71-d289` tested exact `2c9835146c71a7fc5d2b3f5dba80ead7bc4234a2`, tree `fc1000f434ee62e628eb77de4ea9c30c12c6cebe`. The tester read the recorded command, extra test body, control replacement and all six outcomes in `dueproofs.qNx4q0/surface-16404/together/run-1/run.log`.

`TestASessionThatAnsweredItsMailTogetherIsToldOfNoLossOnceItExpired` answered all 16 messages, including the last, waited for their acknowledgements and answer judgment, stopped the listener, aged/purged those messages, and returned through the next listener. The head produced no missing-mail notice in three repetitions. Replacing only `settleAnswered`/`writeAnswers` with the pre-#16404 per-answer write produced the exact false-loss assertion in all three control repetitions, with no other failure. Vet was clean and the command exited zero after judging the expected controls.

This is the implementer's listener-only proof, read by the tester, not a new tester-owned host run. Expiry used a clock and the rig's purge; it is not autonomous JetStream MaxAge evidence. The extra test belongs to the next listener change. No result or pass is recorded for mixed check `c-gaps`.

## Frozen C narrow proof and original Codex fork pair running

The [C narrow run 52613586043](https://github.com/cybermonklabs/legion/actions/runs/52613586043) tests frozen product `b40986ef56c578e16e561fb891a7f379b04260d6`, with driver `8e51eaae08caf69ef70ae0ec566790a68c1e0ba6` on tested tree `6c378dd56b254578aaefe4dcf7c6562adc343f1e`. Its 20 selected rows cover own-picture Stop and no-Stop companions in both stores, modes and histories, plus late-mail compaction and the same-event two-session case in both stores. Every row is a new run, not a carry. The independent source review found no blocker. Only submitted-history Stop has the genuine a284 negative control; never-submitted Stop, late compaction and two-sessions still need their causal controls. The workflow preserves packed-plugin and loaded-plugin digests, the Oh My Pi archive pin, loaded binary digest and reported version before deleting the stack. No raw rig credentials are copied by that collector.

The unchanged original `follows/fork-topics` row is running on [candidate 52612668334](https://github.com/cybermonklabs/legion/actions/runs/52612668334) and [exact-parent control 52613023634](https://github.com/cybermonklabs/legion/actions/runs/52613023634). This row requires the existing record-boundary proof patch. The candidate is plain `69d9ef35` plus that patch (`530161d1a21b7d3dd96f1ab02143d0cb4fc32f4d`), tested `cf657e6d43a0638639518096e25a31c49f7bfd42`; the parent is plain `08a5e891` plus the identical patch (`223cc27090e634a21bedec26fb72f0a5375c889b`), tested `81a7b9dcc1f2bf38bac4a021472ddbc255b17665`. Focused fixture files match between arms and were not changed for this run. The earlier workflows prepared on plain products were not pushed, because they would refuse before the host started.

Both workflows require bundle, selector and strict exit-zero driver typing before any host. A deliberate incompatible assignment must be rejected with TS2322. Source-only review found that accepting a nonzero TypeScript exit could hide skipped semantic checking; the generalized runner gate now refuses any such exit and includes the helpers spawned by path.

The new fork probe uses the [architect-approved child-keeps-B fallback](dispatch://INFRA-8612/comment/c7f209aa-e25f-4738-bb7c-04c7f5fedcc5). It is still being source-qualified. SOURCE must keep its actual plugin PID/start and receive no repeated SessionStart text. Its direct mail must wait until the person's prompt, then show once in SOURCE and never in CHILD. The B post must show once in SOURCE; CHILD may show its own copy at most once. The parent must fail after reaching that measured switch. Different saved topic lists get the separately required D package test. No longer preparatory fork path is being built.

All three runs are in progress from Envoy events. No schedule outcome, mixed-check pass or final-product verdict is recorded here.

## Original Codex fork row: candidate pass and exact-parent failure

The unchanged `follows/fork-topics` row passed on [candidate run 52612668334](https://github.com/cybermonklabs/legion/actions/runs/52612668334), tested `cf657e6d43a0638639518096e25a31c49f7bfd42` on held product `530161d1a21b7d3dd96f1ab02143d0cb4fc32f4d` (plain repair `69d9ef35`). Its [exact-parent run 52613023634](https://github.com/cybermonklabs/legion/actions/runs/52613023634) failed at the first `/resume SOURCE`, tested `81a7b9dcc1f2bf38bac4a021472ddbc255b17665` on held product `223cc27090e634a21bedec26fb72f0a5375c889b` (plain `08a5e891`). Both held products use the same boundary proof patch. The parent reached the switch: its new prompt is in SOURCE's rollout and model request, but its session record still names the fork and SOURCE's registry stayed 404 for 90 seconds. That is a product failure at the measured switch, not a setup refusal.

Both first resumes appended exactly ten SOURCE rollout rows, ordinals 79–88, with the human prompt at 82 and no new SessionStart text. The same Codex PID/start survived each first switch: candidate 16444/49275, parent 16828/42251. Candidate proof events came from plugin PID 16551 before and after the switch, and its client instance moved from the fork to SOURCE. Parent plugin PID 16932 wrote no SOURCE record after the switch. Later termination snapshots retain those plugin PIDs with start values 49322 and 42293. Limit: the original row did not read `/proc` plugin start time at the switch itself. The combined evidence supports a retained-thread repair; it is not the new guarded probe's separate PID/start measurement.

The candidate completed the original row: source A+B with A ended, fork inheriting only B, resume SOURCE, resume fork, kill/restart, `/new` with an empty list, follow C, resume the fork with B, and return to the new session with C. Raw final rollouts contain only the expected topic posts. The later resumes contain new SessionStart rows and earn reload-regression coverage only; the parent did not reach them. SOURCE and its fork both held B, so this row cannot establish distinct saved lists across that first resume.

Independent reader `ReadOriginalForkPairRaw` checked both raw evidence directories, including rollout byte ranges, model requests, registration captures, proof events and termination snapshots. The tester separately verified that both workflows embedded the exact strict runner qualifier `d798856e958050887394c1e042c9283078aa9128d693306165ffe99346902f1d` and the identical fork fixture `54c02c083771f503cafcbc2a1b5d3d06271f45aac0a2d6fe6d50b9ad36e2824b`. Each qualification report matches its tested commit, has zero type diagnostics, and has the deliberate TS2322 control. The embedded qualifier requires strict `tsc` exit zero before writing that report.

This is one candidate run and one parent control. It does not pass `c-follows` or any other mixed check. It drives no spec50 pre-prompt direct-mail window, no held role, no distinct source/fork lists and no registration hold. Those required probes remain open.

## C run-list corrections before the next product head

Independent reader `ReadCFinalRunList` found no proposed carry and no repeat of the 20 narrow rows in the remaining lists. It found these gaps: Pi relay `c-repeat` belongs to C, not the later native work; local `handled/answer-behind-a-proxy` is missing for file and SQL state; startup silence and silence with no mail lack SQL coverage; note-cut repeat recovery lacks file-store coverage; and the current child fixtures do not assert the repeat warning or the minute-without-a-store-answer notice. The tester is correcting these selections and fixtures. The conformance aliases reuse the existing before-admission and effect-before-record behaviors and need no duplicate run solely for their labels.

The implementer reports a new reviewer finding on C `b40986ef`: an accepted/crash-returned direct-person card can escape after Stop while Pi is busy. The next full C composition is held for its runtime repair. The existing narrow run remains in progress and is not cancelled. A deferred local composition was also stopped by the shared pod's memory guard before it made a driver commit; no new C remainder was launched. These are open coverage and product findings, not invented failed check results.

## C narrow run and remaining launches on b40986ef

[Run 52613586043](https://github.com/cybermonklabs/legion/actions/runs/52613586043) completed successfully on product `b40986ef56c578e16e561fb891a7f379b04260d6`, with driver `8e51eaae08caf69ef70ae0ec566790a68c1e0ba6` composed at tested commit `6c378dd56b254578aaefe4dcf7c6562adc343f1e`. Its 20 schedule reports say `pass`, `complete`, and no patched lines. All ten exact-head qualifications report zero driver type diagnostics and reject the incompatible-assignment control with TS2322.

The eight own-picture Stop histories cover file and SQL storage, Send and Aside, and previously submitted versus never-submitted messages. Their observed outcomes distinguish `stop-not-known` from `withdrawn`. While each picture was held, after it opened, and after restart, the stopped message had no conversation row, model request or counted effect. The ordinary counter message and attempt-two Retry each showed once. An independent raw-evidence reader is checking those observations and their limits. The negative control for the never-submitted history remains unrun.

The file and SQL late-command rows kept both late commands from running, including after restart and redelivery. In the SQL silent trace, the ordinary compact control changed the compact counts from `[0,0]` to `[1,1]`; the late compact left them at `[1,1]`. Dispatch's final observations are `not_known`, with `isAccepted: false`, not an explicit refusal. The same-event two-session rows also reported pass. Their missing causal controls still need runs.

The remaining b409 rows started without repeating those 20:

| Run | Tested commit | Workflow commit | Selection |
| --- | --- | --- | --- |
| [52618213561](https://github.com/cybermonklabs/legion/actions/runs/52618213561) | `19bf293cda290616bb3cc8ad4cb3a66fb3d280d4` | `31e9f4dc407644eb2892c81b0d165112269149ed` | 72 plain jobs, 119 schedules |
| [52618628099](https://github.com/cybermonklabs/legion/actions/runs/52618628099) | `e2efe8e4c66b9e4aacaf974866f1795c52eb88c4` | `959d8c07c2fabdc6c6f1e4749ce9f0f948795c3d` | 17 held jobs, 31 schedules; proof product `39c0f76387177241a6ab9036b125da01443b6593` |
| [52620850327](https://github.com/cybermonklabs/legion/actions/runs/52620850327) | `2f99c1cb2427a6243407033e0e9813d93c65067c` | `0e3486535f2b005e68a39aff3e8e95a25bb816d4` | Pi fork, file and SQL |

These launches claim no outcome. The plain selection includes the proxy-answer row in both stores. Expiry rows use main listener `3395b1b26c085c67632a6a25f1aecc40fc9f1497`; the fork also uses that exact base and listener.

[The b409 placement decision](dispatch://INFRA-8612/comment/b055b155-f51f-4641-8ab7-3e5125eeb899) allowed these runs while the inherited queued-card Stop gap stays after C. [The silence decision](dispatch://INFRA-8612/comment/0a47dbd5-40b7-4c88-b5c1-43f4451b9836) keeps the local-file `outage/records-silent` row, including startup and no mail, plus the three actual SQL-save rows; no SQL silent-store adapter was integrated. [The held-role setup decision](dispatch://INFRA-8612/comment/de899979-0ae6-42ff-b8a8-aaa7c1102b70) authorizes the native-fork retention setup, whose source review is in progress.

[The C repair-batch decision](dispatch://INFRA-8612/comment/b8f0d1a0-5978-46ee-a6ec-9d403f6cffdf) now assigns five repairs after b409: a stopped Retry's durable mark, prior typed acceptance before Dispatch's read, an unsaved refused card's repeat warning on Retry, releasing later mail after a Stop answer is refused, and legacy fork cards after the fork's first own evidence. Evidence at b409 remains evidence of b409. The new pushed head needs a diff-based per-row run-or-carry decision and independent review before a carry is accepted. No later head is tested by this entry.

No whole mixed-check pass is recorded. File repeat cuts, child warning and unanswered-store behavior, genuine controls, actual kind pods, SQL old-container fencing, and the private receipt workload remain open.

## Guarded loaded-fork candidate and exact parent launched

The guarded fallback uses fixture SHA-256 `814808c1f1b968fbb99949260b648c9dbe09e4b48d096eef088221e8b0d13f13`. The independent source reader found no source blocker. Both arms use the same helper bytes, SHA-256 `2576789c33af63cd3ea428318862be8c79d6478a50ca9e5035717cf9987eb05a`. Each arm must qualify its exact driver before starting a host.

- [Candidate 52621651066](https://github.com/cybermonklabs/legion/actions/runs/52621651066): product `69d9ef35ecc3aa0529586c9cc6156883116324de`, driver `6df1c988603dbef5d07cad5e2e2530febf360ade`, tested `f7eb92fab21ae2c3420f4b4f8a8f53474524bd00`, workflow `45542b544afdc645eff4679afa4d984dc2174133`.
- [Exact parent 52622131508](https://github.com/cybermonklabs/legion/actions/runs/52622131508): product `08a5e8911ce826f89cd210f707768a08ace357b4`, driver `a6ed5df7ea4d5e20e28ef11f05e881bdbd0904d4`, tested `31c26a9b52deb319f97e8f07b0d95e7a4f27939c`, workflow `dae6382b422ce43a37bc2500b7644bfad9aa2f38`.

No outcome or negative-control credit is claimed. A parent registration timeout counts only under the valid loaded-thread cut; a turn-end timeout, source reload or owner substitution does not count.

## C's b409 fork run failed in both stores

[Run 52620850327](https://github.com/cybermonklabs/legion/actions/runs/52620850327) tested product `b40986ef56c578e16e561fb891a7f379b04260d6` with driver `8e51eaae08caf69ef70ae0ec566790a68c1e0ba6`, at `2f99c1cb2427a6243407033e0e9813d93c65067c`. Both `lost-record/pi-fork` reports are complete failures, with no product patches. Both exact-head qualifiers passed with zero type diagnostics and the TS2322 control.

The actual same-process Pi fork duplicates a copied session card after its own new mail and replay. The upgraded variant duplicates a card handled by main before upgrade; the fresh variant duplicates one handled by C before the fork. Both file and exclusive SQL runs fail with `Pi fork shows a copied message 2 times in-the-forking-program`. The fixture first confirms the actual native fork copied each journal entry exactly, kept the source binding on copied records, and showed each copied message once immediately after the copy. It then sends the fork its own mail and replays the copied message, where the second row appears. The raw fresh-file `final-output.log` holds the new second card at line 212; its first card remains in the inherited journal.

This is four observed failing variants, not an artificial negative control. [Tester result 8f8e5a9a](dispatch://INFRA-8612/result/8f8e5a9a-b344-457d-993c-851a1285ecb2) records the failing first-merge portion of `c-lost-record`. The architect [confirmed the finding and put it in C's last repair batch](dispatch://INFRA-8612/comment/7ee2aeb5-a561-40e9-880a-e783552a2544). A card that stands in the fork's own copied conversation counts there, whichever session it names. The repair must be assessed against fresh and upgraded variants, not just rollback.

## C's held run: 28 observed passes, two timing-oracle failures

[Run 52618628099](https://github.com/cybermonklabs/legion/actions/runs/52618628099) used the same product and driver, with observer product `39c0f76387177241a6ab9036b125da01443b6593`, tested at `e2efe8e4c66b9e4aacaf974866f1795c52eb88c4`. Its 17 exact-head qualifiers passed with zero type diagnostics and the TS2322 control. Thirty schedule reports were produced: 28 say pass and complete, and two fail.

Passing rows cover the three message/save/answer kill boundaries in both stores, message kinds, side questions, shell commands, answer refusal, read failure, outage before admission and after exposure, Stop not-known Retry, both late-card kill boundaries, the file burst, and file-store `outage/records-silent`.

Both `outage/line-stops-nothing` rows failed an assertion on the duration rendered inside the notice's reason. Each raw timing record says `toldAfterMs: 60002`, `silentForSeconds: 55`, `requestsForTheLine: 0`. The timer emitted the notice after a minute with the last five-second refusal's reason. The fixture stopped before its recovery and working-agent stages, so those behaviors have no result from these rows. The architect [confirmed that elapsed time is the rule](dispatch://INFRA-8612/comment/965256c2-f5ad-40d5-80b0-79464907eced). Both original failures stay recorded. No complete product pass follows until a corrected run reaches recovery and the working-agent stages.

The selected held list has 31 schedules, but only 30 reports were collected. The missing report is `sql-burst / handled/burst-admission`. Its [job 162827099130](https://github.com/cybermonklabs/legion/actions/runs/52618628099/job/162827099130) failed before starting the host: Docker could not pull the pinned CI image (`unauthorized`, exit 125). The tester used the one allowed runner-only retry for that job in attempt 2; no passing row was repeated. It is not yet a schedule result. No whole mixed-check pass is recorded.

## Narrow C raw crosscheck and limits

Independent reader `ReadCNarrowRaw` found no contradiction in the sampled raw evidence for [the 20 narrow passes](https://github.com/cybermonklabs/legion/actions/runs/52613586043). They remain positive observations at b409, not whole mixed-check passes. The eight returned-card no-Stop companions are not causal discriminators: a284 also passed the four it ran. All 16 Stop variants align Dispatch acceptance with actual typed hand-over, so they do not distinguish those boundaries. A separate accepted-but-not-handed-over Stop observation remains needed if no existing row supplies it. Retry is observed once, not restarted and replayed. The timely Dispatch `!` positive is in the same product's held `handled/shell-command` rows, both stores, rather than the narrow late-command row. The old a284 late row failed only its missing card, not non-execution.

Three candidate-matched causal controls are now running: [cross-session list 52626561725](https://github.com/cybermonklabs/legion/actions/runs/52626561725), [never-submitted Stop 52626797760](https://github.com/cybermonklabs/legion/actions/runs/52626797760), and [late slash 52627029383](https://github.com/cybermonklabs/legion/actions/runs/52627029383). The duplicate-outage-line control runs on the held product in [52627494284](https://github.com/cybermonklabs/legion/actions/runs/52627494284). No negative-control credit is claimed before the exact intended red and its setup evidence are read.

## C plain remainder: all selected schedules accounted for

[Run 52618213561](https://github.com/cybermonklabs/legion/actions/runs/52618213561), tested `19bf293cda290616bb3cc8ad4cb3a66fb3d280d4`, produced all 119 selected schedule reports: 105 say pass, 10 refused and four failed. All 72 exact-head qualifications have zero driver type diagnostics and TS2322 controls. Reports are complete and have no patched lines. These are reported outcomes, not independently qualified passes or a final-C verdict.

The four failed reports are two fixture faults in both stores. In `handled/retry-with-its-own-key`, the real Dispatch attempt 3 has its own event id and key `:3`; its actual card is the third counted row. The separately injected old-key copy is suppressed. The assertion's fixed `[1,2,2]` count incorrectly excludes the real new attempt. In `stop/still-in-envoy`, `@<session UUID>` produces a comment with `mentions: []`, `deliveries: []` and known-empty recipients, so the row times out before a Stop. It must use the supported `dispatch://agent/<UUID>` address. No C product defect is inferred from either.

The ten refusals are the two-store child-save startup and ended-child observer prerequisites, the four command-deadline rows selected without the held product, and the two source-bound person-takeover rows where a natural frame bypassed the pause. Corrected rows need actual runs; none is a pass. The 105 reported passes await an independent raw read and per-row carry decisions at the repaired C head.

## Copied-card replay on D and E

[The answer to the architect](dispatch://INFRA-8612/comment/0dac9a87-5a3f-4823-8661-280c42250a8f) distinguishes source inference from proof. Both hosts have source paths for recognizing cards in the fork's own conversation, but the topic-fork rows currently send only fresh messages. The tester is adding a pre-replay copied-card witness and repeated envelope at a new sequence, with no additional card afterwards. Claude's separate marked-card-fork row already replays but lacks that pre-replay witness. No final D/E result follows.

## Qualified controls and additional real-host observations

### Four C causal controls

Each arm used driver `8e51eaae08caf69ef70ae0ec566790a68c1e0ba6`, real packed Oh My Pi at the product pin, and exact-head qualification with zero type diagnostics and a `TS2322` type-error control. The controls changed product rules, not the assertions. Every selected arm produced a complete report and no patched lines.

| Control | Run and tested composition | Observed intended failure | Green companion |
| --- | --- | --- | --- |
| One handled list shared across sessions; files and SQL | [52626561725](https://github.com/cybermonklabs/legion/actions/runs/52626561725), `6f8bce62099231f23584415e6731397eb3c417d7` | The second session answered handled but had zero cards, expected one | b409 narrow `follows/two-sessions`, both stores |
| Never-submitted typed input is not retained for Stop; file steer and SQL aside | [52626797760](https://github.com/cybermonklabs/legion/actions/runs/52626797760), `02cea09770d02f256e6109676dac40c9ba3c1ade` | Stop omitted the never-submitted message from its withdrawn list; the returned card escaped, including after restart and replay | b409 narrow matching own-picture Stop histories |
| Unaccepted late slash command runs; signed-out Dispatch, after recovery; files and SQL | [52627029383](https://github.com/cybermonklabs/legion/actions/runs/52627029383), `b2d2e5ef7c0a0764842d1d4e1f914c181d5a4d27` | `The late /compact executed`; counts changed `[1,1]` to `[2,2]` | b409 narrow late-command rows with same driver, including a timely compact that ran once |
| Store-unanswered notice said twice; files | [52627494284](https://github.com/cybermonklabs/legion/actions/runs/52627494284), `99798dbe4a4c21a9e1ad508fe2bb601610d6628c` | Began notice count two, expected one | b409 held `outage/records-silent` file row; the mutation is on the same held product `39c0f763` |

These are the intended red observations, not full-check passes. An independent reader is checking the raw cuts and pair bindings. There is no claim for a control on another host, storage history or missing behavior.

### SQL burst runner retry

The only runner retry, `sql-burst` in attempt 2 of [52618628099](https://github.com/cybermonklabs/legion/actions/runs/52618628099), reached the packed host and passed `handled/burst-admission`, complete, at tested `e2efe8e4c66b9e4aacaf974866f1795c52eb88c4`. No patched lines. The setup failure in attempt 1 remains recorded; its unauthorized image pull was not a product failure. This supplies the held run's one missing schedule report, but does not repair the two old elapsed-time oracle failures.

### Codex loaded-fork resume: qualified pair

The exact-parent pair is [candidate 52621651066](https://github.com/cybermonklabs/legion/actions/runs/52621651066), product `69d9ef35ecc3aa0529586c9cc6156883116324de`, tested `f7eb92fab21ae2c3420f4b4f8a8f53474524bd00`, pass/complete; and [parent 52622131508](https://github.com/cybermonklabs/legion/actions/runs/52622131508), product `08a5e8911ce826f89cd210f707768a08ace357b4`, tested `31c26a9b52deb319f97e8f07b0d95e7a4f27939c`, failed loaded-source registration after 90 seconds. Parentage and unchanged product package trees in both compositions were checked directly in Git. Both use fixture SHA-256 `814808c1f1b968fbb99949260b648c9dbe09e4b48d096eef088221e8b0d13f13`, host helper `2576789c…`, zero type diagnostics and `TS2322`.

Independent reader `ReadLoadedForkPair` confirms that the old thread stayed loaded in the same Codex and plugin processes on both arms. Native logs say that resume overrides were ignored for a loaded thread; sampled startup/reload signs are empty. The candidate re-registered the source after its first prompt, and waiting direct and topic messages showed there once. The parent completed its source prompt, but the handoff still named the fork and the source stayed 404 while the fork answered 200. This rules out a dead listener and a prompt that never reached the source. A hung plugin server is the strongest alternative, but does not explain the unmoved hook handoff. Credit the commit as a whole, not the prompt hook alone: another hook bundle changed too.

No evidence here distinguishes which topic list the source got back: both sessions follow topic B. It proves no role move, `/new`, child's direct mail after the switch, hook approval, restart, pod placement, older Codex version, or other host. A B post already shown in the fork was also shown once in the source when it returned; it was waiting for both. The reader found no contradiction in the summary.

### Whole-old-container Pi fence candidate

[Candidate 52625625528](https://github.com/cybermonklabs/legion/actions/runs/52625625528), product b409, immutable fixture `fa12f68cdaa460b15209f9a8356a6ea1fef8299b`, reports pass/complete with no errors. Both old-pod entrypoints qualified. All 124 qualified driver source hashes match the immutable overlay; the extra Codex hooks hash matches the untouched product. The downloaded ciphertext matched its SHA-256 and decrypted successfully. The thawed old process's first write was refused with `SessionLeaseLostError`, no held write was saved, and the journal stayed at 17,524 bytes. An independent raw reader and paired reclaiming-control result are still needed. This is not yet a qualified pair or a whole `c-lost-record` pass.

### Authority and remaining work

The live spec is still v50. Live Verification v44 has exactly the same returned text and content hash (`609a96b9…`) as retained v42; no check requirement changed. The corrected outage rows now run on a new driver whose only change is the approved elapsed-time oracle and its document. File-repeat, child and D/E fork replay fixture additions remain subject to source review and real-host runs. Private file and disk-backed SQL receipt jobs are launched, with no timing verdict yet.

### Independent control crosscheck

`ReadCControlsRaw` confirms the intended raw red in all seven arms. The tester then checked each mutation in Git: its only parent is the matching plain or held product; the whole diff matches the reviewed patch; every product-to-tested package diff is empty; and the green-to-red `scripts/e2e` diff is empty. Outside the driver, each tested pair differs only in the named product source. This closes the reader's composition gap.

The slash control reaches its red only after signed-out Dispatch recovers. It gives no negative-control credit for the 503 or silent states, for execution while Dispatch is away, or for restart and replay. The cross-session control stops before switch-back; the duplicate-notice control covers the running outage with files, not startup, restored notices or SQL.

## Stop after a cross-mode Retry: placement confirmed

[The architect's decision](dispatch://INFRA-8612/comment/dd477ce3-ab6d-43c2-9c51-2d3f2a94d35a) resolves the observation from run 52618213561. Attempt 2's hand-over was saved about five seconds before Stop. Its card waited in Oh My Pi's own queue, where the current plugin cannot remove it. Part C gets only the narrow anti-contradiction credit and needs no new run for this history.

The stronger proof belongs to the small change after C, for both mode orders: Stop names the message as taken back; neither attempt shows or starts a turn; Dispatch marks both as not run. b409 must fail that proof. The already-answered side question remains unchanged. The tester will not count either current row as a complete R11 or late-Stop result.

Part E still needs the real terminal and bridge observation before any program change: if the plugin retains the card it must be removed; if Claude Code already has it the outcome is not known. That behavior is untested here.

## C real-host proof updates

The independent whole-old-container Pi fence pair now qualifies only its named pod-freeze clause. [Candidate 52625625528](https://github.com/cybermonklabs/legion/actions/runs/52625625528) passed with the old process alive after thaw, three held appends refused as `SessionLeaseLostError`, no `done`, and the replacement's SQL journal unchanged at 17,524 bytes through old exit and redelivery. [Reclaiming control 52626165232](https://github.com/cybermonklabs/legion/actions/runs/52626165232) failed at the exact intended error: three old held entries reached SQL and produced two cards. Both fixture trees are byte-identical; qualified source hashes match their immutable bindings. `ReadFenceCandidateRaw` found no blocker for that clause.

Limits: the stage starts Oh My Pi with the exclusive flag rather than the daemon starting it. The control artificially returns the lease holder to the old process. The proof shows a refusal and unchanged journal, not “before touching the database” or exactly where the lease check runs. A freeze between a check and its commit is not driven. In the control `saved: []` counts only the gated append path and is not proof of no SQL write; the leaked journal is the deciding evidence. This is not a whole `c-lost-record` pass.

[Corrected outage run 52630659335](https://github.com/cybermonklabs/legion/actions/runs/52630659335), tested `7c464547b732de0618c7488ed65f7e8d93046660` on held b409, passed with both stores. Both reached the end: a notice after 60,002 ms, no turn for it, later mail while the store stayed silent, exactly one restored notice, and one unavailable/restored pair in the working-agent turn. The quoted reason still said 55 seconds; it is no longer used as the elapsed-time oracle. The two original failed oracle runs stay recorded.

[Corrected person-takeover run 52632006778](https://github.com/cybermonklabs/legion/actions/runs/52632006778), tested `31596cb761d0b800e05563645f71286530e9ec72`, passed with files and SQL after excluding only empty `Envoy-Probe: 1` readiness frames from the uncontrolled-mail guard. [Corrected Retry/Stop run 52636236801](https://github.com/cybermonklabs/legion/actions/runs/52636236801), tested `4064fb08b79f4cc156728a9d496b7dee87b40c7b`, passed all four rows: own-key Retry and mail still in Envoy, with both stores. Genuine later attempts are held for the key discriminator; the comment uses `dispatch://agent/<UUID>`. All exact-head qualifications for these runs show zero type diagnostics and `TS2322`, with complete reports and no patched lines. `ReadCorrectedCNarrow` is checking the raw outcomes before final carry decisions.

## Measured Pi receipt observations and disk gap

`ReadPiReceiptRaw` independently recomputed the ten-minute, 6,361-event / 12,536-copy replay. With files, 11,176 copies counted (5,818 distinct events), 667 were busy and 693 waited but were not busy; p99 was 15 ms and the maximum 65 ms. With SQL, 5,241 counted (4,129 distinct), 642 were busy and 6,653 waited; p99 was 38 ms and the maximum 190 ms. All copies accounted for, without exclusions, give p99 68 ms with files and 143 ms with SQL. No copy lacked a receipt; `currentAfterPeakMs` is zero. The run already has over 100 counted messages, so it needs no quiet replay.

The SQL disk claim is unqualified. Settings samples are all on, but a runner flag and a self-labelled “disk-backed” output do not show the admitted data volume. The architect directed one SQL rerun at C's pushed head with the database container's own data-directory, filesystem/device and durability witness before the first message; the row itself will reject tmpfs or fsync off. The same witness is required for E SQL. The file result stands unless the final diff changes file-record persistence. No full `c-receipt-time` result is recorded: these are Pi relay observations only.

## Setup outcomes that are not product failures

[File-repeat run 52636474283](https://github.com/cybermonklabs/legion/actions/runs/52636474283) never started a host because the tester wrote `lost-record/killed-…` instead of the existing `repeat/killed-…` selectors. [Codex copied-fork run 52635794643](https://github.com/cybermonklabs/legion/actions/runs/52635794643) explicitly refused because the plain product lacks the proof hook this row needs. Unchanged fixture bytes are now rerun with corrected selectors in [52639292171](https://github.com/cybermonklabs/legion/actions/runs/52639292171) and the existing held Codex product in [52639707241](https://github.com/cybermonklabs/legion/actions/runs/52639707241). The file selector run completed with a failure event; its logs are being collected and no cause is yet claimed.

The prior command-deadline run on ordinary held b409 also refused for missing observation fields. Its observation-only supplement is source-qualified; [52637565596](https://github.com/cybermonklabs/legion/actions/runs/52637565596) completed successfully and its raw evidence is being collected. No new product repair follows from the earlier refusal.

## Results of 29 December, late, before the pod's disk was replaced

GitHub deletes the artifacts of each run below 7 days after the run. [The restart document](dispatch://INFRA-8612/artifact/after-restart-tester-md) says where the scripts and fixtures are kept.

### Oh My Pi command deadline, both stores

[Run 52637565596](https://github.com/cybermonklabs/legion/actions/runs/52637565596), tested `bb18cd9dc44855fd9261405729262642b0042e2b` (b409 with observation fields only), driver `8e51eaae`. All four rows are complete and pass, with zero type diagnostics and the type control red. Times are in ms from the first unanswered store call.

| Store | Case | Save returned | Command ran |
| --- | --- | --- | --- |
| files | held 2 s | 2,006 | once |
| files | held 57 s | 57,004 | once |
| files | held past the minute | 61,257 | never; refused at 61,264 |
| files | refused, then saved late | 62,481 (first refusal at 4,006) | never; refused at 62,488 |
| SQL | held 2 s | 2,014 | once |
| SQL | held 57 s | 57,012 | once |
| SQL | held past the minute | 61,266 | never; refused at 61,274 |
| SQL | refused, then saved late | 62,506 (first refusal at 4,010) | never; refused at 62,517 |

Each late command stayed unrun after release, restart and replay, and the person got one reply: "The command was not run: this session could not start it within 60 seconds. Send it as a new message to run it." A retry of the refused save did not restart the minute.

Limits, from the fresh reader `ReadDeadlineRaw`:

- No run has the deadline switched off, so these rows do not show that the 60-second rule caused the refusals. `pi-deadline-disabled.patch` exists and has not run.
- No row has a save that is refused, retried and saved in time. A product that drops every command whose save was once refused would also pass.
- The limit lies somewhere between 57.0 and 61.3 s.
- The row's storage witness repeats the driver's own choice.
- The reader read one of the four reports; I read all four.

This is evidence for parts of `c-handled` and `c-lost-record`, not a pass of either.

### Corrected C rows, read from raw

`ReadCorrectedCNarrow` read runs 52630659335, 52632006778 and 52636236801 and found that all eight rows qualify, each narrowly.

- The takeover row does not assert that the second takeover ran. The raw import record shows it did, in both stores.
- The working agent's notice came after 60,001 ms in both stores; the row does not assert it.
- For own-key Retry, a third native attempt is shown for the comment only.
- The outage rows hold record reads only, so they are no real disk or database outage.

### Repeat with files: no result

[Run 52639292171](https://github.com/cybermonklabs/legion/actions/runs/52639292171) stopped at the type check of my fixture (`host-records-pi-repeat.ts`, TS2367 at line 116) before any host started. It says nothing about the product. The line is fixed and a fresh reader found the fix neutral. The rows have not run again.

### Codex

- [Run 52639707241](https://github.com/cybermonklabs/legion/actions/runs/52639707241), tested `69c1e621a122129ede76f0f7a8a265c90c944e70` (held 69d9): the fork row with a copied card passes. The fork's own completion for event `e81c1654-9884-4d58-803a-c31482fc6b28` was recorded 18 s before the repeat and has neither `sourceEventId` nor `dedupeKey`, so it was not copied from the source's record. No independent reader has read this raw evidence yet.
- [Run 52640407689](https://github.com/cybermonklabs/legion/actions/runs/52640407689), tested `bb6ec19fab8ef3576600cf8e7aec6875ab140fd6` (69d9): role mail through a native resume fails as expected. "The resumed source showed pending mail more than once: role 2 rows, 2 occurrences, direct 2 rows, 2 occurrences."
- [Run 52640600053](https://github.com/cybermonklabs/legion/actions/runs/52640600053), tested `23403138bde2dd73b1dd106e912ba84368de3863` (the exact parent 08a5): fails earlier. "The held SOURCE did not adopt or register after its qualified native /resume prompt."

### What an Oh My Pi receipt means

`ScoutPiFlushCapability` read the pinned source. With files, the save writes the bytes and does not call fsync, so a receipt survives a process loss and not a power loss. With SQL, the save waits for the commit of its own connection, with synchronous commit set on. Neither receipt run recorded, per receipt, that this save path was used.

### Limits of the plain C run (52618213561) that were not recorded before

- `corrected-then-stopped` asserts only that nothing contradicts, and has no restart.
- `behind-a-picture` accepts the old or the corrected command running once; the old one ran.
- `shownOnce` in the follows rows has no quiet wait, so a late duplicate would pass.
- `origin/session-dispatch-collision` asserts that the message shows once, not who it is attributed to.
- The proxy row never forwards a request, so "sent on, reply lost" is not driven.
- No plain positive has a control of its own.
- The SQL receipt files say `storage: "file"`; that field comes from the placement and must not be quoted.

## Part C at b409: the rows that had no result

Product `b40986ef56c578e16e561fb891a7f379b04260d6`, driver `ed04b675a2f7655dae63dadaf852d90b52e1b7ed`. Each job type-checked the driver first, with a type error of its own as the control.

| Run | Row | Store | Result | What the raw evidence shows |
| --- | --- | --- | --- | --- |
| [52656531978](https://github.com/cybermonklabs/legion/actions/runs/52656531978) | `lost-record/pi-fork-written-by-main` | files, database | fails as intended in both | The control for the fork repair. Today's release (`3395b1b2`) wrote the card in the fork. After the upgrade, the fork's conversation holds that card and a second one of the same message. The fork's own records held no completion of the message before the further copy, and one after it. |
| [52657311481](https://github.com/cybermonklabs/legion/actions/runs/52657311481) | `handled/burst-admission` | database, on held build `39c0f763` | pass | All 16 messages stand in order in the conversation, and in order in the one request that followed the busy reply. |
| [52657257060](https://github.com/cybermonklabs/legion/actions/runs/52657257060) | `lost-record/pi-ended-child` | files, database, on observer build `f01bc221` | pass | The program was killed after the main agent's notice of the first message was saved and before that message's record was. After the restart, the later message got one notice of its own, and the first one did not show again. |
| [52657198664](https://github.com/cybermonklabs/legion/actions/runs/52657198664) | `repeat/killed-before-the-note` | files | pass | The kill came before the line was written, and left the conversation file unchanged. The message then ran once, with no line about a repeat. A message of another session and a person's message. |
| same run | `repeat/killed-after-the-note` | files | pass | As above, but the note of the hand-over was saved. The message ran once, with the line that it may be a repeat. |
| same run | `lost-record/pi-child-repeat` | files, database | pass | The subagent got two copies. Only the second says that it may be a repeat. Neither the main agent nor the other subagent got one. |
| same run | `lost-record/pi-child-save` | files, database | **fail** | Two faults, [reported](dispatch://INFRA-8612/comment/8e96d147-434f-4165-a7ca-1071b0b902b5): a second copy of a topic post is answered `done` before the first copy is saved, and the outage notice starts a turn in an idle subagent. The row stopped at the second one. |
| [52660406792](https://github.com/cybermonklabs/legion/actions/runs/52660406792) | `lost-record/pi-child-save`, driver `f108a8cb0a26bcda5b8499f15825fedc5e9bf64d` | files, database | **fail**, by the two known faults alone | The row now notes both faults and goes on to its end. Each message came once, also after a minute in which the store gave no answer, and the mail of the main agent and of the other subagent went on meanwhile. The notice that the store answers again starts a turn too. The architect decided that neither fault fails part C. |
| [52657833646](https://github.com/cybermonklabs/legion/actions/runs/52657833646) | `stop/stopped-while-read` | database | fails as intended | The control: the Stop's answer says "not run" of a message that the agent had already read. |
| same run | `repeat/retry-after-an-unsaved-card` | database | fails as intended | The control: the Retry of a card that the agent had read came without the repeat line. |
| same run | `stop/refused-stop-answer` | database | fails as intended | The control: later mail waits while Dispatch refuses the Stop's answer. |
| same run | `stop/stopped-retry-killed` | database | fails as intended | The control: a Retry that a Stop had taken back shows again after a kill. |

The list of what runs again at the pushed head is [tester-c-run-or-carry-md](dispatch://INFRA-8612/artifact/tester-c-run-or-carry-md).

## Part C at its pushed head 39aaf09e

Product `39aaf09edf24c70b459cd449c282aaedef511149`, the head of #16358. Driver `f108a8cb0a26bcda5b8499f15825fedc5e9bf64d`. Packed Oh My Pi `18.18.6-sami.20261229-194819`. Each job type-checked the driver first, with a type error of its own as the control. No build had a patch. These are results of rows, and no whole check passes here.

The architect takes `skills/envoy/SKILL.md` out of part C with one more push, and [these results count for that head](dispatch://INFRA-8612/comment/65b5d0bb-a32b-4683-b621-0fee71cc26d2).

| Run | Row | Store | Result | What the raw evidence shows |
| --- | --- | --- | --- | --- |
| [52675120204](https://github.com/cybermonklabs/legion/actions/runs/52675120204) | `lost-record/pi-fork-written-by-main` | files, database | pass | A card that today's release (`06f2ab4d`) wrote in the fork stands once in the fork's conversation after the upgrade and a further copy. The control on `b40986ef`, [52656531978](https://github.com/cybermonklabs/legion/actions/runs/52656531978), holds it twice in both stores. |
| same run | `lost-record/pi-fork-upgraded`, `lost-record/pi-fork-fresh` | files, database | pass | The fork gets its own mail and its followed topics in the forking program, in a new program and after a return, beside a run of today's release. Both failed as parts of `pi-fork` on `b40986ef` ([52620850327](https://github.com/cybermonklabs/legion/actions/runs/52620850327)). |
| [52675282024](https://github.com/cybermonklabs/legion/actions/runs/52675282024) | `stop/stopped-while-read` | database | pass | The Stop's answer names nothing as taken back. Dispatch says "Its outcome is not known." The control named the read message as withdrawn. |
| same run | `repeat/retry-after-an-unsaved-card` | database | pass | The Retry came as the person's words with the line "This may be a repeat". The control came without the line. |
| same run | `stop/refused-stop-answer` | database | pass | Later mail showed while Dispatch refused the Stop's answer. In the control it waited. |
| same run | `stop/stopped-retry-killed` | database | pass | The Retry that the Stop took back stayed away after a kill, and Dispatch says that its outcome is not known. The first attempt, which the agent had read before an earlier kill, then came again as a card with the repeat line. In the control the stopped Retry showed again. |
| [52675236269](https://github.com/cybermonklabs/legion/actions/runs/52675236269) | `stop/stop-not-known-retry` | files, database, on held build `b3f53cae` | pass | Each message stands once. Each Retry came once, as a card that names attempt 2. |
| same run | `conformance/read-failure` | files, on `b3f53cae` | pass | One notice that the store doesn't answer, one that it answers again, and the held message and the later one once each. |
| same run | `outage/before-admission` | database, on `b3f53cae` | pass | The same. |
| private runner | `receipt-time/requested-save` | database, on `b3f53cae` | pass | See below. |

The four controls of the repair rows are in [52657833646](https://github.com/cybermonklabs/legion/actions/runs/52657833646).

**The notice "stream recreated"** stands several times in some of these conversations. The driver causes it: it hands some frames over under a stream id of its own (`direct-host-delivery`), and the plugin reports a changed stream. It stands in the same rows on `b40986ef`.

### Receipt time with the database

The replay of the busiest ten minutes, 6,361 events and 12,536 copies, recomputed from the raw samples:

| Copies | Number | Median | p99 | Longest |
| --- | --- | --- | --- | --- |
| Counted: the agent was free and no earlier message waited | 2,485 | 4 ms | 51 ms | 208 ms |
| An earlier message waited | 9,354 | 5 ms | 114 ms | 364 ms |
| The agent was busy | 697 | 44 ms | 229 ms | 233 ms |
| All | 12,536 | 5 ms | 149 ms | 364 ms |

- The limit is 2,000 ms. No copy lacks a receipt, none was sent again, no event is missing or shown wrongly, and the agent was current again at once after the peak minute.
- **The disk:** the database container's own witness, taken before the first message, shows its data directory on an ext4 disk, with `fsync`, `full_page_writes` and `synchronous_commit` on. All 21 later samples agree. This settles the open point of the run at `b40986ef`, whose p99 was 38 ms for 5,241 counted copies and 143 ms for all.
- **Limit:** the settings are read in the watcher's own session, not in the plugin's.
- This is the Oh My Pi relay part with the database alone. The file part stands at 15 ms from `b40986ef`.

The plain rows and the two pod rows follow.

### The plain rows

[52675175816](https://github.com/cybermonklabs/legion/actions/runs/52675175816): 37 jobs with 56 reports. Every selected row has a complete report, and every report passes. I counted the messages in the raw conversations too.

| Rows | Stores | What the raw evidence shows |
| --- | --- | --- |
| `stop/own-picture-stop`, a message that was submitted before the kill; steer and aside | file, sql | The Stop ends the turn. The attempt is saved as "not known", and the person reads the same. At `a284c746` these rows were red in 52598708944 |
| `stop/own-picture-returned-card`, submitted; steer and aside | file, sql | The message comes back as one card, with the line that it may be a repeat |
| Both rows with a message that was never submitted; steer and aside | file, sql | Pass, with no message twice |
| `stop/still-in-envoy` | file, sql | A Stop does not take back a message that Envoy still holds. It then runs once, and a restart and a second send do not run it again |
| `stop/retried-then-stopped`, `stop/stopped-while-asking`, `stop/behind-a-picture` | file, sql | No message shows twice. No attempt is told as not run while its words show |
| `stop/corrected-then-stopped` | sql, two runs | The same. This row always opens the SQL store, so the job named "file" was a second SQL run |
| `handled/retry-with-its-own-key` | file, sql | The Retry shows one more time, and the later copies and the restart add none: 1, 2, 2 for the message and for the comment |
| `handled/later-attempts`, `retry-in-the-other-mode`, `corrected-words`, `after-answer` | file, sql | Pass. A Retry that must show, shows once |
| `handled/retry-killed-at-the-row` | file, sql | After the kill the Retry comes back once, with the repeat line |
| `upgrade/legacy-takeover` | file, sql | A message that the older build showed stands once after the Retry, a second send and a restart. The person reads why it was not shown again |
| `upgrade/killed-at-the-take` | file, sql | No message is hidden. With the first send still in the stream and a Retry in the other mode, the message shows twice, which the spec's limit "At the upgrade" allows. A restart adds none |
| `upgrade/other-mode-after-the-upgrade`, `over-an-older-build` (file), `over-an-older-build-on-the-database` (sql) | file, sql | Pass |
| `expiry/reconnect-losses` | file, sql | Two losses, two notices, and the three messages around them once each |
| `expiry/unread-losses` | file, sql | Five losses, five notices. The mail between them arrives |
| `expiry/two-losses-quiet-control` | file | Pass |
| First rows, once each: `follows/two-sessions`, `gap/told-on-return`, `origin/session-dispatch-collision`, `event-restore/database-restore` | file | Pass |
| First row, once: `startup/waiting-mail` | sql | Pass |

### The two pod rows, on `b40986ef`

[52656975029](https://github.com/cybermonklabs/legion/actions/runs/52656975029), in real kind pods. Both pass, complete and with no patch. The later repairs do not reach them, so they carry to `39aaf09e`: neither has a Stop, a Retry of a typed message or a fork.

- **`rollback/new-old-new`:** one conversation went through four pods with different ids: the new image, the older image, and the new image two times. Each of its five messages stands once. The older build's command did not run again.
- **`handled/answer-behind-a-proxy`:** two commands and two side questions, with a proxy that refuses and with a tunnel that is refused. Each ran once and got one answer.

**With this, each row of part C's list has its result or its carry at `39aaf09e`.** `lost-record/pi-child-save` is not among the green rows: it is red by the two known faults in subagents (52660406792), which the small change after part C repairs.

### The control of the repeat line

[52679978066](https://github.com/cybermonklabs/legion/actions/runs/52679978066): `repeat/killed-after-the-note` on `b40986ef`, with one change: `withRepeatNote` in `packages/pi-envoy/src/missed-messages.ts` returns the message without its line. The control build is `f2628251015af2e41b781f5e93090ef9c79b8137`, and the driver is `ed04b675`, as in the passing file run 52657198664. The passing SQL run is 52618213561.

| Store | Result | What it shows |
| --- | --- | --- |
| file | fails as intended | The kill came at the same place: the note was saved, the line was not, and nothing had run. The message came back once, without the line. Its command then ran once |
| sql | fails as intended | The command had started before the kill. The message came back once, without the line, and the agent ran the command a second time |

Both fail with "The message did not come once more with the line that it may be a repeat". The row stops at its first failure, the message of another session. So this control did not reach the person's message, which comes second.

### Part C at its last head `3931362c`

[52691122168](https://github.com/cybermonklabs/legion/actions/runs/52691122168): `repeat/killed-after-the-note` on `3931362c75ec1a920e0753cf3cc908b18d96cd5e`, as spec v52 words the repeat line. The driver is `1476b1ac24204853b8df0dc3fdef23909cffa4d2`, and the tested commit is `0ed67b4f05ab6a9ce9d189561eebc3eb38e8bc92`.

| Store | Result | What it shows |
| --- | --- | --- |
| file | pass | After the kill, each message shows once with "This may be a repeat: the session ended before it could tell whether you had this message." No advice follows. Each command ran once |
| sql | pass | The same |

The control is the row on a build that adds no line, 52679978066: it fails in both stores. The other results of part C count for `3931362c`, since the commits after `d8a888da` change two test files and these words only.

## Part D at `a4de762f`

- **Product:** `a4de762f7048e7dbe75f596426b2956a81f5b22b` (#16935), on part C's `d8a888da`. The product with a hold on the record store is `b7f270fa06ef507e443e24704b68a6e5399b035b`.
- **Driver:** `30cb831d0a8f316223c2942ec2ea4e527e7540fa` for runs 52688438954 and 52688525698 and for the containers, else `dfdfda0decbea4421404a695a700f27ecad0b7eb`.
- **This is not a pass of part D or of a whole check.** [The review of this head](dispatch://INFRA-8612/comment/a9800e82-9759-41eb-ae26-831c8d39f020) found five cases that none of the rows below drives. Rows for them are in the section on its third review.
- **One row is red:** `expiry/unread-losses`. Its cause is the listener, as the section on the third review says.

### Codex, real packed hosts

| Run | Tested commit | Result |
| --- | --- | --- |
| [52688438954](https://github.com/cybermonklabs/legion/actions/runs/52688438954) | `c8d9a13e` | 12 rows pass |
| [52688525698](https://github.com/cybermonklabs/legion/actions/runs/52688525698) | `07f2ee56`, with the hold | 10 rows pass. Four hook rows are red through the row's own fault: it looked for a hook's note after the plugin had rightly deleted it |
| [52691739694](https://github.com/cybermonklabs/legion/actions/runs/52691739694) | `9cb69aeb`, with the hold | 19 rows pass, the four repaired hook rows among them |
| [52691807188](https://github.com/cybermonklabs/legion/actions/runs/52691807188) | `fbf0be02` | 41 rows pass, 1 fails |

- **52688438954:** `handled/cut-off-turn`, `follows/fork-topics-new-process`, `handled/source-collisions`, `follows/loaded-fork-resume`, `follows/loaded-new-resume`, `handled/new-thread-role-absent`, `handled/new-thread-role-held`, `handled/loaded-role-resume`, `handled/new-thread-interrupted`, `handled/pod-new-thread-interrupted`, `handled/pod-turn-interrupted`, `handled/turn-interrupted`.
- **52688525698:** `handled/code-mode-turn-end`, `handled/dropped-hook`, `handled/effect-before-record`, `handled/record-before-answer`, `follows/fork-topics-save-before-register`, `follows/fork-topics`, `handled/queued-before-next`. `handled/dropped-hook` ran here with Escape and with a kill, in ordinary mode and in code mode.
- **52691739694:** `handled/code-mode-escape`, `handled/code-mode-first-output`, `handled/dropped-hook`, `lost-record/marked-card-fork`, `handled/before-effect`, `handled/nats-restore`, `handled/topic-message`, `handled/answer-not-taken`, `handled/codex-delayed-person`, `handled/codex-first-row-only`, `handled/spilled-message`, `handled/codex-go-back`, `handled/pod-restart-and-kills`, `handled/pod-thread-archived`, `handled/custom-endpoint`, `handled/hook-context`, `handled/shared-server`, `handled/nats-restore-person-and-topic`. `handled/dropped-hook` ran here as the row without a fault, in both modes.
- **52691807188:** `handled/burst-admission`, `expiry/reconnect-losses`, `expiry/two-losses-quiet-control`, `follows/new-session`, `follows/restart-backlog`, `follows/role-message`, `handled/after-answer`, `handled/later-attempts`, `handled/over-20000-records`, `handled/side-question`, `handled/answer-waits`, `handled/codex-queue-refused`, `handled/new-thread-unloaded`, `handled/pod-new-thread`, `handled/pod-thread-deleted`, `handled/pod-thread-unloaded-own-process`, `handled/pod-thread-unloaded`, `handled/new-thread-unloaded-queued`, `handled/new-thread-unloaded-shared`, `handled/pod-new-thread-queued`, `handled/pod-thread-unloaded-queued`, `handled/kill-at-the-row`, `handled/pod-thread-unloaded-queued-shared`, `handled/retry-in-the-other-mode`, `upgrade/killed-after-the-hook`, `handled/late-while-dispatch-is-away`, `follows/lost-controller-lane`, `origin/session-dispatch-collision`, `lost-record/quoted-native-line`, `lost-record/record-deleted`, `upgrade/replay-inode-follows`, `upgrade/attempt-two-after-72h`, `upgrade/torn-sent-return-and-back`, `upgrade/torn-sent-upgrade`, `lost-record/unseen-post`, `upgrade/killed-at-the-take`, `upgrade/other-mode-after-the-upgrade`, `upgrade/legacy-takeover`, `upgrade/return-and-back`, `handled/corrected-words`, `handled/retry-with-its-own-key`.

**The red row, `expiry/unread-losses`:** a message expired unread while Codex and the listener were down, and Codex was told of it. Codex was killed 100 ms after the plugin had recorded that notice. A second message expired unread. Codex started again and handled a new message, and was not told of the second loss within three minutes. The plugin's records hold no trace of a second notice. The run kept no listener log, so it does not show which side lost it. [52697978114](https://github.com/cybermonklabs/legion/actions/runs/52697978114) runs the row again with that log.

**The fork's copied card, `follows/fork-topics`:** the fork's completion of that card was written 18 seconds before the repeat. It names neither the source event nor the dedupe key, and the source's own completion names both. So it comes from the card's text and not from the other session's records.

### Codex in a replacement container that got only the issue volume

In each run the old container was gone, and `/home/legion`, `/tmp` and `/run/legion` were empty in the new one. The raw evidence was read for each.

| Run | Deleted | What was seen |
| --- | --- | --- |
| [52692310962](https://github.com/cybermonklabs/legion/actions/runs/52692310962) | while idle | Four waiting messages show once each. A topic that the session does not follow never comes. Without the volume nothing shows |
| [52692368481](https://github.com/cybermonklabs/legion/actions/runs/52692368481) | before the line | No line and no record at the deletion, one of each after the replacement |
| [52692419978](https://github.com/cybermonklabs/legion/actions/runs/52692419978) | between line and record | One line and no record, then one of each |
| [52692472161](https://github.com/cybermonklabs/legion/actions/runs/52692472161) | between record and answer | One of each, unchanged. The side question is not asked again |
| [52692536330](https://github.com/cybermonklabs/legion/actions/runs/52692536330) | right after the answer | The same |

**Controls:**

| Run | The broken rule | What was seen |
| --- | --- | --- |
| [52695655500](https://github.com/cybermonklabs/legion/actions/runs/52695655500) | The record is written before the line | The message shows 0 times: "Duplicate or missing conversation effect after replacement" |
| [52695691210](https://github.com/cybermonklabs/legion/actions/runs/52695691210), [52695738584](https://github.com/cybermonklabs/legion/actions/runs/52695738584) | A side question's answer is not kept | The model is asked once more: "Replacement re-asked side question model" |

### Controls of the Codex rows

Each one changes one rule in the product. Each is red with the sentence that was written down before the run.

[52692755163](https://github.com/cybermonklabs/legion/actions/runs/52692755163), 26 jobs:

| Row | The broken rule | Sentence |
| --- | --- | --- |
| `handled/answer-waits` | notice-at-the-first-refusal | told of the waiting answer after |
| `handled/later-attempts` | retry-by-message-id | 2 rows for HOST-RECORDS-retry-under-its-own-key |
| `follows/new-session` | one-list-for-all-sessions | rows for HOST-RECORDS-one-event-to-two-sessions |
| `handled/answer-not-taken` | record-before-notice | whose message is recorded |
| `handled/topic-message` | own-rows-before-the-start-not-read | A message showed 2 times |
| `lost-record/unseen-post` | no-adopted-follows | rows for HOST-RECORDS-never-shown |
| `handled/answer-waits` | sign-in-untold | not told of the waiting answer as often |
| `handled/kill-at-the-row` | own-rows-before-the-start-not-read | showed again |
| `handled/after-answer` | answer-before-record | answered before the completion was in the file |
| `handled/pod-restart-and-kills` | thread-is-the-session | Codex plugin registration for |
| `handled/pod-restart-and-kills` | current-thread-only | showed again in a new thread after a kill between its line and its record |
| `handled/pod-restart-and-kills` | own-rows-before-the-start-not-read | changed the rows of HOST-RECORDS-after-confirmRow |
| `handled/pod-new-thread` | new-thread-is-a-new-session | the session to show HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-new-thread` | older-thread-keeps-the-mail | The thread that has the message did not show it once: HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-thread-unloaded` | unload-is-not-seen | the session to show HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-thread-deleted` | stops-at-a-deleted-thread | the session to show HOST-RECORDS-after-the-delete |
| `handled/pod-thread-archived` | archived-is-deleted | showed again though an archived thread shows it |
| `handled/pod-new-thread-queued` | taken-from-loaded | The thread that has the message did not show it once: HOST-RECORDS-in-the-older-threads-queue |
| `handled/pod-new-thread-interrupted` | interrupted-stays | the session to show HOST-RECORDS-in-the-interrupted-threads-queue |
| `handled/pod-thread-unloaded-queued` | unloaded-stays | the session to show HOST-RECORDS-in-the-unloaded-threads-queue |
| `handled/pod-thread-unloaded-queued` | older-end-unmarked | the session to show HOST-RECORDS-in-the-unloaded-threads-queue |
| `handled/pod-thread-unloaded-own-process` | not-asked | The thread that has the message did not show it once |
| `handled/new-thread-unloaded` | not-asked | The thread that has the message did not show it once |
| `handled/new-thread-interrupted` | not-asked | The thread that has the message did not show it once: HOST-RECORDS-in-the-interrupted-threads-queue |
| `handled/new-thread-unloaded-queued` | not-asked | The thread that has the message did not show it once: HOST-RECORDS-in-the-unloaded-threads-queue |
| `handled/new-thread-unloaded-shared` | not-asked | The thread that has the message did not show it once: HOST-RECORDS-in-the-older-sessions-queue |

[52693790917](https://github.com/cybermonklabs/legion/actions/runs/52693790917), 4 jobs:

| Row | The broken rule | Sentence |
| --- | --- | --- |
| `follows/fork-topics` | Cards from the copied part of a fork's conversation are not read | The fork showed its copied card again after its repeat |
| `handled/new-thread-role-held` | A held role counts as none | A message that Codex did not have at /new did not reach the new session that holds the role: topic. `handled/new-thread-role-absent` passes beside it, as it must |
| `upgrade/torn-sent-upgrade`, `upgrade/torn-sent-return-and-back` | A torn `sent` file stops the takeover | A torn sent file prevented valid old history and pending mail from migrating |

[52691877042](https://github.com/cybermonklabs/legion/actions/runs/52691877042): a hook that writes no note makes the repaired `handled/dropped-hook` red with "The hook gave its message and left no "finished" note".

### Claude Code in part D

It keeps no records of its own there, so these rows only show that it does what main does. [52689017975](https://github.com/cybermonklabs/legion/actions/runs/52689017975), tested commit `6ebb7288`:

| Rows | Versions | Result |
| --- | --- | --- |
| Fork in the same process, killed before its registration, and in a new process | 2.1.311, 2.1.358 | Pass |
| Early and late Stop | 2.1.311 | Pass |
| First half of the four upgrades | 2.1.311, 2.1.358 | Complete |
| `/clear` after a fork | 2.1.311, 2.1.358 | The new session gets no mail of topics that it does not follow. Red at a later step: "The first session after its /resume lost previously owed mail". Main has that fault too, and [part E repairs it](dispatch://INFRA-8612/comment/5bb49c88-ec6e-4ed0-9112-00930cd66a61) |
| The same on main, as the control | 2.1.311 | Red at the first step: the session after `/clear` got mail on a topic that it does not follow |

[52689139406](https://github.com/cybermonklabs/legion/actions/runs/52689139406): main's own eleven Claude Code suites on part D's code, 112 tests, 0 failed.

### What these rows cannot show

- Rows that wait for part D's next push did not run: `outage/*`, `handled/outage-line`, `conformance/read-failure`, `handled/pod-thread-unreadable`, and a fork whose own file refuses its first save.
- No row starts Codex as a Legion worker.
- These rows allow one extra copy, so they cannot show that a repeat is hidden: `upgrade/killed-at-the-take`, `upgrade/killed-after-the-hook`, `handled/corrected-words`, `handled/retry-in-the-other-mode`, and the topic message of the two loaded `/resume` rows in the thread that was left.

## Part D at `a4de762f`: the cases of its third review

These rows were written after the list above, for faults that the review found by reading. The product did not change. [The plan that answers them](dispatch://INFRA-8612/comment/e7c4ea20-c1a8-431f-8f37-69a56ae32798) goes into the next push, and each row runs again there.

| Row | Result | What Codex or Dispatch showed |
| --- | --- | --- |
| `handled/new-thread-role-waiting` | Red, [52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097) | A card that waited with Codex at `/new` showed in both sessions. The two other `/new` rows with a role passed in the same run |
| `handled/worker-plugin-restart` | Red, [52700554863](https://github.com/cybermonklabs/legion/actions/runs/52700554863) | A Legion worker's card waited in Codex's queue over a kill. After the resume it stood there twice and showed twice |
| `handled/worker-killed-before-the-add` | Red, [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539) | A person's message to a Legion worker never came after a kill before the add. Dispatch showed it as sent and accepted, with no error, until the row ended five minutes later |
| `upgrade/source-event-under-another-envelope` | Red, 52703797539 | A GitHub and a Slack event that today's release had shown each showed again in another envelope. New events showed once |
| `handled/pod-thread-archived-queued`, `handled/pod-thread-deleted-queued` | Pass, 52703797539 | The message showed once in the new thread. The archived thread's queue still held it at the end |
| `upgrade/queue-history-unreadable-once` | Red, [52707421382](https://github.com/cybermonklabs/legion/actions/runs/52707421382) | At its first start the new build could not read the queue history of a message that today's release had shown. The history was readable again before the message came again, and the message showed twice |
| `follows/resume-hook-cut` | Red, [52709613702](https://github.com/cybermonklabs/legion/actions/runs/52709613702) | After `/resume`, the first prompt's hook wrote its record and could not write the handoff. A minute after the next prompt the earlier session was still not registered. The run before it, in 52707421382, refused, because the row looked for words of the hook that Codex does not keep |

**Part D's early code `06306b86b95dfe2ac976804723ea478bcc22a9bd`, not its head:** all rows of this table pass, the six red ones too, and so do `handled/new-thread-role-person` and `handled/new-thread-role-moved-kill`. Run [52735923432](https://github.com/cybermonklabs/legion/actions/runs/52735923432), driver `51836a2ae562cbbdf052f118da17536b6445b964`. The whole Codex list still has to run at part D's pushed head.

**The cause of the red `expiry/unread-losses` is the listener, not part D.** `frontTold` in `packages/envoy/cmd/listener/expiry_notice.go` takes the second loss as told, though the session only got the first notice. With that function alone changed, the row passes on Codex, all five losses included: [52701750855](https://github.com/cybermonklabs/legion/actions/runs/52701750855), against three red runs with today's listener in [52697978114](https://github.com/cybermonklabs/legion/actions/runs/52697978114). The repair comes with the next listener change, and [it does not hold part D](dispatch://INFRA-8612/comment/8230fafa-6736-4f7a-bf6d-f34758d54f0d). On Oh My Pi the sharper row passes with today's listener, in both stores ([52704323153](https://github.com/cybermonklabs/legion/actions/runs/52704323153)), so only Codex can show the repair.

## Part D at `81925484`, its approved head

Judged against spec v54 and Verification v45.

- **Product:** `81925484899de66d16a62efc0644ca49889b5685` (#16935). The product with a hold on the record store is `a21bec7944e23b3b57a82a45167f4a55bc2cc113`: the same code and one patch that can stop the store at a named step.
- **Driver:** `3a764026ed91fe57385e23c5b275adf1131c7a27`. The rows that ran again used `2166e4f4da39e0617a553fec6eea7d4fc539eec8`.
- **Every row has its result, and none shows a fault of part D.** It is not a pass of a whole check: each check named by these rows also has runs that later parts deliver.
- **"Pod" in a row's name** means a Codex on the CI machine with a pod's session id. Only the replacement containers are real containers.

**All of these results count for `fbb8fe48ec7d1549f997f4ea74a7a7263c6034e2` too, part D's head with the newest `main`.** Compared line by line, part D's own change differs only in three documents and in the two files of `packages/envoy` that were taken out. What `main` brought into the plugin's sources (#17277) is read only by the modules that draw Dispatch's live view.

### Codex at `81925484`

[52780462610](https://github.com/cybermonklabs/legion/actions/runs/52780462610), the plain product: every row passes except the four in the table "Red at first". [52780515725](https://github.com/cybermonklabs/legion/actions/runs/52780515725), the product with the hold: every row passes except two in that table.

**Red at first**

| Row | Cause | Now |
| --- | --- | --- |
| `expiry/unread-losses` | The listener's `frontTold` takes the second loss as told. Part D does not change it | Passes with a repaired listener, six losses and five notices (the fifth and sixth share one): `a2bd9004` and `12ab13b6` in [52794728694](https://github.com/cybermonklabs/legion/actions/runs/52794728694). Without the repair it stays red, which is the control |
| `conformance/store-unavailable` | My matrix ran it on the product without the hold, and it refused to run | `outage/before-admission` makes the same test, and passes |
| `upgrade/torn-sent-upgrade`, `upgrade/torn-sent-return-and-back` | The rows waited for the old words of a warning | Pass: [52785916899](https://github.com/cybermonklabs/legion/actions/runs/52785916899) |
| `handled/codex-delayed-person` | Its real half passes. Its own control waited 35 s, and this head lets a queue run name its line for 40 s | Pass with its own control: [52785957716](https://github.com/cybermonklabs/legion/actions/runs/52785957716) |
| `handled/codex-first-row-only` | Codex wrote both rows before the row could stop it, so the run showed nothing | Pass: [52785957716](https://github.com/cybermonklabs/legion/actions/runs/52785957716) |

**The rows whose red at an earlier head is their control:**

| Row | Red at | Green at `81925484` |
| --- | --- | --- |
| `handled/worker-plugin-restart` | `a4de762f`, [52700554863](https://github.com/cybermonklabs/legion/actions/runs/52700554863) | yes |
| `upgrade/source-event-under-another-envelope`, `handled/worker-killed-before-the-add` | `a4de762f`, [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539) | yes |
| `upgrade/queue-history-unreadable-once` | `a4de762f`, [52707421382](https://github.com/cybermonklabs/legion/actions/runs/52707421382) | yes |
| `follows/resume-hook-cut` | `a4de762f`, [52709613702](https://github.com/cybermonklabs/legion/actions/runs/52709613702) | yes |
| `handled/new-thread-role-waiting` | `a4de762f`, [52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097) | yes |
| `follows/resume-shared-topic`, `follows/resume-shared-topic-role` | `06306b86`, [52744902799](https://github.com/cybermonklabs/legion/actions/runs/52744902799) and [52747381171](https://github.com/cybermonklabs/legion/actions/runs/52747381171) | yes |

### Replacement containers at `81925484`

All five pass on their raw evidence. After each cut every message has one line and one record.

| Cut | Run |
| --- | --- |
| None: four messages wait while the container is replaced, and each shows once. A topic that the session does not follow never shows. The control without the volume is refused with "no rollout found" | [52780755526](https://github.com/cybermonklabs/legion/actions/runs/52780755526) |
| Before the line | [52781242626](https://github.com/cybermonklabs/legion/actions/runs/52781242626) |
| Between line and record | [52781911426](https://github.com/cybermonklabs/legion/actions/runs/52781911426) |
| Between record and answer | [52782304396](https://github.com/cybermonklabs/legion/actions/runs/52782304396) |
| After the answer | [52782566579](https://github.com/cybermonklabs/legion/actions/runs/52782566579) |

A side question that is cut before its line gets a record and no answer, and is not asked again. It was the same at `a4de762f`.

### Controls at `81925484`

Each control changes one rule in the product. Unless the table says otherwise, it is red with the sentence that was written down before its run.

[52782624537](https://github.com/cybermonklabs/legion/actions/runs/52782624537), 37 controls:

| Row | The broken rule | Sentence |
| --- | --- | --- |
| `handled/answer-waits` | notice-at-the-first-refusal | told of the waiting answer after |
| `handled/later-attempts` | retry-by-message-id | 2 rows for HOST-RECORDS-retry-under-its-own-key |
| `follows/new-session` | one-list-for-all-sessions | rows for HOST-RECORDS-one-event-to-two-sessions |
| `handled/answer-not-taken` | record-before-notice | whose message is recorded |
| `outage/records-damaged` | records-told-again | told exactly once that its records give no answer |
| `outage/records-damaged` | records-told-at-once | that its records give no answer |
| `handled/topic-message` | own-rows-before-the-start-not-read | A message showed 2 times |
| `lost-record/unseen-post` | no-adopted-follows | rows for HOST-RECORDS-never-shown |
| `handled/answer-waits` | sign-in-untold | not told of the waiting answer as often |
| `handled/kill-at-the-row` | own-rows-before-the-start-not-read | showed again |
| `handled/after-answer` | answer-before-record | answered before the completion was in the file |
| `handled/pod-restart-and-kills` | thread-is-the-session | Codex plugin registration for |
| `handled/pod-restart-and-kills` | current-thread-only | showed again in a new thread after a kill between its line and its record |
| `handled/pod-restart-and-kills` | own-rows-before-the-start-not-read | changed the rows of HOST-RECORDS-after-confirmRow |
| `handled/pod-new-thread` | new-thread-is-a-new-session | the session to show HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-new-thread` | older-thread-keeps-the-mail | The thread that has the message did not show it once: HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-thread-unloaded` | unload-is-not-seen | the session to show HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-thread-deleted` | stops-at-a-deleted-thread | the session to show HOST-RECORDS-after-the-delete |
| `handled/pod-thread-archived` | archived-is-deleted | showed again though an archived thread shows it |
| `handled/pod-new-thread-queued` | taken-from-loaded | The thread that has the message did not show it once: HOST-RECORDS-in-the-older-threads-queue |
| `handled/pod-new-thread-interrupted` | interrupted-stays | the session to show HOST-RECORDS-in-the-interrupted-threads-queue |
| `handled/pod-thread-unloaded-queued` | unloaded-stays | the session to show HOST-RECORDS-in-the-unloaded-threads-queue |
| `handled/pod-thread-unloaded-queued` | older-end-unmarked | the session to show HOST-RECORDS-in-the-unloaded-threads-queue |
| `follows/fork-topics` | fork-copied | The fork showed its copied card again after its repeat |
| `handled/new-thread-role-held` | role-as-none | A message that Codex did not have at /new did not reach the new session that holds the role. `handled/new-thread-role-absent` passes beside it, as it must |
| `handled/new-thread-role-person` | role-as-none | did not reach the new session |
| `handled/dropped-hook` | no-note | The hook gave its message and left no "finished" note |
| `handled/pod-thread-archived-queued` | archived-queue-counts | Other words than I wrote down, the same fault: "A message that waited in the queue of a thread that a person archived was lost: the new thread does not show it" |
| `handled/pod-thread-deleted-queued` | deleted-queue-counts | The same, for a thread that a person deleted |

**The torn `sent` file:** its control in that run waited for old warning words and counts for nothing. [52786008535](https://github.com/cybermonklabs/legion/actions/runs/52786008535) replaces it: both upgrade rows are red with "A torn sent file prevented valid old history and pending mail from migrating".

**Seven controls stayed green.** At this head the rule that they broke does not decide those rows alone, so taking it out changed nothing. New ones replace them:

| Row | The rule that the new control breaks | Result |
| --- | --- | --- |
| `handled/new-thread-unloaded`, `handled/new-thread-interrupted`, `handled/new-thread-unloaded-queued`, `handled/new-thread-unloaded-shared` | A new thread outside a pod is a session of its own | Red as written, "the session to show HOST-RECORDS-…": [52786277410](https://github.com/cybermonklabs/legion/actions/runs/52786277410) |
| `handled/new-thread-role-moved-kill` | A message that Codex had at a kill, and that is nowhere now, is given again | Red as written, "did not show in the resumed new thread": [52788441973](https://github.com/cybermonklabs/legion/actions/runs/52788441973) |
| `handled/pod-thread-unloaded-own-process` | The end of an older thread is not the end of the current one | Red as written, "the session to show HOST-RECORDS-waiting-at-the-new-thread": [52788441973](https://github.com/cybermonklabs/legion/actions/runs/52788441973) |
| `handled/new-thread-role-absent` | A session without a role leaves the older session's mail alone | Red as written, "Without a role, a message of the older session showed before a person resumed it": [52789367888](https://github.com/cybermonklabs/legion/actions/runs/52789367888) |
| `handled/pod-thread-unreadable` | A thread's file that cannot be read stops the records | Red as written, "A message showed while the records gave no answer": [52791812497](https://github.com/cybermonklabs/legion/actions/runs/52791812497) |

- **What the first of these does not show:** it stops the new session's own mail, before the row looks at the older session's queue. That the three rows with a queue notice such mail in the wrong thread was shown at `a4de762f`, with the same rows: [52692755163](https://github.com/cybermonklabs/legion/actions/runs/52692755163). Outside a pod no single rule keeps that mail apart, since each thread has a mailbox of its own.
- **Two more controls of the unreadable file stayed green** ([52786277410](https://github.com/cybermonklabs/legion/actions/runs/52786277410), [52789367888](https://github.com/cybermonklabs/legion/actions/runs/52789367888)). Three places read that file, and each of them took out only some. The last one takes out the rule where all three read.
- **Three more controls that stayed green,&#32;**[**52786353223**](https://github.com/cybermonklabs/legion/actions/runs/52786353223)**:** the same rule about a role on the three rows with a queue. It does not decide there, because Codex already has the message.

### Claude Code at `81925484`

It keeps no records of its own in part D, so only the first half of the four upgrades ran: what today's release leaves behind.

- **2.1.358:** complete, [52782759582](https://github.com/cybermonklabs/legion/actions/runs/52782759582).
- **2.1.311 and 2.1.355:** complete, [52785916899](https://github.com/cybermonklabs/legion/actions/runs/52785916899). A Legion worker has 2.1.355 since main moved its pin during this list, so part E's rows have to follow.

### What the rows at `81925484` cannot show

- **The first tool call after `/new`** is refused until the new session is ready, for up to a minute. It is the same on main: [52751982314](https://github.com/cybermonklabs/legion/actions/runs/52751982314).
- **No row drives these:** a fork that reads a copied hook context, items without a saved identity, `/new` while the old session's save hangs, a return to the older session before the move, a role that is not known at the take, the prompt hook's wait of 2 s, and a notice after a single refusal.
- **`c-receipt-time` and `c-take-back`** have no Codex run in part D.

## The Oh My Pi change #16987 at `3600514b`: its four new rows

- **Product:** `3600514bedbfb65253bb148cef7c9eac5ff254c7`. Parent: `3931362c75ec1a920e0753cf3cc908b18d96cd5e`. Driver: `113117e71db54e9f8d121713b6019c3ed5030cef`.
- **This is not a pass of #16987.** [Its review](https://github.com/cybermonklabs/legion/pull/16987#pullrequestreview-6557061259) asks for one change, so these rows run again at its next head, with 108 jobs of the older Oh My Pi rows that the change can reach.
- Each row ran with the session's records in a file and in a database. Head: [52710294427](https://github.com/cybermonklabs/legion/actions/runs/52710294427). Parent: [52710368744](https://github.com/cybermonklabs/legion/actions/runs/52710368744).

| Row | What it shows | Head | Parent |
| --- | --- | --- | --- |
| `repeat/typed-retry-after-a-kill` | A kill loses the line of a person's typed message. Its Retry shows once and says that it may be a repeat | Pass | Red: "The Retry of a message that the agent may have had before a kill came without the line that it may be a repeat" |
| `stop/saved-before-not-known` | A Stop stands in the session's records before Dispatch is told that the outcome is not known | Pass | Pass, so only its control proves it, and only with the database |
| `lost-record/pi-child-answers-late` | A message to a subagent stays open until its model has answered. After two stops without an answer the main agent gets it | Pass | Red: "Envoy was answered done for a message that the subagent's model had not answered and that the main agent had not got" |
| `follows/pi-saves-refused` | `envoy_subscribe` answers in time while the records can't be saved | Pass | Red: "envoy_subscribe kept the agent's turn waiting for 30087 ms while the session's store gave no answer" |

| The broken rule | Row | Result |
| --- | --- | --- |
| A follow waits ten minutes for its save | `follows/pi-saves-refused`, database | Red, [52712545053](https://github.com/cybermonklabs/legion/actions/runs/52712545053): the turn waited 30074 ms |
| A Retry never says that it may be a repeat | `repeat/typed-retry-after-a-kill`, file and database | Red, [52712975820](https://github.com/cybermonklabs/legion/actions/runs/52712975820): the same sentence as on the parent |
| Dispatch is told of a Stop before it is saved | `stop/saved-before-not-known`, database | Red, [52713100110](https://github.com/cybermonklabs/legion/actions/runs/52713100110): "Dispatch was told that the outcome is not known before the session's own records held the Stop" |
| The main agent doesn't get what a subagent had twice | `lost-record/pi-child-answers-late`, file | Red, [52712735454](https://github.com/cybermonklabs/legion/actions/runs/52712735454): "The main agent did not get the message that its subagent had twice and did not answer" |
| The main agent gets it after the first stop | `lost-record/pi-child-answers-late`, file | Red, [52712879618](https://github.com/cybermonklabs/legion/actions/runs/52712879618): "The main agent got the message before its subagent had stopped twice without an answer" |
| A model error counts as an answer | `lost-record/pi-child-answers-late`, database | Red, [52712401922](https://github.com/cybermonklabs/legion/actions/runs/52712401922): the same sentence as on the parent |

**What these rows don't show:** the first attempt's late copy after its Retry shows the same words a second time, both times with the line that they may be a repeat. The rows accept that, because no written rule covers this order.

### The same change at `e0690c4c`

- **Product:** `e0690c4c11a499aa2317c83c2452e3b62df249ef`.
- **The four new rows** pass on file and on database: [52731293427](https://github.com/cybermonklabs/legion/actions/runs/52731293427). `lost-record/pi-child-save` and `lost-record/pi-ended-child` pass on both too: [52732440434](https://github.com/cybermonklabs/legion/actions/runs/52732440434).
- **The older Oh My Pi rows that the change can reach, 106 jobs:** 86 pass in [52732638218](https://github.com/cybermonklabs/legion/actions/runs/52732638218). 19 need a build with the test's hold in it, and 17 of them pass there: [52735524745](https://github.com/cybermonklabs/legion/actions/runs/52735524745). `deadline-edge` passes on both stores in [52739147314](https://github.com/cybermonklabs/legion/actions/runs/52739147314), on a build that keeps the observed step too.
- **`roles-sql` was red once, through the fixture.** It killed the program 17 ms after the agent had asked for the role, before the plugin had saved it. With a fixture that waits for the agent's answer it passes: [52736042811](https://github.com/cybermonklabs/legion/actions/runs/52736042811), driver `3e6f285b57a4da7069f658f4c1b42daa2a790ae2`.
- **Subagents on worker threads,** nine at once, sessions in files. Each cell has its run. The first two rows use driver `99640c98edaad4f02c7807f5ac42222ce99473ac`, the third `25dc5417ef58a454a56b2c8d0b0de0e2356c212c`.

| Row (`lost-record/…`) | Before, `3600514b` | `e0690c4c` |
| --- | --- | --- |
| `pi-thread-answers-late` | green, [52739863547](https://github.com/cybermonklabs/legion/actions/runs/52739863547) | green, [52739738958](https://github.com/cybermonklabs/legion/actions/runs/52739738958) |
| `pi-thread-ended-in-the-save` | red, [52739863547](https://github.com/cybermonklabs/legion/actions/runs/52739863547) | green, [52739738958](https://github.com/cybermonklabs/legion/actions/runs/52739738958) |
| `pi-thread-parks-in-the-save` | green, [52741862381](https://github.com/cybermonklabs/legion/actions/runs/52741862381) | red, [52741758095](https://github.com/cybermonklabs/legion/actions/runs/52741758095) |

- **The red row at `e0690c4c`:** the main agent was told of a message that its subagent had answered. It is the known fault of the parked subagent, and the next head repairs it, as the next part shows. The same row in [52739863547](https://github.com/cybermonklabs/legion/actions/runs/52739863547) counts for nothing, since it stopped on a wrong assertion of the fixture.

### The same change at `cf3e876f`

- **Product:** `cf3e876f0bde80c85aaad7365c33f4748c83b158`. Driver of the older rows: `3e6f285b57a4da7069f658f4c1b42daa2a790ae2`.
- **Subagents on worker threads:** `pi-thread-answers-late`, `pi-thread-ended-in-the-save` and `pi-thread-parks-in-the-save` all pass: [52752211000](https://github.com/cybermonklabs/legion/actions/runs/52752211000). The last one was red at `e0690c4c`. Now the parked subagent gets the message and the main agent is told of none.
- **Run again, because the seven new commits can reach them, 18 jobs:** all pass, on file and on database.

| Rows | Run |
| --- | --- |
| `pi-child-answers-late`, `pi-child-repeat`, `late-while-dispatch-is-away`, `side-question-while-away` | [52752748726](https://github.com/cybermonklabs/legion/actions/runs/52752748726) |
| `pi-child-save`, `pi-ended-child` (build with the observed step) | [52752897555](https://github.com/cybermonklabs/legion/actions/runs/52752897555) |
| `answer-waits`, `answer-behind-a-proxy` | [52753758484](https://github.com/cybermonklabs/legion/actions/runs/52753758484) |
| `message-kinds`, `side-question`, `shell-command`, `answer-not-taken` (build with the test's hold) | [52753944286](https://github.com/cybermonklabs/legion/actions/runs/52753944286) |

- **The late side question's card,** read in the saved conversation of `side-question`: at `e0690c4c` ([52732638218](https://github.com/cybermonklabs/legion/actions/runs/52732638218)) it said "needs no answer" and also `expects_reply: required` with a reply command. At `cf3e876f` those two fields are gone. No row asserts this; a package test does (`consumer-delivery-cards.test.ts`).
- **Carried from `e0690c4c`, 92 older jobs.** No row reads the fields that the card lost. The rows that read the reply about a command look for the word "unknown", which the new text still has. No row waits the ten minutes after which the new notice for an older Dispatch comes.
- **Not seen on a real host:** that notice, which the change's package tests drive (none after nine minutes, one after ten), and a kill of the program while the main session saves a subagent's late answer.

## The fault in production: sessions told again and again that messages may be missing

- **Row:** `expiry/listener-change`, on a real Oh My Pi. Three sessions answer all of their mail under listener 59.3.0 (`aa4eb952`). Then another listener takes its place while they run. Mail lives 6 minutes in place of 72 hours, and the new listener's cycle is 20 seconds in place of 60.
- **Bar:** the table under "The repair" below has them, counted from the last listener's start (dispatch://INFRA-8612/comment/77a7f581-fd36-4afe-89e5-58ade07f25d9).
- **Production's listener `0250dabb`:** red in [52719040955](https://github.com/cybermonklabs/legion/actions/runs/52719040955), driver `06daae2ce177c16da5b9c3756a0ba6bdb37f9af7`, with "Sessions that had answered all of their mail were told again and again that messages may be missing".

| Session | Plugin 16.12.1 (`d2167016`) | main's plugin (`e3cdd5b3`) |
| --- | --- | --- |
| Ended once and came back | 5 notices | 5 notices |
| Never ended, quiet | 2 notices | 1 notice |
| Never ended, busy | 0 | 0 |

- **Cause, shown by the listener's records:** its first pass over the old mail comes while the sessions' relays are starting. Each session then counts as having read nothing, so its answered mail is recorded as owed.
- **A green that proves nothing:** [52713198447](https://github.com/cybermonklabs/legion/actions/runs/52713198447) had a listener with a cycle of 2 seconds, and its first pass came too late to meet starting relays. The row now refuses in that case.
- **A second fault, seen in 52713198447:** one message that really expired brought a second false notice after the session's next answer. By the architect's decision, #16404 ends it.
- **The repaired listener:** `d75e229e98b9d56e1505f9558b7535b191385b01` (#17169). Its bars and its runs follow under "The repair".

### The repair

| Form | Came back | Busy | Quiet |
| --- | --- | --- | --- |
| Directly from 59.3.0, without old records | 0 | 0 | 0 |
| Roll-out from `0250dabb` with its wrong records, one copy of the stream | at most 1 | at most 1 | 3 or 4 don't hold the merge |
| Roll-out from `0250dabb`, three copies, as in production | at most 1 | at most 1 | 0 |

- After that, three new connections bring no notice, and one message that really expires unread is told once. In the roll-out form it goes to the session that already had its false notice.
- With one copy, a third or fourth notice for the quiet session doesn't hold the merge (dispatch://INFRA-8612/comment/27906fc6-f605-4b07-bd8c-9f09320aa0ef). The next small listener change ends it.
- **Control of the roll-out form:** `0250dabb` in both places is red on both plugins in [52723484590](https://github.com/cybermonklabs/legion/actions/runs/52723484590). The session that came back was told 5 more times.
- **The first form of the repair,** `0bf17ef869aea3d7877ed97c9aa93314345762c3`: the direct form is green on both plugins in [52723956471](https://github.com/cybermonklabs/legion/actions/runs/52723956471). In the roll-out form the counts were 1, 0 and 2, over the bar of that time and within the bar above.
- **The final repair `d75e229e98b9d56e1505f9558b7535b191385b01` with three copies, as in production:** [52732168167](https://github.com/cybermonklabs/legion/actions/runs/52732168167), driver `e152aa65f31294997bf98094986f572bc9923ff5`. Each cell is came back / busy / quiet, counted from the last listener's start.

| Form | Plugin | With the repair | Control, `0250dabb` at the end |
| --- | --- | --- | --- |
| Directly from 59.3.0 | 16.12.1 | 0 / 0 / 0, green | 5 / 0 / 0, red |
| Directly from 59.3.0 | main's | 0 / 0 / 0, green | 5 / 0 / 0, red |
| Roll-out from `0250dabb` | 16.12.1 | 1 / 0 / 0, green | 5 / 0 / 0, red |
| Roll-out from `0250dabb` | main's | 1 / 0 / 0, green in the third run | 5 / 0 / 0, red |

- **The last part that didn't run:** the driver sent the message 2 ms after it had asked for the pause of the session's mail, and with three servers the pause wasn't in force yet. So the message wasn't lost, and the session showed it. The driver now waits for the pause (`59bee14fc3ea5015018f6f5244297ed87c548574`), and with a pause that holds long enough the job is green in [52743775108](https://github.com/cybermonklabs/legion/actions/runs/52743775108), driver `b25c93b094d873ec591ba8cc4bfb02bfb3603662`: 1 / 0 / 0, nothing after three new connections, and the lost message told once. In [52738217182](https://github.com/cybermonklabs/legion/actions/runs/52738217182) between the two, the counts were the same and the last part didn't run either: the mail was let go 44 ms after the message's life had ended, one server still had it, and the session showed it. 17 seconds later the listener told that session once that messages may be missing. That is by design: for a message with less than 5 seconds to live it doesn't trust the session's position (`ExpiryFrontMargin`).
- **The final repair with one copy:** the direct form is green on both plugins in [52729107243](https://github.com/cybermonklabs/legion/actions/runs/52729107243). The roll-out form with main's plugin is green in [52733186403](https://github.com/cybermonklabs/legion/actions/runs/52733186403): 1 / 0 / 3, and the lost message told once. With 16.12.1 it is 1 / 0 / 3 too, and the quiet session got a fourth notice after the new connections (second attempt of the same run). That job is red on this count alone, which doesn't hold the merge, and it stopped before the lost message.
- **Really lost mail on the final repair `d75e229e98b9d56e1505f9558b7535b191385b01`:** `expiry/two-losses-quiet-control`, `expiry/reconnect-losses` and `expiry/unread-losses` are green on file and on database in [52729257363](https://github.com/cybermonklabs/legion/actions/runs/52729257363).
- **Runs that count for nothing:** 52728762693, and the four `-3copies` jobs of 52729107243. The rig started one NATS server in place of three, so they stopped before their first step.

### One lost message told more than once: #16404, `main` and the next listener change

- **Row:** `expiry/listener-change` with one more step. After one message is really lost, the session goes on answering, and the row counts how often it's told of that loss. The spec's R3 allows one notice.
- **False notices, #16404 at `8ab3fbaa`:** gone in all eight jobs of [52780606998](https://github.com/cybermonklabs/legion/actions/runs/52780606998). Only the new step is red there.

**The short step, three answers:**

| Listener | Run | Notices for one lost message |
| --- | --- | --- |
| #16404 `8ab3fbaa` | [52780606998](https://github.com/cybermonklabs/legion/actions/runs/52780606998) | 2 in seven jobs, 3 in one |
| `main` `289bbb8c` | [52788070559](https://github.com/cybermonklabs/legion/actions/runs/52788070559) | 4 in both jobs |
| The next listener change `12ab13b6`, before its repair | [52788741027](https://github.com/cybermonklabs/legion/actions/runs/52788741027) | 2 in all four jobs |

**The long step, answers until no notice came for longer than a message lives** ([52789308651](https://github.com/cybermonklabs/legion/actions/runs/52789308651), driver `6aa2bfb7862207190ec6aefee47e778668a3d508`):

| Listener | Job | Notices | Last one, in message lives after the loss |
| --- | --- | --- | --- |
| #16404 `8ab3fbaa` | one server | 3 | 1.11 |
| #16404 `8ab3fbaa` | three servers, handed on by `0250dabb` | 3 | 0.25 |
| `main` `a6f21eca` | one server | 10 | 1.29 |
| `main` `a6f21eca` | three servers, handed on by `0250dabb` | 3 | 0.25 |

- **They end in all four jobs.** At the end the session's record holds no open place and no waiting loss.
- **A green long step says only that they end.** It isn't a pass of R3, since each job told one loss at least three times.
- **On `main` it is chance when they end,** by the code and the records: the place closes only when the walk, which brings a proof, sees the moved front before the writer that runs with a registration.
- **Limits:** one job for each line of the long step, and in the three-server pair both listeners came out the same.
- **Next:** the repair in the next listener change has to bring one notice for one lost message.


Document token: sha256:d41c052cec20abcdfe16d46edb02f898ebb04835a57fafcd1e398c0b2f9d9d78
