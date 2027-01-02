import { expect, test } from "bun:test";

import { ApiError } from "../../api/client";
import type { ConversationNode, ConversationPage } from "./conversation-wire";
import {
  CHILD_ISSUES,
  EARLIER_COMMENTS,
  type GraphPages,
  type GraphQuery,
  graphNodesOf,
  placesLeft,
  readGraph,
} from "./graph-pages";
import { conversationPage, KEY, treeNode } from "./tree-fixtures";

const ROOT = treeNode({
  child_count: 3,
  children_cursor: "root-2",
  id: KEY,
  kind: "issue",
  text: "",
});

const post = (id: string, more: Partial<ConversationNode> = {}, parent = ROOT) =>
  treeNode({ id, kind: "comment", text: id, ...more }, parent);

const WIDE = post("wide", { child_count: 3, children_cursor: "wide-2" });

const CHILD = treeNode({ id: "CORE-2", kind: "issue", text: "A child" }, ROOT);

type Answers = Readonly<Record<string, ConversationPage>>;

const PAGES: Answers = {
  "": conversationPage([ROOT, post("one"), WIDE, post("under-1", {}, WIDE)], {
    comments_before: "before-1",
    cursor: "root-2",
    remaining: 1,
  }),
  "branch=late": conversationPage([post("late")]),
  "branch=old": conversationPage([post("old")]),
  "branch=under-3": conversationPage([post("under-3", {}, WIDE)]),
  "branch=wide&cursor=wide-2": conversationPage(
    [post("under-2", {}, WIDE), post("under-3", {}, WIDE)],
    { cursor: null, remaining: 0 }
  ),
  "comments_before=before-1": conversationPage([ROOT, post("old")], { cursor: "old-2" }),
  "comments_before=before-1&cursor=old-2": conversationPage([post("older")]),
  "cursor=root-2": conversationPage([post("late")], { cursor: null, remaining: 0 }),
  "kind=issue": conversationPage([CHILD], { cursor: "issues-2", remaining: 4 }),
  "cursor=issues-2&kind=issue": conversationPage([
    treeNode({ id: "CORE-3", kind: "issue", text: "Another child" }, ROOT),
  ]),
};

function asText(asked: GraphQuery): string {
  return Object.entries(asked)
    .map(([name, value]) => `${name}=${value}`)
    .sort()
    .join("&");
}

interface Reads {
  readonly asked: string[];
  read(asked: GraphQuery): Promise<ConversationPage>;
}

function reads(answers: Answers = PAGES): Reads {
  const asked: string[] = [];
  return {
    asked,
    read: async (query) => {
      const text = asText(query);
      asked.push(text);
      const page = answers[text];
      if (page === undefined) throw new ApiError(404, { code: "NOT_FOUND" });
      return page;
    },
  };
}

function open(
  { read }: Reads,
  partial: {
    readonly kept?: GraphPages;
    readonly presses?: string[];
    readonly target?: string;
  } = {}
): Promise<GraphPages> {
  return readGraph({
    issueKey: KEY,
    kept: partial.kept,
    presses: partial.presses ?? [],
    read,
    target: partial.target ?? null,
  });
}

const ids = ({ pages }: GraphPages) => graphNodesOf(KEY, pages).map((node) => node.id);

const left = ({ pages }: GraphPages) =>
  Object.fromEntries([...placesLeft(KEY, pages)].map(([place, at]) => [place, at.left]));

test("the first read takes the tree and the child issues, without the issue itself, and names each place that has more", async () => {
  const server = reads();
  const graph = await open(server);
  expect(server.asked).toEqual(["", "kind=issue"]);
  expect(ids(graph)).toEqual(["one", "wide", "under-1", "CORE-2"]);
  expect(left(graph)).toEqual({
    [CHILD_ISSUES]: 4,
    [EARLIER_COMMENTS]: undefined,
    [KEY]: 1,
    wide: 2,
  });
});

test("where the server lists no requirement and no check, a post the conversation already draws counts as drawn and a statement does not, and a place whose posts are all drawn has no line", async () => {
  const { pages } = await open(reads());
  const wideLeft = (...drawnToo: readonly ConversationNode[]) =>
    placesLeft(KEY, pages, drawnToo).get("wide")?.left;
  const [second, third] = [post("under-2", {}, WIDE), post("under-3", {}, WIDE)];
  const statement = treeNode({ id: "r-1", kind: "requirement", text: "Keep it" }, WIDE);
  expect(wideLeft(second)).toBe(1);
  expect(wideLeft(post("under-1", {}, WIDE), statement)).toBe(2);
  expect(placesLeft(KEY, pages, [second, third]).has("wide")).toBe(false);
});

test("under the issue too, what the conversation already draws is taken off the number, but not a comment of an earlier window", async () => {
  const at = (id: string, hour: string) => post(id, { made_at: `2026-12-20T${hour}:00:00Z` });
  const first = conversationPage([ROOT, at("one", "09"), at("two", "10")], {
    comments_before: "before-1",
    cursor: "root-2",
    remaining: 3,
  });
  const { pages } = await open(reads({ ...PAGES, "": first }));
  const rootLeft = (...drawnToo: readonly ConversationNode[]) =>
    placesLeft(KEY, pages, drawnToo).get(KEY)?.left;
  expect(rootLeft(at("one", "09"))).toBe(3);
  expect(rootLeft(at("three", "11"), { ...at("four", "12"), parent: null })).toBe(1);
  expect(rootLeft(at("three", "11"), at("three", "11"))).toBe(2);
  expect(rootLeft(at("earlier", "08"))).toBe(3);
  expect(rootLeft({ ...at("three", "11"), state: "deleted" })).toBe(3);
  const later = ["11", "12", "13"].map((hour) => at(`at-${hour}`, hour));
  expect(placesLeft(KEY, pages, later).has(KEY)).toBe(false);
});

test("where the server lists requirements and checks, its numbers hold them, so one that the conversation draws counts as drawn", async () => {
  const statement = (id: string, parent: ConversationNode) =>
    treeNode({ id, kind: "requirement", text: id }, parent);
  const first = conversationPage(
    [ROOT, post("one"), WIDE, statement("r-1", WIDE), post("under-1", {}, WIDE)],
    { cursor: "root-2", remaining: 2 }
  );
  const { pages } = await open(reads({ ...PAGES, "": first }));
  const left = (...drawnToo: readonly ConversationNode[]) => {
    const places = placesLeft(KEY, pages, drawnToo);
    return [places.get("wide")?.left, places.get(KEY)?.left];
  };
  expect(left()).toEqual([1, 2]);
  expect(left(statement("r-1", WIDE))).toEqual([1, 2]);
  expect(left(statement("r-2", WIDE), statement("r-3", ROOT))).toEqual([undefined, 1]);
});

test("a press reads the next page of its own place alone, on the pages that are there, and the place goes when it has no more", async () => {
  const kept = await open(reads());
  const server = reads();
  const graph = await open(server, { kept, presses: ["wide"] });
  expect(server.asked).toEqual(["branch=wide&cursor=wide-2"]);
  expect(ids(graph)).toEqual(["one", "wide", "under-1", "CORE-2", "under-2", "under-3"]);
  expect(Object.keys(left(graph))).not.toContain("wide");

  const issues = reads();
  const further = await open(issues, { kept: graph, presses: ["wide", CHILD_ISSUES] });
  expect(issues.asked).toEqual(["cursor=issues-2&kind=issue"]);
  expect(ids(further).at(-1)).toBe("CORE-3");
  expect(Object.keys(left(further))).not.toContain(CHILD_ISSUES);
});

test("a press for earlier comments reads their whole window", async () => {
  const kept = await open(reads());
  const server = reads();
  const graph = await open(server, { kept, presses: [EARLIER_COMMENTS] });
  expect(server.asked).toEqual([
    "comments_before=before-1",
    "comments_before=before-1&cursor=old-2",
  ]);
  expect(ids(graph)).toEqual(expect.arrayContaining(["old", "older"]));
  expect(Object.keys(left(graph))).not.toContain(EARLIER_COMMENTS);
});

test("a read from the start takes every page the reader opened again", async () => {
  const server = reads();
  const graph = await open(server, { presses: ["wide", KEY] });
  expect(server.asked).toEqual(["", "kind=issue", "branch=wide&cursor=wide-2", "cursor=root-2"]);
  expect(graph.pageParams).toEqual(["wide", KEY]);
  expect(ids(graph)).toEqual(expect.arrayContaining(["under-3", "late"]));
});

test("a node of an address is looked for page by page until it is there", async () => {
  const presses: string[] = [];
  const graph = await open(reads(), { presses, target: "under-3" });
  expect(ids(graph)).toContain("under-3");
  expect(graph.absent).toBeNull();
  expect(presses).toEqual(graph.pageParams as string[]);
});

test("an address of a node the graph does not hold reads no further page, and the answer names it", async () => {
  const server = reads();
  const graph = await open(server, { target: "nobody" });
  expect(server.asked).toEqual(["", "kind=issue", "branch=nobody"]);
  expect(graph.absent).toBe("nobody");
  expect(ids(graph)).toContain("one");
});

test("a child issue of an address is looked for in the child issues alone", async () => {
  const server = reads();
  const graph = await open(server, { target: "CORE-3" });
  expect(server.asked).toEqual(["", "kind=issue", "cursor=issues-2&kind=issue"]);
  expect(graph.absent).toBeNull();
  const none = await open(reads(), { target: "CORE-99" });
  expect(none.absent).toBe("CORE-99");
});

test("a place the server no longer knows starts the read over, with the same pages opened", async () => {
  const kept = await open(reads());
  const server = reads();
  let refused = false;
  const graph = await readGraph({
    issueKey: KEY,
    kept,
    presses: ["wide"],
    read: (asked) => {
      if (!refused) {
        refused = true;
        return Promise.reject(new ApiError(400, { code: "INVALID_QUERY" }));
      }
      return server.read(asked);
    },
    target: null,
  });
  expect(server.asked).toEqual(["", "kind=issue", "branch=wide&cursor=wide-2"]);
  expect(ids(graph)).toContain("under-3");
});
