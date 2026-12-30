# Codex fork: resend a copied card

`follows/fork-topics` now sends the fork a card that already stands in the fork's own copied conversation, and requires that the fork does not show it again.
Nothing here has been built, type-checked or run.
Every statement about product `69d9ef35ecc3aa0529586c9cc6156883116324de` is from reading its source, except where a captured run is named.

The step answers [the architect's request to add it to the D row](dispatch://INFRA-8612/comment/7ee2aeb5-a561-40e9-880a-e783552a2544).
The rule there: a card in the fork's own conversation counts, whichever session it names; the source session's records do not count.

## Files

- Fixture: `/legion/scratch/tmp/tester/later/host-records-codex-fork-topics.ts`, SHA-256 `5f3c28409edd4dce4c48197415b7a4a93b89420e4f1b195de55c8eb430b88ac7`.
- Before this change it was `814808c1f1b968fbb99949260b648c9dbe09e4b48d096eef088221e8b0d13f13`, the file that loaded-fork runs 52621651066 and 52622131508 are bound to.
- `codexForkTopics` is the only existing function that changed.
  `codexLoadedForkResume`, `codexLoadedNewResume` and every helper they call are byte-for-byte the same.
- The selector stays `--host codex --case follows --schedule fork-topics`.
  The wire script needs no change.

## What the row does now

1. The source handles its direct barrier card, as before.
   The fixture keeps that settled delivery before it types `/fork`.
2. Right after the native `/fork`, before the fork's first prompt, the fixture reads the fork's conversation from the rollout files.
   It follows the fork's `history_base` and reads the source rollout only up to the cutoff.
   It reads no session's records here.
3. The fork takes its first prompt, registers and passes the existing topic round and the save-before-register check.
4. The fixture publishes the same envelope again, at a new stream sequence, to the fork's address.
5. After the existing return to the source, the source handles a new direct card.
   The fork never held that card, since it came after the fork.
6. After the existing return to the fork, the fixture publishes that second card to the fork in the same way.
7. The existing kill, restart, `/new` and resume steps follow unchanged.

| Card | Before its repeat | After its repeat |
| --- | --- | --- |
| Copied: the source handled it before the fork | once in the fork's history, none in the fork's own rollouts | the same single row, none in the fork's own rollouts |
| Uncopied: the source handled it after the fork | none in the fork, once in the source | once in the fork's own rollouts |

For both repeats the fixture requires:

- a delivery to the fork's session, with the fork's address in `Envoy-Subject`, the same envelope bytes and a later stream sequence;
- `done` for that delivery;
- one completion in the fork's own record file, written before `done`, that names the row of the card in the fork's conversation.

The copied card is counted again after the fork's return and after its restart, so a late second card fails too.

## Which messages count

| Message | Verdict | Meaning |
| --- | --- | --- |
| `The native fork's history does not hold its source's handled card exactly once before its cutoff` | `refused` | The case was not set up. It counts for no arm. |
| `The uncopied control is not a card that only the fork's source has shown` | `refused` | The same, for the second card. |
| `The fork showed its copied card again` … | `fail` | The fork showed a card that its conversation already held. |
| `1 rows for HOST-RECORDS-resumed-original-source-`… after the fork's return | `fail` | The fork hid a card that it never held, as a program-wide duplicate check would. |
| `The fork's own completion names another row` … | `fail` | The fork settled the repeat, but its record does not point to the card in its conversation. |

The evidence is in `fork-topics.jsonl`, in the steps `copied-card-before-its-repeat`, `copied-card-repeated-to-fork` and `uncopied-card-repeated-to-fork`.
The two repeat steps are written before their counts are judged, so a failed run has them.

## Reused functions

- `prepareSource` and `topicRound`, through their existing return value: the words of the direct barrier card.
- `nativeFork` and its `lineage` check of `history_base`.
- `conversation` in `host-records-codex-rollout.ts`, which already reads a fork's history up to its cutoff.
  The driver copies that were compared all export it, with SHA-256 `f62e5b2ae849b8a4ba482d42924d80da1dfb58079ffb3a53d5ce75571e2d7900`.
- `relay.replay(delivery, target)` and `relay.settled`.
- `scenarios.shown`, `scenarios.completions`, `scenarios.committed` and `relay.assertRecordedFirst`.
- `shownInThread`, already in the fixture.

No host stand-in, host method, model reply or product edit was added.
The changed imports are `basename` from `node:path`, and `conversation` and `ShownRow` from `host-records-codex-rollout`.

## Expected-failing control

This is a proposal. Do not compose it into a candidate.

- Product: `69d9ef35ecc3aa0529586c9cc6156883116324de`, with the usual proof instrumentation.
- File: `packages/claude-envoy/src/codex/codex-record-rows.ts`, Git blob `2101f1d51a23c7be319badde5624599b4fcd80b1`.
- SHA-256 before: `12b1a04c48905ddf5713a39969e720d0bd48ee05bb8d2cd41e96b897131d8f11`.
- SHA-256 after: `35d8d792e1a4bc4120bd1d593792b17f21357e94ad251ddf062f2ff2e2d1a46a`.
- Refuse the control unless the first hash matches, the line `for (const [rollout, end] of through) {` occurs once, and the result has the second hash.

```diff
--- a/packages/claude-envoy/src/codex/codex-record-rows.ts
+++ b/packages/claude-envoy/src/codex/codex-record-rows.ts
@@ -352,6 +352,7 @@
     }
     const shown = new Map<string, { readonly from: HeldRollout; readonly line: CodexRecordRow[] }>()
     for (const [rollout, end] of through) {
+      if (rollout.owner === undefined) continue
       const { content, incarnation, path } = rollout
       if (content === undefined) throw new Error(`the Codex rollout ${path} was not read`)
       const journal = { journalId: binding.journalId, incarnation }
```

`owner` is set only for rollouts of the session's own threads, so the line drops exactly the rows that came through `history_base` from another thread.
The product still finds, opens and checks the source rollout and its cutoff.
A session's own older rollouts keep their rows.

The one line covers the import and the fallback, since both read cards from the same `rows()`:

- the takeover's import, through `listLegacyRows`;
- the lookup at delivery, through `findRow` and `findRepeat`;
- the confirmation of a row, through `sync`.

Turning off the import alone would probably fail too. [INFERENCE]
A card's mark is made with a secret of the session that showed it, and each record file has its own random secret.
So the lookup at delivery does not know the source's marks, and the import is the path that knows a copied agent card.

The control counts only if all of these hold:

1. The unchanged product passes the row with the same driver.
2. The run records `copied-card-before-its-repeat` with one row in `whole` and none in `own`.
3. The run records `copied-card-repeated-to-fork` with one row in `after.own`.
4. The row fails with `The fork showed its copied card again after its repeat`.

A refusal, a setup timeout or a failed topic round gives no credit.
`patch --dry-run` accepted the diff on the retained source of `69d9ef35`; nothing was built from it.

## Read this before counting a pass

The row does not check where the fork's completion came from.
For each new run, the person or agent who counts the pass must read the fork's completion of the copied card.
Find it by `eventId` in two places:

- `fork-keeps-B-not-ended-A/records.jsonl`, the fork's record file as it stood before the repeat;
- `completions` in the step `copied-card-repeated-to-fork` of `fork-topics.jsonl`.

Compare it with the source's completion of the same `eventId` in `source-before-fork/records.jsonl`.

| The fork's completion | Reading |
| --- | --- |
| It stood there before the repeat, and its `identity` has no `sourceEventId` and no `dedupeKey` | The fork rebuilt it from the card's text, as the rule wants. |
| It stood there before the repeat, and its `identity` has `sourceEventId` or `dedupeKey`, or its `id` is that of the source's completion | It came from the source's record. Do not count the pass. |
| It was first written after the repeat reached the fork | The lookup at delivery wrote it. Both fields are then expected. This differs from the source reading of `69d9ef35`, so explain it before counting the pass. |

The two fields separate these because `identityFromCard` in `packages/envoy-client/src/host/legacy-takeover.ts` sets neither, while `frameIdentity` in `frame-identity.ts` takes both from a delivered envelope.
The driver's envelopes always carry both, so the source's completion must have them.
If it has neither, the comparison says nothing.

## What this row cannot tell

- **Copied records.** The source both showed and recorded the copied card before the fork.
  A product that copies the source's completions into the fork at the fork's start, against the second half of the architect's rule, would pass this row's own checks.
  The uncopied card does not catch that, since its completion came later.
  Only the reading above looks for it, and a copy that drops `sourceEventId` and `dedupeKey` and takes a new `id` would pass that too.
- **`lost-record/marked-card-fork` does not cover this for the native `/fork`.** There, `codex fork` starts the fork in a second process.
  Its hidden-card step deletes the fork's record file and starts the fork again, also in a new process.
  A native `/fork` instead goes through `adoptHandoff` in `packages/claude-envoy/src/envoy-channel-server.ts`, in the running plugin server.
  A product that copies records only in `adoptHandoff` would pass `marked-card-fork`, so that row's pass is no evidence against it.
- **Card kinds.** Both cards are direct agent messages that Codex shows as user rows.
  The row says nothing about a copied card from a hook, a person's message, a role message or a card that today's release wrote.
- **Timing.** The last count of the copied card is after the restarted fork's topic round, so a copy that shows during the `/new` part is missed.
