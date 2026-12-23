import { expect, test } from "bun:test";
import { buildFleet } from "./fleet-model";

const hour = 3_600_000;
const to = 12 * hour;

const sessions = [
  { id: "root", parentId: null, title: "Parent" },
  { id: "child", parentId: "root", title: "Child" },
  { id: "grandchild", parentId: "child", title: "Grandchild" },
  { id: "sibling", parentId: "root", title: "Other child" },
];

test("trees include non-running ancestors and siblings and total the window spend once", () => {
  const { trees } = buildFleet({
    to,
    quietMs: hour,
    roster: [{ id: "grandchild", title: "", host: "box", kind: "box" }],
    sessions,
    people: new Set(["root"]),
    usage: new Map([
      ["root", { usd: 2, priced: 2, unpriced: 0 }],
      ["grandchild", { usd: 3, priced: 1, unpriced: 4 }],
    ]),
  });
  expect(
    trees.map(({ root, descendants, running, usage }) => [root.id, descendants, running, usage])
  ).toEqual([["root", 3, 1, { usd: 5, priced: 3, unpriced: 4 }]]);
  expect(trees[0]?.root.children.map(({ id }) => id)).toEqual(["child", "sibling"]);
  expect(trees[0]?.root.children[0]?.children[0]?.id).toBe("grandchild");
});

test("a missing parent stays a parent; only known historical activity is flagged", () => {
  const { rows, quietCount } = buildFleet({
    to,
    quietMs: hour,
    roster: [
      { id: "child", title: "", host: "box", kind: "box" },
      { id: "no-record", title: "", host: "box", kind: "box" },
      { id: "exactly", title: "", host: "box", kind: "box" },
      { id: "fan", title: "", host: "fan", kind: "pod", fan: true },
    ],
    sessions: [{ id: "child", parentId: "missing", title: "Child" }],
    people: new Set(["child", "fan"]),
    imports: new Map([["box", { at: to, covered: new Set(["child", "exactly"]) }]]),
    activity: new Map([
      ["child", { at: to - hour - 1, label: "Model response" }],
      ["exactly", { at: to - hour, label: "Model response" }],
    ]),
  });
  const get = (id: string) => rows.find((row) => row.id === id);
  expect(get("child")?.starter).toEqual({ kind: "parent", id: "missing", title: null });
  expect(get("no-record")?.quiet).toBe(false);
  expect(get("exactly")?.activityCoverage).toBe("current");
  expect(get("fan")?.starter).toEqual({ kind: "unknown" });
  expect(quietCount).toBe(1);
});

test("silence is measured before the host frontier only for sessions covered by its import", () => {
  const frontier = 8 * hour;
  const { rows, quietCount } = buildFleet({
    to,
    quietMs: hour,
    roster: [
      { id: "at-frontier", title: "", host: "box", kind: "box" },
      { id: "old-copy", title: "", host: "box", kind: "box" },
      { id: "recorded-gap", title: "", host: "box", kind: "box" },
      { id: "newer-local", title: "", host: "box", kind: "box" },
      { id: "other-host", title: "", host: "pod", kind: "pod" },
    ],
    sessions: [],
    people: new Set(["at-frontier"]),
    activity: new Map([
      ["at-frontier", { at: frontier - 1, label: "Model response" }],
      ["old-copy", { at: frontier - 2 * hour, label: "Model response" }],
      ["recorded-gap", { at: frontier - 2 * hour, label: "Model response" }],
      ["newer-local", { at: frontier - 2 * hour, label: "Model response" }],
      ["other-host", { at: frontier - 2 * hour, label: "Model response" }],
    ]),
    imports: new Map([
      ["box", { at: frontier, covered: new Set(["at-frontier", "recorded-gap", "newer-local"]) }],
    ]),
    newerLocalFiles: new Set(["newer-local"]),
  });
  expect(rows.map(({ quiet, activityCoverage }) => [quiet, activityCoverage])).toEqual([
    [false, "near-import"],
    [false, "unknown"],
    [true, "quiet"],
    [false, "unimported"],
    [false, "unknown"],
  ]);
  expect(rows[0]?.starter).toEqual({ kind: "typed" });
  expect(quietCount).toBe(1);
});

test("a pod can use its own stored session clock, but not a prior incarnation or another source", () => {
  const { rows } = buildFleet({
    to,
    quietMs: hour,
    roster: ["matched", "older", "different"].map((id) => ({
      id,
      title: "",
      host: "pod",
      kind: "pod",
    })),
    sessions: [],
    people: new Set(),
    podRecords: new Map(
      ["matched", "older", "different"].map((id) => [
        id,
        { at: to, startedAt: to - 3 * hour, sourceHost: "loader" },
      ])
    ),
    activity: new Map([
      ["matched", { at: to - 2 * hour, label: "Model response", host: "loader" }],
      ["older", { at: to - 4 * hour, label: "Model response", host: "loader" }],
      ["different", { at: to - 2 * hour, label: "Model response", host: "other-loader" }],
    ]),
  });
  expect(rows.map((row) => row.activityCoverage)).toEqual(["quiet", "unknown", "unknown"]);
});
