import { beforeAll, expect, test } from "bun:test";

import { graphNode } from "../../../__tests__/graph-fixture";
import type { DisplayTree, GraphEdge, GraphReferences, ReferenceTarget } from "../../../api/types";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { buildDispatchReference } from "../../refs/routes";
import type { LineNames } from "../one-line";
import { NODE_REFERENCES_WORDS } from "../page-words";
import { nodeLineOf } from "../projection-fixture";
import { issueItemWords, referenceRows } from "./references-list";
import {
  blockTarget,
  type ServingTask,
  servingTask,
  statementsReaching,
} from "./serving-task-fixture";

const AT = "2026-11-15T10:00:00Z";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const NO_WORDS: ReadonlyMap<string, string> = new Map();

const NO_TARGETS: readonly ReferenceTarget[] = [];

const NO_KNOWN: LineNames = {
  ambiguous: new Set(),
  author: (actor) => actor?.id ?? "",
  cited: new Map(),
  deleted: new Map(),
  edited: new Set<string>(),
  issue: "LAY-2",
  issues: [],
  lines: new Map(),
  names: new Map<string, string>(),
  unread: new Set(),
};

function run(text: string, ...marks: DisplayTree[]): DisplayTree {
  return marks.length === 0 ? { text, type: "text" } : { marks, text, type: "text" };
}

function reading(...paragraphs: (string | readonly DisplayTree[])[]): DisplayTree {
  return {
    content: paragraphs.map((runs) => ({
      content: typeof runs === "string" ? [run(runs)] : runs,
      type: "paragraph",
    })),
    type: "doc",
  };
}

function commentWords(
  comments: Readonly<Record<string, DisplayTree>>
): ReadonlyMap<string, string> {
  return issueItemWords({
    asks: undefined,
    comments: Object.entries(comments).map(([id, tree]) => ({ body_tree: tree, id })),
    messages: undefined,
  });
}

function taskRows(tasks: readonly ServingTask[], known: LineNames = NO_KNOWN) {
  return referenceRows(
    NO_WORDS,
    tasks.map((task) => task.edge),
    tasks.map((task) => task.target),
    known,
    "LAY-2"
  );
}

type ReadEdge = NonNullable<GraphReferences["edges"]>[number];

function edge(fields: {
  at?: string;
  excerpt?: string;
  id: string;
  issueKey?: string;
  kind: GraphEdge["kind"];
  nodeKind: GraphEdge["node"]["kind"];
  parent?: NonNullable<GraphEdge["node"]["parent"]>;
  project?: string;
  reading?: DisplayTree;
  ref?: string;
  text?: string;
}): ReadEdge {
  return {
    created_at: fields.at ?? AT,
    direction: "in",
    ...(fields.excerpt === undefined
      ? {}
      : {
          excerpt: {
            text: fields.excerpt,
            ...(fields.reading === undefined ? {} : { text_tree: fields.reading }),
          },
        }),
    kind: fields.kind,
    node: graphNode({
      id: fields.id,
      ...(fields.issueKey === undefined ? {} : { issue_key: fields.issueKey }),
      kind: fields.nodeKind,
      ...(fields.parent === undefined ? {} : { parent: fields.parent }),
      ...(fields.project === undefined ? {} : { project: fields.project }),
      ...(fields.ref === undefined ? {} : { ref: fields.ref }),
      ...(fields.text === undefined ? {} : { text: fields.text }),
    }),
    source_seq: null,
  };
}

test("one row per citing node, in the order the read answers them", () => {
  const words = commentWords({ "c-1": reading("Thread 1 opens here.") });
  const rows = referenceRows(
    words,
    [
      edge({
        excerpt: "Thread 1 opens here.",
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: "dispatch://LAY-2/comment/c-1",
      }),
      edge({
        excerpt: "Check 1 of the redesign.",
        id: "v-1",
        kind: "serves",
        nodeKind: "block",
        ref: "dispatch://LAY-2/artifact/verification-md#b-c1",
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows.map((row) => row.key)).toEqual(["comment:c-1", "block:v-1"]);
  expect(rows.map((row) => row.words)).toEqual(["Thread 1 opens here.", ""]);
  expect(rows.map((row) => row.ref)).toEqual([
    "dispatch://LAY-2/comment/c-1",
    "dispatch://LAY-2/artifact/verification-md#b-c1",
  ]);
});

test("a node that cites the row twice is one row", () => {
  const words = commentWords({ "c-1": reading("It names it here.", "And again here.") });
  const rows = referenceRows(
    words,
    [
      edge({
        excerpt: "It names it here.",
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: "dispatch://LAY-2/comment/c-1",
      }),
      edge({
        excerpt: "And again here.",
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: "dispatch://LAY-2/comment/c-1",
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows).toHaveLength(1);
  expect(rows[0]?.words).toBe("It names it here. And again here.");
});

test("a tuple of the model names the row over a mention, and keeps the mention's place", () => {
  const rows = referenceRows(
    NO_WORDS,
    [
      edge({
        excerpt: "Task 8 of the redesign.",
        id: "p-8",
        kind: "mentions",
        nodeKind: "block",
        ref: "dispatch://LAY-2/artifact/plan-md#b-t8",
      }),
      edge({
        excerpt: "Thread 1 opens here.",
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: "dispatch://LAY-2/comment/c-1",
      }),
      edge({
        excerpt: "Task 8 of the redesign.",
        id: "p-8",
        kind: "needs",
        nodeKind: "block",
        ref: "dispatch://LAY-2/artifact/plan-md#b-t8",
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows.map((row) => `${row.key} ${row.kind}`)).toEqual([
    "block:p-8 needs",
    "comment:c-1 mentions",
  ]);
});

test("an issue that needs the row reads as blocked by it under either name of the link", () => {
  const needed = (kind: GraphEdge["kind"]) =>
    referenceRows(
      NO_WORDS,
      [edge({ id: "LAY-3", kind, nodeKind: "issue", ref: "dispatch://LAY-3" })],
      NO_TARGETS,
      NO_KNOWN,
      undefined
    );
  expect(needed("needs").map((row) => row.kind)).toEqual(["blocked_by"]);
  expect(needed("needs")).toEqual(needed("blocked_by"));
});

test("a node outside this issue's items carries no line of the read's text", () => {
  const words = commentWords({ "c-1": reading("Thread 1 opens here.") });
  const rows = referenceRows(
    words,
    [
      edge({
        id: "LAY-9",
        kind: "child_of",
        nodeKind: "issue",
        ref: "dispatch://LAY-9",
        text: "The rail becomes an icon rail.",
      }),
      edge({
        excerpt: "Check 1 of the redesign.",
        id: "v-1",
        kind: "serves",
        nodeKind: "block",
        ref: "dispatch://LAY-2/artifact/verification-md#b-c1",
        text: "Check 1 of the redesign.",
      }),
      edge({
        excerpt: "It cites the statement from another issue.",
        id: "c-9",
        issueKey: "LAY-9",
        kind: "mentions",
        nodeKind: "comment",
        ref: "dispatch://LAY-9/comment/c-9",
        text: "It cites the statement from another issue.",
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows.map((row) => [row.key, row.words])).toEqual([
    ["issue:LAY-9", ""],
    ["block:v-1", ""],
    ["comment:c-9", ""],
  ]);
});

test("a citing item of this issue is named by the words of its tree, never its stored source", () => {
  const stored = "**Bob** checks the [cited statement](dispatch://CORE-2/spec#b-r1)";
  const words = commentWords({
    "c-1": reading([
      run("Bob", { type: "strong" }),
      run(" checks the "),
      run("cited statement", { attrs: { href: "dispatch://CORE-2/spec#b-r1" }, type: "link" }),
    ]),
  });
  const rows = referenceRows(
    words,
    [
      edge({
        excerpt: stored,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: "dispatch://LAY-2/comment/c-1",
        text: stored,
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  const line = rows[0]?.words ?? "";
  expect(line).toBe("Bob checks the cited statement");
  expect(line).not.toContain("**");
  expect(line).not.toContain("dispatch://");
});

test("a citing item is named by all of its words, with no cut", () => {
  const paragraphs = [
    "It opens on one sentence.",
    "The rest of the block follows it, and runs on past the hundred characters one line of a node holds.",
  ];
  const words = commentWords({ "c-1": reading(...paragraphs) });
  const rows = referenceRows(
    words,
    [
      edge({
        excerpt: paragraphs.join("\n\n"),
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: "dispatch://LAY-2/comment/c-1",
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows[0]?.words).toBe(paragraphs.join(" "));
});

test("a citing item whose words cite a named node and one with no name draws all its words, the second by its kind's word", () => {
  const named = buildDispatchReference({ id: "c-2", key: "LAY-2", kind: "comment" });
  const unnamed = buildDispatchReference({ id: "a-3", key: "LAY-2", kind: "ask" });
  const text = `Compare ${named} with ${unnamed} before the review.`;
  const words = commentWords({ "c-1": reading(text) });
  const rows = referenceRows(
    words,
    [
      edge({
        excerpt: text,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: buildDispatchReference({ id: "c-1", key: "LAY-2", kind: "comment" }),
      }),
    ],
    NO_TARGETS,
    { ...NO_KNOWN, names: new Map([[named, "The rail follows the statement"]]) },
    undefined
  );
  const line = rows[0]?.words ?? "";
  expect(line).toBe(
    `Compare The rail follows the statement with ${NODE_REFERENCES_WORDS.kinds.ask} before the review.`
  );
  expect(line, "the row draws the unnamed question's address").not.toContain(unnamed);
  expect(line, "the row draws the unnamed question's id").not.toContain("a-3");
});

test("a citing item's words name a reference whose post its author edited with its edited mark, as the outline's row does", () => {
  const named = buildDispatchReference({ id: "c-2", key: "LAY-2", kind: "comment" });
  const text = `Compare ${named} before the review.`;
  const rows = referenceRows(
    commentWords({ "c-1": reading(text) }),
    [
      edge({
        excerpt: text,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: buildDispatchReference({ id: "c-1", key: "LAY-2", kind: "comment" }),
      }),
    ],
    NO_TARGETS,
    {
      ...NO_KNOWN,
      edited: new Set([named]),
      names: new Map([[named, "The rail follows the statement"]]),
    },
    "LAY-2"
  );
  expect(rows[0]?.words, "the row names the edited comment without its edited mark").toBe(
    "Compare The rail follows the statement · edited before the review."
  );
});

test("a citing node's words write an issue by its key alone, named or not, with no title", () => {
  const title = "The rail follows the statement";
  const known = { ...NO_KNOWN, names: new Map([["dispatch://LAY-7", title]]) };
  const text = "Compare dispatch://LAY-7, dispatch://LAY-7/plan, LAY-7 and dispatch://LAY-9 first.";
  const [item] = referenceRows(
    commentWords({ "c-1": reading(text) }),
    [
      edge({
        excerpt: text,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: buildDispatchReference({ id: "c-1", key: "LAY-2", kind: "comment" }),
      }),
    ],
    NO_TARGETS,
    known,
    "LAY-2"
  );
  const [block] = taskRows(
    [servingTask("t1", "Answer dispatch://LAY-7 and dispatch://LAY-9 first. Then draw the panel.")],
    known
  );
  expect(item?.words).toBe("Compare LAY-7, LAY-7, LAY-7 and LAY-9 first.");
  expect(block?.words).toBe("Answer LAY-7 and LAY-9 first.");
  for (const line of [item?.words ?? "", block?.words ?? ""]) {
    expect(line, "the row writes the issue's title").not.toContain(title);
    expect(line, "the row writes an address").not.toContain("dispatch://");
  }
});

test("a citing node's words write an unnamed issue's plan and verification tabs by its key alone, and its spec by the word for a document", () => {
  const text =
    "Compare dispatch://LAY-9/plan, dispatch://LAY-9/verification and dispatch://LAY-9/spec first.";
  const [item] = referenceRows(
    commentWords({ "c-1": reading(text) }),
    [
      edge({
        excerpt: text,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: buildDispatchReference({ id: "c-1", key: "LAY-2", kind: "comment" }),
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    "LAY-2"
  );
  const document = NODE_REFERENCES_WORDS.kinds.artifact;
  const words = item?.words ?? "";
  expect(words).toBe(`Compare LAY-9, LAY-9 and ${document} first.`);
  expect(words, "the row writes an address").not.toContain("dispatch://");
  expect(
    words.split(document).length - 1,
    "the row writes a plan or verification tab by the word for a document"
  ).toBe(1);
});

test("a citing item's words name a cited post's author as the page names an author, as the outline's row does", () => {
  const named = buildDispatchReference({ id: "c-2", key: "LAY-2", kind: "comment" });
  const planner = { id: "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d", kind: "session" };
  const text = `Compare ${named} before the review.`;
  const rows = referenceRows(
    commentWords({ "c-1": reading(text) }),
    [
      edge({
        excerpt: text,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: buildDispatchReference({ id: "c-1", key: "LAY-2", kind: "comment" }),
      }),
    ],
    NO_TARGETS,
    {
      ...NO_KNOWN,
      author: (actor) => (actor?.id === planner.id ? "Release planner" : ""),
      cited: new Map([[named, { author: planner }]]),
      names: new Map([[named, "LAY-2 · comment by session:7a8b9c0d…"]]),
    },
    "LAY-2"
  );
  expect(rows[0]?.words).toBe("Compare LAY-2 · comment by Release planner before the review.");
});

test("a citing item's words name a whole document and a block of one by their published names, never by a chip's line", () => {
  const document = "dispatch://LAY-2/artifact/plan-md";
  const block = "dispatch://LAY-2/spec#b-r2";
  const text = `Read ${document} and ${block} first.`;
  const rows = referenceRows(
    commentWords({ "c-1": reading(text) }),
    [
      edge({
        excerpt: text,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: buildDispatchReference({ id: "c-1", key: "LAY-2", kind: "comment" }),
      }),
    ],
    NO_TARGETS,
    {
      ...NO_KNOWN,
      lines: new Map([
        [document, "Plan"],
        [block, "R2. Addresses"],
      ]),
      names: new Map([
        [document, "plan.md"],
        [block, "Every address reads as a name"],
      ]),
    },
    "LAY-2"
  );
  expect(rows[0]?.words).toBe("Read plan.md and Every address reads as a name first.");
});

test("a citing item whose words cite a project document's question with no name draws it by the word for a question", () => {
  const unnamed = buildDispatchReference({
    item: { id: "a-4", kind: "ask" },
    kind: "document",
    project: "LAY",
    slug: "design",
  });
  const text = `Answer ${unnamed} before the review.`;
  const rows = referenceRows(
    commentWords({ "c-1": reading(text) }),
    [
      edge({
        excerpt: text,
        id: "c-1",
        kind: "mentions",
        nodeKind: "comment",
        ref: buildDispatchReference({ id: "c-1", key: "LAY-2", kind: "comment" }),
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows[0]?.words).toBe(`Answer ${NODE_REFERENCES_WORDS.kinds.ask} before the review.`);
});

test("a node the read carries no words and no address of is still one row", () => {
  const rows = referenceRows(
    NO_WORDS,
    [edge({ id: "s-1", kind: "mentions", nodeKind: "session" })],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows).toEqual([
    {
      at: AT,
      code: false,
      key: "session:s-1",
      kind: "mentions",
      nodeKind: "session",
      ref: undefined,
      source: undefined,
      words: "",
    },
  ]);
});

test("a block of a comment, a message or a question that mentions the row is that item, once", () => {
  const comment = { id: "c-1", kind: "comment", ref: "dispatch://LAY-2/comment/c-1" };
  const words = issueItemWords({
    asks: [{ id: "a-1", question_tree: reading("Which statement is this about?") }],
    comments: [{ body_tree: reading("It names the row here.", "And here again."), id: "c-1" }],
    messages: [
      {
        message: { body_tree: reading("The thread opens."), id: "m-1" },
        replies: [{ body_tree: reading("Its reply names the row."), id: "m-2" }],
      },
    ],
  });
  const rows = referenceRows(
    words,
    [
      edge({
        excerpt: "It names the row here.",
        id: "c-1#b1",
        kind: "mentions",
        nodeKind: "block",
        parent: comment,
        ref: "dispatch://LAY-2/comment/c-1#b1",
      }),
      edge({
        excerpt: "And here again.",
        id: "c-1#b2",
        kind: "mentions",
        nodeKind: "block",
        parent: comment,
        ref: "dispatch://LAY-2/comment/c-1#b2",
      }),
      edge({
        excerpt: "Which statement is this about?",
        id: "a-1#b1",
        kind: "mentions",
        nodeKind: "block",
        parent: { id: "a-1", kind: "ask", ref: "dispatch://LAY-2/ask/a-1" },
      }),
      edge({
        excerpt: "Its reply names the row.",
        id: "m-2#b1",
        kind: "mentions",
        nodeKind: "block",
        parent: { id: "m-2", kind: "message", ref: "dispatch://LAY-2/message/m-2" },
      }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows.map((row) => [row.key, row.nodeKind, row.ref, row.words])).toEqual([
    [
      "comment:c-1",
      "comment",
      "dispatch://LAY-2/comment/c-1",
      "It names the row here. And here again.",
    ],
    ["ask:a-1", "ask", "dispatch://LAY-2/ask/a-1", "Which statement is this about?"],
    ["message:m-2", "message", "dispatch://LAY-2/message/m-2", "Its reply names the row."],
  ]);
});

test("a block of a document is not read as an item", () => {
  const rows = referenceRows(
    NO_WORDS,
    [
      {
        ...edge({
          id: "v-1",
          kind: "serves",
          nodeKind: "block",
          ref: "dispatch://LAY-2/artifact/v#b-c1",
        }),
        node: {
          ...edge({ id: "v-1", kind: "serves", nodeKind: "block" }).node,
          document: "dispatch://LAY-2/artifact/v",
          parent: { id: "artifact-v", kind: "artifact" },
          ref: "dispatch://LAY-2/artifact/v#b-c1",
        },
      },
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows.map((row) => [row.key, row.nodeKind, row.ref])).toEqual([
    ["block:v-1", "block", "dispatch://LAY-2/artifact/v#b-c1"],
  ]);
});

test("a row carries where the citing node is from and when it referenced the row", () => {
  const rows = referenceRows(
    NO_WORDS,
    [
      edge({
        at: "2026-11-14T09:00:00Z",
        id: "c-9",
        issueKey: "LAY-9",
        kind: "mentions",
        nodeKind: "comment",
      }),
      edge({ id: "a-1", kind: "mentions", nodeKind: "artifact", project: "LAY" }),
    ],
    NO_TARGETS,
    NO_KNOWN,
    undefined
  );
  expect(rows.map((row) => [row.source, row.at])).toEqual([
    ["LAY-9", "2026-11-14T09:00:00Z"],
    ["LAY", AT],
  ]);
});

test("two tasks of one plan that serve the row each carry the first line of its own words", () => {
  const rows = taskRows([
    servingTask("t1", "Draw the history in Details. Each entry keeps its day."),
    servingTask("t2", "Read the history from the event log. It pages two hundred at a time."),
  ]);
  expect(
    rows.map((row) => [row.key, row.words]),
    "each task is not named by its own first line"
  ).toEqual([
    ["block:plan-md#t1", "Draw the history in Details."],
    ["block:plan-md#t2", "Read the history from the event log."],
  ]);
});

test("a task whose opening line is longer than the excerpt is named by its first line", () => {
  const task = servingTask(
    "t1",
    "Draw the history in Details. Each entry keeps its day.",
    undefined,
    statementsReaching("t1", 520)
  );
  expect(
    task.edge.excerpt?.text,
    "the excerpt holds the task's words, so the case proves nothing"
  ).not.toContain("Draw the history");
  const [row] = taskRows([task]);
  expect(
    row?.words,
    "the task whose opening line passes the excerpt is not named by its first line"
  ).toBe("Draw the history in Details.");
  expect(row?.code).toBe(false);
});

test("a task whose first sentence is longer than a row's line is named with the outline's ellipsis", () => {
  const sentence =
    "Read the history from the event log one page of two hundred events at a time, newest first, and keep the read mark where the reader left it.";
  const task = servingTask(
    "t1",
    `${sentence} It pages on.`,
    undefined,
    statementsReaching("t1", 420)
  );
  const excerpt = task.edge.excerpt?.text ?? "";
  expect(
    excerpt.includes("Read the history") && !excerpt.includes(sentence),
    "the excerpt is not cut inside the task's first sentence, so the case proves nothing"
  ).toBe(true);
  const [row] = taskRows([task]);
  expect(row?.words, "the task's first sentence is not cut with the outline's ellipsis").toBe(
    "Read the history from the event log one page of two hundred events at a time, newest first, and keep…"
  );
});

test("a citing block's line is cut as the outline cuts a row's one line", () => {
  const sentence =
    "Read every row of the outline at each width the page draws at, from the phone up to the widest screen it holds today";
  const rows = taskRows([
    servingTask("t1", `---\n\n${sentence}`, [
      { type: "horizontal_rule" },
      { content: [run(sentence)], type: "paragraph" },
      { content: [run("A second paragraph.")], type: "paragraph" },
    ]),
  ]);
  expect(rows[0]?.words).toBe(
    "Read every row of the outline at each width the page draws at, from the phone up to the widest…"
  );
});

test("a task whose words open on a heading is named by the heading's words alone, as the outline names it", () => {
  const rows = taskRows([
    servingTask(
      "t1",
      "## Draw the history\n\nEach entry keeps its day.",
      [
        { attrs: { level: 2 }, content: [run("Draw the history")], type: "heading" },
        { content: [run("Each entry keeps its day.")], type: "paragraph" },
      ],
      statementsReaching("t1", 520)
    ),
  ]);
  expect(rows[0]?.words, "the task's line runs its heading into the paragraph under it").toBe(
    "Draw the history"
  );
});

function orderedList(order: number, ...items: (string | DisplayTree)[]): DisplayTree {
  return {
    ...(order === 1 ? {} : { attrs: { order } }),
    content: items.map((item) => ({
      content: [typeof item === "string" ? { content: [run(item)], type: "paragraph" } : item],
      type: "list_item",
    })),
    type: "ordered_list",
  };
}

test("a task that opens on a numbered list keeps the list's number, as the outline's line keeps it", () => {
  for (const [stored, list, line] of [
    [
      "1. Stand the harness up.\n2. Run it.",
      orderedList(1, "Stand the harness up.", "Run it."),
      "1. Stand the harness up.",
    ],
    [
      "3. Stand the harness up.\n4. Run it.",
      orderedList(3, "Stand the harness up.", "Run it."),
      "3. Stand the harness up.",
    ],
    [
      "2. 1. bun install, then stand the harness up.",
      orderedList(2, orderedList(1, "bun install, then stand the harness up.")),
      "2. 1. bun install, then stand the harness up.",
    ],
  ] as const) {
    const task = servingTask("t1", stored, [list]);
    const [row] = taskRows([task]);
    const outline = nodeLineOf({
      id: "plan-md#t1",
      text: stored,
      tree: task.target.text_tree,
      type: "plan_task",
    });
    expect(row?.words, `${stored}: the row does not keep the list's number`).toBe(line);
    expect(row?.words, `${stored}: the row does not read as the outline's line`).toBe(outline);
  }
});

test("a citing block's line names each reference it writes, never by its address", () => {
  const named = buildDispatchReference({ id: "c-2", key: "LAY-2", kind: "comment" });
  const unnamed = buildDispatchReference({ id: "a-3", key: "LAY-2", kind: "ask" });
  const rows = taskRows(
    [servingTask("t1", `Answer ${unnamed} as ${named} asks. Then draw the panel.`)],
    { ...NO_KNOWN, names: new Map([[named, "The rail follows the statement"]]) }
  );
  const line = rows[0]?.words ?? "";
  expect(line).toBe(
    `Answer ${NODE_REFERENCES_WORDS.kinds.ask} as The rail follows the statement asks.`
  );
  expect(line, "the row draws an address").not.toContain("dispatch://");
});

test("a code block that quotes the row is named by its code's first line, as typed", () => {
  const task = "dispatch://LAY-2/artifact/plan-md#b-t1";
  const ref = "dispatch://LAY-2/artifact/notes-md#b-c9";
  const code = `See ${task} for the history.\nThen read the log.`;
  const [row, ...more] = referenceRows(
    NO_WORDS,
    [
      edge({
        excerpt: `\`\`\`\n${code}\n\`\`\``,
        id: "notes-md#c9",
        issueKey: "LAY-2",
        kind: "mentions",
        nodeKind: "block",
        ref,
      }),
    ],
    [blockTarget(ref, [{ content: [run(code)], type: "code_block" }], `\`\`\`\n${code}\n\`\`\``)],
    { ...NO_KNOWN, names: new Map([[task, "Draw the history in Details."]]) },
    "LAY-2"
  );
  expect(more).toHaveLength(0);
  expect(
    [row?.code, row?.words],
    "the code block is not named by its code's first line as typed, as code"
  ).toEqual([true, `See ${task} for the history.`]);
});

test("an item of another issue is named by the first line of its words, and one of this issue by all of them", () => {
  const said = "It cites the statement from another issue. Then it moves on.";
  const block = "dispatch://LAY-9/comment/c-9#b1";
  const rows = referenceRows(
    commentWords({ "c-1": reading("Thread 1 opens here.", "Its second paragraph follows.") }),
    [
      edge({
        excerpt: said,
        id: "c-9#b1",
        issueKey: "LAY-9",
        kind: "mentions",
        nodeKind: "block",
        parent: { id: "c-9", kind: "comment", ref: "dispatch://LAY-9/comment/c-9" },
        ref: block,
      }),
      edge({
        excerpt: "Thread 1 opens here.",
        id: "c-1",
        issueKey: "LAY-2",
        kind: "mentions",
        nodeKind: "comment",
        reading: reading("Thread 1 opens here."),
        ref: "dispatch://LAY-2/comment/c-1",
      }),
    ],
    [blockTarget(block, [{ content: [run(said)], type: "paragraph" }], said)],
    NO_KNOWN,
    "LAY-2"
  );
  expect(rows.map((row) => [row.key, row.source, row.words])).toEqual([
    ["comment:c-9", "LAY-9", "It cites the statement from another issue."],
    ["comment:c-1", "LAY-2", "Thread 1 opens here. Its second paragraph follows."],
  ]);
});

test("a node with no words of its own carries none", () => {
  const wordless = servingTask("t1", "---", [{ type: "horizontal_rule" }]);
  const unanswered = servingTask("t2", "Draw the panel.");
  const gone = servingTask("t3", "Read the panel.");
  const rows = referenceRows(
    NO_WORDS,
    [
      wordless.edge,
      unanswered.edge,
      gone.edge,
      edge({
        excerpt: "The rail becomes an icon rail.",
        id: "LAY-9",
        kind: "child_of",
        nodeKind: "issue",
        reading: reading("The rail becomes an icon rail."),
        ref: "dispatch://LAY-9",
      }),
      edge({
        excerpt: "notes.md",
        id: "a-1",
        issueKey: "LAY-2",
        kind: "mentions",
        nodeKind: "artifact",
        reading: reading("notes.md"),
        ref: "dispatch://LAY-2/artifact/notes-md",
      }),
    ],
    [wordless.target, { gone: true, kind: "block", name: "", ref: gone.target.ref }],
    NO_KNOWN,
    "LAY-2"
  );
  expect(rows.map((row) => [row.key, row.words])).toEqual([
    ["block:plan-md#t1", ""],
    ["block:plan-md#t2", ""],
    ["block:plan-md#t3", ""],
    ["issue:LAY-9", ""],
    ["artifact:a-1", ""],
  ]);
});
