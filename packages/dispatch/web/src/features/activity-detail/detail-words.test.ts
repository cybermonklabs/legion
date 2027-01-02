import { expect, test } from "bun:test";

import { clockWords } from "../activity-strip/time-words";
import {
  activeBuckets,
  addTimes,
  agentNowWords,
  endedOf,
  laneBuckets,
  roleWords,
  timeParts,
} from "./detail-words";

const MINUTE = 60_000;
const SEEN = "2027-01-02T07:00:00.000Z";

test("time parts split tools from waits, count the time between steps and leave out empty parts", () => {
  expect(
    timeParts({
      active_ms: 240 * MINUTE,
      by_tool: {},
      model_ms: 180 * MINUTE,
      span_ms: 300 * MINUTE,
      tool_ms: 60 * MINUTE,
      waiting_ms: 20 * MINUTE,
    })
  ).toEqual([
    { key: "model", label: "Model", ms: 180 * MINUTE, tone: "work" },
    { key: "tools", label: "Tools", ms: 40 * MINUTE, tone: "work" },
    { key: "waiting", label: "Waiting on a tool", ms: 20 * MINUTE, tone: "wait" },
    { key: "between", label: "Between steps", ms: 60 * MINUTE, tone: "quiet" },
  ]);
  expect(
    timeParts({
      active_ms: 10 * MINUTE,
      by_tool: {},
      model_ms: 10 * MINUTE,
      span_ms: 10 * MINUTE,
      tool_ms: 0,
      waiting_ms: 0,
    }).map((part) => part.key)
  ).toEqual(["model"]);
});

test("a lane counts the agent and its subagents at once, and adds their compactions", () => {
  const span = (bucket: number, model_ms: number, compactions = 0) => ({
    at: "",
    bucket,
    compactions,
    model_calls: model_ms > 0 ? 1 : 0,
    model_ms,
    tool_ms: 0,
    tool_starts: 0,
    waiting_ms: 0,
  });
  expect(
    laneBuckets(
      [span(2, MINUTE), span(3, 0, 1)],
      [
        { active: 2, bucket: 2, compactions: 1 },
        { active: 1, bucket: 5, compactions: 0 },
      ]
    )
  ).toEqual([
    { bucket: 2, compactions: 1, units: 3 },
    { bucket: 3, compactions: 1, units: 0 },
    { bucket: 5, compactions: 0, units: 1 },
  ]);
  expect(
    activeBuckets([{ activity: [span(1, MINUTE)] }, { activity: [span(1, MINUTE), span(4, 0)] }])
  ).toEqual([{ active: 2, bucket: 1, compactions: 0 }]);
});

test("the time of the agents adds up, and no known time gives null", () => {
  const time = (ms: number) => ({
    active_ms: ms,
    by_tool: {},
    model_ms: ms,
    span_ms: ms,
    tool_ms: 0,
    waiting_ms: 0,
  });
  expect(addTimes([time(MINUTE), null, time(2 * MINUTE)])?.active_ms).toBe(3 * MINUTE);
  expect(addTimes([null, null])).toBeNull();
});

test("a role reads as a word, and a missing role reads as Agent", () => {
  expect(roleWords("plan_reviewer")).toBe("Plan reviewer");
  expect(roleWords(null)).toBe("Agent");
  expect(roleWords("")).toBe("Agent");
});

test("an agent's words give its last step from the spans, and its end when it ended", () => {
  const at = (minutes: number) => new Date(Date.parse(SEEN) - minutes * MINUTE).toISOString();
  const words = (given: { endedAt?: string; lastEventAt: string | null }) =>
    agentNowWords({
      ended: given.endedAt === undefined ? null : { at: given.endedAt, how: "released" },
      lastEventAt: given.lastEventAt,
      observedAt: SEEN,
    });
  expect(words({ lastEventAt: at(4) })).toBe(`last step at ${clockWords(at(4))}`);
  expect(words({ lastEventAt: at(130) })).toBe(`last step at ${clockWords(at(130))}, 2 h ago`);
  expect(words({ endedAt: at(60), lastEventAt: at(61) })).toBe(`ended ${clockWords(at(60))}`);
  expect(words({ lastEventAt: null })).toBe("no agent data");
});

test("a session that still holds its issue is not ended, whatever its last end", () => {
  const ended = { at: SEEN, how: "closed" } as const;
  expect(endedOf({ alive: true, ended })).toBeNull();
  expect(endedOf({ alive: null, ended })).toBeNull();
  expect(endedOf({ alive: false, ended })).toBe(ended);
});
