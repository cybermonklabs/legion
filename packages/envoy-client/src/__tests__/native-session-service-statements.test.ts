import { expect, test } from "bun:test";
import { A, B, C, HOUR } from "../../test/native/session-mail/bench";
import {
  opening,
  type ServiceOrderEvent,
  type Store,
} from "../../test/native/session-mail/service-order-events";
import { replayServiceOrder } from "../../test/native/session-mail/service-order-search";

const list = (program = 0): ServiceOrderEvent => ({ kind: "list", program });
const beat = (program = 0): ServiceOrderEvent => ({ kind: "heartbeat", program });
const mail = (program = 0): ServiceOrderEvent => ({ kind: "mail", program });
const checkpoint = (id: number): ServiceOrderEvent => ({ kind: "checkpoint", id });
const grow = (by: number): ServiceOrderEvent => ({ kind: "grow-log", by });
const message = (id: number): ServiceOrderEvent => ({ kind: "stored-message", id });
const time = (hours: number): ServiceOrderEvent => ({ kind: "pass-time", ms: hours * HOUR });
const second: ServiceOrderEvent = { kind: "second-program" };
const add = (topic: string, program = 0): ServiceOrderEvent => ({
  kind: "add-topic",
  topic,
  program,
});
const restore = (
  checkpoint: number,
  stores: Store[],
  fresh: Store[] = [],
  id = 100
): ServiceOrderEvent => ({ kind: "restore", checkpoint, stores, fresh, id });

const ORDERS: { name: string; events: ServiceOrderEvent[] }[] = [
  {
    name: "a pending write-back retains its floor through a return of fan-out alone",
    events: [
      ...opening,
      grow(8),
      checkpoint(10),
      add(C),
      restore(1, ["log", "records", "fanout"]),
      second,
      list(1),
      list(1),
      checkpoint(11),
      restore(10, ["fanout"]),
      beat(),
      restore(11, ["fanout"]),
      beat(),
      add(B, 1),
    ],
  },
  {
    name: "a lost base that a change has named holds the list that stands until the log has reached it",
    events: [
      list(),
      list(),
      checkpoint(1),
      add(B),
      restore(0, ["log", "records", "fanout"], ["fanout"], 18),
      add(A),
      grow(1),
      restore(1, ["log"], [], 34),
      beat(),
      restore(1, ["mailboxes", "fanout"], ["mailboxes", "fanout"], 43),
      beat(),
    ],
  },
  {
    name: "a list that ends by its age while it waits for the log ends no wait",
    events: [
      list(),
      list(),
      restore(0, ["log", "mailboxes"], ["log", "mailboxes"], 14),
      checkpoint(16),
      time(6),
      grow(2),
      restore(16, ["log", "records"], ["records"], 37),
      beat(),
      time(66),
      beat(),
    ],
  },
  {
    name: "a base that was named before the records came back holds nothing",
    events: [
      list(),
      list(),
      checkpoint(1),
      add(B),
      restore(0, ["log", "mailboxes", "fanout"], ["mailboxes", "fanout"], 20),
      { kind: "deny-topic", topic: A },
      grow(1),
      restore(1, ["records", "mailboxes", "fanout"], ["records", "mailboxes"], 40),
      beat(),
    ],
  },
  {
    name: "checkpoints create no new cause for a gap",
    events: [
      ...opening,
      grow(2),
      checkpoint(10),
      restore(1, ["log", "fanout"]),
      grow(1),
      beat(),
      restore(10, ["records", "fanout"]),
      beat(),
      checkpoint(50),
      beat(),
      checkpoint(51),
      beat(),
    ],
  },
  {
    name: "a call of another program gives the gap of the same lost list no new name",
    events: [
      list(),
      list(),
      grow(8),
      checkpoint(14),
      restore(0, ["log", "mailboxes", "fanout"], ["mailboxes"], 23),
      grow(1),
      second,
      beat(),
      restore(14, ["records", "mailboxes", "fanout"], ["mailboxes"], 42),
      list(),
      { kind: "remove-topic", topic: B, program: 1 },
    ],
  },
  {
    name: "a lost base supplies a new gap cause when an older restored copy no longer counts",
    events: [
      list(),
      list(),
      second,
      list(1),
      checkpoint(11),
      list(1),
      checkpoint(33),
      restore(33, ["log", "records", "fanout"], ["records"], 38),
      restore(11, ["log", "mailboxes", "fanout"], ["mailboxes", "fanout"], 40),
      beat(),
      add(C, 1),
    ],
  },
  {
    name: "a renewed list still copies once fan-out reads its older entry in a log of a new identity",
    events: [
      list(),
      list(),
      checkpoint(1),
      time(6),
      beat(),
      time(66),
      beat(),
      checkpoint(2),
      restore(1, ["log"], ["log"], 30),
      grow(8),
      beat(),
      restore(1, ["log"], [], 31),
      restore(2, ["fanout"], [], 32),
      message(10),
      mail(),
    ],
  },
  {
    name: "a lost base supplies a gap cause beside a copy that has the same number of the log before",
    events: [
      list(),
      list(),
      add(C),
      restore(0, ["log", "fanout"], ["log", "fanout"], 21),
      checkpoint(22),
      list(),
      { kind: "fanout-held" },
      list(),
      restore(22, ["log", "records", "mailboxes"], ["mailboxes"], 37),
      beat(),
      { kind: "remove-topic", topic: B, program: 0 },
    ],
  },
  {
    name: "a loss is told once more after the record that named it has ended by its age",
    events: [
      list(),
      list(),
      restore(0, ["log", "mailboxes"], ["mailboxes"], 11),
      time(72),
      second,
      list(1),
      time(72),
      mail(),
    ],
  },
  {
    name: "a lost list under another log identity supplies a distinct gap cause",
    events: [
      list(),
      list(),
      checkpoint(1),
      time(72),
      second,
      beat(),
      { kind: "fanout-held" },
      restore(1, ["log", "fanout"], ["log"], 34),
      beat(1),
      { kind: "fanout-reads" },
      mail(1),
    ],
  },
  {
    name: "a lost confirmed list is covered by an applicable gap",
    events: [...opening, restore(1, ["log", "records"]), mail()],
  },
  {
    name: "a reused number never authorizes mail older than its first writing",
    events: [
      ...opening,
      restore(0, ["log", "records", "fanout"]),
      message(10),
      second,
      list(1),
      list(1),
      checkpoint(11),
      restore(0, ["log"], ["log"], 12),
      restore(11, ["log"], ["log"], 13),
    ],
  },
  {
    name: "a list that the service wrote after two messages copies neither once their log is back",
    events: [
      list(),
      list(),
      checkpoint(1),
      { kind: "deny-topic", topic: A },
      { kind: "fanout-held" },
      message(17),
      message(18),
      checkpoint(20),
      restore(1, ["log", "records"], ["log", "records"], 22),
      { kind: "fanout-reads" },
      beat(),
      restore(20, ["log", "records", "mailboxes"], ["mailboxes"], 48),
    ],
  },
];

test.each(ORDERS)("$name", async ({ events }) => {
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
});
