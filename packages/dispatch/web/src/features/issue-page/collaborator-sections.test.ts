import { expect, test } from "bun:test";

import { collaboratorSections } from "./collaborator-sections";
import { legionAgent, otherAgent } from "./collaborators-fixture";

test("collaboratorSections groups the server's list into the three sections the panel draws", () => {
  const sections = collaboratorSections({
    agents: [
      legionAgent("new-planner", "planner", "2026-10-26T02:00:00Z"),
      legionAgent("old-planner", "planner", "2026-10-26T00:00:00Z", "new-planner"),
      legionAgent("tester", "tester", "2026-10-26T03:00:00Z"),
      otherAgent("loud", "2026-10-26T04:00:00Z"),
      otherAgent("quiet", null),
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [{ kind: "user", last_at: null, login: "alice", reasons: ["assignee"] }],
  });

  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((agent) => agent.session_id)])
  ).toEqual([
    ["planner", ["new-planner", "old-planner"]],
    ["tester", ["tester"]],
  ]);
  expect(sections.others.map((agent) => agent.session_id)).toEqual(["loud", "quiet"]);
  expect(sections.people.map((person) => person.login)).toEqual(["alice"]);
});

test("collaboratorSections puts a plan role's agents in a Legion section after the six", () => {
  const sections = collaboratorSections({
    agents: [
      legionAgent("checker", "checker", "2026-10-26T03:00:00Z"),
      legionAgent("merger", "merger", "2026-10-26T02:00:00Z"),
      legionAgent("archivist", "archivist", "2026-10-26T01:00:00Z"),
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });

  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((agent) => agent.session_id)])
  ).toEqual([
    ["merger", ["merger"]],
    ["archivist", ["archivist"]],
    ["checker", ["checker"]],
  ]);
  expect(sections.others).toEqual([]);
});

test("collaboratorSections keeps an agent whose role or timestamps it cannot read", () => {
  const skewed = {
    ...legionAgent("future-role", "tester", "2026-10-26T00:00:00Z"),
    legion: {
      replaced_at: null,
      replaced_by: null,
      role: "Archivist",
      role_token: "legion-archivist",
      started_at: "2026-10-26T00:00:00Z",
    },
  };
  const sections = collaboratorSections({
    agents: [
      skewed,
      legionAgent("early", "tester", "2026-10-26T01:00:00Z"),
      { ...legionAgent("unreadable", "tester", "yesterday"), last_at: null },
      legionAgent("archivist", "archivist", "2026-10-26T02:00:00Z"),
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });

  expect(sections.others.map((agent) => agent.session_id)).toEqual(["future-role"]);
  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((a) => a.session_id)])
  ).toEqual([
    ["tester", ["early", "unreadable"]],
    ["archivist", ["archivist"]],
  ]);
});
