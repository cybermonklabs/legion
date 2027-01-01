import { expect, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";

import type { Message } from "../../api/types";
import { KEY } from "../decision-card/decision-fixture";
import { conversationPath } from "./decisions-filter/decisions-parts";
import { historyItem, issueAddress, pathToTarget, presetPath } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import { type NodeType, PRESET_ORDER, type Preset } from "./page-words";
import { drawStage, stubReads } from "./slots/stage-fixtures";
import { CHORDS } from "./useIssueKeymap";

const messageFixture: Message = {
  author: { id: "alice", kind: "user" },
  body: "A message.",
  broadcast_id: null,
  created_at: "2026-09-11T00:00:00Z",
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "message",
  in_reply_to: null,
  issue_key: "CORE-1",
  reply_block: null,
  target: null,
};

function node(id: string, type: NodeType, over: Partial<TreeNode> = {}): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id,
    question: false,
    replaced: false,
    text: id,
    transcluded: false,
    type,
    waiting: false,
    ...over,
  };
}

const askNode = node("spec#b-q-open", "ask", {
  reference: "dispatch://CORE-1/ask/ask-9",
});
const commentNode = node("comment-7", "comment", {
  reference: "dispatch://CORE-1/comment/comment-7",
});
const tree = node("CORE-1", "issue", {
  children: [node("spec", "document", { children: [askNode] }), commentNode],
});

test("each control of the filter row carries its own address (R2, R20)", () => {
  expect(presetPath("CORE-1", "dashboard")).toBe("/issues/CORE-1/dashboard");
  expect(presetPath("CORE-1", "conversation")).toBe("/issues/CORE-1/conversation");
  expect(presetPath("CORE-1", "spec")).toBe("/issues/CORE-1/spec");
  expect(presetPath("CORE-1", "verification")).toBe("/issues/CORE-1/verification");
  expect(presetPath("CORE-1", "plan")).toBe("/issues/CORE-1/plan");
  expect(presetPath("CORE-1", "decisions")).toBe("/issues/CORE-1/decisions");
});

test("the address says which filter it opens, which document, and which node it names", () => {
  expect(issueAddress({ key: "CORE-1", kind: "issue" }, "", "", "spec").preset).toBe("dashboard");
  expect(issueAddress({ key: "CORE-1", kind: "conversation" }, "", "", "spec").preset).toBe(
    "conversation"
  );
  for (const kind of ["dashboard", "spec", "verification", "plan", "decisions"] as const) {
    expect(issueAddress({ key: "CORE-1", kind }, "", "", "spec").preset).toBe(kind);
  }
  const spec = issueAddress({ key: "CORE-1", kind: "artifact", slug: "spec" }, "?v=2", "", "spec");
  expect(spec.preset).toBe("spec");
  expect(spec.document).toBe("spec");
  expect(spec.version).toBe(2);
  expect(issueAddress({ key: "CORE-1", kind: "spec" }, "", "", "spec").document).toBeUndefined();
  expect(issueAddress({ key: "CORE-1", kind: "artifacts" }, "", "", "spec").document).toBe(
    undefined
  );
  expect(issueAddress({ key: "CORE-1", kind: "issue" }, "?ask=ask-9", "", "spec").target).toEqual({
    id: "ask-9",
    kind: "item",
  });
  expect(issueAddress({ key: "CORE-1", kind: "issue" }, "", "#b-r3", "spec").target).toEqual({
    id: "r3",
    kind: "block",
  });
  for (const kind of ["ask", "comment", "message"] as const) {
    const item = issueAddress({ id: "item-9", key: "CORE-1", kind }, "", "", "spec");
    expect(item.target, `/${kind}s/<id> names no node to focus`).toEqual({
      id: "item-9",
      kind: "item",
    });
    expect(item.document, `/${kind}s/<id> opens a document`).toBeUndefined();
    expect(item.preset, `/${kind}s/<id> opens a filter`).toBe("conversation");
  }
});

test("the issue's own address opens Dashboard unless it names a node or words, and each of those opens Conversation at it", () => {
  const own = { key: "CORE-1", kind: "issue" } as const;
  for (const [address, route, search, hash, preset, target, filter] of [
    ["/issues/CORE-1", own, "", "", "dashboard", undefined, ""],
    [
      "/issues/CORE-1/dashboard",
      { key: "CORE-1", kind: "dashboard" },
      "",
      "",
      "dashboard",
      undefined,
      "",
    ],
    [
      "/issues/CORE-1/conversation",
      { key: "CORE-1", kind: "conversation" },
      "",
      "",
      "conversation",
      undefined,
      "",
    ],
    ["/issues/CORE-1#b-r3", own, "", "#b-r3", "conversation", { id: "r3", kind: "block" }, ""],
    [
      "/issues/CORE-1?ask=ask-9",
      own,
      "?ask=ask-9",
      "",
      "conversation",
      { id: "ask-9", kind: "item" },
      "",
    ],
    [
      "/issues/CORE-1?comment=comment-7",
      own,
      "?comment=comment-7",
      "",
      "conversation",
      { id: "comment-7", kind: "item" },
      "",
    ],
    ["/issues/CORE-1?q=routes", own, "?q=routes", "", "conversation", undefined, "routes"],
    [
      "/issues/CORE-1/conversation#b-r3",
      { key: "CORE-1", kind: "conversation" },
      "",
      "#b-r3",
      "conversation",
      { id: "r3", kind: "block" },
      "",
    ],
  ] as const) {
    const opened = issueAddress(route, search, hash, "spec");
    expect(opened.preset, `${address} opens another view`).toBe(preset satisfies Preset);
    expect(opened.target, `${address} names another node`).toEqual(target);
    expect(opened.filter, `${address} narrows to other words`).toBe(filter);
  }
});

test("Threads' addresses open Threads, /threads/<id> with its record, and t t opens /threads from every other view", () => {
  const record = "0b6f3c1e-58a4-4d6e-9c41-7f2d8e1a9b30";
  const list = issueAddress({ key: "CORE-1", kind: "threads" }, "", "", "spec");
  expect(list.preset, "/threads opens another view").toBe("threads");
  expect(list.record, "/threads opens a record").toBeUndefined();
  expect(list.target, "/threads names a node of the outline").toBeUndefined();
  const opened = issueAddress({ key: "CORE-1", kind: "threads", record }, "", "", "spec");
  expect(opened.preset, "/threads/<id> opens another view").toBe("threads");
  expect(opened.record, "/threads/<id> carries another record").toBe(record);
  expect(opened.target, "/threads/<id> names a node of the outline").toBeUndefined();
  expect(opened.document, "/threads/<id> opens a document").toBeUndefined();
  for (const kind of ["ask", "comment", "message"] as const) {
    expect(
      issueAddress({ id: record, key: "CORE-1", kind }, "", "", "spec").record,
      `/${kind}s/<id> carries a record of Threads`
    ).toBeUndefined();
  }
  expect(presetPath("CORE-1", "threads")).toBe("/issues/CORE-1/threads");
  const chord = CHORDS.find(({ keys }) => keys === "t t");
  if (chord === undefined) throw new Error("the view row binds no t t");
  for (const view of PRESET_ORDER.filter((preset) => preset !== "threads")) {
    expect(chord.path("CORE-1", view), `t t on ${view}`).toBe("/issues/CORE-1/threads");
  }
});

test("Conversation's address is /conversation from each place that writes it", async () => {
  const conversation = `/issues/${KEY}/conversation`;
  expect(presetPath(KEY, "conversation")).toBe(conversation);
  expect(conversationPath({ reference: `dispatch://${KEY}/spec#b-r1` })).toBe(
    `${conversation}#b-r1`
  );
  for (const chord of CHORDS) {
    const active = PRESET_ORDER.find((view) => view === chord.tab);
    if (active === undefined) throw new Error(`the chord ${chord.keys} names no view`);
    expect(chord.path(KEY, active), `${chord.keys} on its own view`).toBe(conversation);
  }
  const reads = stubReads();
  const view = drawStage("#b-no-such-block", { preset: "conversation" });
  try {
    const back = await waitFor(() => screen.getByRole("link", { name: `Back to ${KEY}` }));
    expect(back.getAttribute("href")).toBe(conversation);
  } finally {
    view.unmount();
    for (const spy of reads) spy.mockRestore();
  }
});

test("an address that names a document opens it at the item or the block, with or without a version; only an issue address goes by the item alone", () => {
  const spec = { key: "CORE-1", kind: "spec" } as const;
  for (const [route, search, hash, document, item, preset] of [
    [spec, "?comment=comment-7", "", "spec", { id: "comment-7", kind: "comment" }, "spec"],
    [spec, "?ask=ask-7", "#b-p1", "spec", { id: "ask-7", kind: "ask" }, "spec"],
    [
      { key: "CORE-1", kind: "artifact", slug: "spec" },
      "?comment=comment-7",
      "#b-p1",
      "spec",
      { id: "comment-7", kind: "comment" },
      "spec",
    ],
    [
      { key: "CORE-1", kind: "artifact", slug: "notes-md" },
      "?ask=ask-7",
      "",
      "notes-md",
      { id: "ask-7", kind: "ask" },
      "artifacts",
    ],
    [spec, "?v=1&comment=comment-7", "", "spec", { id: "comment-7", kind: "comment" }, "spec"],
    [
      { key: "CORE-1", kind: "artifact", slug: "notes-md" },
      "?v=2&ask=ask-7",
      "",
      "notes-md",
      { id: "ask-7", kind: "ask" },
      "artifacts",
    ],
    [
      { key: "CORE-1", kind: "artifact", slug: "spec" },
      "?mark=comment-7",
      "",
      "spec",
      { id: "comment-7", kind: "mark" },
      "spec",
    ],
    [spec, "?mark=ask-7", "", "spec", { id: "ask-7", kind: "mark" }, "spec"],
  ] as const) {
    const opened = issueAddress(route, search, hash, "spec");
    const named = `${route.kind} ${search}${hash}`;
    expect(opened.document, `${named} opens another document`).toBe(document);
    expect(opened.documentItem, `${named} lands on another item of the document`).toEqual(item);
    expect(opened.target, `${named} names another target`).toEqual({ id: item.id, kind: "item" });
    expect(opened.preset, `${named} opens another view`).toBe(preset);
  }
  for (const search of ["?comment=comment-7", "?v=1&comment=comment-7"]) {
    for (const route of [
      { key: "CORE-1", kind: "issue" },
      { key: "CORE-1", kind: "conversation" },
    ] as const) {
      const own = issueAddress(route, search, "", "spec");
      expect(own.document, `${route.kind} ${search} opens a document`).toBeUndefined();
      expect(own.documentItem, `${route.kind} ${search} lands in a document`).toBeUndefined();
      expect(own.target).toEqual({ id: "comment-7", kind: "item" });
      expect(own.preset).toBe("conversation");
    }
  }
  const block = issueAddress(spec, "?v=3", "#b-p1", "spec");
  expect(block.document).toBe("spec");
  expect(block.version).toBe(3);
  expect(block.target).toEqual({ document: "spec", id: "p1", kind: "block" });
  const otherBlock = issueAddress(
    { key: "CORE-1", kind: "artifact", slug: "notes-md" },
    "",
    "#b-p1",
    "spec"
  );
  expect(otherBlock.document).toBe("notes-md");
  expect(otherBlock.preset).toBe("artifacts");
  expect(otherBlock.target).toEqual({ document: "notes-md", id: "p1", kind: "block" });
  expect(issueAddress(spec, "", "", "spec").document).toBeUndefined();
  expect(issueAddress(spec, "?q=routes", "", "spec").document).toBeUndefined();
  expect(issueAddress(spec, "?v=3", "#b-p1", undefined).document).toBeUndefined();
});

test("an item of a thread the history holds is the history's, and no other item is", () => {
  const agent = { id: "session-1", kind: "session" } as const;
  const daemon = { id: "legion-daemon:CORE", kind: "session" } as const;
  const person = { id: "alice", kind: "user" } as const;
  const tied = {
    artifact_id: "spec",
    block_id: null,
    mark_id: "mark-1",
    orphaned: false,
    quote: "The words it is tied to.",
    version: 1,
  };
  const comments = [
    { anchor: null, ask_id: null, author: agent, id: "agents-root", reply_to: null },
    { anchor: null, ask_id: null, author: agent, id: "agents-reply", reply_to: "agents-root" },
    { anchor: null, ask_id: null, author: agent, id: "mixed-root", reply_to: null },
    { anchor: null, ask_id: null, author: person, id: "mixed-reply", reply_to: "mixed-root" },
    { anchor: tied, ask_id: null, author: agent, id: "tied-root", reply_to: null },
    { anchor: null, ask_id: null, author: agent, id: "tied-reply", reply_to: "tied-root" },
    { anchor: null, ask_id: "ask-1", author: agent, id: "under-ask", reply_to: null },
  ];
  const messages = [
    {
      message: { ...messageFixture, author: daemon, id: "daemon-message" },
      replies: [
        { ...messageFixture, author: agent, id: "daemon-agent-reply" },
        { ...messageFixture, author: person, id: "daemon-person-reply" },
      ],
    },
    {
      message: { ...messageFixture, author: agent, id: "agents-message" },
      replies: [{ ...messageFixture, author: agent, id: "agents-message-reply" }],
    },
    {
      message: { ...messageFixture, author: agent, id: "asked-message" },
      replies: [{ ...messageFixture, author: person, id: "answered-message" }],
    },
  ];
  const landing = (id: string) => historyItem({ id, kind: "item" }, comments, messages, undefined);
  for (const id of [
    "agents-root",
    "agents-reply",
    "daemon-message",
    "daemon-agent-reply",
    "daemon-person-reply",
  ]) {
    expect(landing(id), `${id} is drawn in the outline`).toBe(id);
  }
  for (const id of [
    "mixed-root",
    "mixed-reply",
    "tied-root",
    "tied-reply",
    "under-ask",
    "agents-message",
    "agents-message-reply",
    "asked-message",
    "answered-message",
  ]) {
    expect(landing(id), `${id} lands in the history`).toBeUndefined();
  }
  expect(
    historyItem({ id: "agents-root", kind: "item" }, undefined, undefined, undefined)
  ).toBeUndefined();
  expect(
    historyItem({ id: "agents-root", kind: "block" }, comments, messages, undefined)
  ).toBeUndefined();
});

test("an item is found by its own id, and an ask by the address of the ask it was indexed from", () => {
  const byId = pathToTarget(tree, { id: "comment-7", kind: "item" });
  expect(byId?.map((found) => found.id)).toEqual(["CORE-1", "comment-7"]);

  const byReference = pathToTarget(tree, { id: "ask-9", kind: "item" });
  expect(byReference?.map((found) => found.id)).toEqual(["CORE-1", "spec", "spec#b-q-open"]);

  const byBlock = pathToTarget(tree, { id: "q-open", kind: "block" });
  expect(byBlock?.map((found) => found.id)).toEqual(["CORE-1", "spec", "spec#b-q-open"]);

  expect(pathToTarget(tree, { id: "nothing", kind: "item" })).toBeUndefined();
  expect(pathToTarget(tree, undefined)).toBeUndefined();
});

test("a stored block address can skip an earlier copy and still find its canonical row", () => {
  const copy = node("summary", "document", { children: [askNode], transcluded: true });
  const copiesOnly = { ...tree, children: [copy] };
  const withOriginal = { ...tree, children: [copy, ...tree.children] };
  const target = { document: "spec", id: "q-open", kind: "block" } as const;

  expect(pathToTarget(withOriginal, target)?.map(({ id }) => id)).toEqual([
    "CORE-1",
    "summary",
    "spec#b-q-open",
  ]);
  expect(pathToTarget(withOriginal, target, true)?.map(({ id }) => id)).toEqual([
    "CORE-1",
    "spec",
    "spec#b-q-open",
  ]);
  expect(pathToTarget(copiesOnly, target, true)).toBeUndefined();
});

test("an unreadable block fragment names no block and keeps the route's own target", () => {
  expect(issueAddress({ key: "CORE-1", kind: "issue" }, "", "#b-50%", "spec").target).toBe(
    undefined
  );
  const plan = issueAddress(
    { key: "CORE-1", kind: "artifact", slug: "plan-md" },
    "",
    "#b-50%",
    "spec"
  );
  expect(plan.target).toBeUndefined();
  expect(plan.document).toBe("plan-md");
  expect(issueAddress({ key: "CORE-1", kind: "issue" }, "", "#b-a%20b", "spec").target).toEqual({
    document: undefined,
    id: "a b",
    kind: "block",
  });
});

test("an item's own address with a part fragment names the item's node", () => {
  for (const kind of ["ask", "comment", "message"] as const) {
    expect(issueAddress({ id: "item-7", key: "CORE-1", kind }, "", "#b-o2", "spec").target).toEqual(
      {
        id: "item-7",
        kind: "item",
      }
    );
  }
});

test("a block of a document's address is found in that document, not in another one's", () => {
  const specTask = node("spec#b-t1", "plan_task");
  const planTask = node("plan-md#b-t1", "plan_task");
  const documents = node("CORE-1", "issue", {
    children: [
      node("spec", "document", { children: [specTask] }),
      node("plan-md", "document", { children: [planTask] }),
    ],
  });

  const address = issueAddress(
    { key: "CORE-1", kind: "artifact", slug: "plan-md" },
    "",
    "#b-t1",
    "spec"
  );
  expect(address.target).toEqual({ document: "plan-md", id: "t1", kind: "block" });
  expect(pathToTarget(documents, address.target)?.map((found) => found.id)).toEqual([
    "CORE-1",
    "plan-md",
    "plan-md#b-t1",
  ]);
  expect(pathToTarget(documents, { document: "verification-md", id: "t1", kind: "block" })).toBe(
    undefined
  );
  expect(
    pathToTarget(
      documents,
      issueAddress({ key: "CORE-1", kind: "issue" }, "", "#b-t1", "spec").target
    )?.map((found) => found.id)
  ).toEqual(["CORE-1", "spec", "spec#b-t1"]);
});

test("a block a spec address names is found in the spec, not in another document", () => {
  const planOnly = node("CORE-1", "issue", {
    children: [
      node("spec-md", "document"),
      node("plan-md", "document", { children: [node("plan-md#b-t1", "plan_task")] }),
    ],
  });
  const both = node("CORE-1", "issue", {
    children: [
      node("plan-md", "document", { children: [node("plan-md#b-t1", "plan_task")] }),
      node("spec-md", "document", { children: [node("spec-md#b-t1", "requirement")] }),
    ],
  });
  const addresses = [
    issueAddress({ key: "CORE-1", kind: "spec" }, "", "#b-t1", "spec-md"),
    issueAddress({ block: { id: "t1" }, key: "CORE-1", kind: "spec" }, "", "", "spec-md"),
  ];
  for (const address of addresses) {
    expect(
      pathToTarget(planOnly, address.target)?.map((found) => found.id),
      "the spec's address lands on another document's block of the same id"
    ).toBeUndefined();
    expect(pathToTarget(both, address.target)?.map((found) => found.id)).toEqual([
      "CORE-1",
      "spec-md",
      "spec-md#b-t1",
    ]);
    expect(address.target).toEqual({ document: "spec-md", id: "t1", kind: "block" });
  }
});

test("the children's address names the first row of their group, and the documents' address opens Artifacts", () => {
  const children = issueAddress({ key: "CORE-1", kind: "children" }, "", "", "spec");
  expect(children.target).toEqual({ id: "CORE-1", kind: "children" });
  expect(children.preset).toBe("conversation");
  const withChildren = node("CORE-1", "issue", {
    children: [askNode, node("CORE-2", "child_issue"), node("CORE-3", "child_issue")],
  });
  expect(pathToTarget(withChildren, children.target)?.map((found) => found.id)).toEqual([
    "CORE-1",
    "CORE-2",
  ]);

  const documents = issueAddress({ key: "CORE-1", kind: "artifacts" }, "", "", "spec");
  expect(documents.preset).toBe("artifacts");
  expect(documents.target).toBeUndefined();
  expect(documents.document).toBeUndefined();
  const document = issueAddress(
    { key: "CORE-1", kind: "artifact", slug: "notes-md", version: 2 },
    "",
    "",
    "spec"
  );
  expect(document.preset).toBe("artifacts");
  expect(document.document).toBe("notes-md");
  expect(document.version).toBe(2);
  expect(
    issueAddress({ key: "CORE-1", kind: "artifact", slug: "spec" }, "", "", "spec").preset
  ).toBe("spec");
});
