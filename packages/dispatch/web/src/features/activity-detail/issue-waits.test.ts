import { expect, test } from "bun:test";
import type { DispatchEvent, IssueDetails } from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import type { IssueAgent } from "./activity-contract";
import { fixtureIssueSessions } from "./activity-fixture";
import { eventWho } from "./event-who";
import { agentFacts, agentNames } from "./issue-facts";
import { type WaitsInput, waitsRule, waitsTone } from "./issue-waits";

const TO = "2027-01-02T07:00:00.000Z";
const NOW = Date.parse(TO);
const WINDOW = { from: "2027-01-01T07:00:00.000Z", to: TO };
const MINUTE = 60_000;

function at(minutesAgo: number): string {
  return new Date(NOW - minutesAgo * MINUTE).toISOString();
}

function comment(seq: number, minutesAgo: number, actor: DispatchEvent["actor"]): DispatchEvent {
  return {
    actor,
    created_at: at(minutesAgo),
    id: seq,
    issue_key: "INFRA-9412",
    notify: false,
    payload: { body: "Keep the old queue." },
    seq,
    type: "comment.created",
  } as DispatchEvent;
}

function input(
  given: {
    readonly agents?: readonly IssueAgent[];
    readonly events?: readonly DispatchEvent[];
    readonly issue?: Partial<IssueDetails>;
  } & Partial<Pick<WaitsInput, "blockers" | "subagentsLast">>
): WaitsInput {
  const agents = given.agents ?? fixtureIssueSessions(WINDOW, NOW).items;
  const events = given.events ?? [];
  return {
    blockers: given.blockers ?? [],
    events,
    facts: agentFacts(agents, events),
    issue: { ...issueDetails(), status: "in_progress", ...given.issue } as IssueDetails,
    names: agentNames(agents),
    now: NOW,
    subagentsLast: given.subagentsLast ?? null,
    visible: () => true,
  };
}

const quietAgents = (): IssueAgent[] =>
  fixtureIssueSessions(WINDOW, NOW).items.map((agent) => ({
    ...agent,
    last_step: agent.last_step === null ? null : { ...agent.last_step, at: at(300) },
  }));

test("a done issue reads done before anything else, in green", () => {
  const rule = waitsRule(input({ issue: { closed_at: at(60), status: "done" } }));
  expect(rule).toEqual({ closedAt: NOW - 60 * MINUTE, kind: "done" });
  expect(waitsTone(rule)).toBe("done");
});

test("an open question outranks a blocker, and the oldest question leads", () => {
  const asks = [
    { asked_of: "sam", created_at: at(10), id: "2", question: "Newer?" },
    { asked_of: "ana", created_at: at(90), id: "1", question: "Older?" },
  ] as IssueDetails["open_asks"];
  const rule = waitsRule(
    input({
      blockers: [{ key: "INFRA-1", status: "todo", title: "Blocker" }],
      issue: { open_asks: asks },
    })
  );
  expect(rule.kind).toBe("ask");
  expect(rule.kind === "ask" ? rule.asks.map((ask) => ask.id) : []).toEqual(["1", "2"]);
  expect(waitsTone(rule)).toBe("bad");
});

test("a done blocker does not hold the issue", () => {
  const blocked = waitsRule(input({ blockers: [{ key: "INFRA-1", status: "todo", title: "B" }] }));
  expect(blocked.kind).toBe("blocker");
  const free = waitsRule(input({ blockers: [{ key: "INFRA-1", status: "done", title: "B" }] }));
  expect(free.kind).not.toBe("blocker");
});

test("a person's comment as the newest event waits for an agent to act on it, naming who is at work", () => {
  const rule = waitsRule(input({ events: [comment(1, 20, { id: "devon@x.io", kind: "user" })] }));
  expect(rule.kind).toBe("comment");
  if (rule.kind !== "comment") return;
  expect(rule.by.label).toBe("devon");
  expect(rule.working.map((one) => one.name)).toEqual(["reviewer", "architect"]);
  expect(waitsTone(rule)).toBe("work");
  const alone = waitsRule(
    input({ agents: quietAgents(), events: [comment(1, 20, { id: "devon", kind: "user" })] })
  );
  expect(alone.kind === "comment" ? alone.working : null).toEqual([]);
  expect(waitsTone(alone)).toBe("still");
});

test("agents with a step in the last 30 minutes work on it", () => {
  const rule = waitsRule(input({}));
  expect(rule.kind).toBe("working");
  expect(rule.kind === "working" ? rule.last : 0).toBe(NOW - MINUTE);
});

test("with no agent at work, an issue in review waits for review, in amber", () => {
  const rule = waitsRule(input({ agents: quietAgents(), issue: { status: "needs_review" } }));
  expect(rule.kind).toBe("review");
  expect(waitsTone(rule)).toBe("still");
});

test("with no recent step, the issue waits for an agent and says when the last step was", () => {
  const rule = waitsRule(input({ agents: quietAgents() }));
  expect(rule.kind).toBe("stepless");
  expect(rule.kind === "stepless" ? rule.lastStep : 0).toBe(NOW - 300 * MINUTE);
});

test("with no agent data, agents that wrote in the last 30 minutes write on it; else none in these days", () => {
  const agent = { id: "s-1", kind: "session" as const, act: { agent: "architect" } };
  const writing = waitsRule(input({ agents: [], events: [comment(1, 5, agent)] }));
  expect(writing).toEqual({ at: NOW - 5 * MINUTE, kind: "writing", writers: ["architect"] });
  const none = waitsRule(input({ agents: [], events: [comment(1, 90, agent)] }));
  expect(none).toEqual({ kind: "none", lastEvent: NOW - 90 * MINUTE });
});

test("who did an event: a person's login, a known agent's name, Legion, Dispatch or other agent", () => {
  const names = new Map([["s-1", "implementer 2"]]);
  expect(eventWho({ id: "sam@x.io", kind: "user" }, names)).toMatchObject({
    kind: "person",
    label: "sam",
    title: "sam@x.io",
  });
  expect(eventWho({ id: "s-1", kind: "session" }, names)).toMatchObject({
    kind: "agent",
    label: "implementer 2",
    session: "s-1",
  });
  expect(
    eventWho({ act: { agent: "legion_reviewer" }, id: "s-2", kind: "session" }, names)
  ).toMatchObject({ kind: "agent", label: "legion reviewer" });
  expect(eventWho({ id: "s-3", kind: "session", service: "legion" }, names)).toMatchObject({
    kind: "legion",
    label: "Legion",
  });
  expect(eventWho({ id: "dispatch", kind: "system" }, names)).toMatchObject({
    kind: "dispatch",
    label: "Dispatch",
  });
  expect(
    eventWho({ id: "s-4", kind: "session", origin: { session_title: "Fix CI" } }, names)
  ).toMatchObject({ kind: "other", label: "other agent", title: "Fix CI" });
});
