import { expect, test } from "bun:test";
import { A, B, C, HOUR } from "../../test/native/session-mail/bench";
import {
  opening,
  type ServiceOrderEvent,
} from "../../test/native/session-mail/service-order-events";
import {
  replayServiceOrder,
  searchServiceOrders,
} from "../../test/native/session-mail/service-order-search";

const list = (program = 0): ServiceOrderEvent => ({ kind: "list", program });
const beat = (): ServiceOrderEvent => ({ kind: "heartbeat", program: 0 });
const mail = (): ServiceOrderEvent => ({ kind: "mail", program: 0 });
const checkpoint = (id: number): ServiceOrderEvent => ({ kind: "checkpoint", id });
const grow = (by: number): ServiceOrderEvent => ({ kind: "grow-log", by });
const message = (id: number): ServiceOrderEvent => ({ kind: "stored-message", id });
const time = (hours: number): ServiceOrderEvent => ({ kind: "pass-time", ms: hours * HOUR });
const add = (topic: string, program = 0): ServiceOrderEvent => ({
  kind: "add-topic",
  topic,
  program,
});
const restore = (
  checkpoint: number,
  stores: ("log" | "records" | "fanout")[],
  fresh: ("log" | "records" | "fanout")[] = [],
  id = 100
): ServiceOrderEvent => ({ kind: "restore", checkpoint, stores, fresh, id });

const ORDERS: { name: string; events: ServiceOrderEvent[] }[] = [
  {
    name: "a retained unread message has its copy or a gap covering its storage time",
    events: [
      list(),
      list(),
      { kind: "fanout-held" },
      message(10),
      time(1 / 60),
      message(11),
      checkpoint(12),
      restore(12, ["log"], ["log"]),
      { kind: "fanout-reads" },
      mail(),
    ],
  },
  {
    name: "a list never authorizes a message stored before that list",
    events: [
      ...opening,
      restore(0, ["log", "records", "fanout"]),
      message(10),
      grow(1),
      list(),
      list(),
      checkpoint(12),
      grow(1),
      checkpoint(13),
      { kind: "fanout-held" },
      restore(13, ["log"], ["log"]),
      restore(12, ["log"]),
      { kind: "fanout-reads" },
      mail(),
    ],
  },
  {
    name: "a message stored under a valid list stays owed while a successor waits",
    events: [
      ...opening,
      time(66),
      { kind: "fanout-held" },
      message(10),
      add(C),
      time(6),
      { kind: "fanout-reads" },
      mail(),
    ],
  },
  {
    name: "an independently renewed list still copies after its older log returns",
    events: [
      list(),
      list(),
      checkpoint(1),
      time(6),
      beat(),
      time(66),
      beat(),
      restore(1, ["log"]),
      message(10),
      mail(),
    ],
  },
  {
    name: "repeated heartbeats do not rename a pending adoption gap",
    events: [
      ...opening,
      grow(2),
      checkpoint(10),
      restore(1, ["log", "fanout"]),
      grow(1),
      beat(),
      restore(10, ["records", "fanout"]),
      beat(),
      beat(),
      beat(),
    ],
  },
  {
    name: "a known pending list is unavailable rather than absent",
    events: [
      ...opening,
      grow(8),
      checkpoint(10),
      add(C),
      restore(1, ["log", "records", "fanout"]),
      { kind: "second-program" },
      list(1),
      list(1),
      restore(10, ["fanout"]),
      beat(),
      list(),
    ],
  },
  {
    name: "a returned still-open gap covers the same restored list loss",
    events: [
      ...opening,
      checkpoint(7),
      restore(1, ["log", "records"]),
      mail(),
      checkpoint(10),
      restore(7, ["log", "records"]),
      beat(),
      restore(10, ["log", "records"]),
      mail(),
    ],
  },
  {
    name: "confirmation names the list counted by fan-out even when the log lacks it",
    events: [
      ...opening,
      checkpoint(7),
      add(C),
      restore(7, ["log"]),
      beat(),
      restore(7, ["records"]),
      mail(),
    ],
  },
  {
    name: "a branch lost after confirmation is reported before its first copied message is read",
    events: [
      list(),
      list(),
      checkpoint(1),
      { kind: "fanout-held" },
      grow(1),
      add(B),
      checkpoint(2),
      restore(1, ["log", "records"]),
      { kind: "second-program" },
      list(1),
      list(1),
      { kind: "fanout-reads" },
      { kind: "heartbeat", program: 1 },
      restore(2, ["log", "records"]),
      message(21),
      { kind: "mail", program: 1 },
    ],
  },
  {
    name: "a topic removal stays above the lost list that fan-out read",
    events: [...opening, restore(1, ["log", "records"]), { kind: "deny-topic", topic: A }, beat()],
  },
];

test.each(ORDERS)("$name", async ({ events }) => {
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
});

test("an erased confirmed list without surviving evidence is undecided", async () => {
  const events: ServiceOrderEvent[] = [
    ...opening,
    restore(1, ["log", "records", "fanout"]),
    grow(1),
    { kind: "second-program" },
    list(1),
    list(1),
    beat(),
    list(),
    message(14),
    mail(),
  ];
  expect(await replayServiceOrder(events, "fanout-events")).toEqual({
    findings: [],
    invalid: false,
    undecided: true,
  });
});

test("finite orders report how many ran and how many lack decisive evidence", async () => {
  const result = await searchServiceOrders({
    seed: 0x9025,
    count: 8,
    steps: 48,
    mode: "fanout-events",
  });
  expect(result.played).toBe(8);
  expect(result.undecided).toBeGreaterThanOrEqual(0);
  expect(result.undecided).toBeLessThanOrEqual(result.played);
});
