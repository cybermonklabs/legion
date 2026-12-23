import { expect, test } from "bun:test";
import { type DependencyRecord, openDependencies } from "./dependencies";

const scope = new Map([
  ["EX-1", "todo"],
  ["EX-2", "in_progress"],
  ["EX-3", "todo"],
  ["EX-4", "done"],
  ["EX-5", "todo"],
]);

function record(
  issue_key: string,
  blockers: [string, string][] = [],
  parent_key = "EX-1"
): DependencyRecord {
  return { issue_key, parent_key, blockers, has_blockers: 1 };
}

test("counts distinct waiting issues and follows only recorded open blockers; parentage is separate", () => {
  const result = openDependencies(scope, [
    record(
      "EX-1",
      [
        ["EX-2", "todo"],
        ["EX-4", "todo"],
        ["EX-2", "todo"],
      ],
      ""
    ),
    record("EX-2", [["EX-3", "todo"]]),
    record("EX-3", [["OTHER-1", "todo"]]),
    record("EX-4"),
    record("EX-5", [["OTHER-2", ""]]),
  ]);
  expect(result.blockedCount).toBe(3);
  expect(result.prerequisiteCount).toBe(3);
  expect(result.longestChain).toEqual(["EX-1", "EX-2", "EX-3", "OTHER-1"]);
  expect(result.waiting.find((row) => row.issue === "EX-5")?.waitsFor).toEqual([
    { issue: "OTHER-2", status: null, inScope: false },
  ]);
  expect(result.parentEdges).toContainEqual({ issue: "EX-5", parent: "EX-1" });
  expect(result.missingIssueKeys).toEqual([]);
});

test("reports an actual cycle rather than a false maximum, while keeping readable waits", () => {
  const result = openDependencies(scope, [
    record("EX-1", [["EX-2", "todo"]]),
    record("EX-2", [["EX-3", "todo"]]),
    record("EX-3", [["EX-2", "todo"]]),
  ]);
  expect(result.blockedCount).toBe(3);
  expect(result.cycle).toEqual(["EX-2", "EX-3", "EX-2"]);
  expect(result.longestChain).toBeNull();
  expect(result.missingIssueKeys).toEqual(["EX-5"]);
});

test("distinguishes a recorded empty blocker list from no list", () => {
  const result = openDependencies(
    new Map([
      ["EX-1", "todo"],
      ["EX-2", "todo"],
    ]),
    [record("EX-1", [], ""), { ...record("EX-2"), has_blockers: 0 }]
  );
  expect(result.waiting).toEqual([]);
  expect(result.longestChain).toEqual([]);
  expect(result.missingIssueKeys).toEqual(["EX-2"]);
});
