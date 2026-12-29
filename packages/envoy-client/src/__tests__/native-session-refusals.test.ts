import { expect, test } from "bun:test";
import { answer, type Refusals, remember, restore, seen } from "../native/session-refusals";

const spot = { seq: 5n, log_seq: 50n, log_id: "l1" };

test("RC7: a refusal holds its spot until refused or not_here answers", () => {
  let state: Refusals = { pending: new Map(), reasons: new Map() };
  state = remember(state, "x", "m1", spot, { kind: "host_refused" });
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
  let state: Refusals = { pending: new Map(), reasons: new Map() };
  state = remember(state, "x", "m1", spot, { kind: "newer_format", format: 3 });
  state = restore(state, "m2");
  expect(state.pending.size).toBe(0);
  expect(state.reasons.get("x")).toEqual({ kind: "newer_format", format: 3 });
  state = seen(state, "y", "m2", { ...spot, seq: 5n });
  expect(state.pending.has("y")).toBe(false);
  state = seen(state, "x", "m2", { ...spot, seq: 8n });
  expect(state.pending.get("x")).toMatchObject({
    store: "m2",
    spot: { seq: 8n },
    reason: { kind: "newer_format", format: 3 },
  });
});
