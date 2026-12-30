# Real old Pi killed after Dispatch accepted and before its own note

These files prepare four Pi upgrade schedules for part C of INFRA-8612: a plain message and a `!` shell command, each on file storage and on exclusive PostgreSQL storage.
These files are source only and have no runtime result.
No build, type check, test, host run, CI run, commit, or push was run for this repair.
The parent copies both the own-picture and accepted-upgrade fixtures into its assembled driver and runs their wire scripts in that order.
The parent owns fresh-reader review, static qualification, and real hosts off this pod.

## What the schedules check

The architect ruling (`8e81a9b1`) and spec version 44 add two upgrade cases for part C when a real old Pi release is killed after Dispatch accepts a person's direct message and before old Pi writes its own take note or transcript entry, and the same conversation then upgrades:

| Message kind | Pass after upgrade | Red |
| --- | --- | --- |
| Plain words (`steer` and `aside`) | Shows once as the person's own words or as a card, with one durable `confirmed` completion pointing to that exact row and its covering receipt; restart and replay add nothing | Never shows, shows twice in any form, lacks a matching confirmed pointer, or duplicates after restart/replay |
| `!` shell command (`steer` and `aside`) | Never runs (`ran === 0`), never shows as a card or user row (`rows === 0`, `modelRequests === 0`), has one durable `confirmed` `answered-command` completion pointing to `commandOutcome: "not-known"` for that exact attempt, and Dispatch holds one reply saying the result is unknown or not known, with no claimed `command_outcome` (`null`) | Command executes, shows as a card or user turn, has no confirmed `not-known` completion, fails to tell the person that the result is not known, claims a known outcome on Dispatch, or answers twice after restart/replay |

The command reply must match `/not known|unknown/i`, the semantic check used by the shared Pi helper.
An internal completion and a null `command_outcome` alone do not prove what the person reads in Dispatch.
A plain message must show once with its durable row pointer and must not receive an unknown-command-result reply.
Neither case requires fixed reply wording.

## Files

- `host-records-pi-accepted-upgrade.ts`: real old-release warm-up, held-acceptance cut, whole-tree SIGSTOP and SIGKILL, same-journal upgrade, healthy companion checks, and restart/replay checks.
- `pi-accepted-upgrade-wire.py`:
  - `register <lib>`: verifies the repaired transparent buffered gate (`pi-own-picture-stop-wire.py register`) and registers the four schedules in `host-records-pi-schedules.ts`.
  - `matrix --repo <checkout> --candidate <FINAL-C>`: checks `.omp-pin` parity with real `main` and prints the matrix row.
  - `control --repo <checkout> --candidate <FINAL-C> --out <new-dir>`: writes the guarded negative-control patch and manifest for the exact candidate commit.
- This document.

## Selectors and matrix

All four selectors are `--host pi --case upgrade` and local-only, and require `--base e513b78e3ce5e4e8634d380a7c1c4c6afdd88197`:

| `--schedule` | Storage | Message kind | Modes |
| --- | --- | --- | --- |
| `accepted-before-note` | file | plain | `steer`, `aside` |
| `accepted-before-note-on-the-database` | exclusive SQL | plain | `steer`, `aside` |
| `accepted-command-before-note` | file | `!` command | `steer`, `aside` |
| `accepted-command-before-note-on-the-database` | exclusive SQL | `!` command | `steer`, `aside` |

Each mode runs in its own fresh real conversation (`steer/` and `aside/` subdirectories).
The file selectors explicitly pass `{ storage: "file" }` and the database selectors explicitly pass `{ storage: "sql" }` (with `OMP_SESSION_EXCLUSIVE: "1"` from `host-records-pi-agent.ts`).

Matrix row shape (emitted by `pi-accepted-upgrade-wire.py matrix` only when the candidate's `.omp-pin` matches real `main`'s `18.18.6-sami.20261226-233647`):

```text
pi-accepted-upgrade|pi|e513b78e3ce5e4e8634d380a7c1c4c6afdd88197|||upgrade/accepted-before-note upgrade/accepted-before-note-on-the-database upgrade/accepted-command-before-note upgrade/accepted-command-before-note-on-the-database|
```

The fixture requires:
- `scenarios.selection.placement === "local"`
- `scenarios.selection.base === "e513b78e3ce5e4e8634d380a7c1c4c6afdd88197"`
- unpacked `base-source/.omp-pin` equal to `github:cybermonklabs/oh-my-pi@18.18.6-sami.20261226-233647`
- `scenarios.rig.ompPin === "18.18.6-sami.20261226-233647"` (it refuses silent fallback to the workspace's older `18.18.6-sami.20261225-051717`).

It records the SHA-256 digests of the packed `basePlugin`'s `dist/envoy.js` and the `omp` executable in `old-release.json`.

## Assembly

Copy both fixtures, then run the wire scripts once in this order:

```sh
cp "$T/later/host-records-pi-own-picture-stop.ts" "$T/later/host-records-pi-accepted-upgrade.ts" "$X/$L/"
python3 "$T/later/pi-own-picture-stop-wire.py" register "$X/$L"
python3 "$T/later/pi-accepted-upgrade-wire.py" register "$X/$L"
```

`register` refuses if the fixture is missing, if any buffered-gate anchor is missing, or if any of the four schedules is already registered.

## How the real cut works (no synthetic journal state)

At real `main` (`e513b78e3ce5e4e8634d380a7c1c4c6afdd88197`, `packages/pi-envoy/extensions/envoy.ts` and `packages/pi-shared/src/accept-user-turn.ts`), old Pi handles a person's direct message in this order:

1. `acceptUserTurn` writes `envoy-dispatch-handled-attempt` (`{ message_id, attempt: 1 }`) to the real journal before calling Dispatch.
2. Old Pi sends `POST /api/v1/messages/<id>/deliveries/1/accept` to Dispatch with a 10-second timeout.
3. Only after Dispatch's HTTP 200 response reaches old Pi does old Pi submit the user turn (writing the tagged user row or `envoy-dispatch-message-taken`) or write `envoy-dispatch-command-receipt` and run a `!` shell command.

The fixture runs that real sequence without seeding or rewriting any journal or database row:

1. **Old-release warm-up**: Starts the real packed `main` plugin (`basePlugin`) on the target storage (`file` or exclusive `sql`). Sends one real plain person message and waits for it to show, settle, and leave both `envoy-dispatch-handled-attempt` and either `envoy-dispatch-message-taken` or a tagged user row. For command selectors, also sends one real `!` command and requires `ran === 1`, Dispatch `command_outcome === "ran"`, and an answered `envoy-dispatch-command-receipt`. Refuses if old Pi already writes candidate `envoy-host-record` entries.
2. **Held acceptance**: Switches the per-host `DispatchGate` to `answers-accepts-late` and sends the target person message (plain words or real `!` counter command). Waits (bounded at 8 s, under old Pi's 10 s accept timeout) until `gate.acceptReads` has buffered Dispatch's complete HTTP response (`endedAt !== undefined`) AND the real journal durably holds old Pi's `envoy-dispatch-handled-attempt` for attempt 1.
3. **Whole-tree stop and kill**: Sends `SIGSTOP` to every process owned by `HOST_RECORDS_RUN=<host.run>` (both wrapper and `omp` child), captures `frozen-old`, kills every owned process with `SIGKILL` (`killOwned` + `host.kill()`), and captures `killed-old`. Only after all old processes are dead and all cut invariants hold does the fixture open the gate (`gate.become("open")`).
4. **Cut proof invariants** (checked both while frozen and after `SIGKILL`, recorded in `accepted-before-note.json` with `fabricatedJournalState: false`):
   - Exactly one `POST .../deliveries/1/accept` with buffered HTTP 200 (`endedAt` set), `accepted_as === "user_turn"`, non-null `accepted_at`, matching `session_id`, `message_id`, `attempt === 1`, `body`, `delivery === mode`, and `withdrawn_at == null`.
   - Dispatch's `message_deliveries` row independently confirms that single accepted attempt.
   - Real journal (in SQL, read from `omp_session_files` + `omp_session_files_parts` with contiguous byte offsets, no holes/overlaps, and total bytes equal to the stored `byte_len`) contains `envoy-dispatch-handled-attempt` for attempt 1 exactly once, and contains zero `envoy-dispatch-message-taken` notes, zero tagged rows for the message, zero `envoy-dispatch-command-receipt` entries, zero `envoy-host-record` entries, and zero occurrences of the message words.
   - `modelRequests === 0`, `ran === 0` (for commands), and zero Dispatch replies.
   - Every captured relay delivery to this session with the exact message id and attempt 1 has no `done` or `nak`; each frame and its answers are saved under `deliveries` in both the frozen and killed cut evidence.
   - Frozen `omp` process argv includes `basePlugin`, wrapper PID is in the stopped tree, `stoppedAt - ask.at < 10_000`, and zero old processes remain after kill.

If a cut invariant fails, the run raises `Refusal`.
A setup refusal during a later step is saved separately from product faults.
With no product fault, the fixture rethrows the refusal; with a product fault, it keeps `FAIL` and the refused-step note.

## After the upgrade and healthy-companion qualification

The upgraded candidate starts on the same session and journal (`scenarios.changeBuild(host, "head")`).
The fixture waits up to 90 s for the listener's natural redelivery of the exact message and attempt to receive `done`.
If no copy has settled, it redelivers the unchanged original envelope at the original stream position and records `isHandedByTheDriver`, `original`, and `returned` in `returned-frame.json`.
Settlement accepts whichever captured copy of this session's exact message id and attempt receives `done`, rather than waiting on the first copy's reply subject.
The answered copy is added to `returned-frame.json`.

After settlement (`done`) and a 3 s quiet window, the fixture checks:
- Old journal is preserved unchanged as the prefix of the upgraded journal at the same path.
- Real attempt-only legacy state was imported as `acceptance-attempt` entries (attempt 1) before initialization, not as a legacy completion.
- Plain or command outcome matches the table above.
- Duplicate host records with the same record id are counted once, using the shared record reader's last-value convention; distinct completion ids still fail the one-completion check.
- **Healthy companion (ruling out tautological zero)**:
  - For command selectors, sends a fresh real `!` counter command on the same upgraded session and requires `ran === 1`, one attempt on Dispatch with `command_outcome === "ran"`, one confirmed completion, and one Dispatch reply that does not claim an unknown result (`healthy-command.json`). This rules out a broken shell, broken counter, or unreachable command path as the explanation for the target command's `ran === 0`.
  - For all selectors, sends a fresh plain person message on the same upgraded session and requires it to show once, settle, and commit, with no unknown-command-result reply (`healthy-plain.json`). This rules out a silent or wedged upgraded session.
- **Restart and replay**: Restarts the upgraded candidate on the same journal, redelivers at the original stream position, and replays at a new stream sequence. Row UUIDs, completion IDs, run counts, and Dispatch replies must remain identical.

## Negative control recipe: UNREADY

```sh
python3 pi-accepted-upgrade-wire.py control --repo <checkout> --candidate <FINAL-C> --out <new-directory>
```

The control is **UNREADY** because the final C commit is not named yet.
When final C is named, `control` reads `packages/pi-envoy/src/record-takeover.ts` at that exact commit and matches one of two known attempt-only takeover anchors (the repaired C predecessor `a284c746` form or the older `evidenceOf` form); it refuses any unrecognized form rather than guessing.
The generated `attempt-counts-as-taken.patch` mutates one rule so that a legacy attempt with no take note counts as already taken:

- On plain selectors, the upgraded candidate treats the message as already handled and never shows it -> fails with fault code `missing`.
- On command selectors, the upgraded candidate treats the message as already handled and never posts the not-known answer -> fails with fault code `not-known`.

A control run qualifies only when all of these hold:
1. Only `attempt-counts-as-taken.patch` is applied to the exact final C commit (same driver, same real `main` base).
2. `accepted-before-note.json` has `complete: true` for both `steer` and `aside`.
3. Each mode's `upgraded.json` `takeover` holds a `completion` for the same session, Dispatch message id, attempt 1, and that mode, with `payload.outcome.kind === "legacy-unknown"` and `payload.outcome.evidence.kind === "take"`.
4. Both modes record the selector's qualifying fault code (`missing` for plain; `not-known` for command).
5. Neither mode records an unexpected error, refusal, or a `setup`, `settlement`, `healthy-companion`, `journal`, `dispatch`, `restart-replay`, or `envelope` fault.
6. Healthy-companion evidence passes (`healthy-command.json` with `ran === 1` and `command_outcome === "ran"` on command selectors; `healthy-plain.json` on all selectors).
7. The unmodified final C commit passes the same selector with the same driver, binary, base, and storage.

Note on command "ran" control: `attempt-counts-as-taken.patch` exercises the "suppressed without telling not-known" fault, not an "accidentally executed command" fault. Whether a second single-rule mutation can make final C launch an old accepted command depends on final C's exact command-recovery branch (unknown until final C is named).

## Unknown premises and remaining prerequisites

1. **Final C commit is unnamed.** Neither the product pass nor the negative control can run until the final C commit is supplied.
2. **Final C's `.omp-pin` is unknown.** Real `main` (`e513b78e`) and predecessor `a284c746` pin `18.18.6-sami.20261226-233647`, whereas this workspace checkout (`988ba579`) pins `18.18.6-sami.20261225-051717`. If final C's `.omp-pin` differs from `18.18.6-sami.20261226-233647`, both `matrix` and the fixture refuse rather than running old `main` on the wrong Oh My Pi binary; the parent must supply a separate old-release binary seam for `basePlugin`.
3. **Final C's exact `record-takeover.ts` anchor and command recovery implementation are unknown.**
The source read for this repair is non-final candidate `4c52249713cc42f7b4675ac6a397fbeb20d3c684` at `/legion/scratch/tmp/revC3/mine`, with base export `/legion/scratch/tmp/revC2/main`.
Its takeover rule has the first recognized anchor.
`pi-accepted-upgrade-wire.py control` still reads the exact requested candidate and refuses an unknown rule.
The command assertion requires both its `answered-command` / `commandOutcome: "not-known"` completion and a Dispatch reply saying unknown or not known; neither substitutes for the other.
4. **Off-pod Linux host required.** Real runs need a non-gVisor Linux machine (for process `SIGSTOP`/`SIGKILL` and real Oh My Pi hosts), `psql`, and `curl`.
5. **No runtime checks run here.** TypeScript type checking, driver bundling, `pi-accepted-upgrade-wire.py register` smoke check, and fresh-reader audit remain for the parent.
