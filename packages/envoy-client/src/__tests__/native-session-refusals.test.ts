import { expect, test } from "bun:test";
import { encodeSessionRefuseRequest } from "@legion/contracts/envoy-native";
import {
  answer,
  close,
  paced,
  type Refusals,
  refusalOf,
  remember,
  restore,
  seen,
} from "../native/session-refusals";
import { named } from "../native/session-waits";

const spot = { seq: 5n, log_seq: 50n, log_id: "l1" };

test("RC7: a refusal holds its spot until refused or not_here answers", () => {
  let state: Refusals = { pending: new Map(), reasons: new Map(), closed: new Map() };
  state = remember(state, "x", "m1", spot, { kind: "host_refused" }, 0);
  expect(state.pending.get("x")).toMatchObject({
    store: "m1",
    spot,
    reason: { kind: "host_refused" },
  });
  expect(answer(state, "x", "m2").pending.has("x")).toBe(true);
  state = answer(state, "x", "m1");
  expect(state.pending.size).toBe(0);
  expect(state.reasons.get("x")).toEqual({ kind: "host_refused" });
});

test("LO1: restoration drops numbers and keeps refusal reasons by message id", () => {
  let state: Refusals = { pending: new Map(), reasons: new Map(), closed: new Map() };
  state = remember(state, "x", "m1", spot, { kind: "newer_format", format: 3 }, 0);
  state = restore(state, "m2", 0);
  expect(state.pending.size).toBe(0);
  expect(state.reasons.get("x")).toEqual({ kind: "newer_format", format: 3 });
  state = seen(state, "y", "m2", { ...spot, seq: 5n }, 0);
  expect(state.pending.has("y")).toBe(false);
  state = seen(state, "x", "m2", { ...spot, seq: 8n }, 0);
  expect(state.pending.get("x")).toMatchObject({
    store: "m2",
    spot: { seq: 8n },
    reason: { kind: "newer_format", format: 3 },
  });
});

test("NF1: a format that no request can carry is refused without its number", () => {
  const bare = { kind: "newer_format" as const };
  for (const [format, reason] of [
    [2 ** 53 - 1, { ...bare, format: 2 ** 53 - 1 }],
    [2 ** 53, bare],
    [1e30, bare],
    [1.5, bare],
  ] as const) {
    expect(refusalOf({ ...bare, format })).toEqual(reason);
    const refusal = { mailbox_id: "m1", session: "s", seq: 1n, reason };
    encodeSessionRefuseRequest({ request_id: "0".repeat(32), ...refusal });
  }
  expect(refusalOf({ kind: "unreadable" })).toEqual({ kind: "unreadable" });
});

test("rule 11: the wait of a refusal whose mailbox has ended is kept no longer than it runs", () => {
  let state: Refusals = { pending: new Map(), reasons: new Map(), closed: new Map() };
  state = remember(state, "x", "m1", spot, { kind: "host_refused" }, 0);
  state = paced(state, (pace) => named(pace, 60_000, 0, () => 0));
  state = restore(state, "m2", 0);
  expect(restore(state, "m3", 59_999).closed).toEqual(new Map([["x", 60_000]]));
  expect(restore(state, "m3", 60_000).closed).toEqual(new Map());
});

test("rule 11: of two waits for a refusal whose mailbox has ended the longer one counts", () => {
  const empty: Refusals = { pending: new Map(), reasons: new Map(), closed: new Map() };
  const state = close(empty, "x", 60_000);
  expect(close(state, "x", 1_000).closed).toEqual(new Map([["x", 60_000]]));
  expect(close(state, "x", 90_000).closed).toEqual(new Map([["x", 90_000]]));
});
