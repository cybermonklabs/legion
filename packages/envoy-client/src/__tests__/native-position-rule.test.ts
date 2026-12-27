import { expect } from "bun:test";
import {
  contextId,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyNativePosition,
  ENVOY_POSITION_PROTOCOL,
  type EnvoyContextCommitAnswer,
  type EnvoyNativePosition,
  encodeEnvoyContextCommitAnswer,
  encodeEnvoyNativePosition,
  formatNatsTimeStamp,
  nativePositionDirectGetSubject,
  nativePositionKeySubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { settled, until } from "@legion/test-fixtures/wait";
import contextRecords from "../../../contracts/fixtures/envoy-native/context-records.json";
import positionVectors from "../../../contracts/fixtures/envoy-native/position.json";
import { drivenClock } from "../../test/native/driven-clock";
import { otherDescribe as describe, otherTest as test } from "../../test/native/row-kinds";
import { nativePeriods } from "../native/clock";
import type { ContextInbox } from "../native/inbox";
import {
  applyPositionEvent,
  EMPTY_POSITION,
  eventOutcome,
  natsPositionStore,
  PositionConflict,
  type PositionDraft,
  type PositionEvent,
  PositionKeeper,
  PositionUnconfirmed,
  positionRecord,
  type StoredPosition,
} from "../native/positions";

const SID = "sess-position-rule";
const CTX = contextId(SID, "session", false, []);
const SUBJECT = sessionMailboxSubject(SID, CTX);
const MAILBOX = "mailbox-a";
const REPLACED = "mailbox-b";
const SOURCE = "source-a";
const START_MS = 1_800_000_000_000;
/** The catch-up service's clock, which neither the keeper nor its host reads. */
const at = (ms: number) => formatNatsTimeStamp(BigInt(ms) * 1_000_000n);

/** The commit answer of the contracts' vector named `name`, as its decoder reads it. */
function commitVector(name: string): EnvoyContextCommitAnswer {
  const vector = contextRecords.commit_answers.find((row) => row.name === name);
  if (vector === undefined) throw new Error(`no commit answer vector named ${name}`);
  return decodeEnvoyContextCommitAnswer(vector.value);
}

/** A registration's commit answer: registration_seq 1042 under one registration_stream, with its
 *  watermark pair at 77. */
const COMMIT = commitVector("a registration's commit answer, its cut its registration_seq");
/** Another identity of ENVOY_NOTIFICATIONS's `registration_stream`, from the contracts' native
 *  position vectors. */
const OTHER_STREAM = positionVectors.native[0]?.record.registration_stream ?? "";

/** `COMMIT` with `changes`, written and read back by the contracts' codec. */
function commitWith(changes: Partial<EnvoyContextCommitAnswer>): EnvoyContextCommitAnswer {
  return decodeEnvoyContextCommitAnswer(encodeEnvoyContextCommitAnswer({ ...COMMIT, ...changes }));
}

/** The registration event of a register answer whose commit answer is `commit`, under MAILBOX,
 *  with the first watermark (`accountedSeq`, `accountedAt`). */
function registrationOf(
  commit: EnvoyContextCommitAnswer,
  accountedSeq = 2,
  accountedAt = at(START_MS - 1_000)
): PositionEvent {
  return {
    type: "registration",
    answer: {
      commit,
      mailbox_stream_id: MAILBOX,
      accounted_seq: accountedSeq,
      accounted_at: accountedAt,
    },
  };
}

const identity: PositionEvent = { type: "identity", mailboxStreamId: MAILBOX };
const registration = registrationOf(COMMIT);
/** The registration pair `COMMIT` names. */
const PAIR = {
  registration_seq: COMMIT.registration_seq,
  registration_stream: COMMIT.registration_stream,
};
/** A copy of another mailbox of the session the merged view holds, handled at 5. */
const sibling: PositionEvent = {
  type: "copy",
  outcome: "handled",
  place: { mailboxStreamId: MAILBOX, seq: 5, own: false },
  source: { streamId: SOURCE, seq: 40 },
};
/** A copy of the context's own mailbox, handled at 6. */
const own: PositionEvent = {
  type: "copy",
  outcome: "handled",
  place: { mailboxStreamId: MAILBOX, seq: 6, own: true },
  source: { streamId: SOURCE, seq: 41 },
};
const duplicate: PositionEvent = { type: "duplicate" };

function after(...events: PositionEvent[]): PositionDraft {
  return events.reduce(applyPositionEvent, EMPTY_POSITION);
}

/** The record the position after `events` writes. */
function recordAfter(...events: PositionEvent[]): EnvoyNativePosition {
  const record = positionRecord(after(...events), SUBJECT);
  if (record === undefined) throw new Error("the events write no record");
  return record;
}

function watermark(accountedSeq: number, ms: number, mailboxStreamId = MAILBOX): PositionEvent {
  return { type: "watermark", mailboxStreamId, accountedSeq, accountedAt: at(ms) };
}

/** One write the store was sent: its record and the revision it rested on, none for a write with
 *  no condition. */
interface SentWrite {
  readonly position: EnvoyNativePosition;
  readonly revision: number | undefined;
}

function memoryStore() {
  const writes: EnvoyNativePosition[] = [];
  const sent: SentWrite[] = [];
  return {
    writes,
    sent,
    async read(): Promise<StoredPosition | undefined> {
      const position = writes.at(-1);
      return position === undefined ? undefined : { revision: writes.length, position };
    },
    async write(position: EnvoyNativePosition, expected: number | undefined): Promise<number> {
      sent.push({ position, revision: expected });
      if (expected !== undefined && expected !== writes.length) throw new PositionConflict();
      writes.push(decodeEnvoyNativePosition(encodeEnvoyNativePosition(position)));
      return writes.length;
    },
  };
}

/** A store that keeps each request out until the row answers or refuses it, the last one asked. */
function heldStore() {
  const asked: string[] = [];
  let last = Promise.withResolvers<never>();
  const ask = (request: string) => {
    asked.push(request);
    last = Promise.withResolvers<never>();
    return last.promise;
  };
  return {
    asked,
    answer: (value: StoredPosition | undefined) => last.resolve(value as never),
    refuse: (error: Error) => last.reject(error),
    read: () => ask("read"),
    write: () => ask("write"),
  };
}

describe("a write that handles nothing", () => {
  // A fully accounted read sets accounted_seq to its tail and accounted_at to the time the
  // catch-up service returned: the watermark is a write of its own, outcome accounted, that moves
  // the watermark alone and keeps the source and repeats.
  test("a watermark under the identity the position counts in is written as accounted and moves the watermark alone", () => {
    const handled = after(identity, registration, own, duplicate);
    const moved = watermark(9, START_MS);
    expect(eventOutcome(handled, moved)).toBe("accounted");
    expect(applyPositionEvent(handled, moved)).toEqual({
      ...handled,
      accounted_seq: 9,
      accounted_at: at(START_MS),
      outcome: "accounted",
    });
  });

  test("a watermark that moves nothing names no outcome: the pair the position holds, a sequence below it, another identity", () => {
    const moved = applyPositionEvent(after(identity, registration, own), watermark(9, START_MS));
    for (const still of [
      watermark(9, START_MS),
      watermark(8, START_MS + 1_000),
      watermark(12, START_MS, REPLACED),
    ]) {
      expect(eventOutcome(moved, still)).toBeUndefined();
      expect(applyPositionEvent(moved, still)).toBe(moved);
    }
    // The same sequence at a later time of the catch-up service moves accounted_at.
    expect(eventOutcome(moved, watermark(9, START_MS + 1_000))).toBe("accounted");
  });

  // The decided rule: a duplicate behind the position raises repeats and keeps the position and
  // the last outcome, whether that is a copy's or an accounted write's.
  test("a duplicate keeps the position and the last outcome, handled or accounted, and raises repeats", () => {
    const handled = after(identity, registration, own);
    expect(eventOutcome(handled, duplicate)).toBe("kept");
    expect(applyPositionEvent(handled, duplicate)).toEqual({ ...handled, repeats: 1 });
    const accounted = applyPositionEvent(handled, watermark(9, START_MS));
    expect(applyPositionEvent(accounted, duplicate)).toEqual({ ...accounted, repeats: 1 });
  });

  // A read whose last copies the merged view excludes: before the activation point the read's
  // tail moves read_seq past them, and so past mailbox_seq, which stays (the contracts' vector
  // "an accounted position past a copy the merged view excludes, before activation").
  test("a merged read that ended before the activation point moves read_seq to its tail as accounted, keeping mailbox_seq and the source", () => {
    const handled = after(identity, registration, sibling);
    const read: Extract<PositionEvent, { readonly type: "read" }> = {
      type: "read",
      mailboxStreamId: MAILBOX,
      registration: PAIR,
      readSeq: 12,
    };
    expect(eventOutcome(handled, read)).toBe("accounted");
    const moved = applyPositionEvent(handled, read);
    expect(moved).toEqual({ ...handled, read_seq: 12, outcome: "accounted" });
    expect(moved).toMatchObject({ mailbox_seq: 0, source: { streamId: SOURCE, seq: 40 } });
    // `read_seq` is the cursor of the view of the registration in force: a read of another
    // registration's view, of an earlier registration_seq or of the same one under another
    // registration_stream, or of another identity's stream, moves nothing, and nor does one that
    // ends at or before `read_seq`.
    for (const still of [
      { ...read, registration: { ...PAIR, registration_seq: PAIR.registration_seq - 1 } },
      { ...read, registration: { ...PAIR, registration_stream: OTHER_STREAM } },
      { ...read, mailboxStreamId: REPLACED },
      { ...read, readSeq: 5 },
    ]) {
      expect(eventOutcome(handled, still)).toBeUndefined();
      expect(applyPositionEvent(handled, still)).toBe(handled);
    }
  });

  // The decided rule: a marker that carries nothing for the host moves read_seq; the marker that
  // passes the activation point moves mailbox_seq to itself and sets `activated`, and each later
  // marker keeps it.
  test("a marker of the own mailbox moves read_seq alone before the activation point; the activating marker moves mailbox_seq to itself and sets activated, which a later marker keeps", () => {
    const handled = after(identity, registration, sibling);
    const earlier: Extract<PositionEvent, { readonly type: "accounted_item" }> = {
      type: "accounted_item",
      mailboxStreamId: MAILBOX,
      seq: 7,
      activated: false,
    };
    const merged = applyPositionEvent(handled, earlier);
    expect(merged).toEqual({ ...handled, read_seq: 7, outcome: "accounted" });
    const activating = { ...earlier, seq: 8, activated: true };
    const activated = applyPositionEvent(merged, activating);
    expect(activated).toEqual({ ...merged, read_seq: 8, mailbox_seq: 8, activated: true });
    expect(applyPositionEvent(activated, { ...activating, seq: 9 })).toEqual({
      ...activated,
      read_seq: 9,
      mailbox_seq: 9,
    });
    for (const still of [earlier, { ...activating, mailboxStreamId: REPLACED }]) {
      expect(eventOutcome(merged, still)).toBeUndefined();
    }
    expect(eventOutcome(activated, activating)).toBeUndefined();
  });

  // `activated` holds for the pair and the identity the record names: a write that names another
  // pair or identity, or that starts read_seq again at 0, leaves it out; and no write under one
  // identity lowers mailbox_seq.
  test("activated is left out of a write for another pair, another identity or the view's start again, a retry keeps it, and no write under one identity lowers mailbox_seq", () => {
    const activated = after(identity, registration, own, {
      type: "accounted_item",
      mailboxStreamId: MAILBOX,
      seq: 8,
      activated: true,
    });
    expect(activated).toMatchObject({ mailbox_seq: 8, read_seq: 8, activated: true });
    expect(applyPositionEvent(activated, registration)).toEqual({
      ...activated,
      outcome: "registered",
    });
    const { activated: _activated, ...unactivated } = activated;
    expect(
      applyPositionEvent(
        activated,
        registrationOf(commitWith({ registration_stream: OTHER_STREAM }))
      )
    ).toEqual({
      ...unactivated,
      registration_stream: OTHER_STREAM,
      read_seq: 0,
      outcome: "registered",
    });
    // The view's start again under the pair it holds takes the answer's first watermark, below
    // the one it holds.
    const restart: PositionEvent = {
      type: "registration",
      answer: {
        commit: COMMIT,
        mailbox_stream_id: MAILBOX,
        accounted_seq: 1,
        accounted_at: at(START_MS - 5_000),
      },
      reset: true,
    };
    const restarted = applyPositionEvent(activated, restart);
    expect(restarted).toEqual({
      ...unactivated,
      read_seq: 0,
      accounted_seq: 1,
      accounted_at: at(START_MS - 5_000),
      outcome: "registered",
    });
    const replaced = applyPositionEvent(activated, { type: "identity", mailboxStreamId: REPLACED });
    expect(replaced).toMatchObject({ mailbox_stream_id: REPLACED, mailbox_seq: 0, read_seq: 0 });
    expect(replaced.activated).toBeUndefined();
    // The record carries the member through the contracts' codec, and leaves it out once dropped.
    const record = positionRecord(activated, SUBJECT);
    if (record === undefined) throw new Error("the activated position writes no record");
    expect(decodeEnvoyNativePosition(encodeEnvoyNativePosition(record)).activated).toBe(true);
    expect(positionRecord(restarted, SUBJECT)).not.toHaveProperty("activated");
    // An own copy read again behind the position moves neither sequence back.
    const again: PositionEvent = { ...own, outcome: "repeat" } as PositionEvent;
    for (const position of [activated, restarted]) {
      expect(applyPositionEvent(position, again).mailbox_seq).toBe(8);
    }
  });

  // A withheld gap item stands in the place of an own copy that catch-up withheld: its receipt is
  // a gap, and mailbox_seq passes it so the oldest owed copy is the next one.
  test("a withheld gap item is written as gap and moves read_seq and mailbox_seq past it, keeping the source and repeats", () => {
    const handled = after(identity, registration, own, duplicate);
    const withheld: Extract<PositionEvent, { readonly type: "gap_item" }> = {
      type: "gap_item",
      place: { mailboxStreamId: MAILBOX, seq: 9, own: true },
    };
    expect(eventOutcome(handled, withheld)).toBe("gap");
    expect(applyPositionEvent(handled, withheld)).toEqual({
      ...handled,
      read_seq: 9,
      mailbox_seq: 9,
      outcome: "gap",
    });
    const replaced = { ...withheld, place: { ...withheld.place, mailboxStreamId: REPLACED } };
    expect(eventOutcome(handled, replaced)).toBeUndefined();
    expect(applyPositionEvent(handled, replaced)).toBe(handled);
  });

  test("a new mailbox_stream_id voids the watermark with mailbox_seq and read_seq", () => {
    const moved = after(identity, registration, own, watermark(9, START_MS));
    const voided = applyPositionEvent(moved, { type: "identity", mailboxStreamId: REPLACED });
    expect(voided).toMatchObject({ mailbox_seq: 0, read_seq: 0, accounted_seq: 0 });
    expect(voided.accounted_at).toBeUndefined();
    expect(eventOutcome(moved, { type: "identity", mailboxStreamId: REPLACED })).toBeUndefined();
  });
});

/** A context inbox for a `natsPositionStore` with no NATS: it answers a direct get (a request with
 *  no body) with an absent key and a write with the bucket's acknowledgement at the next revision,
 *  and keeps the subject and body of each request. */
function recordingInbox() {
  const requests: { readonly subject: string; readonly body: string }[] = [];
  const inbox = {
    async request(subject: string, body: string) {
      requests.push({ subject, body });
      return body === ""
        ? { type: "answer", value: { type: "absent" } }
        : {
            type: "answer",
            value: { stream: "KV_envoy_session_positions", seq: requests.length, duplicate: false },
          };
    },
  } as unknown as ContextInbox;
  return { inbox, requests };
}

// A registration in force writes outcome `registered` with the pair its commit answer names and
// the first watermark its register answer returns, and `read_seq` 0; `read_seq` and the watermark
// are bound to the mailbox identity and to that pair.
describe("a registration taken from its commit answer", () => {
  test("a registration from a decoded commit answer writes `registered` with its registration_seq and registration_stream, the first watermark its register answer returns, read_seq 0 and no source, on the key nativePositionKeySubject(sid, ctx) read by nativePositionDirectGetSubject(sid, ctx)", async () => {
    const { inbox, requests } = recordingInbox();
    const periods = nativePeriods();
    const keeper = new PositionKeeper({
      store: natsPositionStore(inbox, SID, CTX, periods),
      mailboxSubject: SUBJECT,
      clock: drivenClock(START_MS),
      periods,
    });
    await settled("the start's read", keeper.load());
    keeper.apply(identity);
    await settled("the registration's write", keeper.commit(registration));
    expect(nativePositionKeySubject(SID, CTX)).toMatch(
      /^\$KV\.envoy_session_positions\.n\.[0-9a-f]{64}$/
    );
    expect(requests.map((request) => request.subject)).toEqual([
      nativePositionDirectGetSubject(SID, CTX),
      nativePositionKeySubject(SID, CTX),
    ]);
    expect(decodeEnvoyNativePosition(requests[1]?.body ?? "")).toEqual({
      protocol: ENVOY_POSITION_PROTOCOL,
      mailbox_stream_id: MAILBOX,
      mailbox_subject: SUBJECT,
      mailbox_seq: 0,
      registration_seq: COMMIT.registration_seq,
      registration_stream: COMMIT.registration_stream,
      read_seq: 0,
      source_stream_id: "",
      source_seq: 0,
      accounted_seq: 2,
      accounted_at: at(START_MS - 1_000),
      outcome: "registered",
      repeats: 0,
    });
    // The first watermark is the register answer's, not the commit answer's own pair, which the
    // service computed it from.
    expect(COMMIT.watermark.seq).not.toBe(2);
    keeper.close();
  });

  test("a second registration of the same registration_seq under another registration_stream, with the first's watermark in the record, takes its own watermark and starts read_seq at 0, keeping mailbox_seq and the source", () => {
    const first = applyPositionEvent(after(identity, registration, own), watermark(30, START_MS));
    expect(first).toMatchObject({ read_seq: 6, accounted_seq: 30, accounted_at: at(START_MS) });
    const other = commitWith({ registration_stream: OTHER_STREAM });
    expect(other.registration_seq).toBe(COMMIT.registration_seq);
    const second = applyPositionEvent(first, registrationOf(other, 12, at(START_MS + 5_000)));
    expect(second).toEqual({
      ...first,
      registration_stream: OTHER_STREAM,
      read_seq: 0,
      accounted_seq: 12,
      accounted_at: at(START_MS + 5_000),
      outcome: "registered",
    });
  });

  test("a retry of the same registration, its registration_seq and registration_stream again, keeps read_seq and takes no watermark behind the one the record holds", () => {
    const handled = applyPositionEvent(after(identity, registration, own), watermark(30, START_MS));
    expect(applyPositionEvent(handled, registration)).toEqual({
      ...handled,
      outcome: "registered",
    });
  });

  test("a retry whose answer names the watermark sequence the record holds keeps the later of the two times, whichever fraction digits each writes", () => {
    const held = applyPositionEvent(after(identity, registration, own), watermark(30, START_MS));
    const retry = (accountedAt: string) =>
      applyPositionEvent(held, registrationOf(COMMIT, 30, accountedAt)).accounted_at;
    expect(retry(at(START_MS - 1_000))).toBe(at(START_MS));
    // As text, the time with a fraction sorts before the one of the whole second.
    const later = formatNatsTimeStamp(BigInt(START_MS) * 1_000_000n + 1n);
    expect(later < at(START_MS)).toBe(true);
    expect(retry(later)).toBe(later);
    expect(
      applyPositionEvent({ ...held, accounted_at: later }, registrationOf(COMMIT, 30, at(START_MS)))
        .accounted_at
    ).toBe(later);
  });

  test("a position that names no registration_stream writes no record: a copy or a gap before the first registration owes no write, and the registration's write carries them", async () => {
    const unregistered = after(identity, own);
    expect(unregistered).toMatchObject({ mailbox_stream_id: MAILBOX, outcome: "handled" });
    expect(unregistered.registration_stream).toBeUndefined();
    expect(positionRecord(unregistered, SUBJECT)).toBeUndefined();
    const store = memoryStore();
    const keeper = new PositionKeeper({
      store,
      mailboxSubject: SUBJECT,
      clock: drivenClock(START_MS),
      periods: nativePeriods(),
    });
    await settled("the start's read", keeper.load());
    keeper.apply(identity);
    await settled("the copy, which owes no write", keeper.commit(own));
    await settled(
      "the gap, which owes no write",
      keeper.commit({ type: "gap", mailboxStreamId: MAILBOX })
    );
    expect(store.sent).toEqual([]);
    await settled("the registration's write", keeper.commit(registration));
    expect(store.writes).toEqual([recordAfter(identity, own, registration)]);
    expect(store.writes[0]).toMatchObject({ outcome: "registered", read_seq: 0, mailbox_seq: 6 });
    keeper.close();
  });
});

/** A keeper on a store in memory that read the key empty and wrote the registration and a copy of
 *  the own mailbox, revisions 1 and 2. */
async function registered() {
  const clock = drivenClock(START_MS);
  const periods = nativePeriods();
  const store = memoryStore();
  const keeper = new PositionKeeper({ store, mailboxSubject: SUBJECT, clock, periods });
  await keeper.load();
  keeper.apply(identity);
  await settled("the registration's write", keeper.commit(registration));
  await settled("the copy's write", keeper.commit(own));
  return { clock, periods, store, keeper };
}

describe("the position keeper", () => {
  // Two fully accounted reads within an hour write the watermark once.
  test("writes a watermark by itself as accounted, at most once in watermarkMinIntervalMs of the injected clock", async () => {
    const { clock, periods, store, keeper } = await registered();
    expect(keeper.offerWatermark(MAILBOX, 9, at(START_MS))).toBe(true);
    await settled("the watermark's write", keeper.whenDurable());
    expect(store.writes.map((write) => write.outcome)).toEqual([
      "registered",
      "handled",
      "accounted",
    ]);
    const [, handled, accounted] = store.writes;
    expect(accounted).toEqual({
      ...handled,
      accounted_seq: 9,
      accounted_at: at(START_MS),
      outcome: "accounted",
    });
    clock.advance(periods.watermarkMinIntervalMs - 1);
    expect(keeper.offerWatermark(MAILBOX, 12, at(START_MS + 1_000))).toBe(false);
    await settled("no write owed", keeper.whenDurable());
    expect(store.writes).toHaveLength(3);
    clock.advance(1);
    expect(keeper.offerWatermark(MAILBOX, 12, at(START_MS + 1_000))).toBe(true);
    await settled("the watermark's write an hour on", keeper.whenDurable());
    expect(store.writes.at(-1)).toMatchObject({
      outcome: "accounted",
      accounted_seq: 12,
      accounted_at: at(START_MS + 1_000),
      mailbox_seq: 6,
      source_stream_id: SOURCE,
      source_seq: 41,
    });
    keeper.close();
  });

  test("writes nothing for a read, a marker or a watermark that moves no field", async () => {
    const { store, keeper } = await registered();
    keeper.apply({ type: "read", mailboxStreamId: MAILBOX, registration: PAIR, readSeq: 6 });
    keeper.apply({ type: "accounted_item", mailboxStreamId: MAILBOX, seq: 6, activated: false });
    expect(keeper.offerWatermark(MAILBOX, 2, at(START_MS - 1_000))).toBe(false);
    await settled("no write owed", keeper.whenDurable());
    expect(store.writes.map((write) => write.outcome)).toEqual(["registered", "handled"]);
    keeper.close();
  });

  // Each tail answer, one a heartbeat, brings an identity event: one of the identity the position
  // already ends on is not kept, so the events the keeper reduces at each call stay bounded. The
  // bound is no behaviour a caller sees, so the row reads the keeper's private list, checked as an
  // array at the read.
  test("keeps no identity event of the identity the position ends on, and a commit after many still resolves on its own write", async () => {
    const { store, keeper } = await registered();
    const pendingCount = () => {
      const pending: unknown = Reflect.get(keeper, "pending");
      if (!Array.isArray(pending)) throw new Error("the keeper holds no pending list");
      return pending.length;
    };
    for (let beat = 0; beat < 1_000; beat += 1) keeper.apply(identity);
    expect(pendingCount()).toBe(0);
    const next: PositionEvent = {
      type: "copy",
      outcome: "handled",
      place: { mailboxStreamId: MAILBOX, seq: 9, own: true },
      source: { streamId: SOURCE, seq: 42 },
    };
    await settled("the next copy's write", keeper.commit(next));
    expect(store.writes.at(-1)).toMatchObject({ outcome: "handled", mailbox_seq: 9, read_seq: 9 });
    // A new identity is kept: it voids the position, which the next write under it carries.
    keeper.apply({ type: "identity", mailboxStreamId: REPLACED });
    keeper.apply({ type: "identity", mailboxStreamId: REPLACED });
    expect(pendingCount()).toBe(1);
    await settled("the gap's write", keeper.commit({ type: "gap", mailboxStreamId: REPLACED }));
    expect(store.writes.at(-1)).toMatchObject({
      mailbox_stream_id: REPLACED,
      mailbox_seq: 0,
      read_seq: 0,
      accounted_seq: 0,
      outcome: "gap",
    });
    keeper.close();
  });

  // The context's next run writes the same record, so an ended run's request may lead to no other.
  test("starts no request once closed, whatever the one still out is answered: the start's read, its confirming write, the read before an unanswered write goes again and a write", async () => {
    const clock = drivenClock(START_MS);
    const periods = nativePeriods();
    const refusal = new PositionConflict();
    const begin = () => {
      const store = heldStore();
      const keeper = new PositionKeeper({ store, mailboxSubject: SUBJECT, clock, periods });
      return { store, keeper, load: keeper.load().catch((error: unknown) => error) };
    };
    const stored = { revision: 3, position: recordAfter(identity, registration, own) };

    const read = begin();
    read.keeper.close();
    read.store.answer(stored);
    expect(await settled("the closed start", read.load)).toBeInstanceOf(PositionUnconfirmed);
    expect(read.store.asked).toEqual(["read"]);

    const confirming = begin();
    confirming.store.answer(stored);
    await until("the confirming write", () => confirming.store.asked.length === 2);
    confirming.keeper.close();
    confirming.store.refuse(refusal);
    expect(await settled("the closed start", confirming.load)).toBeInstanceOf(PositionUnconfirmed);
    expect(confirming.store.asked).toEqual(["read", "write"]);

    const again = begin();
    again.store.answer(undefined);
    await again.load;
    again.keeper.apply(identity);
    again.keeper.apply(registration);
    again.store.refuse(new Error("no answer came"));
    await until("the retry armed", () => clock.pending().length > 0);
    clock.advance(periods.unavailableRetryMs);
    expect(again.store.asked).toEqual(["read", "write", "read"]);
    again.keeper.close();
    again.store.answer(undefined);

    const refused = begin();
    refused.store.answer(undefined);
    await refused.load;
    refused.keeper.apply(identity);
    refused.keeper.apply(registration);
    refused.keeper.close();
    refused.store.refuse(refusal);

    await new Promise((resolve) => setImmediate(resolve));
    expect(again.store.asked).toEqual(["read", "write", "read"]);
    expect(refused.store.asked).toEqual(["read", "write"]);
  });

  test("takes no confirming write for a key that holds no position: its first write rests on revision 0", async () => {
    const { store, keeper } = await registered();
    expect(store.sent[0]?.revision).toBe(0);
    expect(store.sent[0]?.position.outcome).toBe("registered");
    keeper.close();
  });
});
