# Topics and waiting mail of a real Claude Code fork

The repaired `clear-after-fork` fixture is an E positive check on Claude Code `2.1.311` and `2.1.358`.
It has not been built, type checked, linted or run.
The other three selector names and their controls are unchanged.
Only this guide and `host-records-claude-fork-topics.ts` were changed; driver integration, matrices and product code were not.

## Authority and placement

[The architect's placement decision](dispatch://INFRA-8612/comment/5bb49c88-ec6e-4ed0-9112-00930cd66a61) says: “Part D neither made it nor repairs it; part E ends it.”
The captured loss below is inherited from main, not a D blocker.
The old green `clear-after-fork` result counts for nobody.
E must show every waiting post once in its own session on both Claude versions.
The captured D run is its negative control.
No result here is a pass for final E or a result carried to a later D head.

The architect read main, D and E's working copy and ran nothing.
Their source finding is that `createDeliveryDedupe()` is made once per program and identifies a message by its event, not its session.
After the fork shows a post, `dedupe.claim` rejects the source session's copy and the host answers `done` without a line.
Their E source finding is that sessions with records return before this guard.
These are the architect's source-read findings, not a tester-observed code-causation result.
The earlier in-memory-ledger hypothesis in the lost-mail report is superseded by that finding.

The separate package test required by the same decision belongs to E: two sessions in one program get the same post, once each.
Its negative build lets a session with records pass through the program-wide guard.
This host fixture neither implements that package test nor substitutes for it.

D `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed` stores Claude follows in per-session replay files.
E's host-record runs must demonstrate that the actual store is `host records`.
A replay-file result proves no E host-record persistence claim.
Neither the repaired fixture nor this guide changes D's running Claude code.

## Frozen inputs and captured failure

| Input | Identity |
| --- | --- |
| Repaired `host-records-claude-fork-topics.ts` | SHA-256 `436388d92efb82b2ddfea25fa51372d21a022d713861a2f3a03370d738451c05` |
| Superseded fixture used by the captured run | SHA-256 `94c1820a432211229b71b62c4a3301cdde54849298d064fbe96d1f3987cf17a2` |
| Superseded guide before this repair | SHA-256 `c68176f0b6f20ecbaf44ed2445cdafdf9abbfb0d21a3a053070dbb5af6fd8e9a` |
| Product in captured run | `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed` |
| Tested commit | `2ec7ad19020947f0575f6a9a3e7b2288d3d69d93` |
| Workflow | `0fb633083bce3623e208c95022892857d09f3c71` |
| Driver | `04dadb89e2b35dde7205fe82fabca86dee9cc94f` |
| Captured run | [52569188215](https://github.com/cybermonklabs/legion/actions/runs/52569188215) |

`d-claude-fork-source-binding.json` records that tested commit's sole product parent, an empty product-package delta, the driver and the old fixture hash.
It is evidence for that captured run only.

In `ev-d-claude-fork-efafa944/`, every old report said pass, including `clear-after-fork`.
Raw mail and transcript evidence instead show this:

| Version | Source session | Lost stream sequences | Consumer sequence after resume | Source-session relay frames |
| --- | --- | --- | --- | --- |
| `2.1.311` | `7579d89d-a0d0-478e-89f9-8da0300c9c52` | 8, 13, 20 | 26 | `tester-claude-fork-topics-311/evidence/follows-clear-after-fork/relay.jsonl:74-82` |
| `2.1.358` | `f710de66-6c2b-4520-8ff8-c30803a5026d` | 8, 14, 20 | 27 | `tester-claude-fork-topics-358/evidence/follows-clear-after-fork/relay.jsonl:57-65` |

Each source session answered those three B posts `received` and `done` within milliseconds after `/resume <first>`.
None of the three markers appears in that session's final transcript or saved replay ledger.
A fresh B post did show after resume.
`claude-resume-lost-mail-evidence.json` preserves each exact event id, words, stream sequence, session, delivery time and answer time.
`claude-resume-lost-mail.md` describes the captured order.
The parent receipt's product is superseded; its raw loss is not an execution of this repaired observer.

Spec47 R2 says: “The record is the session's own. What the same program showed to another session hides nothing”.
Verification42 `c-follows` requires every post the session was owed to show once.
The source session was not replaced by `/clear`; its B mail was owed to that source, independently of the fork's row.

## Registration and invocation

Keep the existing wire script and four selectors:

```text
follows/fork-keeps-topics
follows/fork-killed-before-registration
follows/clear-after-fork
follows/fork-in-a-new-process
```

`driver.sh` copies the fixture through `integrate-fixtures.py`.
`claude-fork-topics-wire.py` registers it in `host-records-scenarios.ts` and `host-records-options.ts` before the driver is bundled.
Its existing placement remains `local` only because Claude receives the commands in a real terminal.
No second rig, proof patch or new-process-fork mutation is introduced.

```bash
bash scripts/e2e/host-records-relay.sh --host claude --case follows --schedule <name> --evidence-dir <new directory>
```

The pinned version is `2.1.311`.
Pass `--claude-version 2.1.358` for the other version.
For a base-plugin control, pass `--base <40-hex commit>` and `HOST_RECORDS_STAYS_ON_BASE=1`.
A base run without an explicit `HOST_RECORDS_STAYS_ON_BASE=0` or `1` is refused.
`0` selects the head plugin; `1` selects the base plugin.
`programs.jsonl` must identify the plugin actually loaded before a control is credited.

The existing main control is `e513b78e3ce5e4e8634d380a7c1c4c6afdd88197`.
The same-process loss control is withdrawn D `dec5ec719e74cee2dbc16d58b82b62f3326f426a`.
Its former branch name is not proof that the commit remains available; a future driver must be able to archive the exact control commit.
This repair does not change either control or any matrix row.

## What each selector judges

Every selector starts a source session, follows A and B, receives real mail on both, then leaves A through its own tool call.
A and B are unique real topics, not saved-state injections.

| Selector | Judged behavior |
| --- | --- |
| `fork-keeps-topics` | `/branch` moves the running program into a fork. B shows once and A does not. After killing the program and resuming the fork, the same holds. The existing restart does not purge listener interests; this selector alone does not prove restoration from the fork's own file. |
| `fork-killed-before-registration` | The proxy holds the fork's first `/v1/interests/subscribe`, snapshots both own stores, and the process is killed. The fork's listener interest is purged to HTTP `404` before restart. Its own chosen store held B without A at registration and at the kill, and the restarted fork receives B once, not A. |
| `clear-after-fork` | Keeps exact old B publications and their per-session interests, checks source and live-fork backlog on same-process resumes without purging, preserves the new-round assertions, then separately kills, purges and restarts each source/fork to judge its actual saved follow list. |
| `fork-in-a-new-process` | Another process opens `--fork-session`. It follows neither A nor B and receives neither. No new mutation or claim was added. |

Claude's same-process fork command is `/branch`, not `/fork`.
`/fork` in the pinned version starts background work and leaves the current session in place.
[Claude's session documentation](https://code.claude.com/docs/en/sessions.md) describes `/branch` as copying the transcript and switching the running process to write to it.
The fixture verifies the actual `SessionStart` source, session id and process, and the same-process fork's own `forkedFrom.sessionId`.
It waits for a saved transcript, typing a prompt first when necessary.

### `clear-after-fork`: waiting mail first

1. Fork the source in the same program; publish the existing before-clear A/B round and retain the exact returned descriptors.
   The source is inactive and live; its actual listener row, not the fork's current list, determines whether it was subscribed to B.
2. `/clear` the fork and run the existing A/B-negative round in the replacement conversation.
   Keep the source live and watched.
   Mark the just-cleared fork non-live for these new publications: R5 does not require an ended session to receive new mail.
   It is not queried as a live interest recipient and its `listenerTopics` is `null`, not a fabricated empty listener response.
3. Follow C in the cleared conversation.
4. `/resume <fork>` without purging anything.
   Capture the target's registration before the command; require a fresher registration after it.
   Check the prior relevant descriptors before publishing a new topic round.
   This first return to the session ended by `/clear` does not require newly owed B from its ended interval.
   Preserve the existing fresh B-once, A/C-absent assertions.
5. `/resume <first>` without purging anything.
   Before another topic round, require every retained B descriptor owed to this inactive source to show once in the source's own transcript and settle there.
   A fork's row or answer cannot satisfy it.
   The source has the three pre-existing B posts from the old reproduction when the real interests still subscribe it.
   Preserve the existing new B-once, A/C-absent assertions afterward.
6. Return once more to the now-live fork.
   The B post published while the source was current is owed to the inactive live fork when its real interest includes B.
   Check that post in the fork's own transcript and settlement, plus every retained irrelevant A/C marker.
   Publish no extra topic round at this last return, so both B backlogs are consumed before the restoration experiment.
7. Kill the program only after those unpurged checks.
   For each of the source and fork, capture its own saved files and registration, purge its departed listener interest to HTTP `404`, and resume it in a real new process.
   Require a fresh registration, then compare the actual saved user-topic list and actual listener user-topic list with exactly B.
   Remove only that session's own direct-address topic from the comparison.
   Kill it before restarting the other.

Purging an interest row can change the resume path or consumer state.
For that reason, no purge precedes the old waiting-mail check.
The separate later restart isolates own-list restoration after the waiting B posts were already judged.
The fixture neither deletes nor manufactures those waiting publications, changes their identities, rewrites a replay file, nor directly injects delivery frames.

## Exact mail observers and evidence

`topicMail` now returns and stores every topic publication's actual `eventId`, canonical `topic`, exact `words`, JetStream `streamSequence` and relay-delivery floor.
`published-mail.jsonl` is written at each publication before a later mail assertion can fail.
The descriptor includes a recipient snapshot for every watched session: id, live/current status, listener topics and that session's persisted topics in the actual chosen store.
An old B post is owed when that recipient was live and its real listener topics at publication included B; the current session's list is never copied to another recipient.
The persisted list is retained beside that actual routing evidence and is checked independently after the later purged restart.
A missing owed backlog is `REFUSED`, not a vacuous pass.

On each resume, a unique direct message is shown and settled before the backlog check, bounding earlier stream mail without a new topic marker.
The observer then waits on real own-session settlement, not an arbitrary added sleep, for up to 120 seconds.
An already-settled old message with no own row is classified immediately as loss.
The pre-existing `typedInto` terminal delay and the new-round `topicMail` absence window were not changed by this repair.

A backlog relay copy must match the exact event id, topic, words and stream-sequence header.
A transcript count uses `matching(transcript, targetSession.id, words)`, whose eligible-row filter rejects another session, sidechains, subagents and summary rows.
Every owed B post requires exactly one such own row and a `done` answer on an exact own-session copy, with no `nak`.
Every retained irrelevant A/C post requires no own row and no own relay copy.

`backlog-outcomes.jsonl` contains one explicit row per checked publication and session before assertions run.
Each row holds the exact identity, recipient snapshots, expected count, own row UUID/session/type, own relay frames with all answers and times, and separately named other-session copies with their answers.
It records one of these outcomes:

- `shown-once-and-settled`
- `lost-on-own-session`
- `waiting-on-own-session`
- `repeated-on-own-session`
- `unsettled-on-own-session`
- `irrelevant-mail-on-own-session`
- `not-owed-and-absent`

The own-session failure signatures are:

```text
The first session after its /resume lost previously owed mail on its own session: {"session":...,"eventId":...,"topic":...,"words":...,"streamSequence":...} (0 own rows, ... own frames; answers: ...)
The live fork after returning from the first session lost previously owed mail on its own session: ...
<who> repeated previously owed mail on its own session: ...
<who> did not settle previously owed mail on its own session: ...
<who> got irrelevant mail on its own session: ...
```

`<label>-backlog-transcript.jsonl`, `<label>-backlog-replay.json` and `<label>-backlog-records.jsonl` preserve the corresponding own files.
The explicit own loss and exact `received`/`done` answers distinguish the inherited program guard failure from a report-only verdict or another session's success.

`registrations.jsonl` preserves the listener registration responses and their `updated_at` values.
After a resume, `registered` reuses the existing five-argument `newRegistration(listener, session, ended, what, ms)` helper, then requires a nonempty client instance and `updated_at` strictly greater than the target's captured pre-command value.
It does not demand a changed client-instance id for a same-process switch and cannot accept the unchanged old registration row.
The `SessionStart` hook separately proves that the requested target was resumed by the original process with the same `/proc` start time.
The purged-restoration starts use `launched` to record and verify the real new Claude process and loaded plugin.
No timestamp, PID, session id or store record is fabricated.

`restored-follows.jsonl` records the store, expected B, actual saved list and actual listener list after the purged restart.
`before-the-listener-purge-*` and `after-the-purged-restart-*` preserve the files.
The exact errors are:

```text
The resumed session's own saved list is wrong: <session>
The resumed session did not restore its own saved list without the listener's row: <session>
```

The existing `topic-mail.jsonl`, `<label>-transcript.jsonl`, `<label>-records.jsonl` and `<label>-replay.json` remain the new-round evidence.
`held-registration.jsonl` and the at-registration/at-kill snapshots remain the kill-before-registration evidence.

## Stores and E boundaries

`storeOf` derives the store from real first-session files containing B without A.
`replayTopics` reads `state.topics` in the replay file.
`recordTopics` reads this session's `follow-change` rows, either `replace` or `change` with added/removed topics.
A list in both stores, an unknown shape, or no usable first-session store is refused rather than guessed.
If the fork later holds a list in the other store too, `savedTopics` refuses that ambiguity.

Credit an E persistence run only when the actual chosen store is `host records`.
Credit D replay-store observations only as replay-store observations.
The E package two-session guard test, host session-database runs, native transport, pod replacement, role behavior and replay-write failures are separate checks.
This local relay fixture proves none of them.

## Setup refusals and genuine failures

`setup` converts unmet prerequisites to `REFUSED`.
They include the real source/fork creation, known plugin selection, a valid source store, saved fork transcript and `forkedFrom`, real command acceptance and typed marker after the switch, and a listener purge reaching HTTP `404`.
A resume with no actual retained owed B descriptor is also refused: it did not establish the backlog premise.
An unknown or ambiguous persisted-file shape is refused, not interpreted as product loss.

After those prerequisites, stale or missing registration, exact owed mail missing/repeated/unsettled, irrelevant A/C delivery, wrong saved follows, failed purged restart and failure to restore follows are failures.
The existing fork-before-clear B check remains setup for the `/clear` claim; withdrawn dec5 therefore remains a same-process `fork-keeps-topics` control, not a `/clear` control.
A restart or registration failure alone does not establish the message-loss cause.
Read the own-session outcome rows and exact answers before using a failure as the lost-mail control.

| Existing claim/control | Signature that counts |
| --- | --- |
| Same-process fork loses B on withdrawn dec5 | `The fork in the running program did not show once the mail on a topic that it follows: ...host-records-kept-... (0 rows, 0 frames)` |
| Main wrongly keeps B after `/clear` | `The session after /clear got mail on a topic that it does not follow: ...host-records-kept-...` |
| Main registers the fork without its saved B | `The fork asked for its registration before its own saved list held its topics: ...`, with B in `asked`, absent from `saved` and `savedAtTheKill`, followed by post-kill B loss after listener purge |
| E's inherited program-wide guard loss | The captured D run's exact source-session B identities are answered `received`/`done`, absent from its own transcript/ledger; the repaired fixture's corresponding failure prefix is `The first session after its /resume lost previously owed mail on its own session:` |

A refusal, startup failure, direct-marker timeout or unrelated zero-row result does not count as one of those controls.
The held proxy snapshots when it receives the request; a save started alongside it may count as before the snapshot.
The unchanged main control demonstrates a missing save, not every possible late-save ordering.
No late-save mutation is added or executed by this repair.

## Remaining runtime premises

- The repaired observer, added live-fork return, fresh-registration floor and separate purged restarts have not been executed.
- The captured D run exercised `/branch`, `/clear` and the original two `/resume <uuid>` commands, the real project `SessionStart` hook, same-process identity and new-process fork on both versions.
  It is not evidence that the added return and later purge sequence work on E.
- The registration floor assumes a resumed target produces a newer listener registration timestamp.
  If it does not, the check fails rather than accepting its old row.
- The direct bound relies on the relay's stream order and the model/transcript durability used by the existing rig.
  No new arbitrary backlog delay was introduced.
- The source and the resumed live fork must have real B interests while inactive; the publication snapshots expose that premise.
  A session just ended by `/clear` is not assigned new-mail debt during that ended interval.
- The final E commit, packed plugin hash and actual host-record store must be recorded by the future run.
  The architect's source expectation that E bypasses the guard is not a runtime pass.
- There is still no dedicated new-process-fork mutation.
  The separate E package guard control and this captured D control cover the specified two-session loss, not a new fork mutation.

No host, build, test, type check, lint, formatter, Go command, Docker command or CI run was started for this repair.
