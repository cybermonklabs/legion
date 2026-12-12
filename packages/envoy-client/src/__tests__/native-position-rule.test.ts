import { describe, expect, test } from "bun:test";
import {
  contextId,
  decodeEnvoyNativePosition,
  type EnvoyNativePosition,
  encodeEnvoyNativePosition,
  formatNatsTimeStamp,
  sessionMailboxSubject,
} from "@legion/contracts";
import { settled } from "@legion/test-fixtures/wait";
import { drivenClock } from "../../test/native/driven-clock";
import { nativePeriods } from "../native/clock";
import {
  applyPositionEvent,
  EMPTY_POSITION,
  eventOutcome,
  type NativePositionStore,
  PositionConflict,
  type PositionDraft,
  type PositionEvent,
  PositionKeeper,
} from "../native/positions";

// The native position's rule and its keeper with no NATS: the outcome each event writes, by the
// rule a write that handles nothing follows (outcome `accounted`), and the keeper's writes of it
// on a store in memory and a driven clock. The watermark cases of libs-v-merged-view-ts that the
// rule alone decides are here; the rows that read them through a session on real NATS are in
// native-merged-view-scope.test.ts, native-session-positions.test.ts and
// native-session-clocks.test.ts. Run it alone: `bun test src/__tests__/native-position-rule.test.ts`.

const SID = "sess-position-rule";
const SUBJECT = sessionMailboxSubject(SID, contextId(SID, "session", false, []));
const MAILBOX = "mailbox-a";
const REPLACED = "mailbox-b";
const SOURCE = "source-a";
const START_MS = 1_800_000_000_000;
/** The catch-up service's clock, which neither the keeper nor its host reads. */
const at = (ms: number) => formatNatsTimeStamp(BigInt(ms) * 1_000_000n);

const identity: PositionEvent = { type: "identity", mailboxStreamId: MAILBOX };
const registration: PositionEvent = {
  type: "registration",
  mailboxStreamId: MAILBOX,
  registrationSeq: 3,
  accountedSeq: 2,
  accountedAt: at(START_MS - 1_000),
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

function watermark(accountedSeq: number, ms: number, mailboxStreamId = MAILBOX): PositionEvent {
  return { type: "watermark", mailboxStreamId, accountedSeq, accountedAt: at(ms) };
}

/** A store in memory: each write through the contracts' codec, so a record no reader reads is
 *  refused as the bucket's writer refuses it, and each write that lands kept in order. */
function memoryStore(): NativePositionStore & { readonly writes: EnvoyNativePosition[] } {
  let revision = 0;
  let stored: string | undefined;
  const writes: EnvoyNativePosition[] = [];
  return {
    writes,
    async read() {
      return stored === undefined
        ? undefined
        : { revision, position: decodeEnvoyNativePosition(stored) };
    },
    async write(position, expected) {
      if (expected !== revision) throw new PositionConflict();
      stored = encodeEnvoyNativePosition(position);
      writes.push(decodeEnvoyNativePosition(stored));
      revision += 1;
      return revision;
    },
  };
}

describe("a write that handles nothing", () => {
  // libs-v-merged-view-ts, "a fully accounted read ... sets accounted_seq to L and accounted_at to
  // the returned time": the watermark is a write of its own, outcome accounted, that moves the
  // watermark alone and keeps the source and repeats.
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

  // libs-v-merged-view-ts, a read whose last copies the merged view excludes: before the
  // activation point the read's tail moves read_seq past them, and so past mailbox_seq, which
  // stays (the contracts' vector "an accounted position past a copy the merged view excludes,
  // before activation").
  test("a merged read that ended before the activation point moves read_seq to its tail as accounted, keeping mailbox_seq and the source", () => {
    const handled = after(identity, registration, sibling);
    const read: Extract<PositionEvent, { readonly type: "read" }> = {
      type: "read",
      mailboxStreamId: MAILBOX,
      registrationSeq: 3,
      readSeq: 12,
    };
    expect(eventOutcome(handled, read)).toBe("accounted");
    const moved = applyPositionEvent(handled, read);
    expect(moved).toEqual({ ...handled, read_seq: 12, outcome: "accounted" });
    expect(moved).toMatchObject({ mailbox_seq: 0, source: { streamId: SOURCE, seq: 40 } });
    // `read_seq` is the cursor of the view of the registration in force: a read of an earlier
    // registration's view, or of another identity's stream, moves nothing, and nor does one that
    // ends at or before `read_seq`.
    for (const still of [
      { ...read, registrationSeq: 2 },
      { ...read, mailboxStreamId: REPLACED },
      { ...read, readSeq: 5 },
    ]) {
      expect(eventOutcome(handled, still)).toBeUndefined();
      expect(applyPositionEvent(handled, still)).toBe(handled);
    }
  });

  // The decided rule: a marker that carries nothing for the host moves read_seq; after the
  // activation point mailbox_seq moves with it. The activation point's own marker is the merged
  // view's last item.
  test("a marker of the own mailbox moves read_seq alone up to the activation point, and mailbox_seq with it after it", () => {
    const handled = after(identity, registration, sibling);
    const activation: Extract<PositionEvent, { readonly type: "marker" }> = {
      type: "marker",
      mailboxStreamId: MAILBOX,
      seq: 7,
      activated: false,
    };
    const activated = applyPositionEvent(handled, activation);
    expect(activated).toEqual({ ...handled, read_seq: 7, outcome: "accounted" });
    const later = { ...activation, seq: 8, activated: true };
    expect(applyPositionEvent(activated, later)).toEqual({
      ...activated,
      read_seq: 8,
      mailbox_seq: 8,
    });
    for (const still of [activation, { ...later, mailboxStreamId: REPLACED }]) {
      expect(eventOutcome(activated, still)).toBeUndefined();
    }
  });

  // libs-v-merged-view-ts, "a new mailbox_stream_id voids it".
  test("a new mailbox_stream_id voids the watermark with mailbox_seq and read_seq", () => {
    const moved = after(identity, registration, own, watermark(9, START_MS));
    const voided = applyPositionEvent(moved, { type: "identity", mailboxStreamId: REPLACED });
    expect(voided).toMatchObject({ mailbox_seq: 0, read_seq: 0, accounted_seq: 0 });
    expect(voided.accounted_at).toBeUndefined();
    expect(eventOutcome(moved, { type: "identity", mailboxStreamId: REPLACED })).toBeUndefined();
  });
});

describe("the position keeper", () => {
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

  // libs-v-merged-view-ts, "two fully accounted reads within an hour write the watermark once".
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
    keeper.apply({ type: "read", mailboxStreamId: MAILBOX, registrationSeq: 3, readSeq: 6 });
    keeper.apply({ type: "marker", mailboxStreamId: MAILBOX, seq: 6, activated: true });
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
});
