import { expect, test } from "bun:test";
import type { DispatchEvent } from "../../api/types";
import type { IssueAgent, SpanTime } from "./activity-contract";
import { FIXTURE_AGENTS, fixtureIssueSessions } from "./activity-fixture";
import {
  agentFacts,
  agentNames,
  agentState,
  chartSpan,
  subagentState,
  subagentSums,
  sumTimes,
  workSplit,
} from "./issue-facts";

const TO = "2027-01-02T07:00:00.000Z";
const NOW = Date.parse(TO);
const WINDOW = { from: "2027-01-01T07:00:00.000Z", to: TO };
const MINUTE = 60_000;
const [, , TESTER] = FIXTURE_AGENTS;

function agents(): IssueAgent[] {
  return [...fixtureIssueSessions(WINDOW, NOW).items];
}

function result(seq: number, minutesAgo: number, verdict: "fail" | "pass"): DispatchEvent {
  return {
    actor: { id: TESTER?.id ?? "", kind: "session" },
    created_at: new Date(NOW - minutesAgo * MINUTE).toISOString(),
    id: seq,
    issue_key: "INFRA-9412",
    notify: false,
    payload: { role: "tester", verdict },
    seq,
    type: "result.recorded",
  } as DispatchEvent;
}

test("agents take their role in lower case, numbered by start only when a role repeats", () => {
  const at = (minutes: number) => new Date(NOW - minutes * MINUTE).toISOString();
  const names = agentNames([
    { claimed_at: null, role: "implementer", session_id: "b", started_at: at(10) },
    { claimed_at: null, role: "implementer", session_id: "a", started_at: at(50) },
    { claimed_at: at(5), role: "legion_reviewer", session_id: "c", started_at: null },
    { claimed_at: null, role: null, session_id: "d", started_at: null },
  ]);
  expect([...names]).toEqual([
    ["a", "implementer 1"],
    ["b", "implementer 2"],
    ["c", "legion reviewer"],
    ["d", "agent"],
  ]);
});

test("open agents come first, newest step first, and stopped ones follow", () => {
  const facts = agentFacts(agents(), []);
  expect(facts.map((one) => one.name)).toEqual([
    "reviewer",
    "architect",
    "implementer",
    "tester",
    "planner",
  ]);
  expect(facts.map((one) => one.open)).toEqual([true, true, true, false, false]);
});

test("an agent failed when any result of its newest 15-minute round failed", () => {
  const failedLast = agentFacts(agents(), [result(2, 100, "fail"), result(1, 300, "pass")]);
  const tester = failedLast.find((one) => one.agent.session_id === TESTER?.id);
  expect(tester?.failed).toBe(true);
  expect(tester?.results.map((dot) => dot.passed)).toEqual([false, true]);

  const passedLast = agentFacts(agents(), [result(2, 100, "pass"), result(1, 300, "fail")]);
  expect(passedLast.find((one) => one.agent.session_id === TESTER?.id)?.failed).toBe(false);

  const sameRound = agentFacts(agents(), [result(2, 100, "pass"), result(1, 110, "fail")]);
  expect(sameRound.find((one) => one.agent.session_id === TESTER?.id)?.failed).toBe(true);
});

test("the state reads blue while the last step is under 30 minutes old, amber when open and quiet, red when it failed", () => {
  const facts = agentFacts(agents(), [result(1, 390, "fail")]);
  const byName = new Map(facts.map((one) => [one.name, agentState(one, NOW)]));
  expect(byName.get("reviewer")).toMatchObject({ text: "last step 1 min ago", tone: "work" });
  expect(byName.get("implementer")).toMatchObject({
    text: "open · last step 2 h ago",
    tone: "still",
  });
  expect(byName.get("tester")).toMatchObject({ lead: "failed", tone: "bad" });
  expect(byName.get("tester")?.text).toMatch(/^stopped 6 h ago · last step /u);
  expect(byName.get("planner")).toMatchObject({ tone: "plain" });
});

test("work is model time outside tools plus tool time outside waits; open time not working is idle", () => {
  const time: SpanTime = {
    active_ms: 100,
    by_tool: {},
    model_ms: 70,
    span_ms: 180,
    tool_ms: 60,
    waiting_ms: 25,
  };
  expect(workSplit(time)).toEqual({ idle: 80, model: 40, tools: 35, waiting: 25, work: 75 });
});

test("time sums add each part and merge the tools by name; no known time sums to none", () => {
  const one: SpanTime = {
    active_ms: 10,
    by_tool: { bash: { calls: 2, ms: 6 } },
    model_ms: 4,
    span_ms: 20,
    tool_ms: 6,
    waiting_ms: 1,
  };
  const two: SpanTime = {
    ...one,
    by_tool: { bash: { calls: 1, ms: 3 }, read: { calls: 4, ms: 1 } },
  };
  expect(sumTimes([one, null, two])).toEqual({
    active_ms: 20,
    by_tool: { bash: { calls: 3, ms: 9 }, read: { calls: 4, ms: 1 } },
    model_ms: 8,
    span_ms: 40,
    tool_ms: 12,
    waiting_ms: 2,
  });
  expect(sumTimes([null])).toBeNull();
});

test("subagents read 'at work this hour' only while their newest hour is recent", () => {
  const hour = 60 * MINUTE;
  expect(subagentState([{ count: 3, ms: hour, start: NOW - 30 * MINUTE }], NOW)).toMatchObject({
    text: "3 at work this hour · peak 3",
  });
  expect(
    subagentState(
      [
        { count: 5, ms: hour, start: NOW - 10 * hour },
        { count: 2, ms: hour, start: NOW - 6 * hour },
      ],
      NOW
    ).text
  ).toMatch(/^peak 5 at once · last /u);
  expect(subagentState([], NOW)).toMatchObject({ text: "no agent data" });
});

test("the chart spans from the first start inside the window to the newest step", () => {
  const sessions = fixtureIssueSessions(WINDOW, NOW);
  const facts = agentFacts(sessions.items, []);
  const span = chartSpan(facts, subagentSums(sessions), sessions, NOW);
  expect(span.first).toBe(Date.parse(WINDOW.from));
  expect(span.last).toBe(NOW);
});
