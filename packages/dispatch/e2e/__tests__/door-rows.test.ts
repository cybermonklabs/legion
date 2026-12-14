/** Job: the browser rows of the reference picker judge the rows each door lists by
 *  `doorRowsFault` (`e2e/door-rows.ts`), and a fault in it would pass or fail them for the wrong
 *  reason, so these rows hold which rows the ordered, `#` and `@` doors accept, with no browser. */

import { expect, test } from "bun:test";

import { doorRowsFault } from "../door-rows";

const expected = ["Documents: zephyr.md", "Issues: Zephyr rollout", "Agents: Zephyr bot"];
const autosaved = ["Issues: Where a person writes", "Documents: spec.md"];
const invalidRows = [
  [
    "a foreign last expected row with no host tail",
    [expected[0], expected[1], "Agents: Another bot"],
  ],
  ["a foreign row after the expected rows", [...expected, "Issues: Another issue"]],
  ["a foreign tail", [...expected, ...autosaved, "Issues: Another issue"]],
  ["a foreign row in the host tail", [...expected, autosaved[0], "Documents: Another document.md"]],
  ["an empty list", []],
  ["a missing first expected row", expected.slice(1)],
  ["a missing last expected row", expected.slice(0, -1)],
  ["a missing middle expected row", [expected[0], expected[2], ...autosaved]],
  ["a duplicate expected row", [...expected, expected[0], ...autosaved]],
  ["a duplicate host issue", [...expected, ...autosaved, autosaved[0]]],
  ["a duplicate host document", [...expected, ...autosaved, autosaved[1]]],
  ["a wrong prefix order", [expected[1], expected[0], expected[2], ...autosaved]],
  ["a reversed host tail", [...expected, autosaved[1], autosaved[0]]],
  ["host rows before the prefix", [...autosaved, ...expected]],
  ["an interleaved host row", [expected[0], autosaved[0], ...expected.slice(1), autosaved[1]]],
  ["a partial host tail with only the issue", [...expected, autosaved[0]]],
  ["a partial host tail with only the document", [...expected, autosaved[1]]],
] as const;

test("the ordered door accepts its expected rows alone or with the complete host tail", () => {
  expect(doorRowsFault(expected, expected, autosaved)).toBeUndefined();
  expect(doorRowsFault([...expected, ...autosaved], expected, autosaved)).toBeUndefined();
});

test.each(invalidRows)("the ordered door rejects %s", (_, rows) => {
  expect(doorRowsFault(rows, expected, autosaved)).toBeDefined();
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
