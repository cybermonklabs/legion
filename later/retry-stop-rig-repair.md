# Retry and still-in-Envoy Stop fixture repair

Two new fixture copies repair the test setup and schedule, not product code.
No local build, test, type check, lint, formatter, host, or CI run was started.
Independent source review found no blocker; the parent's remote exact-head qualification is still required before any pass claim.

## Source binding and scope

`L` is `/legion/scratch/tmp/tester/later`.
`T` is `/legion/scratch/tmp/tester`.
Both originals are in `L/c-b409-narrow-source/scripts/e2e/lib`.
The preserved source binding names product `b40986ef56c578e16e561fb891a7f379b04260d6` and qualified driver `8e51eaae08caf69ef70ae0ec566790a68c1e0ba6` (`L/c-b409-narrow-source-binding.json:2-4`).
The raw run's `source.json` instead records assembled driver commit `19bf293cda290616bb3cc8ad4cb3a66fb3d280d4` with an empty working-copy patch.
These are distinct provenance fields, not interchangeable product revisions.

Only these copies and this note were written:

| File | SHA-256 |
| --- | --- |
| Original `host-records-later-copies.ts` | `8faaa99571e03433fd68b062295ba6ec98d02585caad00434e5c4a040dfb2643` |
| New `host-records-later-copies-retry-fixed.ts` | `f132622605b320fe57b87e8c0cc6bded2a004825e196c316538fbef1da753ab8` |
| Original `host-records-pi-envoy-only-stop.ts` | `c838ce2524dbe239d4faf38f584734b49ab485ead832525ecedd2ed953fffaec` |
| New `host-records-pi-envoy-only-stop-fixed.ts` | `be14c762548a490f0b6ad3f96383ce0f810eaef28d6fdb8e226f508547af8130` |

Shared originals, product files, fixture wrappers, matrices and other scratch fixtures were not edited.
The parent must install the first copy at `scripts/e2e/lib/host-records-later-copies.ts` and the second at `scripts/e2e/lib/host-records-pi-envoy-only-stop.ts` in its remote assembled driver.
Their existing imports and exported function names stay unchanged.

## Raw causes in completed plain run 52618213561

Evidence root `E` is `T/ev-c-b409-ready-plain`.
The two Retry logs each report the same exact counts in `pi/handled/retry-with-its-own-key/retry-with-its-own-key.jsonl`: message `[1,2,2]`, comment `[1,2,3]`.
This is not evidence of a product fault.

### Retry: genuine attempt 3 was already a new message

For each storage mode, use `E/tester-<mode>-retry/evidence/handled-retry-with-its-own-key/relay.jsonl`.
The relevant line numbers are the same in both traces:

- Line 10: message Retry 2 answers `duplicate:true`; line 17: real message Retry 3 answers `duplicate:true`.
  Their direct injected envelopes are lines 11 and 18, with attempts 2 and 3 respectively.
- Line 25: initial comment delivery, attempt 1 and the first key.
- Line 30: automatically published comment attempt 2 under first-key plus `:2`.
  Its POST result is line 32, `duplicate:false`.
- Line 33: the fixture also injects attempt 2 with another event id but the same `:2` key.
  It adds no card, since attempt 2 has already been handled.
- Line 40: automatically published comment attempt 3 under first-key plus `:3`.
  Its POST result is line 42, `duplicate:false`.
  The host legitimately shows this separate event and key.
- Line 43: only afterward does the fixture inject attempt 3 with the first key.
  This copy is suppressed as the already handled attempt 3.
  The final count of 3 came from line 40, not line 43.

Exact comment identities:

| Storage | Comment id | Native attempt-3 event (line 40) | Later injected first-key event (line 43) |
| --- | --- | --- | --- |
| file | `d55555ff-8b9b-4719-9315-bb8ce5fd93a9` | `67d9468c681910a152ed4664eafce37d` | `91b41441-0e3f-4d0c-87ec-ba9501d8eb2d` |
| SQL | `89eb1f0f-3d59-4b1c-a57c-0ee4ca77d35f` | `b0a84f1c3db64fc43b55a1465ff66b26` | `167814e7-e7e2-4f72-ae96-8bc5d7b294cf` |

The file journal's line 63 is the attempt-3 comment card and line 64 its `conversation` completion.
The SQL journal's line 63 is that native event's `conversation` completion.
The file journal line 38 and SQL journal line 38 instead show the message's first-key attempt 3 as `passed-over`, reason `the agent saw an earlier copy of this message`.

### Stop: the comment was never addressed to this host

For each mode, use `E/tester-<mode>-stop-envoy/evidence/stop-still-in-envoy/relay.jsonl`.
Line 25 pauses the session's consumer.
Line 29 is the HTTP 201 comment response for `@<host UUID> <marker>`.
Both responses have `mentions:[]`, `deliveries:[]`, and `write_recipients:{known:true,items:[],...}`.
The event id in `write_recipients` does not mean anyone is owed mail.
There is no comment frame to wait for, so `storedMail` times out before Stop is called.
Line 32 resumes mail during cleanup; line 33 carries the separate agent message that was held.

| Storage | Host UUID | Unaddressed comment id | Timeout marker |
| --- | --- | --- | --- |
| file | `7c08e7de-6404-442a-9bf9-c1ecd1d0f569` | `4059a0a5-3be6-419e-a122-63d17b2de594` | `HOST-RECORDS-PI-envoy-only-comment-12f4a561-5b21-4a5b-975d-aac13122e52d` |
| SQL | `d5f99d01-d3c5-4e73-b438-8cf87decb516` | `d565d916-0030-4119-9be7-fc18453c5307` | `HOST-RECORDS-PI-envoy-only-comment-18b6ff3a-5f27-4ca5-8c2a-d86267fbed9f` |

The addressed comment in either Retry trace at line 22 uses `dispatch://agent/<host UUID>`.
Its response has a pinned `mentions` entry with `target:session:<host UUID>` and `session_id:<host UUID>`, plus a pending attempt 1 in `deliveries` for that target.
The pending delivery's `session_id` is null at creation; the repair does not require that field.
`host-records-envoy-only-stop.ts:158` uses this same working address form.

Raw trace SHA-256:

| Trace | SHA-256 |
| --- | --- |
| file Retry `relay.jsonl` | `003dcb6680ce4ccc2892c029b579329cb20089a040f1b2f130075faeab97a7e4` |
| SQL Retry `relay.jsonl` | `da38c4c53cf3c4b2d2e5dba30677e7213d53014b0f8d938879fc887494f0c1c8` |
| file Stop `relay.jsonl` | `7d86b4be6f2235efc0ab5a322a716a4fe1cc63611fa7813f0b92de700fa304e9` |
| SQL Stop `relay.jsonl` | `18b7065153e3be3159c18b1a244e38cda9cc4f7a09f9231978eacd4b386bbbd7` |

## Repaired Retry schedule and what can make it fail

`T/spec50.txt:77-82` says a repeat is known by publication digest, event id or suitable key; the same attempt repeats for the record's lifetime; a later attempt under the old key repeats for 72 hours; a Retry under its own event id and key shows.
The repaired schedule keeps separate tests of the own-key and old-key rules:

1. Deliver real attempt 1 and settle it.
2. Pause the actual consumers with existing `relay.holdMail(target)` before either Retry API call.
3. Request real attempt 2 through the existing Dispatch API, retaining the full reply.
   Refuse unless the reply names this resource id, this session, attempt 2, state `sent` and a boolean `duplicate`.
4. If Dispatch published a nonduplicate envelope, capture its real stored bytes from JetStream after the pre-request sequence boundary and require the reply's `envelope_id` and expected `:2` key.
   If Dispatch says `duplicate:true`, use existing `laterAttempt(first.data, 2)` for the real, already authorized attempt, as the original helper did.
   No imaginary attempt or saved-state injection is used.
5. Inject own-key attempt 2 directly, wait for its `done`, and observe the row count.
   The exact history must later be `[1,2,2]`, and row 2 must be a card.
6. Request genuine attempt 3 while real delivery is still paused.
   Capture it in the same way when Dispatch publishes one.
   Before any native attempt-3 frame can reach the host, inject its payload with fresh event/source-event ids and the first key.
   Require `done`, then require exact counts `[1,2,2]`.
7. Resume consumers in `finally`, also on an assertion or setup refusal.
   For each genuinely stored Retry, wait for its actual stream sequence, require the captured bytes, wait for `done`, and require exactly 2 rows afterward.
8. After restart, redeliver all original, controlled and naturally released frames and still require 2 rows.

Every controlled phase inventories the exact target resource's Dispatch envelopes on the relay.
Only the driver-injected reply subjects are allowed during the pause.
An extra natural target envelope is a `Refusal`, not an ignored frame or a relaxed count.
Empty `Envoy-Probe:1` transport frames are counted separately and are not parsed as envelopes.
Unrelated sessions and unrelated resource events do not contaminate that inventory.
After resume, the inventory must be exactly the controlled copies plus each expected native stored copy, in delivery order.
The raw relay keeps all envelope bytes and replies; the fixture adds event/key/attempt/stream/sequence observations and `done` timestamps for each controlled or released frame.

The old-key exposure is attempt 3, never attempt 2 again.
This distinction is necessary: b409 `packages/envoy-client/src/host/identity.ts:85-92,114-126` builds independent attempt and later-attempt-key names, and any name match suppresses a copy.
Reusing attempt 2 under the first key would pass via the attempt name even if key matching were broken.
With old-key attempt 3 delivered first, no handled attempt 3 exists yet, and no earlier event id matches.
The first key is the discriminator.
A product that drops the later-attempt-key match makes the last count 3; a product that hides every later attempt makes the own-key count 1.
Neither is accepted by `[1,2,2]`.

The subsequent native attempt-3 copy is a different part of the test.
A recent-key match returns `forNow:true` in `identity.ts:240-246`; `host/record-delivery.ts:378-392` then persists attempt 3 as `passed-over`.
When native3 is released, its attempt name matches that saved attempt 3 (`identity.ts:102-126,196-202`) and suppresses it, despite its own event and key.
Its postrelease count of 2 is therefore expected; it does not replace or weaken the earlier old-key-first assertion.
The parent's raw journal inspection can confirm that `passed-over` attribution from the saved identities and settlement order.

## Repaired Stop precondition and preserved assertions

Only the comment address and its setup precondition change, plus the `Refusal` import.
Before `storedMail`, the comment response must have this host's pinned mention and a nonfailed attempt 1 for the returned comment id and `session:<host>` target.
Missing or known-empty recipients refuse setup immediately rather than becoming a product Stop failure.
No assumption is made that `write_recipients.known:true` alone identifies a recipient.

The rest of the Stop fixture remains the original code: no target frames, rows, host records, acceptance, model reads, tool effects or replies while mail stays in Envoy; live host after Stop; `outcome:stopped`; `withdrawn:[]`; release once; real delivery and one counted effect; restart and one replay of each frame with unchanged exact counts.

## Qualification handoff

The smallest remote cases are `pi/local/handled/retry-with-its-own-key` and `pi/local/stop/still-in-envoy`, each once with file records and once with SQL records.
No smaller local case proves the repair: the Retry failure depends on real Dispatch publication keys, actual JetStream consumer pause/resume and Pi durable identity handling; the Stop failure depends on real comment mention parsing.
The parent owns source integration, independent review disposition, remote qualification and runtime checks.
This note makes no pass claim for the generated copies.

Independent fresh-reader `RepairRetryStopRig.ReviewRetryStopRepair` reviewed the final Retry `f1326226…` and Stop `be14c762…` source and returned “No blocker. The planned remote qualification may proceed on these two copies.”
It confirmed the real-attempt ordering, exact target inventory, native release suppression, preserved Stop assertions and reconstructible settlement evidence.
It ran nothing and did not compute hashes; the full hashes above were computed separately in this worker.
The paused-Retry API state `sent` remains a runtime premise to qualify remotely; another state refuses setup rather than passing.
Claude and Codex share `retryWithItsOwnKey`; these four Pi rows do not qualify those hosts.

## Complete source diff

### Retry copy

```diff
--- qualifiedlib/host-records-later-copies.ts
+++ L/host-records-later-copies-retry-fixed.ts
@@ -4,7 +4,7 @@
 import { jetstreamManager } from "@nats-io/jetstream";
 import type { DispatchGate, DispatchState } from "./host-records-dispatch-gate";
 import type { Relay } from "./host-records-relay-wire";
-import { type Json, record, until } from "./host-records-runtime";
+import { type Json, Refusal, record, until } from "./host-records-runtime";
 
 const STREAM = "ENVOY_NOTIFICATIONS";
 const QUIET_MS = 5_000;
@@ -802,59 +802,189 @@
   const { relay, id: target, tag } = session;
   const issue = await relay.ensureIssue("OWNK", "Retries with a key of their own");
   const kinds = {
-    message: async (words: string): Promise<{ first: Json; again: () => Promise<number> }> => {
+    message: async (words: string) => {
       const { id, delivery } = await send(session, words, "steer");
-      return {
-        first: delivery,
-        again: async () => (await relay.retryPerson(id, "steer")).attempt,
-      };
+      return { id, first: delivery, again: () => relay.retryPerson(id, "steer") };
     },
-    comment: async (words: string): Promise<{ first: Json; again: () => Promise<number> }> => {
+    comment: async (words: string) => {
       const floor = relay.deliveries.length;
       const { id } = await relay.commentIssue(issue, `dispatch://agent/${target} ${words}`);
       return {
+        id,
         first: await relay.delivery(target, words, floor),
-        again: async () =>
-          (
-            await relay.post(
-              relay.rig.dispatch,
-              `/api/v1/comments/${id}/deliveries`,
-              { delivery: "steer" },
-              true
-            )
-          ).attempt,
+        again: () =>
+          relay.post(
+            relay.rig.dispatch,
+            `/api/v1/comments/${id}/deliveries`,
+            { delivery: "steer" },
+            true
+          ),
       };
     },
   };
+  const { streams } = await jetstreamManager(relay.connection);
   const all: { words: string; frames: Json[] }[] = [];
+  const payloadOf = (envelope: Json): Json =>
+    typeof envelope.payload === "string" ? JSON.parse(envelope.payload) : envelope.payload;
+  const headerOf = (frame: Json, name: string): string | undefined =>
+    [frame.headers[name]].flat()[0];
+  const isProbe = (frame: Json): boolean =>
+    frame.data === "" && headerOf(frame, "Envoy-Probe") === "1";
   for (const [kind, sendFirst] of Object.entries(kinds)) {
     const words = tag(`own-key-${kind}`);
-    const { first, again } = await sendFirst(words);
+    const { id, first, again } = await sendFirst(words);
     await relay.done(first);
     await Bun.sleep(QUIET_MS);
     const counts = [(await session.rows(words)).length];
-    const attempt = await again();
-    const envelope = JSON.parse(relay.laterAttempt(first.data, attempt)) as Json;
-    const own = await relay.deliverDirectly(
-      target,
-      JSON.stringify({ ...envelope, dedupe_key: `${envelope.dedupe_key}:${attempt}` })
-    );
-    await relay.done(own);
+    const firstKey = (JSON.parse(first.data) as Json).dedupe_key;
+    if (attemptOf(first) !== 1 || typeof firstKey !== "string" || firstKey === "")
+      throw new Refusal(`The first delivery of ${kind} ${id} is no attempt 1 with a key`);
+    const floor = relay.deliveries.length;
+    const controlled: Json[] = [];
+    const native: { attempt: number; sequence: number; data: string }[] = [];
+    const frames: Json[] = [first];
+    const note = (step: string, facts: Json): void =>
+      record(join(session.dir, "retry-with-its-own-key.jsonl"), { kind, step, id, ...facts });
+    const targetFrames = (): Json[] =>
+      relay.deliveries.slice(floor).filter((frame) => {
+        if (frame.session !== target || isProbe(frame) || !frame.data.includes(id)) return false;
+        const envelope = JSON.parse(frame.data) as Json;
+        return envelope.source === "dispatch" && payloadOf(envelope)?.event?.payload?.id === id;
+      });
+    const describe = (frame: Json): Json => {
+      const envelope = JSON.parse(frame.data) as Json;
+      return {
+        at: frame.at,
+        reply: frame.reply,
+        event: envelope.event_id,
+        key: envelope.dedupe_key,
+        attempt: payloadOf(envelope).delivery?.attempt,
+        stream: headerOf(frame, "Envoy-Stream-Id"),
+        sequence: headerOf(frame, "Envoy-Stream-Seq"),
+      };
+    };
+    const inventory = (step: string, expected: readonly Json[]): void => {
+      const actual = targetFrames();
+      note(step, {
+        actual: actual.map(describe),
+        expected: expected.map(describe),
+        probes: relay.deliveries
+          .slice(floor)
+          .filter((frame) => frame.session === target && isProbe(frame)).length,
+      });
+      if (
+        actual.length !== expected.length ||
+        actual.some((frame, index) => frame.reply !== expected[index]!.reply)
+      )
+        throw new Refusal(`Uncontrolled delivery of ${kind} ${id} during ${step}`);
+    };
+    const requestAttempt = async (wanted: number): Promise<Json> => {
+      const before = (await streams.info(STREAM)).state.last_seq;
+      const answer = await again();
+      note("authorized-retry", { wanted, answer, afterSequence: before });
+      if (
+        answer.attempt !== wanted ||
+        answer[`${kind}_id`] !== id ||
+        answer.session_id !== target ||
+        answer.state !== "sent" ||
+        typeof answer.duplicate !== "boolean"
+      )
+        throw new Refusal(
+          `Dispatch did not send attempt ${wanted} of ${kind} ${id}: ${JSON.stringify(answer)}`
+        );
+      inventory(`attempt-${wanted}-held`, controlled);
+      if (answer.duplicate) return JSON.parse(relay.laterAttempt(first.data, wanted)) as Json;
+      let sequence = before + 1;
+      const stored = await until(`Envoy to store attempt ${wanted} of ${id}`, async () => {
+        const last = (await streams.info(STREAM)).state.last_seq;
+        for (; sequence <= last; sequence++) {
+          const message = await streams.getMessage(STREAM, { seq: sequence });
+          if (message?.subject !== `notifications.agent.${target}`) continue;
+          const data = message.string();
+          if (!data.includes(id)) continue;
+          const envelope = JSON.parse(data) as Json;
+          const payload = payloadOf(envelope);
+          if (
+            envelope.source === "dispatch" && payload?.event?.payload?.id === id &&
+            payload.delivery?.attempt === wanted
+          )
+            return { envelope, sequence, data };
+        }
+        return undefined;
+      });
+      const { envelope } = stored;
+      note("publisher-envelope-held", { attempt: wanted, sequence: stored.sequence, envelope });
+      if (
+        envelope.event_id !== answer.envelope_id ||
+        envelope.dedupe_key !== `${firstKey}:${wanted}`
+      )
+        throw new Refusal(
+          `Envoy's attempt ${wanted} of ${kind} ${id} is not the one that Dispatch named, with a key of its own`
+        );
+      native.push({ attempt: wanted, sequence: stored.sequence, data: stored.data });
+      inventory(`attempt-${wanted}-captured`, controlled);
+      return envelope;
+    };
+    const settle = async (step: string, delivery: Json): Promise<readonly string[]> => {
+      frames.push(delivery);
+      const { at, data } = await relay.done(delivery);
+      await Bun.sleep(QUIET_MS);
+      const rows = await session.rows(words);
+      note(step, {
+        delivery: describe(delivery),
+        settlement: { at, data },
+        rows: rows.length,
+        cards: cardsOf(rows),
+      });
+      return rows;
+    };
+    const inject = async (step: string, envelope: Json): Promise<readonly string[]> => {
+      const delivery = await relay.deliverDirectly(target, JSON.stringify(envelope));
+      controlled.push(delivery);
+      const rows = await settle(step, delivery);
+      inventory(`${step}-settled`, controlled);
+      return rows;
+    };
+    const releaseMail = await relay.holdMail(target);
+    try {
+      inventory("before-retry", controlled);
+      const second = await requestAttempt(2);
+      const ownRows = await inject("own-key-attempt-2", {
+        ...second,
+        dedupe_key: `${firstKey}:2`,
+      });
+      counts.push(ownRows.length);
+      const third = await requestAttempt(3);
+      const oldRows = await inject("first-key-attempt-3", {
+        ...third,
+        event_id: randomUUID(),
+        source_event_id: randomUUID(),
+        dedupe_key: firstKey,
+      });
+      counts.push(oldRows.length);
+      note("counts", { counts });
+      assert.deepEqual(
+        counts,
+        [1, 2, 2],
+        `A ${kind} that was seen, its Retry with a key of its own, and one with the first key`
+      );
+      assert(CARD.test(ownRows[1]!), `The Retry of a ${kind} with a key of its own is no card`);
+    } finally {
+      await releaseMail();
+    }
+    const released: Json[] = [];
+    for (const { attempt, sequence, data } of native) {
+      const delivery = await relay.copyAt(target, sequence, floor);
+      if (delivery.data !== data)
+        throw new Refusal(`The held attempt ${attempt} of ${kind} ${id} left Envoy changed`);
+      released.push(delivery);
+      const rows = await settle(`native-attempt-${attempt}-released`, delivery);
+      assert.equal(rows.length, 2, `Envoy's own copy of attempt ${attempt} of a ${kind} showed again`);
+    }
     await Bun.sleep(QUIET_MS);
-    const rows = await session.rows(words);
-    counts.push(rows.length);
-    const same = await relay.deliverDirectly(target, relay.laterAttempt(first.data, await again()));
-    await relay.done(same);
-    await Bun.sleep(QUIET_MS);
-    counts.push((await session.rows(words)).length);
-    record(join(session.dir, "retry-with-its-own-key.jsonl"), { kind, counts });
-    assert.deepEqual(
-      counts,
-      [1, 2, 2],
-      `A ${kind} that was seen, its Retry with a key of its own, and one with the first key`
-    );
-    assert(CARD.test(rows[1]!), `The Retry of a ${kind} with a key of its own is no card`);
-    all.push({ words, frames: [first, own, same] });
+    inventory("released", [...controlled, ...released]);
+    assert.equal((await session.rows(words)).length, 2, "Released native mail changed the row count");
+    all.push({ words, frames });
   }
   await session.capture("retried");
   await session.restart();
```

### Pi Stop copy

```diff
--- matchinglib/host-records-pi-envoy-only-stop.ts
+++ L/host-records-pi-envoy-only-stop-fixed.ts
@@ -4,7 +4,7 @@
 import type { PiHost } from "./host-records-pi-host";
 import { piTag } from "./host-records-pi-rows";
 import type { PiScenarios } from "./host-records-pi-scenarios";
-import { hostRecords, type Json, record, until } from "./host-records-runtime";
+import { hostRecords, type Json, Refusal, record, until } from "./host-records-runtime";
 
 const QUIET_MS = 3_000;
 const DID_NOT_RUN = /\b(?:taken back|withdra(?:wn|wal)|did not run|didn't run|not run|not sent)\b/i;
@@ -113,7 +113,19 @@
       const floor = relay.deliveries.length;
       await relay.agent(host.id, session);
       await relay.storedMail(host.id, session);
-      await relay.commentIssue(issue, `@${host.id} ${comment}`);
+      const posted = await relay.commentIssue(issue, `dispatch://agent/${host.id} ${comment}`);
+      const target = `session:${host.id}`;
+      const isMentioned = Array.isArray(posted.mentions) && posted.mentions.some(
+        (each: Json) => each.target === target && each.session_id === host.id
+      );
+      const isOwed = Array.isArray(posted.deliveries) && posted.deliveries.some(
+        (each: Json) => each.comment_id === posted.id && each.target === target &&
+          each.attempt === 1 && each.state !== "failed"
+      );
+      if (typeof posted.id !== "string" || !isMentioned || !isOwed)
+        throw new Refusal(
+          `Dispatch did not address the comment to ${target}: ${JSON.stringify(posted)}`
+        );
       await relay.storedMail(host.id, comment);
       const { id } = await relay.person(host.id, `${words} ${door.counted(mark)}`);
       await relay.storedMail(host.id, words);
```
