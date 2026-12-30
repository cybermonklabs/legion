# The base killed after Dispatch accepted, and before its own note

These files prepare four Claude Code schedules for part E of INFRA-8612: a plain message and a command, each at a terminal and in the bridge. They are source only.
No build, type check, test, host, CI run, commit or push was run for them, so they have no result.
The parent adds them to the driver, qualifies it once and runs the real hosts off this pod.

## What it must show

[The placement ruling](dispatch://INFRA-8612/comment/45aaf7a0-1b48-40e1-a106-b56a84beeba4) asks that E survives a base that was killed after the take and before the note.

For a plain message, [the recorded decision](dispatch://INFRA-8612/comment/c502c719-20fd-4122-b5e5-50b25d99ff30) sets the bar:

| Where | Pass | Red |
| --- | --- | --- |
| Terminal | The message shows once, as the person's own words or as a card | It never shows, or shows twice in any form |
| Bridge | One card | It never shows, shows twice, or shows as the person's own words |

The run writes down which form came, also when it passes: `shownAs` in `accepted-before-note-verdict.jsonl`.

For a command, [spec version 44](dispatch://INFRA-8612/spec@v44) sets the bar, at a terminal and in the bridge alike: it does not run, and the person reads once that its result is not known. It does not show to the agent, as a card or in any other form.

A plain message that an edit turned into a command has no schedule here. Dispatch refuses the edit of a direct message (409 `NOT_AN_ISSUE_MESSAGE`), so [the architect leaves that case to a package test](dispatch://INFRA-8612/comment/87afc466-3407-469e-98c8-c99706fb03c1).

`upgrade/killed-at-the-take` stays a separate case. It kills the base before Dispatch has accepted anything, and then sends a Retry. These schedules send no Retry.

## Files

- `host-records-claude-accepted-before-note.ts`: the cut, what follows it, and the plain message.
- `host-records-claude-accepted-command.ts`: the command. It uses the same cut.
- `claude-accepted-before-note-wire.py`: `register` adds the schedules to an assembled driver. `control` writes the patch of the negative control.
- This document.

## Selectors and matrix

All are `--host claude --case upgrade`:

| `--schedule` | Message | Where |
| --- | --- | --- |
| `killed-after-accept-before-note` | plain | terminal |
| `killed-after-accept-before-note-by-bridge` | plain | bridge |
| `killed-after-accept-before-note-command` | command | terminal |
| `killed-after-accept-before-note-command-by-bridge` | command | bridge |

All are local only and need `--base`. Each runs a Send (`steer`) and an Aside (`aside`), each in its own session.
They need no environment variable. The base is part D, `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`:

```text
accept-note-311|claude|efafa944cb8d90c4b6383408c1a90fd0cd6e53ed|2.1.311||upgrade/killed-after-accept-before-note upgrade/killed-after-accept-before-note-by-bridge upgrade/killed-after-accept-before-note-command upgrade/killed-after-accept-before-note-command-by-bridge|
accept-note-358|claude|efafa944cb8d90c4b6383408c1a90fd0cd6e53ed|2.1.358||upgrade/killed-after-accept-before-note upgrade/killed-after-accept-before-note-by-bridge upgrade/killed-after-accept-before-note-command upgrade/killed-after-accept-before-note-command-by-bridge|
```

Claude Code 2.1.311 decides, and 2.1.358 is diagnostic. If part D changes, both rows need its new commit.
The fixtures do not hold that commit. They write the base that was selected into the proof, and check how that base behaves.

`HOST_RECORDS_STAYS_ON_BASE=1` starts the base again instead of E. Such a run cannot pass, since the base keeps no host records. It is no control.

## Assembly

1. `owned` in `integrate-fixtures.py` needs both `'host-records-claude-accepted-before-note.ts'` and `'host-records-claude-accepted-command.ts'`.
2. `driver.sh` needs this line after the `pi-own-picture-stop-wire.py register` line:

```sh
python3 "$T/later/claude-accepted-before-note-wire.py" register "$X/$L"
```

The order matters. The fixture reads `DispatchGate.acceptReads`, which the own-picture wire adds.
The script requires the repaired form of that wire, which buffers each acceptance whole before it forwards it. It looks for `private async wholeAnswer(`.
It refuses if that line, one of the two fixtures or an exact source anchor is missing, or if a schedule is already registered.

## The cut, by source

At `efafa944` the order in the base is:

1. It saves `<message id>#1` in the `handled` list of `turns/<session>.json`.
2. It asks Dispatch for the turn (`packages/pi-shared/src/accept-user-turn.ts`, `acceptUserTurn`).
3. After the answer it hands the words to Claude Code. A command it first lists under `commands`, as queued and then as started (`packages/claude-envoy/src/envoy-channel-server.ts`), and then runs.
4. After that it writes the empty note `turns/<session>.taken/<message id>.taken` (`packages/claude-envoy/src/user-turn-router.ts`).

So the early key is there in every real run. Neither the note nor the command's entry can come before the answer.

The schedule first sends one message of a session and one of a person. Both must show and settle.
The base must name them in its own files, and the person's message must get its `.taken` note. A missing note says something later only because of this.
A command schedule also sends the base one command of its own, which must run once and be told as `ran`. So the base does take commands there.

The route to Dispatch then holds back the answer to the next take. The person's message goes to the real Dispatch, which really accepts it.
When the route has the whole answer, every process of the host is stopped with SIGSTOP. All of this must hold then, and again after the kill:

- the base asked once, and Dispatch answered HTTP 200 with `accepted_as: user_turn`, an `accepted_at`, this session, this message and attempt 1;
- Dispatch holds that one attempt, accepted;
- the early key is there, and the base's file does not name the message as a row, a waiting message or a command;
- there is no `.taken` note;
- the conversation file does not hold the words, and the model did not get them;
- the relay has no `done` and no `nak`.

The run also checks that:

- the only plugin process was the base's;
- the base had waited less than its 10 seconds for the answer;
- the base left no `envoy-host-records` file.

The proof is saved before the kill with `complete: false`, and after the kill with the final value.
The route opens only after the kill, so the base never gets the answer.
If any of this does not hold, the run is refused. That is also so for a later base that writes its note before it asks Dispatch.

## After the kill

E starts on the same session. The relay should bring the original message again.
If no copy is answered within 90 seconds, the driver hands over the same envelope at the same place in the stream, and says so in `isHandedByTheDriver`.

The message must settle with one `done`. After 5 more seconds, this must hold for every message:

- E took it over as an acceptance attempt alone, with no `takenAt`;
- Dispatch still holds one accepted attempt.

| Plain message | Command |
| --- | --- |
| It shows once, in a form that the first table allows | It ran 0 times, by the model's own count, and no row of the conversation names it |
| It has one completion, which is confirmed and names that row by its bytes and digest | It has one completion, which is confirmed and says `answered-command` with `not-known` |
| | Dispatch has one reply, which says that the result is not known, and no `command_outcome` |

Something new must then work, so that a session that takes nothing does not look like a right answer. For a plain message that is an ordinary message. For a command it is a new command, which must run once and be told as `ran`.
E is restarted, and gets one copy from the same place in the stream and one from a new place. The rows, the completion, the count of runs and the replies must stay the same.

By source, the older E cut `8c04f6111e940c17d88174172462044face9995f` shows the person's own words at a terminal and a card in the bridge (`prepareRecorded` in `user-turn-router.ts`). This is a prediction, not a result.

## Negative control: UNREADY

```sh
python3 claude-accepted-before-note-wire.py control --repo <checkout> --candidate <FINAL-E> --out <new directory>
```

This writes `attempt-counts-as-taken.patch` and its manifest. It needs the exact commit of E, which is not named yet.
The patch changes one rule in `claude-record-takeover.ts`: an attempt with no note then counts as taken.
By source, E would then treat the message as handled, answer `done`, show nothing and tell the person nothing.
The script knows the rule in two forms: the one at `efafa944` and the one in the older E cut. It refuses any other.

A red control counts only if all of these hold:

- `accepted-before-note.json` has `complete: true` for both modes;
- the verdict of both modes has the selector's fault code: `missing` for a plain message, and `not-told` for a command;
- neither mode has the fault `session`, `unsettled` or an error;
- in `upgraded.json`, `seen.takeover` holds a completion for the message with `payload.outcome.kind === "legacy-unknown"` and `payload.outcome.evidence.kind === "take"`;
- the same selector is green on E itself, with the same driver, base and Claude Code version.

`ce-controls.py` cannot run it as it stands, because its one `BASE` is `a42a01bc43a6fd2a63a8c226335e6c8e3605a841` and not part D.

## Evidence

Each selector keeps `accepted-before-note-verdict.jsonl`, with one line for each mode. Below `steer/` and `aside/` are:

- `accepted-before-note.json`: the proof of the cut, and what was missing if it was refused;
- `killed-transcript.jsonl` and `killed-turns.json`: the base's files at the kill;
- `upgraded.json` and `restarted.json`: rows and their form, records, completions, Dispatch's attempts, each copy with its answers, and how many model requests held the words. For a command also how often it ran, and what Dispatch tells the person;
- `dispatch-gate.jsonl`: when the route held and opened, and each acceptance.

The number of model requests is recorded and not required.

## Still needed

- The final commit of E, and a driver that is qualified on it.
- The repaired own-picture wire, with the parent's check that it forwards the exact bytes.
- A Linux machine that is not gVisor. The runs need process signals, and the terminal needs `tmux` and a private `XDG_RUNTIME_DIR` on a local disk. The command schedules need `psql` for the scratch Dispatch's database, as other schedules do, and `curl`.
- The types, the bundle and the selection of the four schedules are unchecked.
