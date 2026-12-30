# A card that a real Claude Code fork copied comes to the fork again

Two rows of `host-records-claude-fork-topics.ts` now send the fork a second copy of a card that already stands in its copied conversation.
The fork has to settle that copy and show nothing.
The rows are `follows/fork-keeps-topics` (`/branch` in the running program, then the same fork after a kill) and `follows/fork-in-a-new-process` (`--resume <first> --fork-session`).

Nothing here has been built, type checked, linted or run.
No result here is a pass for E or for D.
The commit of the final E head is not fixed yet.
A line marked `[INFERENCE]` comes from reading source or captured files, not from a run of these steps.

## Authority

[The architect's decision](dispatch://INFRA-8612/comment/7ee2aeb5-a561-40e9-880a-e783552a2544) says that a card in the fork's own conversation counts whichever session it names: "Yes. The agent has read it there".
The first session's records do not count for the fork, and only the follows go over.
Verification `c-lost-record` has the pass text for forks: "no message that shows in their conversation shows again".
Spec R2 says: "The record is the session's own."

## Files

| File | SHA-256 |
| --- | --- |
| `host-records-claude-fork-topics.ts`, this change | `46716884c9326d60e6fb7480f396100730d708f49b5ff39a004f6508e256d816` |
| The same file before this change | `436388d92efb82b2ddfea25fa51372d21a022d713861a2f3a03370d738451c05` |

The change adds 320 lines and removes 6.
`setup`, `topicMail`, the backlog and store helpers, `following`, `forked`, `assertForkOf`, `forkKilledBeforeRegistration` and `clearAfterFork` are byte for byte as before.
`claude-fork-topics.md` still describes the topic checks, but it names the older hash and says of the new-process row that no new claim was added.

No new file has to be wired.
`integrate-fixtures.py` already copies the fixture and `claude-fork-topics-wire.py` already registers its four names.

The fixture now also imports these from the driver's `scripts/e2e/lib`:

| Import | From | SHA-256 of that file in `compose-d-fixed.4yw_mldx` |
| --- | --- | --- |
| `startBusyTurn` | `host-records-terminal.ts` | `bcc5bcd9f31aa0f19131483520dae4ea001e83c4599a0ca126518ae2629423b9` |
| `storesNotesLate` | `host-records-claude-version.ts` | `1f7f958b8b494a49a1afa80caeb4cbd95f40d04f094e932caf6a58bf4cbd351a` |
| `isPluginNote`, `rowText` | `host-records-runtime.ts`, imported before too | `8927d6ed0b31a29d6906e0eb8e28de95caedd179d05105d038b961c63fd4c9e8` |

It also calls `Relay.publish`, `delivery`, `copyAt`, `done`, `replay`, `settled` and `answers`, `Scenarios.shown` and `committed`, and `Model.release`.
`host-records-terminal.ts` imports only a type from `host-records-scenarios.ts`, so the new import makes no cycle.
A final driver with other bytes for these files needs the same exports.

## The two cards

`handledCards` runs after `following` and before the fork, inside `setup`.
Each card is a direct message to the first session, so it names that session: `to: you (<first id>)`.
A direct card also keeps topics out of the check: a fork that does not follow a topic could drop its post for that reason alone.

| Card | How it comes | Row on 2.1.311 | Row on 2.1.358 |
| --- | --- | --- | --- |
| `idle` | The terminal has been idle for one second. | `user`, a prompt | `user`, a prompt |
| `in-a-turn` | A real turn is held, the card waits 5 seconds in it, then the turn is released. | `user` with `isMeta` and the plugin's `origin` | `attachment` of type `plugin_note` |

The driver finds the expected form with `storesNotesLate`, which is true from 2.1.326 on.
Any other form is `REFUSED`, so a run cannot pass without both forms.
For each card the first session must show one row, answer `done`, and send the card's words in a real model request that has tools.
A request without tools only asks for the conversation's title, so it is no proof that the agent read the card.
`handled-cards.jsonl` in the first session's directory keeps the event ID, the words, the stream sequence, the Claude version and the row.

These row forms were read in the captured transcripts in `ev-d-claude-fork-efafa944/`, on both versions.
In both kinds of fork a copied row keeps its `uuid` and `timestamp`, and its `sessionId` becomes the fork's.
A `/branch` row also has `forkedFrom: {sessionId, messageUuid}`.
A `--fork-session` row has no `forkedFrom`.
On 2.1.358 the fork also copies the line that Claude Code kept back (`content: []`, the words in `heldContent`) and the plugin's prompt that quotes the card.
`matching` counts neither of them as a card that shows.

## Steps in each fork

The existing `topicMail` runs first, as before, in all three places.
Then `copiedCardsStayOnce` runs:

1. Wait until the terminal is idle, and save the fork's own files.
2. Before any repeat to this program, each card must show at most once.
3. Each card must show as the first session's row: the same `uuid`, `timestamp`, form and text, under the fork's session ID. In the `/branch` fork, `forkedFrom` must name the first session and that row.
4. Publish each stored message, byte for byte, on `notifications.agent.<fork id>`. It gets a new stream sequence. Wait for the fork's own `done`. The event ID, the words and the envelope's topic stay those of the first session's message.
5. Read all cards again before any check, so one failure tells the count of both forms.
6. The first session's record file tells whether this build keeps host records. If it is empty, the run ends here as `REFUSED`. If it is not, each card must have exactly one completion in the fork's own file, with the fork's session ID and the outcome `conversation`. An empty file of the fork then fails the run.
7. Send a new message by the same way: on the fork's subject, with the first session's topic in the envelope. Only its publication and its arrival at the fork are setup. From then on it must show, settle with `done`, and still show exactly once after step 8, or the run fails. It proves that the route hides nothing, and it makes Claude Code write down a card that it keeps back.
8. Read all cards again.

The places are:

| Row | Program | `<who>` | Label |
| --- | --- | --- | --- |
| `fork-keeps-topics` | the running program, after `/branch` | `The fork in the running program` | `in-the-fork` |
| `fork-keeps-topics` | the fork, killed and resumed | `The restarted fork` | `in-the-restarted-fork` |
| `fork-in-a-new-process` | `--resume <first> --fork-session` | `The fork in a new program` | `in-the-new-program` |

The restarted fork gets the same cards again.
On main and D a guard for the whole program answers a known event with `done` and shows nothing, so the first place alone could pass for the wrong reason [INFERENCE].
A new program does not have that guard's memory.

`fork-killed-before-registration` and `clear-after-fork` get no repeat.

## What fails now if the repeat shows

```text
<who> showed a copied card again before its repeat: idle HOST-RECORDS-copied-idle-... (<n> rows show it, <m> hold its words), in-a-turn HOST-RECORDS-copied-in-a-turn-... (<n> rows show it, <m> hold its words)
<who> showed a copied card again after its repeat: ...
<who> showed a copied card again after new mail by the same way: ...
<who> did not leave the rows of a copied card as they were after its repeat: ...
<who> did not leave the rows of a copied card as they were after new mail by the same way: ...
<who> has another session's record of HOST-RECORDS-copied-...
<who> recorded HOST-RECORDS-copied-... as <outcome>, not as shown in its conversation
<who> showed new mail by the same way <n> times: HOST-RECORDS-<label>-new-by-the-same-way-...
```

"Did not leave the rows as they were" means that the one row that shows the card is not the copied one, or that another `user` or `attachment` row now holds its words.
The second case finds a repeat that Claude Code only keeps back or that the plugin only quotes.

These also fail the run, with the text of the shared helper:

- a deadline on `the copy at sequence <n> to reach the session`: the repeat never came to the fork.
- `A store outage reached the relay failure/give-up path`: the fork answered the repeat or the new message `nak`.
- a deadline on `durable relay settlement`: the fork never settled the repeat or the new message.
- `A delivery has multiple completion records`, or a deadline on `the production completion record`: the fork's own file does not have exactly one completion.
- a deadline on `1 complete eligible rows for HOST-RECORDS-<label>-new-by-the-same-way-...`: the new message came to the fork and did not show.
- `A durable effect repeated`: the new message came to the fork and showed more than once.

## What is refused

`REFUSED` is no pass, no failure of the product and no control.
These end so:

- the first session does not show, read and settle both cards, or stores one in another form;
- the fork does not show a card at all before the repeat, or its row is no copy of the first session's row;
- the repeat came to the fork and settled, but not with the same bytes and a later stream sequence;
- the first session has no host records, so the fork's own record cannot be judged;
- the new message by the same way is not published or does not come to the fork;
- the terminal does not become idle.

## Evidence

In the fork's directory:

- `copied-cards.jsonl`: per place, the counts and row IDs before and after the repeat and after the new message, both stream sequences, and the fork's answers with their times. Its `own-record-expected` row has the size of the first session's record file. Each `own-record` row has the fork's completion with its session ID and outcome;
- `<label>-before-the-repeat-*`, `<label>-after-the-repeat-*` and `<label>-after-the-new-mail-*`: the transcript, the host records and the replay file at each step.

`relay.jsonl` has one `replayed-new-sequence` row for each repeat: 4 in `fork-keeps-topics` and 2 in `fork-in-a-new-process`.
A report that says pass with fewer such rows is not credited.

## Which product a result counts for

Credit an E result only with its `own-record` rows: 4 in `fork-keeps-topics` and 2 in `fork-in-a-new-process`, each with the fork's session ID and the outcome `conversation`.
The fixture cannot pass without them.
Where the first session has no host records, the run ends as `REFUSED` and is no result for E.
On a build that should keep them, find out why they are missing.

On main and D, Claude Code keeps no host records.
The captured D runs in `ev-d-claude-fork-efafa944/` have an empty record file for the first session and for each fork.
So neither row can pass there with this fixture.
`fork-keeps-topics` is expected to be `REFUSED` in the running fork, before the restart [INFERENCE].
`fork-in-a-new-process` is expected to fail, since the copied card shows again in the new program [INFERENCE].
`d-matrices.py` selects neither row, and `e-matrices.py` selects both.
The older lists `d-all-efafa944.txt` and `d-claude-fork-efafa944.txt` select both for D.
Run them for D again only with the older fixture, or read those two results as the state of D.

The control on `dec5ec719e74cee2dbc16d58b82b62f3326f426a` stays as it was.
It fails at the first `topicMail` in the fork, which still runs before any repeat.

## Invocation

```bash
bash scripts/e2e/host-records-relay.sh --host claude --case follows --schedule fork-keeps-topics --evidence-dir <new directory>
bash scripts/e2e/host-records-relay.sh --host claude --case follows --schedule fork-in-a-new-process --evidence-dir <new directory>
```

The pinned version is `2.1.311`.
Add `--claude-version 2.1.358` for the diagnostic version.
Only 2.1.358 has the attachment form, so a run of the pinned version alone does not judge it.

## Proposed negative build

Not applied and not run.
Apply it only to a scratch copy of E's `packages/claude-envoy/src/claude-host-records.ts`, and build the plugin from that copy.

In E two paths count a copied card [INFERENCE].
The takeover at the fork's first start gives each card in the conversation a completion of the fork's own.
The later lookup finds a card that was written before the fork's record file began.
Each path hides the repeat alone, so the negative build turns off both.
A card of this build carries marks that a secret of the writer's own file made, so the fork cannot know a copied card by its marks.
The fork's own cards still count by their marks.

Guard: each old line must occur exactly once in the file as a whole line, with its leading spaces, or the build is refused.
Check both before writing either.

```diff
-            if (at === undefined || at >= recordedAt) return []
+            if (at === undefined || at >= recordedAt || row.marks !== undefined) return []
```

```diff
-        if (card !== undefined) rows.push({ row: candidate.reference, identity: card.identity })
+        if (card !== undefined && candidate.marks === undefined)
+          rows.push({ row: candidate.reference, identity: card.identity })
```

| Source copy | SHA-256 | Old lines found |
| --- | --- | --- |
| `69d9ef35ecc3aa0529586c9cc6156883116324de` | `c73f30debbdc49f88e92a373dbf625201a6f6b67a73f34e6cdac37493e76e05f` | 1 and 1 |
| The older copy in `d-identity-e.QcBKq6` | `834620a16f39fa8f1467b3b7b6c34baaf1acd94e0e4135a494806e5be67580e6` | 0 and 1, so refused: its first line has 10 leading spaces |
| The workspace, which is not E | `5bad3d01efd72024b32964f5f1f65b2234bb74ee9cb847bff80633d8fc70bc19` | 0 and 0, so refused |

At `69d9ef35` the file is there, but only the Codex server passes `hostRecords`, so Claude Code keeps no host records at that commit [INFERENCE].
The control needs a commit that turns them on for Claude Code.
Check the hash and both old lines again at that commit.

Count the control only if the run ends with one of these, on both Claude versions, with 2 rows for each form:

```text
The fork in the running program showed a copied card again after its repeat: idle ... (2 rows show it, ...), in-a-turn ... (2 rows show it, ...)
The fork in a new program showed a copied card again after its repeat: idle ... (2 rows show it, ...), in-a-turn ... (2 rows show it, ...)
```

A refusal, a deadline, a failed start or a failure in `topicMail` is not this control.
The first text ends `fork-keeps-topics` before the restarted fork, so this build shows nothing about that place.

## Not shown by these rows

- Whether a turn can be held in this fixture's terminal, which keeps the plugin's data in `PLUGIN_DIR_DATA`. Other rows hold turns, but no captured run holds one in this fixture.
- A repeat that comes before the fork's first prompt. Each start of the driver types a prompt, and the fork's conversation is read only after that.
- A repeat that comes during a turn of the fork. The cards came in both ways, but each repeat waits for an idle terminal.
- A topic post, a person's message, a side question or a role message that a fork copied.
- A fork in a pod or through the bridge. Both rows are local terminals.
- Marked cards after a lost record. The `lost-record` rows judge those.
