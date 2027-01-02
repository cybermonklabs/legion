import { expect, test } from "bun:test";
import { assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { AGENT, KEY, READER, treeNode } from "./tree-fixtures";
import type { MoveWay } from "./tree-move-places";
import { blockMoves, reachStep, rowsTaken, topRows } from "./tree-several";

const post = (id: string, parent: ConversationNode | null = null, by = READER) =>
  treeNode({ author: [by], id, kind: "comment", text: id }, parent);

const at = (id: string) => `dispatch://${KEY}/comment/${id}`;
const ISSUE = `dispatch://${KEY}`;

const ground = (nodes: readonly ConversationNode[]) => ({
  issueKey: KEY,
  mayWrite: true,
  reader: READER.id,
  tree: assembleTree(nodes),
  zoom: null,
});

const movesOf = (nodes: readonly ConversationNode[], ids: readonly string[], way: MoveWay) => {
  const given = ground(nodes);
  const rows = ids.map((id) => {
    const row = given.tree.rows.get(`comment/${id}`) ?? given.tree.rows.get(id);
    if (row === undefined) throw new Error(`no row ${id}`);
    return row;
  });
  return blockMoves(given, rows, way);
};

const SHOWN = ["a", "b", "c", "d"];

test("Shift+Down takes in the next drawn row and Shift+Up gives it back; from the first row Shift+Up takes in the row above; the ends stop it", () => {
  expect(reachStep(SHOWN, "b", null, 1)).toBe("c");
  expect(reachStep(SHOWN, "b", "c", 1)).toBe("d");
  expect(reachStep(SHOWN, "b", "d", 1)).toBe("d");
  expect(reachStep(SHOWN, "b", "d", -1)).toBe("c");
  expect(reachStep(SHOWN, "b", "c", -1)).toBeNull();
  expect(reachStep(SHOWN, "b", null, -1)).toBe("a");
  expect(reachStep(SHOWN, "b", "a", -1)).toBe("a");
  expect(reachStep(SHOWN, "b", "a", 1)).toBeNull();
  expect(reachStep(SHOWN, "gone", null, 1)).toBeNull();
});

test("the taken rows run from the first row to the other end in the drawn order; with no other end, or one no longer drawn, the first row alone", () => {
  expect(rowsTaken(SHOWN, "b", null)).toEqual(["b"]);
  expect(rowsTaken(SHOWN, "b", "d")).toEqual(["b", "c", "d"]);
  expect(rowsTaken(SHOWN, "c", "a")).toEqual(["a", "b", "c"]);
  expect(rowsTaken(SHOWN, "b", "gone")).toEqual(["b"]);
  expect(rowsTaken(SHOWN, null, "c")).toEqual([]);
});

test("a taken row under another taken row goes with it: only the rows no taken row stands over act", () => {
  const top = post("top");
  const under = post("under", top);
  const deeper = post("deeper", under);
  const tree = assembleTree([top, under, deeper, post("next")]);
  expect(topRows(tree, ["comment/top", "comment/under", "comment/deeper", "comment/next"])).toEqual(
    ["comment/top", "comment/next"]
  );
  expect(topRows(tree, ["comment/under", "comment/deeper"])).toEqual(["comment/under"]);
});

test("Up puts the rows together above the row above them, first row first, and each goes back where it stood", () => {
  const nodes = ["p1", "p2", "p3", "p4"].map((id) => post(id));
  expect(movesOf(nodes, ["p2", "p3"], "up")).toEqual([
    {
      address: at("p2"),
      back: { after: at("p1"), under: ISSUE },
      to: { after: ISSUE, under: ISSUE },
    },
    {
      address: at("p3"),
      back: { after: at("p2"), under: ISSUE },
      to: { after: at("p2"), under: ISSUE },
    },
  ]);
  expect(movesOf(nodes, ["p1", "p2"], "up")).toBeUndefined();
});

test("Down puts the rows together below the row below them", () => {
  const nodes = ["p1", "p2", "p3", "p4"].map((id) => post(id));
  expect(movesOf(nodes, ["p1", "p2"], "down")).toEqual([
    {
      address: at("p1"),
      back: { after: ISSUE, under: ISSUE },
      to: { after: at("p3"), under: ISSUE },
    },
    {
      address: at("p2"),
      back: { after: at("p1"), under: ISSUE },
      to: { after: at("p1"), under: ISSUE },
    },
  ]);
  expect(movesOf(nodes, ["p3", "p4"], "down")).toBeUndefined();
});

test("Tab puts the rows together last under the row above the first of them, and Shift+Tab puts them together after their parent", () => {
  const p1 = post("p1");
  const kept = post("kept", p1);
  const nodes = [p1, kept, post("p2"), post("p3")];
  expect(movesOf(nodes, ["p2", "p3"], "indent")).toEqual([
    {
      address: at("p2"),
      back: { after: at("p1"), under: ISSUE },
      to: { after: at("kept"), under: at("p1") },
    },
    {
      address: at("p3"),
      back: { after: at("p2"), under: ISSUE },
      to: { after: at("p2"), under: at("p1") },
    },
  ]);
  const top = post("top");
  const out = [top, post("c1", top), post("c2", top), post("after")];
  expect(movesOf(out, ["c1", "c2"], "outdent")).toEqual([
    {
      address: at("c1"),
      back: { after: at("top"), under: at("top") },
      to: { after: at("top"), under: ISSUE },
    },
    {
      address: at("c2"),
      back: { after: at("c1"), under: at("top") },
      to: { after: at("c1"), under: ISSUE },
    },
  ]);
  expect(movesOf(nodes, ["p1", "p2"], "indent")).toBeUndefined();
  expect(movesOf(nodes, ["p2", "p3"], "outdent")).toBeUndefined();
});

test("if one of the rows may not take the act, none does: another person's row, rows that are not beside each other, rows under two parents", () => {
  const top = post("top");
  const theirs = [post("p1"), post("p2"), post("p3", null, AGENT), post("p4")];
  expect(movesOf(theirs, ["p2", "p3"], "up")).toBeUndefined();
  expect(movesOf(theirs, ["p1", "p2"], "down")).toBeDefined();
  const apart = ["p1", "p2", "p3", "p4"].map((id) => post(id));
  expect(movesOf(apart, ["p2", "p4"], "up")).toBeUndefined();
  const two = [top, post("c1", top), post("p2"), post("p3")];
  expect(movesOf(two, ["c1", "p2"], "down")).toBeUndefined();
  expect(movesOf(two, [], "down")).toBeUndefined();
});

test("under a requirement the rows step together only when all are checks or none is", () => {
  const rule = treeNode({
    id: "r",
    kind: "requirement",
    revision: "4",
    state: "proposed",
    text: "R",
  });
  const check = (id: string) =>
    treeNode(
      {
        id,
        kind: "check",
        revision: "5",
        serves: ["dispatch://requirement/r"],
        state: "proposed",
        text: id,
      },
      rule
    );
  const nodes = [rule, check("c1"), check("c2"), check("c3"), post("p1", rule), post("p2", rule)];
  expect(movesOf(nodes, ["check/c1", "check/c2"], "down")).toEqual([
    {
      address: "dispatch://check/c1",
      back: { after: "dispatch://requirement/r", under: "dispatch://requirement/r" },
      to: { after: "dispatch://check/c3", under: "dispatch://requirement/r" },
    },
    {
      address: "dispatch://check/c2",
      back: { after: "dispatch://check/c1", under: "dispatch://requirement/r" },
      to: { after: "dispatch://check/c1", under: "dispatch://requirement/r" },
    },
  ]);
  expect(movesOf(nodes, ["check/c3", "p1"], "up")).toBeUndefined();
  expect(movesOf(nodes, ["check/c2", "check/c3"], "down")).toBeUndefined();
});
