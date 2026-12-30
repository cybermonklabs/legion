# Codex in code mode: fixtures and cases

In code mode, Codex's model sends a script to the `exec` tool. The script calls the other tools. These fixtures script the model's answers on real Codex 0.171.0, with the real installed plugin and hooks. They do not make fake hook deliveries or output.

These scratch files have not been type-checked, bundled or run since this repair. The source review used candidate D `cd10e89f925e5f5f4ccce4df466d7bcb5d9ddbaf`; this neither names it final nor records a result for that build. The hook's files follow `/legion/scratch/tmp/infra8612.qSP3vY/parts/d-hook-contract.md` and the [current recovery decision](dispatch://INFRA-8612/comment/9cf425b2-89ed-46d8-b2b2-5ccf2d8652f7).

## Integration

After the `wire.py` step, `driver.sh` calls:

```sh
python3 $T/later/codex-code-mode-wire.py $X/$L
```

It can run before or after `codex-cutoff-wire.py` on a fresh baseline. **Wire delta for this repair: none.** The parent's assembled driver already has the old wire effects; do not rerun `codex-code-mode-wire.py` there, because its substitutions require unwired anchors. Replace only the two revised fixture files in that assembly. The three selectors and the existing model hold API already exist. The parent must qualify the assembled driver off-pod.

| File | Purpose |
|---|---|
| `host-records-codex-code-mode.ts` | Code-mode settings, model scripts and tool rows for both modes |
| `host-records-codex-code-mode-cases.ts` | Three cases with a hook that outlives the script's first output or its turn |
| `host-records-codex-dropped-hook.ts` | `handled/dropped-hook` in both modes and shared hook capture |
| `codex-code-mode-wire.py` | Adds these files to the driver's model, host, scenarios and schedules |
| `code-mode-controls-extra.py` | Generates the two additional product mutants and five exact control entries below |

## Settings

| Variable | Value | Effect |
|---|---|---|
| `HOST_RECORDS_CODE_MODE` | unset or `0` | Uses direct mode, with no change to its model answers or Codex config |
| | `1` | Sets `code_mode_only = true` and answers through real `exec` scripts |
| `HOST_RECORDS_CODE_MODE_INTERRUPT` | unset | Keeps Codex's default: Escape stops the script, its tool and its hook |
| | `0` | Leaves the script, tool and hook running after Escape; only `handled/code-mode-escape` accepts it |

Any other value refuses. `HOST_RECORDS_CODE_MODE_INTERRUPT` also refuses without code mode. The dropped-hook settings `HOST_RECORDS_DROPPED_HOOK_END=kill` and `HOST_RECORDS_DROPPED_HOOK_CONTROL=1` work in both modes.

## Selector rows

`d-held.txt`, `d-plain.txt` and `d-launch-controls.py` now hold these rows:

| Build | Cases | Mode |
|---|---|---|
| held | Six `handled/dropped-hook` rows: Escape, `HOST_RECORDS_DROPPED_HOOK_END=kill` and `HOST_RECORDS_DROPPED_HOOK_CONTROL=1`, each in both modes | `0` and `1` |
| held | `handled/code-mode-first-output`, `handled/code-mode-turn-end` | `1` |
| held | `handled/code-mode-escape` | `1`, with `HOST_RECORDS_CODE_MODE_INTERRUPT=0` |
| held | `handled/hook-context`, `handled/shared-server`, `handled/custom-endpoint`, `handled/pod-thread-unreadable`, `outage/records-silent`, `outage/line-stops-nothing` | `1` |
| plain | `handled/burst-admission`, `outage/records-damaged`, `lost-record/record-deleted` | `1` |
| plain with base | `upgrade/attempt-two-after-72h`, `upgrade/killed-after-the-hook` | `1` |
| controls | 5 (`records-told-again`), 6 (`records-told-at-once`) and 20 (`handled/pod-thread-unreadable`) | `1` |

The other cases stay in direct mode. Container stages do too, since they run no tool.

## Three cases with a hook that stays alive

1. A script starts a tool of 9 seconds. A person's message comes while that tool runs.
2. The real PostToolUse hook takes the message. The fixture stops that exact hook with SIGSTOP.
3. The script gives its first output after 10 seconds. The hook is still stopped.
4. By a hook age of 4 seconds, another tool's hook ends, the turn ends, or Escape ends the turn.
5. The hook stays stopped until age 7 seconds. SIGCONT comes by age 8 seconds, and the hook must end by itself by age 9 seconds. Codex's own limit is 10 seconds.

While the hook is stopped, repeated checks require the same process in state `T` and no message row, completion or relay answer. The plugin must not put the message back, record a queued input, or put it in `sent` or `queued`. Each look reads completion records before rollout rows and requires `completions.length <= rows.length`. It also requires the completion record before a relay answer.

The fixture records `misleading-step-reached` before it starts the after-step checks. An assertion from those checks starts with `After the misleading step:` and retains `requireHeldAfterStep` in its stack. This separates a control that breaks only after the second tool, turn end or Escape from one that breaks at the original take.

After the hook ends, the message must show once from that hook in its original turn, after the later step. It must stay the only total row and completion for 15 seconds and after a later real tool turn. That later model request must hold it once. The fixture also checks ordering while waiting for that later tool turn.

The evidence records `heldAfterTheStepMs`. The hook stays still for at least 3 seconds after the later step, and usually longer. D looks at a taken message every 250 ms, so it looks many times in that span.

## `handled/dropped-hook`

The fixture stops the real hook after its take, verifies its exact process/start identity in state `T`, and requires no finished note. It then observes the held take for at least 1,250 ms, with looks every 50 ms and at least two completed looks required. The plugin's sweep interval is 250 ms, so the held observation covers five intervals, rather than one instant or one slow read.

Escape or a child-only SIGKILL then ends the hook. The fixture proves the original process ended and reads the finished note again before testing recovery. A finished note refuses this no-note run. An end near Codex's native 10-second hook timeout also refuses.

Recovery is asserted before any later prompt. Within 4,000 ms of observing the hook dead, the Escape run requires a new matching `queued-input`, an actual queue run, or a message row; returning to `waiting/` alone is insufficient. For the live kill run only, returning the exact message to `waiting/` can finish this first check and release the held turn. `autonomous-no-note-recovery` records the evidence, elapsed time and `nextPromptSent: false`. A deadline also records `returnedToWaiting`, so a returned-but-not-queued failure cannot be mistaken for the never-returned mutant.

For the child-only kill, the model's next answer is held under the original tool's marker. The original turn must remain live until recovery is observed, in code mode and direct mode. The fixture releases that answer only after the recovery evidence exists. This separates immediate no-note recovery from recovery that waits for turn end. The held model answer changes no hook output, take or product record.

After a child-only kill, the fixture additionally requires the message to show by itself within 60,000 ms, before typing any later prompt. This wait uses `until`, so a timeout is a product failure, not a setup refusal. Returning the file but never sweeping idle mail cannot pass by letting the next prompt's hook take it. Escape does not require an autonomous new turn: Codex starts nothing by itself after an interrupted turn, as the spec allows.

The fixture then runs one later genuine tool turn. One total rollout row and one completion must remain through a 15-second quiet window. The row must have a matching new queue run/queued-input or a second hook take and input. A recovered row in the ended hook's original turn is allowed: the authority requires giving the message again at once, not only in a later turn.

The natural control stops nothing. It requires the genuine hook route, the matching take note and the finished note. It requires exactly one total row/completion through a 15-second quiet window, a later genuine tool turn, and another quiet window. Counting only the hook's original turn is no longer sufficient.

## The hook's notes

All nine rows use these two files, under the thread's folder in `codex-inbox`:

| File | When the hook saves it | What the fixture does with it |
|---|---|---|
| `takes/<entry>/<id>.json` | before the take | reads it right after SIGSTOP, because D removes it when the message goes back or is settled |
| `finished/<id>.json` | after its whole output | reads it once the hook is in state `T`, and again after the hook has ended |

There must be exactly one take note. Its process ID, process start, turn and `tool_use_id` must be those of the hook that the fixture stopped. For the natural control, which stops no process, the start time is not compared.

In every row that stops the hook, the phase `hook-stands-still-in-its-take` records the hook's state and both notes. It comes before any assertion about the plugin. The run refuses unless the state is `T` and there is no "finished" note. So an early recovery counts against the plugin only while its hook is alive and unfinished.

The three cases above also require the "finished" note after their hook has ended by itself. A D that saves no take notes, such as `dec5ec71`, refuses in all nine rows.

## Refusals and failures

A refusal exits 2 when the run does not reach its question. Examples are wrong offered tools, a failed `exec_command` or script, a missed hook boundary, a wrong hook input, or a late setup step.

A failed assertion about the message or its records still exits 1. If the stand-in script also failed, the assertion keeps its result and gets a note. A timeout after a stand-in script fault becomes a refusal. An Envoy tool error is not classified as a stand-in fault, because the plugin may have caused it.

All nine rows also refuse if D's hook command or its limit of 10 seconds changes. The contract says that `hooks.json` is the same as on main.

## Evidence

- `code-mode.jsonl` and `dropped-hook.jsonl` record hook ages, process state, the later step and the outcome. The `pins` phase records the plugin build, Codex binary, mode, config and offered tools.
- `native-hook-input/` contains the original hook input. The wrapper copies it and does not change the hook's output or exit status.
- The captures contain rollouts, inbox files, records, queue runs, relay answers and Dispatch message state.

## Controls and limits

Keep the three existing `hook-process-ended` controls in `ce-controls.py` unchanged. They make every PID count as ended and must fail while the original hook is stopped alive and has no finished note. Their red may precede the script's first output. They test the common live-hook guard, not the later boundaries.

`code-mode-controls-extra.py` adds two different product mutants:

- `hook-ended-after-step` keeps the live-hook guard before the later step, but treats that hook as over once its turn ends. It also incorrectly treats two completed tool outputs in the rollout as an ended turn. In `code-mode-first-output`, the second output follows the second tool's hook exit. The fixture refuses a fresh host that already has tool outputs, so the first output alone cannot trigger this mutant.
- `hook-no-finished-recovery` returns false when the ended hook has no finished note. It removes the immediate recovery rule rather than changing a test deadline, hook command or fixture assertion.

The generator reads each product file from the named commit with `git show`, requires every anchor exactly once, and writes only patches plus a manifest. It starts no build, host or test. It has not been run for this repair:

```sh
python3 "$T/later/code-mode-controls-extra.py" "$FINAL_D" "$PATCH_DIR"
```

### Exact entries for the parent

The parent integration appends the following five entries to `OWN['d-process-held']`, retaining its existing three entries. `POSITIVES['d-process-held']` names `d-held.txt`, which contains each exact matching positive environment. The resulting part has eight controls. Its `requires_readable_fixtures` validator now also compares both fixture files byte-for-byte with `T/later` before checking the stopped-hook premise, so an older assembled driver is refused.

The generator's `CONTROL_ENTRIES` is the executable form of these seven-field tuples:

```python
(label, host, version, extra, case, combination, expected)
```

| Label | `extra` | `case` | `combination` | `expected` |
|---|---|---|---|---|
| `codex-after-step-first-output` | `HOST_RECORDS_CODE_MODE=1` | `handled/code-mode-first-output` | `codex-host-records-proof+hook-ended-after-step` | `AFTER_STEP_RED` |
| `codex-after-step-turn-end` | `HOST_RECORDS_CODE_MODE=1` | `handled/code-mode-turn-end` | `codex-host-records-proof+hook-ended-after-step` | `AFTER_STEP_RED` |
| `codex-after-step-escape` | `HOST_RECORDS_CODE_MODE=1 HOST_RECORDS_CODE_MODE_INTERRUPT=0` | `handled/code-mode-escape` | `codex-host-records-proof+hook-ended-after-step` | `AFTER_STEP_RED` |
| `codex-no-finished-recovery-escape` | `HOST_RECORDS_CODE_MODE=1` | `handled/dropped-hook` | `codex-host-records-proof+hook-no-finished-recovery` | `NO_FINISHED_RED` |
| `codex-no-finished-recovery-kill` | `HOST_RECORDS_CODE_MODE=1 HOST_RECORDS_DROPPED_HOOK_END=kill` | `handled/dropped-hook` | `codex-host-records-proof+hook-no-finished-recovery` | `NO_FINISHED_RED` |

Every entry has `host='codex'` and `version=''`. These are the exact regex constants, also exported by the generator:

```python
AFTER_STEP_RED = (
    r'After the misleading step: (The plugin [^\n]*(its hook had|from its hook while the hook still ran)'
    r'|The message was given while the process of the hook that took it still ran)'
    r'[\s\S]*\n\s+at (async )?requireHeldAfterStep\b'
)
NO_FINISHED_RED = (
    r'DeadlineError: Timed out waiting for autonomous no-note recovery after the hook was proven dead, '
    r'before any next prompt \(4000 ms\); last observed: hookDead=true, finished=false, turnLive=(true|false), returnedToWaiting=false'
)
```

The parent may import the generator with `importlib.util.spec_from_file_location` and append its `CONTROL_ENTRIES`, or copy the tuples and constants. Generate these patches in the same directory passed as `--patches`. Apply the same final Codex proof patch to positive and mutant trees, before the mutant. Then use the existing `ce-controls.py d-process-held ... --proof ... --prepare-only` route.

The existing three controls also need their missing patch copied from the source supplied with the explicitly final D. `controls-parts.py` does not generate it. Before preparing these controls, copy it and check that it fits that exact product tree; the control compositor must also accept it after the same proof patch as the positive:

```sh
R=/legion/scratch/tmp/infra8612.qSP3vY
cp "$R/parts/controls/D-final/hook-process-ended.patch" "$PATCH_DIR/hook-process-ended.patch"
git -C "$W" archive "$FINAL_D" packages/claude-envoy/src/codex/codex-process-reads.ts | tar -x -C "$FINAL_D_SOURCE"
git -C "$FINAL_D_SOURCE" apply --check "$PATCH_DIR/hook-process-ended.patch"
```

`W` is the repository, and `FINAL_D_SOURCE` is an otherwise empty source directory created for this check. A source-fit failure or a proof-plus-mutant fit failure is a setup refusal, not an observed control red. The recipe was not run here.


An after-step control counts only when the positive is green, its mutant verdict is `fail`, its reason matches `AFTER_STEP_RED`, and `code-mode.jsonl` first records `misleading-step-reached` with the original hook still `T` and unfinished. A failure in `stopAtTheTake` or before that phase does not qualify this control.

A no-finished control counts only when the positive is green, the mutant verdict is `fail`, and `NO_FINISHED_RED` matches, including `returnedToWaiting=false`. Its `dropped-hook.jsonl` must first contain `hook-held-for-several-looks` with at least two looks and `original-direct-child-hook-ended` with `hookDead: true` and `finished: null`. The failure capture must still show the exact message in `taken/` with its `takes/` note, rather than a returned waiting message. For the kill entry, the original turn must remain live and `heldTool` must be set. A timeout before the dead-hook premise, the later autonomous-row deadline, a refusal or a failed script does not count for this mutant.

These expected reds are inferred from source, not observed results. No old run or source expectation qualifies them.

## Finished-note coverage and the closed list

The [current decision](dispatch://INFRA-8612/comment/9cf425b2-89ed-46d8-b2b2-5ccf2d8652f7) assigns “each line of the table, the state `Z`, a note that cannot be saved, and a process id that another process has taken over” to package tests. Its real-program list names dropped-hook/control in both modes, the first-output case, and the other closed-list cases where the hook takes a message during a tool. It does not require a new real-host case for each finished-note branch. No extra real-host selector was added.

The nine real-host rows observe a finished note on natural success, but not recovery while no rollout row exists after such a note. The following remain exact real-surface gaps, not claimed coverage:

| Branch without a message row | Smallest existing package proof / control | Real-host gap |
|---|---|---|
| Finished hook, Codex process ended | `codex-hook-take.test.ts`: `a finished hook whose Codex ended`, plus its zombie/PID-reuse variants; `hook-codex-ended.patch` | No held finished-note hook with no row followed by Codex exit. `upgrade/killed-after-the-hook` starts the old release and is not this current-note proof. |
| Finished hook, direct call's turn ended normally or by Escape | `a finished hook of a call in the rollout, once the turn ended` / `once Escape ended the turn`; `hook-call-row.patch` | Neither direct-mode dropped-hook row covers this: both require no finished note. |
| Finished hook, same turn still running, even after a call answer | `a finished hook whose turn still runs, with the call answered`; `hook-any-turn.patch` covers the separate “only another turn ended” error | No real-host hold after the finished note and before its row while the same turn remains live. The live-hook cases do not substitute for this. |
| Finished hook inside a script, turn over, just before/at ten minutes | `a finished hook of a tool inside a script, just before ten minutes` / `after ten minutes`, also after Escape; `hook-too-early.patch` / `hook-never.patch` | No ten-minute real-host no-row interval. The new no-note timeout is deliberately not this branch. |
| Finished hook with `turnId: null` | `isHookOver` has the null guard; the read `hookEnds` table has no null-turn case, and none of the listed controls targets it | Package-test gap relative to “each line of the table”; needs its owner, not a synthetic real-hook input from this worker. |

The existing package `fixture()` opens the rollout, records and take reader and accepts `noteHookTake(...)`. Its table already accepts a real ended Codex process identity and controlled time. The null-turn row is the smallest missing package extension: keep hook ended/finished and Codex live with `turnId: null`, require `waiting` even after another turn ends or ten minutes, then require `lost` once the noted Codex identity has ended. Add a control removing `if (turnId === null) return false`. This is outside this worker's product scope and has not been implemented or run here.

Source review also found package cases for an unsaved finished note, zombie and reused PID. The final D list schedules `codex-hook-take.test.ts` and its named controls. That list is not evidence that any case ran or passed. The parent needs the final package-run outcomes and qualification of the repaired real-host fixtures.

