import { expect, test } from "bun:test";

import { doorRowsFault } from "../door-rows";

const expected = ["Documents: zephyr.md", "Issues: Zephyr rollout", "Agents: Zephyr bot"];
const autosaved = ["Issues: Where a person writes", "Documents: spec.md"];

/** A fault names the whole list it read as well as the row that made it fail. */
function expectFault(rows: readonly string[], reason: string): void {
  expect(doorRowsFault(rows, expected, autosaved)).toBe(
    `Picker rows ${JSON.stringify(rows)}: ${reason}.`
  );
}

test("the expected rows alone pass", () => {
  expect(doorRowsFault(expected, expected, autosaved)).toBeUndefined();
});

test("the expected rows followed by the host's autosaved rows pass", () => {
  expect(doorRowsFault([...expected, ...autosaved], expected, autosaved)).toBeUndefined();
});

test("an autosaved row between two expected rows passes", () => {
  expect(
    doorRowsFault([expected[0], autosaved[0], ...expected.slice(1)], expected, autosaved)
  ).toBeUndefined();
});

test("autosaved rows before the expected rows pass in either order", () => {
  expect(
    doorRowsFault([...autosaved].reverse().concat(expected), expected, autosaved)
  ).toBeUndefined();
});

test("a stray row fails even when the host's rows are allowed", () => {
  expectFault(
    [...expected, "Issues: Another issue"],
    'row "Issues: Another issue" is neither expected nor autosaved'
  );
});

test("a missing expected row fails", () => {
  expectFault(expected.slice(0, -1), 'expected row "Agents: Zephyr bot" is missing');
});

test("a missing expected row in the middle fails", () => {
  expectFault([expected[0], expected[2]], 'expected row "Issues: Zephyr rollout" is missing');
});

test("expected rows out of order fail", () => {
  expectFault(
    [expected[1], expected[0], expected[2]],
    'expected row "Issues: Zephyr rollout" is out of order'
  );
});

test("an autosaved row listed twice fails", () => {
  expectFault(
    [...expected, autosaved[0], autosaved[0]],
    'autosaved row "Issues: Where a person writes" is listed twice'
  );
});

test("an expected row listed twice fails", () => {
  expectFault([...expected, expected[0]], 'expected row "Documents: zephyr.md" is out of order');
});

test("the # door allows only the host issue once", () => {
  const issues = [expected[1]];
  const host = [autosaved[0]];
  expect(doorRowsFault([...issues, ...host], issues, host)).toBeUndefined();
  expect(doorRowsFault([...issues, autosaved[1]], issues, host)).toContain(
    "neither expected nor autosaved"
  );
  expect(doorRowsFault([...issues, ...host, ...host], issues, host)).toContain("listed twice");
});

test("the @ door stays exact because autosave cannot add parties", () => {
  const agents = [expected[2]];
  expect(doorRowsFault(agents, agents, [])).toBeUndefined();
  expect(doorRowsFault([...agents, autosaved[0]], agents, [])).toContain(
    "neither expected nor autosaved"
  );
});

// The host's stored query can add its document and issue after the three seeded matches.
test("the writing-box CI list fails the old exact check and passes with the host rows", () => {
  const rows = [
    "Documents: zephyr.md",
    "Issues: Zephyr rollout",
    "Agents: Zephyr bot",
    "Issues: Where a person writes",
    "Documents: spec.md",
  ];
  expect(doorRowsFault(rows, expected, [])).toContain("neither expected nor autosaved");
  expect(doorRowsFault(rows, expected, autosaved)).toBeUndefined();
});

// This row tests the second displayed option, not the order of the seeded candidates.
test("the keyboard CI list fails the old exact set check and passes with the host rows", () => {
  const candidates = ["Documents: Keyboard alpha.md", "Documents: Keyboard beta.md"];
  const host = ["Documents: spec.md", "Issues: Edit a document"];
  const rows = [
    "Documents: Keyboard alpha.md",
    "Documents: Keyboard beta.md",
    "Documents: spec.md",
    "Issues: Edit a document",
  ];
  expect(doorRowsFault([...rows].sort(), [...candidates].sort(), [])).toContain(
    "neither expected nor autosaved"
  );
  expect(doorRowsFault([...rows].sort(), [...candidates].sort(), host)).toBeUndefined();
});
