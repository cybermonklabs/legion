import { expect, test } from "bun:test";

import { doorRowsFault } from "../door-rows";

const expected = ["Documents: zephyr.md", "Issues: Zephyr rollout", "Agents: Zephyr bot"];
const autosaved = ["Issues: Where a person writes", "Documents: spec.md"];
const invalidRows = [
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
  expect(fault).toContain(JSON.stringify(rows));
  expect(fault).toContain(JSON.stringify(expected));
  expect(fault).toContain(JSON.stringify(autosaved));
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

/** The keyboard row's doors: two candidates in the order the picker lists them (the live sessions
 *  as set, a search's equal matches newest first), then the host tail that autosave can make its
 *  typed query find: the issue, then for `[[` its spec. */
const keyboardSpec = "Documents: spec.md";
const keyboardHost = "Issues: Edit a document";
const keyboardDocuments = ["Documents: Keyboard beta.md", "Documents: Keyboard alpha.md"] as const;
const keyboardTail = [keyboardHost, keyboardSpec] as const;
const keyboardDoors = [
  ["@", ["Agents: Keyboard alpha", "Agents: Keyboard beta"], []],
  ["#", ["Issues: Keyboard beta", "Issues: Keyboard alpha"], [keyboardHost]],
  ["[[", keyboardDocuments, keyboardTail],
] as const;

test.each(keyboardDoors)(
  "the keyboard %s door accepts its candidates alone or with the complete host tail",
  (_, candidates, host) => {
    expect(doorRowsFault(candidates, candidates, host)).toBeUndefined();
    expect(doorRowsFault([...candidates, ...host], candidates, host)).toBeUndefined();
  }
);

test.each(keyboardDoors)(
  "the keyboard %s door rejects reordered, missing, duplicate and foreign rows",
  (_, candidates, host) => {
    const [first, second] = candidates;
    for (const rows of [
      [second, first, ...host],
      [first, ...host],
      [first, second, first, ...host],
      [first, second, ...host, "Issues: Another issue"],
    ]) {
      expect(doorRowsFault(rows, candidates, host)).toBeDefined();
    }
  }
);

test.each([
  ["a spec-first host tail", [...keyboardDocuments, keyboardSpec, keyboardHost]],
  ["a partial host tail with only the spec", [...keyboardDocuments, keyboardSpec]],
  ["a partial host tail with only the issue", [...keyboardDocuments, keyboardHost]],
  [
    "an interleaved host row",
    [keyboardDocuments[0], keyboardSpec, keyboardDocuments[1], keyboardHost],
  ],
] as const)("the keyboard [[ door rejects %s", (_, rows) => {
  expect(doorRowsFault(rows, keyboardDocuments, keyboardTail)).toBeDefined();
});
