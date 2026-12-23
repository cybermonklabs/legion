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
    activity: new Map([
      ["child", { at: to - hour - 1, label: "Model response" }],
      ["exactly", { at: to - hour, label: "Model response" }],
    ]),
  });
  const get = (id: string) => rows.find((row) => row.id === id);
  expect(get("child")?.starter).toEqual({ kind: "parent", id: "missing", title: null });
  expect(get("no-record")?.quiet).toBe(false);
  expect(get("exactly")?.quiet).toBe(false);
  expect(get("fan")?.starter).toEqual({ kind: "unknown" });
  expect(quietCount).toBe(1);
});
