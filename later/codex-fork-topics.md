# Codex fork topics: source-only packed-host fixture

Before the diagnostic-only capture edits below, the fixture passed bundle construction, selector validation and driver-only type checking.
Actual-host run52590606710 passed the saved-before-registration and new-process rows but failed the first same-process native resume; the remaining main-selector stages did not run.
The failure and evidence are recorded at dispatch://INFRA-8612/comment/dd7dec72-22f8-4ce0-a266-213cda71da4e.
The current `loaded-fork-resume` row has not been built, type-checked or run.

## Files and selectors

- `/legion/scratch/tmp/tester/later/host-records-codex-fork-topics.ts`
- `/legion/scratch/tmp/tester/later/codex-fork-topics-wire.py`
- `/legion/scratch/tmp/tester/later/codex-fork-topics.md`

The wire script takes the composed driver's `scripts/e2e/lib` directory as its only argument.
Copy the TypeScript fixture there first, then invoke the wire script.
It validates the fixture exports, duplicate selectors, schedule-array anchor, import anchor and run-switch anchor before writing either existing driver file.
It adds no host methods, model behavior, product patch, alias or selector-validation exception.

| Selector | Function | Behavior required |
| --- | --- | --- |
| `--host codex --case follows --schedule fork-topics` | `codexForkTopics` | A same-live-process `/fork` keeps B and not ended A; the original source is resumed and still has its own B; a kill/restart retains fork B without listener fallback; `/new` keeps neither; direct resumes recover each session's own list. |
| `--host codex --case follows --schedule fork-topics-save-before-register` | `codexForkTopicsSaveBeforeRegister` | A real fork-owned append is held with no registration request; after release, the first request is held without forwarding and the committed own list must contain B and not A; a kill before registration still restores B without listener fallback. |
| `--host codex --case follows --schedule fork-topics-new-process` | `codexForkTopicsNewProcess` | A real CLI `codex fork <source>` in another process starts with neither A nor B; the original source still follows B. |
| `--host codex --case follows --schedule loaded-fork-resume` | `codexLoadedForkResume` | A person goes from a same-process fork back to its source while Codex still holds both; mail stored before the person's first prompt there waits, then shows once in the source. |
| `--host codex --case follows --schedule loaded-new-resume` | `codexLoadedNewResume` | A regression row for the reload route only: a person goes back to a thread that `/new` left, and that thread's waiting direct message shows once. |

All five are local-state Codex schedules and require no `--base`.
They use the source-matched head's packed plugin and the rig's pinned real Codex binary.
They do not run a second model implementation or fabricate a Codex session, rollout, history reference, listener result, record, follow or delivered message.

## Decision and break caught

The [architect's recorded fork decision](dispatch://INFRA-8612/comment/18336295-d62b-4533-8ba5-bb1ade4aa470) requires the current topics, minus ended topics, for a fork in one process.
The fork saves its own list before registration.
A new-process Codex fork starts with none; `/new` starts with none; a resumed other session gets its own list.
Mail position, handled messages and roles are unchanged by that decision and are not synthesized or reassigned by this fixture.

The positive source follows A and B through the real offered follow tools, unfollows A through the real tool, and first receives a real B post while receiving no A post.
Removing same-process topic inheritance must then fail on the child's real B delivery, rather than on an intentionally refused setup.
Saving and registering concurrently must fail while the real append is held, before the gate forwards anything.
Saving only after registration must also fail that hold or the first-registration record assertion.
The original source is resumed in the same process before the restart and must still have B and not ended A.
Leaking B through `/new`, or leaking the other session's C through resume, each has its own topic round.

## Reuse findings

The complete baseline files read were:

- `T/frozen-driver/scripts/e2e/lib/host-records-codex-host.ts`;
- `T/frozen-driver/scripts/e2e/lib/host-records-codex-transitions.ts`;
- `T/frozen-driver/scripts/e2e/lib/host-records-codex-scenarios.ts`;
- `T/frozen-driver/scripts/e2e/lib/host-records-codex-schedules.ts`;
- `T/frozen-driver/scripts/e2e/lib/host-records-codex-model.ts`;
- `T/later/host-records-codex-follow-restore.ts`.

Here `T` means `/legion/scratch/tmp/tester`.

`CodexModel` already turns `HOST-RECORDS-FOLLOW` and `HOST-RECORDS-UNFOLLOW` prompts into actual offered tool calls, including tool search when needed.
`CodexHost.follow` sends those prompts and checks the real listener's interest list.
The fixture reuses these unchanged; model acknowledgements are not delivery evidence.

`CodexHost.type` drives the real terminal in its existing tmux pane.
`allRollouts`, `shown`, `prompt`, `awaitRegistered`, `engine`, `kill`, `resume`, `newSession`, `capture` and `CodexScenarios` delivery/completion helpers already expose the necessary host boundaries.
The same-process branch types native `/fork`, waits for the native child-attachment notice, discovers the actual child rollout, sets only the driver's current-thread pointer, and starts the child's first real prompt.
It does not use `CodexHost.fork` for that branch: that method explicitly launches another terminal/process.
The separate new-process selector uses that existing method for the behavior it actually provides.

The baseline `forkedCards` scenario exercises ancestor-card reconstruction but then follows a topic again on the fork.
That cannot establish automatic topic inheritance.
The existing `newSession` scenario covers `/new` and later process resume, not a genuine same-process fork's current list.
The follow-restore fixture provides the useful pattern of deleting the listener's row while the host is dead so the next start must recover its own saved list.

The fixture sets `thread_unload_delay_secs = 600` before the first process starts, so native fork adoption and the held save do not race a five-second old-thread unload.
It changes that setting only while the host is down.
After the main selector kills the fork and purges its listener row, it sets the delay to five seconds before restarting for the `/new` part.
The real unload-log query follows `host-records-codex-pod.ts` without changing that file.
Before `/new`, it records the old plugin processes and listener client instance.
Before asking the new thread to follow C, it requires the actual old-thread unload log, every captured old plugin PID/start pair to have exited, the new live plugin to be the first non-stopping owner entry, and a new real listener client instance.
The log's `shutting down` text alone is not enough, and there is no fixed sleep before following C.

Before launching a source, `prepareTerminal` runs Git's worktree query in that host's actual `cwd` with the host environment and records the answer.
It rejects a directory inside a Git worktree because native `/fork` would open a picker there.
It accepts Git status 128 only when stderr says `not a git repository`; another failure, including dubious ownership, is not evidence that the directory is outside a worktree.
The actual fork must still produce its child-attachment notice and genuine reference-backed rollout.

The added local `RegistrationGate` follows the existing HTTP gate pattern without changing that gate or production code.
It changes only the fixture host's listener URL in that host's disposable `envoy.json` before launch.
It forwards request bytes, methods, response status and headers to the actual listener; it does not mint a registration answer or intercept broker credentials.
For a fork registration, it captures the complete records already in the fork-owned file and the real completed `after-append` proof events before forwarding.
In the save-order selector, the fixture first arms the product's existing `append` hold before the child's first prompt.
At each real child append boundary it checks that the gate has received no child registration, holds for a five-second observation with the plugin still alive, then changes the existing control to `after-append`.
That allows this same append to write and sync but keeps its call from returning.
If the batch is initialization rather than the B-list save, the fixture advances to the next real append under the same controls.
The event cursor advances to just after each processed append rather than to the end of the current log.
If the B-bearing batch has already passed its append boundary when the fixture finds it, the selector refuses because the hold was missed.
It requires the actual B-bearing fork-owned follow record in the held completed batch and another five-second interval with no registration request before clearing the hold.
The observation intervals are explicit bounded concurrency probes, not a timing-free proof over all possible schedules.
This catches a registration launched concurrently with the held save; merely delaying forwarding at the gate does not establish that order.
Only after the append hold is released does the selector accept the first registration request.
The gate leaves that request unanswered and unforwarded until the host is killed, then destroys it rather than forwarding it later.
The real listener must still return 404 for the child registry entry before restart.

In D's source, registration awaits `openDelivery()` before sending to the listener when the adopted session has no relay.
The awaited record open has no path that registers after a delay while the record operation remains unanswered.

Each topic round publishes actual JetStream messages to the named topics.
Expected posts must have one own rollout row, a completion and a `done` answer, with the original topic in `Envoy-Subject`.
An ordinary direct-mail barrier must settle at a later stream sequence than all topic posts.
After that barrier and a two-second drain, forbidden posts must have no own rollout row and no relay delivery frame to this session.
The fixture polls the listener until all expected topics are listed, then rejects any forbidden topic in that list.
This avoids treating the deregistration/re-registration gap as a missing expected follow.
The two-second drain is an observation window, not a replacement for the later-sequence settled barrier or listener-list assertions.
Before the resume command, after its actual prompt, after registration succeeds and on registration failure, the fixture records the actual native PID/start, the process session record, the handoff ID and both sessions' registry status, client-instance ID and interests.
Each capture has a unique prompt-derived directory, so later resumes cannot overwrite earlier evidence.
Each registry and interest read is one request bounded at three seconds.
It preserves the original error if diagnostic collection also fails.
An existing listener instance is allowed: a left session can retain its own server, and the next topic round must still deliver fresh mail to the resumed session's actual rollout.
The fixture does not require a new client-instance ID merely because the native terminal switched threads.

## Native interface source findings

The requested pinned extract `T/codex-0171-src` contains no TUI sources.
A read-only scout found retained TUI source at `/legion/scratch/tmp/infra8612.qSP3vY/codex-notes/codex-src`.
Its `tree.json` names tree `ccf9be8cc458bd6b8336fe84d68d8893f2691a5e`, the commit that the parent resolved from tag `rust-v0.171.0`.
The Git blob ids of the eight local files read for the loaded-source rows equal those in `tree.json`; the other files were not compared.

- `tui/src/app/event_dispatch.rs:747-852` handles the current-thread fork immediately, calls `fork_thread_at`, attaches the returned child and prints `Fork created. You can continue here.`.
- `tui/src/app_server_session.rs:1472-1649` sends the real `ThreadFork` request on the existing connection, not through a new process.
- `tui/src/app/session_lifecycle.rs:1638-1757` attaches that child without automatically submitting another prompt.
- `app-server/src/request_processors/thread_processor.rs:5992-6009` materializes the persistent child's rollout.
- `tui/src/app_event.rs:842-849` and `tui/src/app/event_dispatch.rs:675-702` distinguish the resume picker from a direct UUID/name resume handler in the running TUI.
- `tui/src/app/session_lifecycle.rs:1911-1957` prepares and activates that requested session in the existing TUI.

The first scout could not find the slash-command parser in either retained extract.
A subsequent read of the retained parser source found `/fork` and `/resume <UUID>` commands for 0.171.0, including the Git-worktree picker condition.
That read did not exercise the installed binary.
The fixture checks the actual disposable working directory is outside a worktree before launch.
The parent must still exercise both commands against the installed pinned binary; neither the source handlers nor these files is runtime evidence.
The fixture requires the real fork attachment notice and a newly written `history_base` rollout.
Before resume, the fixture requires the leaving thread's latest unique direct-mail anchor on the terminal.
It then requires the target's anchor to appear and the leaving anchor to disappear, so inherited source history cannot make an unchanged fork screen pass.
A marker must appear in the target's own rollout afterwards, and the Codex PID/start pair must remain unchanged.
Before waiting for listener registration, the fixture records that prompt's marker, the target rollout paths, the process session record's session/source and the handoff session id, and captures every rollout.
This separates a native resume that never reached the target from one that reached it but left the plugin or listener on the fork.
The first return to the still-loaded source remains an in-process resume; a process restart cannot replace it.
For the later return to the separate `/new` session, the fixture first observes that session's actual native unload and old plugin exit, then the fork's replacement plugin ownership and registration.
No elapsed delay alone stands in for those observations.
An unsupported command or different interface fails setup; it is not a qualifying negative control.

In the requested pinned extract itself, `core/src/session/session.rs:2149-2179`, `core/src/hook_runtime.rs:133-180`, and `core/src/session/turn.rs:409-411` establish that fork SessionStart is queued and runs at the child's first turn.
That is why the fixture starts a real child prompt before waiting for its registration.
It does not wait for `hook_started`, `hook_completed` or `session_configured` rollout rows: `rollout/src/policy.rs:187-227` excludes those from durable history.

The fixture requires `forked_from_id` to name the source conversation and resolves `history_base.thread_id` to an actual source rollout ID.
It checks positive byte and ordinal bounds and a byte bound within the source file.
It does not assume a suffixed rollout ID equals the source conversation ID, and it never writes a history reference.
The engine's PID and `/proc` start value must remain equal through the live fork, `/new` and direct resumes.
Outside `loaded-fork-resume`, plugin subprocess continuity is not required: replacing a thread can legitimately replace its plugin subprocess.

## Loaded-source rows

### What `loaded-fork-resume` does

The architect approved this setup in [the ruling on the fallback](dispatch://INFRA-8612/comment/c7f209aa-e25f-4738-bb7c-04c7f5fedcc5).

1. The source follows A and B, then ends A.
2. Native `/fork` creates the child, which keeps B and calls no Envoy tool.
3. Native `/resume` shows the source again.
4. Before anyone types there, the fixture stores one direct message to the source and one post on B, then waits 15 seconds.
5. The fixture types the first prompt in the source and waits for the source's registration.

| Mail | Source, before the prompt | Source, after the prompt | Child, at any time |
| --- | --- | --- | --- |
| Direct message to the source | none | exactly once | never |
| Post on B | none | exactly once | at most once, as the child's own copy |

The fixture counts copies of the words inside each row as well as the rows.
Both messages must stand after the prompt in the same rollout file.
The existing checks for the relay subject, the durable record before `done`, and the unchanged Codex PID and start stay in force.
After one more topic round on the source, the fixture waits 20 seconds and counts both messages again.

Source and child follow the same topic here, so this row cannot tell whose topic list the source registered.
The architect assigned that question to a package test beside `tests/codex-new-thread.test.ts`.

### Why the child keeps B

The first version made the child end B and follow C, and [both runs stopped there](dispatch://INFRA-8612/comment/67926555-f784-457e-b936-e1673531f027), before `/resume`.
In 0.171.0, `/fork` keeps the terminal's subscription to the source (`tui/src/app/event_dispatch.rs:819`, `tui/src/app/thread_routing.rs:169-188`).
Codex unloads only a thread that has no subscriber (`app-server/src/request_processors/thread_lifecycle.rs`, `unloading_target`).
So the source's plugin server stays, and the child's own Envoy tools do not start while it does.

That subscription also makes this row reach the intended route.
Codex shuts down and reloads an idle, unsubscribed thread when `/resume` carries a changed setting (`app-server/src/request_processors/thread_processor.rs:4873-4912`).
With a subscriber it keeps the thread and logs `thread/resume overrides ignored for loaded thread <id>`.
The saved log database can show that line, but the row does not require it.

`/new` ends the subscription, and both earlier `loaded-new-resume` runs reloaded the source.
That row therefore says nothing about a thread that Codex still holds.

### Which failures count

| Message starts with | Verdict | Meaning |
| --- | --- | --- |
| `Loaded-fork setup refused, counts for neither arm` | `refused` | The setup failed, the prompt did not reach the source, or Codex did not keep both threads loaded. |
| `Loaded-fork evidence is incomplete, counts for neither arm` | `refused` | Every check passed, but the native logs were not saved. |
| `Loaded-fork resume failed` | `fail` | The prompt's turn or the registration did not finish, or mail was missing, early, repeated or in the wrong thread. |

The stage stands in brackets after the first and third messages.
`fork-topics.jsonl` keeps the original error and stack.
A product fault during setup is also `refused`; the `fork-topics` row is the one that judges the fork itself.

The fixture checks the loaded route when the source is displayed, at the end of the 15 seconds, and after the first prompt's turn.
If the source shows the prompt but its turn does not finish, the fixture makes the same check and then reports `Loaded-fork resume failed (registration)` with the turn's timeout.
It refuses the row when any of these differs from the state just before `/resume`:

- the source's plugin server, by PID and start;
- the child's plugin server, by PID and start, since "never in the child" says little about a child that Codex unloaded;
- the set of plugin servers, where a new one has appeared;
- the source's rollout, where new SessionStart text stands after the baseline and before the person's prompt.

Codex records SessionStart text before the user message of a turn (`core/src/session/turn.rs:409`).
The baseline refuses a source whose own first turn shows no such text, so the check is known to find it.
After the first prompt has passed these checks, a later change is recorded with the result and no longer refuses the row.

### Native logs

At the end, pass or fail, the fixture copies each `logs_*.sqlite` to `native-logs` in the host's evidence directory with SQLite's `VACUUM INTO`.
It waits 11 seconds first, since Codex writes its log lines at least every 10 seconds (`state/src/log_db.rs`, `LOG_FLUSH_INTERVAL`).
A save that fails after the row has already failed is recorded and printed, and the first failure stays the result.

### Limits of the timing

- The route checks run at three moments.
  A plugin server that starts and ends between two of them is missed.
  A reload would still replace the source's server for good.
- The 15 seconds start after the source is displayed and both messages are stored.
  The time before and after that window has no count of its own.
  The order check finds a source row from before the prompt, and the last count finds a direct message in the child.
- The last count comes about 20 seconds after the last topic round, so a later copy is missed.
- The source must get B in a relay frame of its own.
  If the plugin showed B without one, the row would fail at that wait although the text was shown. [INFERENCE]
- Codex drops log lines when its queue of 2,048 is full, and a slow write can take longer than the 11 seconds.
  The saved log can then miss lines.
- The size of the saved logs is unknown, so the evidence upload may need a higher limit.

### Arms

The candidate is `69d9ef35ecc3aa0529586c9cc6156883116324de` or its successor, and it must pass.
Its parent `08a5e8911ce826f89cd210f707768a08ace357b4` must end with `Loaded-fork resume failed (registration)` and the timeout for `Codex plugin registration`.
If the parent is refused or passes, the row proves nothing about the repair.
Runs 52606381185 and 52606598585 used the first version and count for neither arm.

## Negative control for `fork-topics`

Use the exact real product candidate `e97c09a593d331ecc062a052bf4e8ada73d0ecd8`, with the same composed driver and normal proof instrumentation, as the expected-failing baseline for `follows/fork-topics`.
The architect's decision identifies its unconditional `adoptHandoff` `userTopics.clear()` as the wrong fork behavior.
A direct read of that exact commit confirms the unconditional clear at `packages/claude-envoy/src/envoy-channel-server.ts:3887`.
The expected behavioral failure is that a genuine same-process fork does not receive its own B post once source setup has received B and ended A.
The registration capture is additional evidence of whether B was missing from the child's requested and saved lists.
The save-order selector fails if any child registration request reaches the gate while the real append or its completed B-list batch is held; its later registration capture and kill/restart test are additional oracles.

No control was run here.
First require the repaired product to pass the three `fork-topics*` selectors with the same composed driver.
Only then run the exact D candidate as the intended red control.
Do not report that candidate as a red control until the real program has completed source setup, created a distinct child with genuine `history_base` in the same Codex process, started that child's real first turn, and failed the named fork behavior.
A refusal, missing command, setup timeout before those facts, auth failure, absent proof instrumentation, absent selector, or unrelated runtime failure gives no control credit.
The new-process selector is expected to keep passing on both that candidate and the repaired product; it is a contrasting contract, not the intended red control.

## Parent verification and evidence still required

1. Compose these files with driver commit `2db90ff56c5c887a3846e0de8e73a95dc6b73960` or its explicitly recorded successor, without altering the chosen product source except the established proof instrumentation.
2. Run the wire script against that composed copy; run the parent's one bundle/type pass after all source slices finish.
3. Run each selector with real packed Codex 0.171.0, real listener/NATS/Dispatch/broker, and a non-temporary cache directory outside a Git worktree, as required by the rig and native fork interface.
4. Use the established `LEGION_HOST_RECORDS_PROOF_DIR` instrumentation for the first two selectors; they require real `append`/`after-append` events, and the save-order selector needs the unchanged generic hold to block an append before its return.
5. Retain immutable product and driver identities, package and executable pins, report verdicts, raw host logs and the artifacts below for both positive and negative-control runs.

Evidence produced by the fixture includes `fork-topics.jsonl`, `registration-gate.jsonl`, ordinary host captures and `served-by.jsonl`/broker/termination evidence from the existing host.
`registration-gate.jsonl` contains the first child's requested list, pre-forward saved list, fork-owned follow records and completed append IDs.
`fork-topics.jsonl` contains the Git-worktree precondition, unload setting, source setup and same-process return, real source/child lineage, engine identity, actual topic publications, later-sequence barriers, checked listener interests, the held append with zero registration requests, actual old-server exit/new ownership evidence and the unforwarded-registration kill boundary where selected.
No stored record is edited by the fixture, no listener topic is installed by hand, and a listener-row purge occurs only while that fixture host is dead.
