import { expect, test } from "bun:test";
import type { IssueAgent, IssueSessions, SpanTime } from "@legion/contracts/dispatch-api-v2";
import type { DispatchEvent } from "../../api/types";
import { dollarWords } from "../activity-strip/design-words";
import {
  FIXTURE_AGENTS,
  fixtureIssueSessions,
  fixtureIssueSessionsNotKnown,
} from "./activity-fixture";
import {
  agentFacts,
  agentNames,
  agentState,
  chartSpan,
  checkResults,
  lastSubagentStep,
  newestFirst,
  subagentCounts,
  subagentState,
  subagentSums,
  sumTimes,
  workBuckets,
  workSplit,
} from "./issue-facts";

const TO = "2027-01-02T07:00:00.000Z";
const NOW = Date.parse(TO);
const WINDOW = { from: "2027-01-01T07:00:00.000Z", to: TO };
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const [, , TESTER] = FIXTURE_AGENTS;
const TESTER_ID = TESTER?.id ?? "";
const ISSUE = "INFRA-9412";

function agents(): IssueAgent[] {
  return [...fixtureIssueSessions(WINDOW, NOW).items];
}

function result(
  seq: number,
  minutesAgo: number,
  verdict: "fail" | "pass",
  check = "grading-suite",
  commit?: string
): DispatchEvent {
  return {
    actor: { id: TESTER_ID, kind: "session" },
    created_at: new Date(NOW - minutesAgo * MINUTE).toISOString(),
    id: seq,
    issue_key: "INFRA-9412",
    notify: false,
    payload: {
      check_block_id: check,
      check_issue: "INFRA-9412",
      ...(commit === undefined ? {} : { commit_sha: commit }),
      result_id: `r-${seq}`,
      role: "tester",
      verdict,
    },
    seq,
    type: "result.recorded",
  } as DispatchEvent;
}

function retracted(seq: number, minutesAgo: number, resultId: string): DispatchEvent {
  return {
    actor: { id: "sami@example.com", kind: "user" },
    created_at: new Date(NOW - minutesAgo * MINUTE).toISOString(),
    id: seq,
    issue_key: "INFRA-9412",
    notify: false,
    payload: { check_block_id: "grading-suite", check_issue: "INFRA-9412", result_id: resultId },
    seq,
    type: "result.retracted",
  } as DispatchEvent;
}

function tester(events: readonly DispatchEvent[], until = NOW) {
  return agentFacts(agents(), events, until, ISSUE).find(
    (one) => one.agent.session_id === TESTER_ID
  );
}

function time(parts: Partial<SpanTime>): SpanTime {
  return {
    active_ms: 0,
    by_tool: {},
    model_ms: 0,
    span_ms: 0,
    stalled_ms: 0,
    tool_ms: 0,
    unknown_ms: 0,
    waiting_ms: 0,
    work_ms: 0,
    ...parts,
  };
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
  const facts = agentFacts(agents(), [], NOW, ISSUE);
  expect(facts.map((one) => one.name)).toEqual([
    "reviewer",
    "architect",
    "implementer",
    "tester",
    "planner",
  ]);
  expect(facts.map((one) => one.open)).toEqual([true, true, true, false, false]);
});

test("an agent failed when the newest result of a check in its newest 15-minute round failed, with no commit or request", () => {
  const failedLast = tester([result(2, 100, "fail"), result(1, 300, "pass")]);
  expect(failedLast?.failed).toBe(true);
  expect(failedLast?.results.map((dot) => dot.passed)).toEqual([false, true]);

  expect(tester([result(2, 100, "pass"), result(1, 300, "fail")])?.failed).toBe(false);
  expect(tester([result(2, 100, "pass"), result(1, 110, "fail")])?.failed).toBe(false);
  expect(tester([result(2, 100, "pass"), result(1, 110, "fail", "notify")])?.failed).toBe(true);
});

test("results at the newest result's commit form its round, however far apart in time", () => {
  const [head, old] = ["a".repeat(40), "b".repeat(40)];
  expect(
    tester([result(3, 10, "pass", "grading-suite", head), result(2, 200, "fail", "notify", head)])
      ?.failed
  ).toBe(true);
  expect(
    tester([result(3, 10, "pass", "grading-suite", head), result(2, 12, "fail", "notify", old)])
      ?.failed
  ).toBe(false);
});

test("results of one verification request form its round, so an older request's failure at the same commit does not count", () => {
  const head = "a".repeat(40);
  const asked = (event: DispatchEvent, request: string): DispatchEvent =>
    ({ ...event, payload: { ...event.payload, request_id: request } }) as DispatchEvent;
  expect(
    tester([
      asked(result(3, 10, "pass", "grading-suite", head), "req-2"),
      asked(result(2, 30, "fail", "notify", head), "req-1"),
    ])?.failed
  ).toBe(false);
  expect(
    tester([
      asked(result(3, 10, "pass", "grading-suite", head), "req-2"),
      asked(result(2, 300, "fail", "notify", "b".repeat(40)), "req-2"),
    ])?.failed
  ).toBe(true);
});

test("a result on an ancestor's record counts for the issue it was recorded on, and for no other", () => {
  const onParent = (seq: number, minutesAgo: number, issue: string): DispatchEvent => {
    const own = result(seq, minutesAgo, "fail", "parent-suite");
    return {
      ...own,
      issue_key: "INFRA-9300",
      payload: { ...own.payload, check_issue: "INFRA-9300", issue },
    } as DispatchEvent;
  };
  expect(tester([onParent(2, 10, ISSUE), result(1, 100, "pass")])?.failed).toBe(true);
  expect(tester([onParent(2, 10, "INFRA-9413"), result(1, 100, "pass")])?.failed).toBe(false);
  const unnamed = onParent(3, 5, ISSUE);
  expect(
    tester([
      { ...unnamed, payload: { ...unnamed.payload, issue: undefined } } as DispatchEvent,
      result(1, 100, "pass"),
    ])?.failed
  ).toBe(false);
});

test("a person's result made for a proven session counts as that session's", () => {
  const own = result(1, 10, "fail");
  const acting = {
    ...own,
    actor: { act: { session: TESTER_ID, session_proven: true }, id: "sami", kind: "user" },
  } as DispatchEvent;
  expect(tester([acting])?.failed).toBe(true);
  const unproven = {
    ...own,
    actor: { act: { session: TESTER_ID }, id: "sami", kind: "user" },
  } as DispatchEvent;
  expect(tester([unproven])?.failed).toBe(false);
});

test("a withdrawn result and a result after the page's time count for nothing", () => {
  const events = [retracted(3, 90, "r-2"), result(2, 100, "fail"), result(1, 300, "pass")];
  const withdrawn = tester(events);
  expect(withdrawn?.failed).toBe(false);
  expect(withdrawn?.results).toHaveLength(1);

  const later = checkResults(
    [result(1, 10, "fail")],
    TESTER_ID,
    NOW - 20 * MINUTE,
    new Set([ISSUE])
  );
  expect(later).toEqual({ failed: [], results: [] });
});

test("two results in the same millisecond are ordered by their full time, not by the order they came in", () => {
  const at = (micro: string) => ({ created_at: `2027-01-02T06:00:00.000${micro}Z` });
  const newer = { ...result(5, 60, "fail"), ...at("900") } as DispatchEvent;
  const older = { ...result(6, 60, "pass"), ...at("100") } as DispatchEvent;
  const checks = checkResults([older, newer], TESTER_ID, NOW, new Set([ISSUE]));
  expect(checks.failed).toHaveLength(1);
  expect(checks.results.map((one) => one.passed)).toEqual([false, true]);
  expect(newestFirst([older, newer]).map((one) => one.id)).toEqual([5, 6]);
});

test("the state reads blue while the last step is under 30 minutes old, amber when open and quiet, red when it failed", () => {
  const facts = agentFacts(agents(), [result(1, 390, "fail")], NOW, ISSUE);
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

test("an agent with no record of its hold stays neither open nor stopped, and a stop with no recorded end has no time", () => {
  const [first] = agents();
  if (first === undefined) throw new Error("the fixture has agents");
  const lastStep = first.last_step;
  if (lastStep === null) throw new Error("the fixture agent has a step");
  const quiet = { ...lastStep, at: new Date(NOW - 3 * HOUR).toISOString() };
  const [unknown] = agentFacts(
    [{ ...first, alive: null, ended: null, last_step: quiet }],
    [],
    NOW,
    ISSUE
  );
  if (unknown === undefined) throw new Error("one agent");
  expect(unknown.open).toBe(false);
  expect(agentState(unknown, NOW)).toMatchObject({
    text: "last step 3 h ago · no record of its end",
    tone: "plain",
  });
  const [stopped] = agentFacts(
    [{ ...first, alive: false, ended: null, last_step: quiet }],
    [],
    NOW,
    ISSUE
  );
  if (stopped === undefined) throw new Error("one agent");
  expect(agentState(stopped, NOW).text).toMatch(/^stopped · last step /u);
});

test("work is Go's work time, model part of it and tools the rest; waiting holds stalled time, and not-known time stays apart", () => {
  expect(
    workSplit(
      time({
        active_ms: 100,
        model_ms: 70,
        span_ms: 180,
        stalled_ms: 5,
        tool_ms: 60,
        unknown_ms: 3,
        waiting_ms: 12,
        work_ms: 80,
      })
    )
  ).toEqual({ idle: 80, model: 70, tools: 10, unknown: 3, waiting: 17, work: 80 });
});

test("time sums add each part and merge the tools by name; no known time sums to none", () => {
  const one = time({
    active_ms: 10,
    by_tool: { bash: { calls: 2, ms: 6 } },
    model_ms: 4,
    span_ms: 20,
    stalled_ms: 0,
    tool_ms: 6,
    unknown_ms: 0,
    waiting_ms: 1,
    work_ms: 9,
  });
  const two = { ...one, by_tool: { bash: { calls: 1, ms: 3 }, read: { calls: 4, ms: 1 } } };
  expect(sumTimes([one, null, two])).toEqual({
    active_ms: 20,
    by_tool: { bash: { calls: 3, ms: 9 }, read: { calls: 4, ms: 1 } },
    model_ms: 8,
    span_ms: 40,
    stalled_ms: 0,
    tool_ms: 12,
    unknown_ms: 0,
    waiting_ms: 2,
    work_ms: 18,
  });
  expect(sumTimes([null])).toBeNull();
});

test("a bucket draws its work, its waiting and stalled time as waiting, and its not-known time apart, within the bucket", () => {
  const bucket = {
    active_ms: 70 * MINUTE,
    at: new Date(NOW - HOUR).toISOString(),
    bucket: 23,
    compactions: 0,
    model_ms: 40 * MINUTE,
    stalled_ms: 4 * MINUTE,
    tool_ms: 30 * MINUTE,
    unknown_ms: 6 * MINUTE,
    waiting_ms: 10 * MINUTE,
    work_ms: 50 * MINUTE,
  };
  expect(workBuckets([bucket], HOUR)).toEqual([
    {
      ms: HOUR,
      start: NOW - HOUR,
      unknownMs: 6 * MINUTE,
      waitMs: 14 * MINUTE,
      workMs: 50 * MINUTE,
    },
  ]);
  expect(workBuckets([{ ...bucket, work_ms: 2 * HOUR }], HOUR)[0]?.workMs).toBe(HOUR);
});

test("subagents count once in each bucket the session read names them active in, from the window's start", () => {
  const from = NOW - 24 * HOUR;
  expect(
    subagentCounts([{ active_buckets: [23, 23] }, { active_buckets: [20, 23] }], from, HOUR)
  ).toEqual([
    { count: 1, ms: HOUR, start: from + 20 * HOUR },
    { count: 2, ms: HOUR, start: from + 23 * HOUR },
  ]);
  expect(subagentCounts([{ active_buckets: [] }], from, HOUR)).toEqual([]);
});

test("subagents read 'at work this hour' only while their newest hour holds now, with a peak per hour", () => {
  expect(subagentState([{ count: 3, ms: HOUR, start: NOW - 30 * MINUTE }], NOW)).toMatchObject({
    text: "3 at work this hour · peak 3 per hour",
  });
  expect(subagentState([{ count: 2, ms: 5 * MINUTE, start: NOW - 2 * MINUTE }], NOW).text).toBe(
    "2 at work this 5 min · peak 2 per 5 min"
  );
  expect(
    subagentState(
      [
        { count: 5, ms: HOUR, start: NOW - 10 * HOUR },
        { count: 2, ms: HOUR, start: NOW - 6 * HOUR },
      ],
      NOW
    ).text
  ).toMatch(/^peak 5 per hour · last /u);
  expect(subagentState([], NOW)).toMatchObject({ text: "no agent data" });
});

test("subagent sums skip an agent whose spans could not be read", () => {
  const sessions = fixtureIssueSessions(WINDOW, NOW);
  const [first, ...rest] = sessions.items;
  if (first === undefined) throw new Error("the fixture has agents");
  const unread: IssueSessions = {
    ...sessions,
    items: [{ ...first, subagents: null }, ...rest],
    subagents_parent_unknown: null,
  };
  expect(subagentSums(unread)).toHaveLength(rest.length);
});

test("the subagents' last step is the newest step any of them ended", () => {
  const sums = subagentSums(fixtureIssueSessions(WINDOW, NOW));
  const steps = [
    null,
    new Date(NOW - 2 * HOUR).toISOString(),
    new Date(NOW - 5 * HOUR).toISOString(),
  ];
  expect(
    lastSubagentStep(sums.map((sum, index) => ({ ...sum, last_step_at: steps[index % 3] ?? null })))
  ).toBe(NOW - 2 * HOUR);
  expect(lastSubagentStep(sums.map((sum) => ({ ...sum, last_step_at: null })))).toBeNull();
});

test("the chart ends at the newest step of an open agent, so the quiet time folds", () => {
  const sessions = fixtureIssueSessions(WINDOW, NOW);
  const facts = agentFacts(sessions.items, [], NOW, ISSUE);
  const span = chartSpan(facts, [], sessions, NOW);
  expect(span.first).toBe(Date.parse(WINDOW.from));
  const newest = Math.max(...facts.map((one) => one.last ?? 0));
  expect(span.last).toBe(newest);
  expect(span.last).toBeLessThan(NOW);
});

test("a claim does not set where the chart starts; the first step does", () => {
  const sessions = fixtureIssueSessions(WINDOW, NOW);
  const started = NOW - 3 * HOUR;
  const items = sessions.items.map((agent) => ({
    ...agent,
    claimed_at: new Date(NOW - 20 * HOUR).toISOString(),
    started_at: new Date(started).toISOString(),
  }));
  const span = chartSpan(agentFacts(items, [], NOW, ISSUE), [], { ...sessions, items }, NOW);
  expect(span.first).toBe(started);
});

test("with no step known for any agent, the chart starts at the first claim in the window and runs to now", () => {
  const sessions = fixtureIssueSessionsNotKnown(WINDOW, NOW);
  const claims = sessions.items.map((agent, index) => ({
    ...agent,
    claimed_at: new Date(NOW - (20 + index) * HOUR).toISOString(),
  }));
  const span = chartSpan(
    agentFacts(claims, [], NOW, ISSUE),
    [],
    { ...sessions, items: claims },
    NOW
  );
  expect(span).toEqual({ first: NOW - (19 + claims.length) * HOUR, last: NOW });
  const early = claims.map((agent) => ({ ...agent, claimed_at: "2026-11-01T00:00:00Z" }));
  expect(chartSpan(agentFacts(early, [], NOW, ISSUE), [], sessions, NOW).first).toBe(
    Date.parse(WINDOW.from)
  );
  const unclaimed = claims.map((agent) => ({ ...agent, claimed_at: null }));
  expect(chartSpan(agentFacts(unclaimed, [], NOW, ISSUE), [], sessions, NOW)).toEqual({
    first: NOW - 8 * HOUR,
    last: NOW,
  });
});

test("a cost 'at least' is rounded down, to the cent under one dollar", () => {
  expect(dollarWords(271.99)).toBe("$271");
  expect(dollarWords(1234.5)).toBe("$1,234");
  expect(dollarWords(0.409)).toBe("$0.40");
  expect(dollarWords(0.004)).toBeNull();
});
