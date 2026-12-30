# cutoff-controls.py

Writes four mutations that no older fitter writes, for exactly the product commit that you name.
It starts nothing. `ce-controls.py` turns the patches into runs.

```bash
cd /legion/scratch/tmp/tester/later
python3 cutoff-controls.py codex  <final D> ce-controls/patches-d-<8 characters> cut-off-mail-not-queued
python3 cutoff-controls.py codex  <final D> ce-controls/patches-d-<8 characters> hook-process-ended
python3 cutoff-controls.py claude <final E> ce-controls/patches-e-<8 characters>
python3 cutoff-controls.py pi     <final C> ce-controls/patches-c-<8 characters>
```

It prints each patch with its SHA-256.
Names after the directory choose the controls. The exit then speaks only of those, and the other patches stay as they are. Without a name it fits all of the host's.
If a rule is not in the product exactly once, it prints `UNFITTED`, writes no patch for it, and ends with 1.
Then read the product and find the rule again. Do not change the search text until something fits.

## The mutations

| Patch | Host | What the product no longer does | Failure that counts |
| --- | --- | --- | --- |
| `cut-off-mail-not-queued` | Codex | At the end of a turn, the plugin takes the waiting mail out of its inbox and hands it to Codex's queue. The patch leaves out the second half. | Both starters lose the message that waited. See "Reading the Codex cut-off control" |
| `cut-off-row-counts-as-standing` | Claude Code | After a cut-off turn, the mod asks whether each row still stands, and writes the lost ones again. The patch says yes for every row. | `whose turn was cut off early` |
| `hook-process-ended` | Codex | A message stays with the hook that took it while that hook's process lives. The patch counts every process as ended. | A text about the message leaving its hook, raised by `requireHeldAlone` or `stopAtTheTake`. See `ce-controls.md` |
| `command-start-limit` | Oh My Pi, Claude Code | A command that waited for more than one minute does not start. The patch makes it ten minutes; the schedule waits for two. | `restart-long:` or `store-long: the command ran the wrong number of times` |

The last two are here because they, too, had no fitter. `hook-process-ended` makes the same change as the implementer's `d-hook-process-ended.patch`.

## Reading the Codex cut-off control

`handled/cut-off-turn` runs twice: an agent's message starts the turn and a person's message waits, then the other way round.
The control counts only when both runs fail in this way, in this order:

```
agent starter failed: DeadlineError: Timed out waiting for a later model request to carry the still-queued interrupted message HOST-RECORDS-cut-off-waits-person-<uuid> (...); ... {"inPlugin":false,"queuedFile":true,"queueAttempts":0,"queueRuns":0,"inQueue":false,"lines":0,"starter":{"queueAttempts":1,"queueRuns":1}} ## person starter failed: ... HOST-RECORDS-cut-off-waits-agent-<uuid> (...); ... {the same values}
```

`LOST_AT_THE_CUT` in `ce-controls.py` is the pattern. The values say who lost the message:

- **`inPlugin` false and `queuedFile` true:** the plugin took the message out of `waiting`. Its file is in `queued`.
- **`queueAttempts` 0:** the plugin names a message in a file under `sent` before it calls `codex queue`. No file names this one. If Codex had lost the message, this would be 1, and the control would not count.
- **`queueRuns` 0:** no `codex queue` process with these words was seen. The look for processes can miss a short one, so this value alone proves nothing.
- **`starter`, both at least 1:** both counts found the starter's own hand-over, so they work in this run.
- **`inQueue` false and `lines` 0:** Codex's queue does not have the message, and no line shows it.

Everything else is unqualified:

- **`refused`:** one of the two runs did not reach its cut, or the first request after the cut was not the typed prompt's. One refused run refuses the whole case, whatever the other did.
- **One failure, or another reason:** the control did not show the loss for both kinds of message. This includes a run that lost its starter too. Its reason then names both messages, joined by `&&`.
- **`pass`:** the case did not see the fault.

`ce-controls.py` refuses a driver whose copy of the fixture differs from the one in this directory, because the pattern belongs to that text.
Each run writes `starts-card/cut-off.jsonl` or `starts-person/cut-off.jsonl`. Read these steps:

- **`at interruption`:** the turn, the saved line and the place where the second message waited.
- **`first request after cut`:** the request, and any `thread_rolled_back` row. Such a row would mean that Codex itself took the starter back.
- **`both messages judged`:** where each message ended, and every failure. In the green run, `queueAttempts` of the second message should be 1.

This case does not replace the four older ones, which send mail after Escape: `new-thread-interrupted`, `turn-interrupted`, and the same two with `pod-`.

## Where they fit today

| Patch | Fits | Does not fit |
| --- | --- | --- |
| `cut-off-mail-not-queued` | D `dec5ec71` | final D is not known yet |
| `cut-off-row-counts-as-standing` | E `ca108716` | final E is not known yet |
| `hook-process-ended` | nothing yet | D `dec5ec71` has no such rule. Final D must have it |
| `command-start-limit` | C `6c694e78`, which has the tree of final C `a284c746` | E `ca108716` has no such limit. Final E must have C's |

## What is not proven

None of the four has run on a real host. From reading the source only:

- **Codex, cut-off turn:** the message that starts the turn does not go through the changed line, so the schedule still reaches its cut. The message that waits does. A review of the working copy found no way for that message to arrive after all, by a second copy from Envoy or by a hook. If it does arrive, the control is green or does not fit the pattern, and it needs another mutation. A green control is not a pass.
- **How much the Codex patch removes:** the changed line runs at every turn end, not only after Escape. So the case proves that the message survives the cut, not that the plugin hands it over at the cut.
- **Claude Code 2.1.311:** without the rule, a run before #15454 failed with exactly this text for `escape` and `stop`. That run had other code, so it does not count for this patch.
- **Claude Code 2.1.358:** no such run is known. If that version keeps the row of a cut-off turn itself, the control stays green there.

The starter's assertion on Codex, `Model request <number> does not carry the interrupted message exactly once: HOST-RECORDS-cut-off-starts-…`, has no control.
From the source, I believe that Codex itself keeps a saved line. I found no rule of the plugin whose removal would lose it.
So this half shows that Codex sends its own saved line again and that the plugin does not disturb it. It proves no rule of the plugin.
