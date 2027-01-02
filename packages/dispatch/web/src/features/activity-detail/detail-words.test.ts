import { expect, test } from "bun:test";

import { clockWords } from "../activity-strip/time-words";
import { agentNowWords, roleWords, timeParts } from "./detail-words";

const MINUTE = 60_000;
const SEEN = "2027-01-02T07:00:00.000Z";

test("time parts put work first, join the two tool waits under one name and leave out empty states", () => {
  expect(
    timeParts({
      model: 3 * 60 * MINUTE,
      poll_loop: 10 * MINUTE,
      stalled: 0,
      tool_wait: 20 * MINUTE,
      tool_work: 60 * MINUTE,
      warming: 5 * MINUTE,
    })
  ).toEqual([
    { key: "model", label: "Model", ms: 180 * MINUTE, tone: "work" },
    { key: "tool_work", label: "Tools", ms: 60 * MINUTE, tone: "work" },
    { key: "poll_loop", label: "Waiting on a tool", ms: 30 * MINUTE, tone: "wait" },
    { key: "warming", label: "Warming", ms: 5 * MINUTE, tone: "quiet" },
  ]);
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
      endedAt: given.endedAt ?? null,
      lastEventAt: given.lastEventAt,
      now: null,
      observedAt: SEEN,
    });
  expect(words({ lastEventAt: at(4) })).toBe(`last step at ${clockWords(at(4))}`);
  expect(words({ lastEventAt: at(130) })).toBe(`last step at ${clockWords(at(130))}, 2 h ago`);
  expect(words({ endedAt: at(60), lastEventAt: at(61) })).toBe(`ended ${clockWords(at(60))}`);
  expect(words({ lastEventAt: null })).toBe("last step not known");
});

test("an agent whose state is known says what it runs and for how long", () => {
  expect(
    agentNowWords({
      endedAt: null,
      lastEventAt: null,
      now: { since: "2027-01-02T06:48:00.000Z", state: "tool_work", tool: "bash" },
      observedAt: SEEN,
    })
  ).toBe("running bash for 12 min");
});
