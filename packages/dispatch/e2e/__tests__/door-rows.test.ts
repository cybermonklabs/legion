import { expect, test } from "bun:test";

import { doorRowsFault, unorderedDoorRowsFault } from "../door-rows";

const expected = ["Documents: zephyr.md", "Issues: Zephyr rollout", "Agents: Zephyr bot"];
const autosaved = ["Issues: Where a person writes", "Documents: spec.md"];
const invalidRows = [
  ["a foreign tail", [...expected, ...autosaved, "Issues: Another issue"]],
  ["a foreign row in the host tail", [...expected, autosaved[0], "Documents: Another document.md"]],
  ["an empty list", []],
  ["a missing first expected row", expected.slice(1)],
  ["a missing last expected row", expected.slice(0, -1)],
  ["a missing middle expected row", [expected[0], expected[2], ...autosaved]],
  ["a duplicate expected row", [...expected, expected[0], ...autosaved]],
  ["a duplicate host issue", [...expected, ...autosaved, autosaved[0]]],
  ["a duplicate host document", [...expected, ...autosaved, autosaved[1]]],
] as const;

test("the ordered door accepts its expected rows alone or with the complete host tail", () => {
  expect(doorRowsFault(expected, expected, autosaved)).toBeUndefined();
  expect(doorRowsFault([...expected, ...autosaved], expected, autosaved)).toBeUndefined();
});

test.each(invalidRows)("the ordered door rejects %s", (_, rows) => {
  expect(doorRowsFault(rows, expected, autosaved)).toBeDefined();
});

test.each([
  ["a wrong prefix order", [expected[1], expected[0], expected[2], ...autosaved]],
  ["a reversed host tail", [...expected, autosaved[1], autosaved[0]]],
  ["host rows before the prefix", [...autosaved, ...expected]],
  ["an interleaved host row", [expected[0], autosaved[0], ...expected.slice(1), autosaved[1]]],
  ["a partial host tail with only the issue", [...expected, autosaved[0]]],
  ["a partial host tail with only the document", [...expected, autosaved[1]]],
] as const)("the ordered door rejects %s", (_, rows) => {
  expect(doorRowsFault(rows, expected, autosaved)).toBeDefined();
});

test("an ordered-door fault names the actual rows, expected prefix and autosaved tail", () => {
  const rows = [...expected, "Issues: Another issue"];
  const fault = doorRowsFault(rows, expected, autosaved);
  expect(fault).toContain(`Picker rows ${JSON.stringify(rows)}`);
  expect(fault).toContain(`expected prefix ${JSON.stringify(expected)}`);
  expect(fault).toContain(`autosaved tail ${JSON.stringify(autosaved)}`);
});

test("the # door accepts only its issue followed by zero or one host issue", () => {
  const issues = [expected[1]];
  const host = [autosaved[0]];
  expect(doorRowsFault(issues, issues, host)).toBeUndefined();
  expect(doorRowsFault([...issues, ...host], issues, host)).toBeUndefined();
  for (const rows of [
    [],
    host,
    [...host, ...issues],
    [...issues, autosaved[1]],
    [...issues, ...autosaved],
    [...issues, ...issues],
    [...issues, ...host, ...host],
    [...issues, "Issues: Another issue"],
  ]) {
    expect(doorRowsFault(rows, issues, host)).toBeDefined();
  }
});

test("the @ door accepts only its exact agent row", () => {
  const agents = [expected[2]];
  expect(doorRowsFault(agents, agents, [])).toBeUndefined();
  for (const rows of [
    [],
    [...agents, autosaved[0]],
    [...agents, autosaved[1]],
    [...agents, ...agents],
    [expected[0]],
    [expected[1]],
  ]) {
    expect(doorRowsFault(rows, agents, [])).toBeDefined();
  }
});

test.each([
  ["no host rows", [expected[2], expected[0], expected[1]]],
  ["only the host issue", [autosaved[0], expected[2], expected[0], expected[1]]],
  ["only the host document", [expected[1], autosaved[1], expected[0], expected[2]]],
  ["both host rows", [autosaved[1], expected[2], autosaved[0], expected[0], expected[1]]],
] as const)("the keyboard door accepts reordered candidates with %s", (_, rows) => {
  expect(unorderedDoorRowsFault(rows, expected, autosaved)).toBeUndefined();
});

test.each(invalidRows)("the keyboard door rejects %s", (_, rows) => {
  expect(unorderedDoorRowsFault(rows, expected, autosaved)).toBeDefined();
});

test("the keyboard door rejects host rows when none are allowed", () => {
  expect(unorderedDoorRowsFault(expected, expected, [])).toBeUndefined();
  expect(unorderedDoorRowsFault([...expected, ...autosaved], expected, [])).toBeDefined();
});

test("a keyboard-door fault names the actual rows, candidates and allowed autosaved rows", () => {
  const rows = [...expected, "Issues: Another issue"];
  const fault = unorderedDoorRowsFault(rows, expected, autosaved);
  expect(fault).toContain(`Picker rows ${JSON.stringify(rows)}`);
  expect(fault).toContain(`expected candidates ${JSON.stringify(expected)}`);
  expect(fault).toContain(`autosaved rows ${JSON.stringify(autosaved)}`);
});
