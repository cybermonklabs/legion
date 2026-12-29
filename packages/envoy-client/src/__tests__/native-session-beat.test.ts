import { expect, test } from "bun:test";
import { heartbeatStep, newHeartbeat } from "../native/heartbeat";

test("S3 heartbeat: a mail retry changes no regular presence deadline", () => {
  let state = heartbeatStep(newHeartbeat(), { kind: "up" }, 0, () => 0).heartbeat;
  state = heartbeatStep(
    state,
    { kind: "answer", beat: 1, answer: { result: "stands" } },
    10,
    () => 0
  ).heartbeat;
  const regularAt = state.nextAt;
  state = heartbeatStep(state, { kind: "beat-by", at: 3010 }, 10, () => 0).heartbeat;
  expect(state.nextAt).toBe(regularAt);
  expect(heartbeatStep(state, { kind: "time" }, 3009, () => 0).send).toBeUndefined();
  const retry = heartbeatStep(state, { kind: "time" }, 3010, () => 0);
  expect(retry.send).toEqual({ beat: 2, end: false });
  expect(retry.regular).toBe(false);
  expect(retry.heartbeat.nextAt).toBe(90000);
  state = heartbeatStep(
    retry.heartbeat,
    { kind: "answer", beat: 2, answer: { result: "stands" } },
    3020,
    () => 0
  ).heartbeat;
  expect(heartbeatStep(state, { kind: "time" }, 90000, () => 0).regular).toBe(true);
});

test("S3 heartbeat: mail cannot shorten a presence refusal's named pause or restart an end", () => {
  let state = heartbeatStep(newHeartbeat(), { kind: "up" }, 0, () => 0).heartbeat;
  state = heartbeatStep(
    state,
    { kind: "answer", beat: 1, answer: { result: "unavailable", retry_after_ms: 20000 } },
    10,
    () => 0
  ).heartbeat;
  state = heartbeatStep(state, { kind: "beat-by", at: 1000 }, 10, () => 0).heartbeat;
  expect(heartbeatStep(state, { kind: "time" }, 1000, () => 0).send).toBeUndefined();
  state = heartbeatStep(state, { kind: "end" }, 1000, () => 0).heartbeat;
  state = heartbeatStep(
    state,
    { kind: "answer", beat: state.beats, answer: { result: "ended" } },
    1001,
    () => 0
  ).heartbeat;
  const late = heartbeatStep(state, { kind: "beat-by", at: 2000 }, 1002, () => 0);
  expect(late.send).toBeUndefined();
});
