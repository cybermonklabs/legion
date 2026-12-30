import { expect, test } from "bun:test";
import { B, C } from "../../test/native/session-mail/bench";
import { opening, type ServiceOrderEvent, type Store } from "../../test/native/session-mail/service-order-events";
import { replayServiceOrder } from "../../test/native/session-mail/service-order-search";

const list = (program = 0): ServiceOrderEvent => ({ kind: "list", program });
const beat: ServiceOrderEvent = { kind: "heartbeat", program: 0 };
const checkpoint = (id: number): ServiceOrderEvent => ({ kind: "checkpoint", id });
const grow = (by: number): ServiceOrderEvent => ({ kind: "grow-log", by });
const restore = (checkpoint: number, stores: Store[], fresh: Store[] = [], id = 100): ServiceOrderEvent =>
  ({ kind: "restore", checkpoint, stores, fresh, id });

export const PENDING: ServiceOrderEvent[] = [
  ...opening, grow(8), checkpoint(10), { kind: "add-topic", topic: C, program: 0 },
  restore(1, ["log", "records", "fanout"]), { kind: "second-program" }, list(1), list(1),
  checkpoint(11), restore(10, ["fanout"]), beat, restore(11, ["fanout"]), beat,
  { kind: "add-topic", topic: B, program: 1 },
];
export const GAP_CAUSE: ServiceOrderEvent[] = [
  ...opening, grow(2), checkpoint(10), restore(1, ["log", "fanout"]), grow(1), beat,
  restore(10, ["records", "fanout"]), beat, checkpoint(50), beat, checkpoint(51), beat,
];
export const GAP_COVERAGE: ServiceOrderEvent[] = [
  ...opening, restore(1, ["log", "records"]), { kind: "mail", program: 0 },
];
export const AUTHORIZATION: ServiceOrderEvent[] = [
  ...opening, restore(0, ["log", "records", "fanout"]), { kind: "stored-message", id: 10 },
  { kind: "second-program" }, list(1), list(1), checkpoint(11),
  restore(0, ["log"], ["log"], 12), restore(11, ["log"], ["log"], 13),
];

for (const [name, events] of [
  ["a pending write-back retains its floor through a return of fan-out alone", PENDING],
  ["checkpoints create no new cause for a gap", GAP_CAUSE],
  ["a lost confirmed list is covered by an applicable gap", GAP_COVERAGE],
  ["a reused number never authorizes mail older than its first writing", AUTHORIZATION],
] as const)
  test(name, async () => {
    expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({ findings: [], invalid: false });
  });

test("a lost base supplies a new gap cause when an older restored copy no longer counts", async () => {
  const events: ServiceOrderEvent[] = [
    list(), list(), { kind: "second-program" }, list(1), checkpoint(11), list(1),
    checkpoint(33), restore(33, ["log", "records", "fanout"], ["records"], 38),
    restore(11, ["log", "mailboxes", "fanout"], ["mailboxes", "fanout"], 40),
    beat, { kind: "add-topic", program: 1, topic: C },
  ];
  expect(await replayServiceOrder(events, "fanout-events", "repeated-gap")).toMatchObject({
    findings: [], invalid: false,
  });
});

test("a lost list under another log identity supplies a distinct gap cause", async () => {
  const events: ServiceOrderEvent[] = [
    list(), list(), checkpoint(1), { kind: "pass-time", ms: 72 * 60 * 60 * 1_000 },
    { kind: "second-program" }, beat, { kind: "fanout-held" },
    restore(1, ["log", "fanout"], ["log"], 34),
    { kind: "heartbeat", program: 1 }, { kind: "fanout-reads" }, { kind: "mail", program: 1 },
  ];
  expect(await replayServiceOrder(events, "fanout-events", "repeated-gap")).toMatchObject({
    findings: [], invalid: false,
  });
});
