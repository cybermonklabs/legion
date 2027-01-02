import { expect, test } from "bun:test";

import { assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { CHILD_ISSUES, EARLIER_COMMENTS, type GraphPlace } from "./graph-pages";
import { askInDocument, askOfBlock, GRAPH_LOOK, graphLines, graphNodes } from "./graph-rows";
import { KEY, sampleAsks, treeNode } from "./tree-fixtures";
import { drawnItems } from "./tree-lines";
import { kindWord } from "./tree-words";
import { crumbWords, zoomedItems } from "./tree-zoom";

const ROOT = treeNode({ id: KEY, kind: "issue", text: "" });
const EARLY = treeNode(
  { id: "early", kind: "comment", made_at: "2026-12-20T09:00:00Z", text: "Early" },
  ROOT
);
const LATE = treeNode(
  { id: "late", kind: "ask", made_at: "2026-12-20T12:00:00Z", text: "Late?" },
  ROOT
);
const REPLY = treeNode({ id: "reply", kind: "comment", text: "Reply" }, EARLY);
const TASK = treeNode(
  { id: `${KEY}/plan#b-1`, kind: "block", supertag: "plan_task", text: "Build it" },
  ROOT
);
const CHILD = treeNode({ id: "CORE-2", kind: "issue", text: "A child" }, ROOT);

const NODES = [CHILD, TASK, LATE, REPLY, EARLY];

function graph() {
  return assembleTree(graphNodes(KEY, NODES, [], undefined), GRAPH_LOOK);
}

const placed = (...places: readonly string[]): ReadonlyMap<string, GraphPlace> =>
  new Map(places.map((place) => [place, { asks: {}, left: 2 }]));

function linesOf(places: ReadonlyMap<string, GraphPlace>, folded = new Set<string>()) {
  const tree = graph();
  return graphLines(KEY, tree, drawnItems(tree, [], folded), places, folded, false).map((line) =>
    "item" in line ? line.item.id : `${line.more.place} at ${line.more.depth}`
  );
}

test("the posts and questions under the issue stand in the order they were made, then its other nodes, then its child issues", () => {
  const tree = graph();
  expect(tree.order).toEqual([
    "graph/comment/early",
    "graph/comment/reply",
    "graph/ask/late",
    `graph/block/${TASK.id}`,
    "graph/issue/CORE-2",
  ]);
  expect(tree.rows.get("graph/comment/reply")?.parent).toBe("graph/comment/early");
});

test("a node that both reads hold is drawn once, where the conversation stands it and as the conversation gives it", () => {
  const requirement = treeNode(
    { id: "r-1", kind: "requirement", state: "settled", text: "Keep each write" },
    EARLY
  );
  const check = treeNode(
    {
      id: "k-1",
      kind: "check",
      serves: ["dispatch://requirement/r-1"],
      state: "proposed",
      text: "Two writes read back",
    },
    requirement
  );
  const placedLate = { ...LATE, parent: REPLY.parent, state: "settled" as const };
  const between = treeNode(
    { id: "between", kind: "comment", made_at: "2026-12-20T09:30:00Z", text: "Between" },
    ROOT
  );
  const nodes = graphNodes(
    KEY,
    [...NODES, between],
    [EARLY, requirement, check, placedLate],
    undefined
  );
  const drawn = nodes.map((node) => node.id);
  expect(drawn).toHaveLength(new Set(drawn).size);
  const tree = assembleTree(nodes, GRAPH_LOOK);
  expect(tree.order).toEqual([
    "graph/comment/early",
    "graph/requirement/r-1",
    "graph/check/k-1",
    "graph/comment/reply",
    "graph/ask/late",
    "graph/comment/between",
    `graph/block/${TASK.id}`,
    "graph/issue/CORE-2",
  ]);
  expect(tree.rows.get("graph/ask/late")).toMatchObject({
    node: { state: "settled" },
    parent: "graph/comment/early",
  });
  expect(tree.rows.get("graph/check/k-1")?.node.serves).toEqual(["dispatch://requirement/r-1"]);
});

test("a question written in a document is drawn as the question alone, with what stands in its block under it, and its address leads to its block", () => {
  const artifact_id = "a-spec";
  const block = (block_id: string, supertag: string, parent: ConversationNode) =>
    treeNode(
      {
        block_id,
        document: { artifact_id, position: 1, slug: "spec" },
        id: `${KEY}/spec#${block_id}`,
        kind: "block",
        supertag,
        text: `:::${supertag}{#${block_id}}\nWhich disk holds the log?\n:::`,
      },
      parent
    );
  const written = block("q-disk", "ask", ROOT);
  const reading = block("g-one", "reading", written);
  const question = treeNode(
    {
      id: "a-disk",
      kind: "ask",
      made_at: "2026-12-20T11:30:00Z",
      text: "Which disk holds the log?",
    },
    ROOT
  );
  const asks = sampleAsks([question]).map((ask) => ({
    ...ask,
    block_artifact: { id: artifact_id, primary: true, slug: "spec" },
    block_id: "q-disk",
  }));
  const orderOf = (
    nodes: readonly ConversationNode[],
    held: readonly ConversationNode[],
    known: typeof asks | undefined
  ) => assembleTree(graphNodes(KEY, nodes, held, known), GRAPH_LOOK).order;
  const drawn = [
    "graph/comment/early",
    "graph/ask/a-disk",
    `graph/block/${reading.id}`,
    "graph/ask/late",
  ];
  expect(orderOf([EARLY, LATE, written, reading], [], asks)).toEqual(drawn);
  expect(orderOf([EARLY, LATE, written, reading, question], [], asks)).toEqual(drawn);
  expect(orderOf([EARLY, LATE, written, reading], [question], asks)).toEqual(drawn);
  expect(orderOf([written, reading], [], undefined)).toEqual([
    `graph/block/${written.id}`,
    `graph/block/${reading.id}`,
  ]);
  expect(askInDocument(KEY, asks, "a-disk")).toBe(written.id);
  expect(askInDocument(KEY, asks, "late")).toBe("late");
  expect(askInDocument(KEY, undefined, "a-disk")).toBe("a-disk");
  expect(askOfBlock(KEY, asks, written.id)).toBe("a-disk");
  expect(askOfBlock(KEY, asks, reading.id)).toBe(reading.id);
  expect(askOfBlock(KEY, undefined, written.id)).toBe(written.id);

  const tree = assembleTree(graphNodes(KEY, [written, reading], [], asks), GRAPH_LOOK);
  const items = drawnItems(tree, [], new Set());
  const lines = graphLines(KEY, tree, items, placed(written.id), new Set(), false);
  expect(lines.map((line) => ("item" in line ? line.item.id : line.more.place))).toEqual([
    "graph/ask/a-disk",
    `graph/block/${reading.id}`,
    written.id,
  ]);
});

test("a question written inside another block of a document stands under that block, whichever read gives it first, and keeps its place in the document", () => {
  const document = { artifact_id: "a-spec", position: 1, slug: "spec" };
  const callout = treeNode(
    {
      block_id: "n-one",
      document,
      id: `${KEY}/spec#n-one`,
      kind: "block",
      supertag: "callout",
      text: "Disks",
    },
    ROOT
  );
  const written = treeNode(
    {
      block_id: "q-disk",
      document,
      id: `${KEY}/spec#q-disk`,
      kind: "block",
      supertag: "ask",
      text: "Which disk?",
    },
    callout
  );
  const question = treeNode({ id: "a-disk", kind: "ask", text: "Which disk?" }, ROOT);
  const asks = sampleAsks([question]).map((ask) => ({
    ...ask,
    block_artifact: { id: "a-spec", primary: true, slug: "spec" },
    block_id: "q-disk",
  }));
  for (const [nodes, held] of [
    [[question, callout, written], []],
    [[callout, written], [question]],
    [[question, callout, written], [question]],
  ] as const) {
    const tree = assembleTree(graphNodes(KEY, nodes, held, asks), GRAPH_LOOK);
    const row = tree.rows.get("graph/ask/a-disk");
    expect(tree.order).toEqual([`graph/block/${callout.id}`, "graph/ask/a-disk"]);
    expect(row?.parent).toBe(`graph/block/${callout.id}`);
    expect(row?.node).toMatchObject({ block_id: "q-disk", document: { slug: "spec" } });
  }
});

test("the way back names a block by its words, not by the line that opens it", () => {
  const block = treeNode(
    {
      id: `${KEY}/spec#r-order`,
      kind: "block",
      supertag: "requirement",
      text: ":::requirement{#r-order}\nA read sees each write.\n:::",
    },
    ROOT
  );
  expect(crumbWords(assembleTree([block], GRAPH_LOOK), `graph/block/${block.id}`)).toBe(
    "A read sees each write."
  );
});

test("a post the conversation does not hold stands by its time among the ones it holds, whose own order stays", () => {
  const at = (id: string, hour: string) =>
    treeNode({ id, kind: "comment", made_at: `2026-12-20T${hour}:00:00Z`, text: id }, ROOT);
  const [second, first, between, last] = [
    at("second", "11"),
    at("first", "08"),
    at("between", "10"),
    at("last", "12"),
  ];
  const order = (held: readonly ConversationNode[]) =>
    graphNodes(KEY, [last, between, first, second], held, undefined).map((node) => node.id);
  expect(order([first, second])).toEqual(["first", "between", "second", "last"]);
  expect(order([second, first])).toEqual(["between", "second", "first", "last"]);
});

test("a child issue reads as its reference and its title, whose signs draw as the reader wrote them", () => {
  const child = { key: "CORE-2", title: "Keep *every* write" } as ConversationNode["child"];
  const [node] = graphNodes(
    KEY,
    [{ ...CHILD, ...(child === undefined ? {} : { child }) }],
    [],
    undefined
  );
  expect(node?.text).toBe("dispatch://CORE-2 Keep \\*every\\* write");
  expect(graphNodes(KEY, [CHILD], [], undefined)[0]?.text).toBe("dispatch://CORE-2");
});

test("a node has the sign of its kind and the word that Conversation gives it, and a kind the page does not know is named by its own words", () => {
  const words = (supertag: string) => {
    const node = treeNode({ id: supertag, kind: "block", supertag, text: "Words" }, ROOT);
    const [row] = assembleTree([node], GRAPH_LOOK).rows.values();
    if (row === undefined) throw new Error(`${supertag} has no row`);
    return [kindWord(row), row.sign?.glyph];
  };
  const [requirement, constraint, unknown] = ["requirement", "constraint", "lens_kind"].map(words);
  expect(requirement?.[0]).toBe("requirement");
  expect(constraint).toEqual(["constraint", requirement?.[1]]);
  expect(unknown?.[0]).toBe("lens kind");
  expect(unknown?.[1]).toBeString();
  const asked = graph().rows.get("graph/ask/late");
  expect(asked === undefined ? undefined : kindWord(asked)).toBe("question");
  const post = graph().rows.get("graph/comment/early");
  expect(post?.sign).toBeUndefined();
});

test("each place with more has its line after its last row, one step under the row it belongs to", () => {
  expect(linesOf(placed(EARLIER_COMMENTS, EARLY.id, KEY, CHILD_ISSUES))).toEqual([
    `${EARLIER_COMMENTS} at 0`,
    "graph/comment/early",
    "graph/comment/reply",
    `${EARLY.id} at 1`,
    "graph/ask/late",
    `graph/block/${TASK.id}`,
    `${KEY} at 0`,
    "graph/issue/CORE-2",
    `${CHILD_ISSUES} at 0`,
  ]);
});

test("a folded row hides its line, and a zoom leaves only the lines under the row", () => {
  expect(linesOf(placed(EARLY.id), new Set(["graph/comment/early"]))).toEqual([
    "graph/comment/early",
    "graph/ask/late",
    `graph/block/${TASK.id}`,
    "graph/issue/CORE-2",
  ]);
  const tree = graph();
  const items = zoomedItems(drawnItems(tree, [], new Set()), "graph/comment/early");
  const places = placed(EARLIER_COMMENTS, EARLY.id, KEY, CHILD_ISSUES);
  const lines = graphLines(KEY, tree, items, places, new Set(), true);
  expect(lines.map((line) => ("item" in line ? line.item.id : line.more.place))).toEqual([
    "graph/comment/early",
    "graph/comment/reply",
    EARLY.id,
  ]);
});
