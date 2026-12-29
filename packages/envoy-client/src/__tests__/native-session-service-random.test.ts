import { expect, test } from "bun:test";
import { A, B } from "../../test/native/session-mail/bench";
import type { ServiceOrderEvent } from "../../test/native/session-mail/service-order-events";
import {
  replayServiceOrder,
  searchServiceOrders,
} from "../../test/native/session-mail/service-order-search";

const ORDERS: { name: string; events: ServiceOrderEvent[] }[] = [
  {
    name: "a topic removal stays above the lost list that fan-out read",
    events: [
      { kind: "list", program: 0 },
      { kind: "list", program: 0 },
      { kind: "checkpoint", id: 1 },
      { kind: "add-topic", program: 0, topic: B },
      { kind: "heartbeat", program: 0 },
      { kind: "restore", checkpoint: 1, stores: ["log", "records"], fresh: [], id: 2 },
      { kind: "deny-topic", topic: A },
      { kind: "heartbeat", program: 0 },
    ],
  },
  {
    name: "a heartbeat repair stays above messages that fan-out read",
    events: [
      { kind: "list", program: 0 },
      { kind: "list", program: 0 },
      { kind: "second-program" },
      { kind: "stored-message", id: 15 },
      { kind: "grow-log", by: 1 },
      { kind: "restore", checkpoint: 0, stores: ["log"], fresh: [], id: 29 },
      { kind: "grow-log", by: 2 },
      { kind: "heartbeat", program: 1 },
    ],
  },
];

test.each(ORDERS)("$name", async ({ events }) => {
  expect(await replayServiceOrder(events, "public")).toEqual({ findings: [], invalid: false });
});

test("a message that fan-out had not read before a new identity of the log has its copy", async () => {
  const events: ServiceOrderEvent[] = [
    { kind: "list", program: 0 },
    { kind: "list", program: 0 },
    { kind: "fanout-held" },
    { kind: "stored-message", id: 10 },
    { kind: "pass-time", ms: 60_000 },
    { kind: "stored-message", id: 11 },
    { kind: "checkpoint", id: 12 },
    { kind: "restore", checkpoint: 12, stores: ["log"], fresh: ["log"], id: 13 },
    { kind: "fanout-reads" },
    { kind: "mail", program: 0 },
  ];
  expect(await replayServiceOrder(events, "fanout-events")).toEqual({
    findings: [],
    invalid: false,
  });
});

test("a branch lost after confirmation is reported before its first copied message is read", async () => {
  const events: ServiceOrderEvent[] = [
    { kind: "list", program: 0 },
    { kind: "list", program: 0 },
    { kind: "checkpoint", id: 1 },
    { kind: "fanout-held" },
    { kind: "grow-log", by: 1 },
    { kind: "add-topic", program: 0, topic: B },
    { kind: "checkpoint", id: 2 },
    { kind: "restore", checkpoint: 1, stores: ["log", "records"], fresh: [], id: 10 },
    { kind: "second-program" },
    { kind: "list", program: 1 },
    { kind: "list", program: 1 },
    { kind: "fanout-reads" },
    { kind: "heartbeat", program: 1 },
    { kind: "restore", checkpoint: 2, stores: ["log", "records"], fresh: [], id: 20 },
    { kind: "stored-message", id: 21 },
    { kind: "mail", program: 1 },
  ];
  expect(await replayServiceOrder(events, "fanout-events")).toEqual({
    findings: [],
    invalid: false,
  });
});

test("lists stay above fan-out reads and confirmed list losses are reported", async () => {
  await searchServiceOrders({ seed: 0x9025, count: 8, steps: 48, mode: "fanout-events" });
});
