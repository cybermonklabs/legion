import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { ApiError, type WriteRequest } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import { KEY, READER, treeNode } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import {
  closeTab,
  editRow,
  leavePage,
  nodeChanged,
  noteOf,
  openTree,
  rest,
  rowOf,
  type Server,
  stores,
  type Tree,
  withServer,
} from "./tree-row-edit-fixtures";
import { TREE_WORDS } from "./tree-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  resetTreeLineStores();
});

const ONE = "comment/c-one";
const TWO = "comment/c-two";
const FIRST = "The first row.";
const WORDS = "Ship it today.";
const ISSUE = `dispatch://${KEY}`;
const CHANGED = "Changed in another tab after Backspace.";

const own = (id: string, text: string, parent: ConversationNode | null = null) =>
  treeNode({ author: [READER], id, kind: "comment", text, words_revision: "1" }, parent);

function twoRows(): ConversationNode[] {
  return [own("c-one", FIRST), own("c-two", WORDS)];
}

type Turn = (request: WriteRequest) => Promise<void> | undefined;

const isCreate = (request: WriteRequest) =>
  request.method === "POST" && /^\/api\/v2\/issues\/[^/]+\/comments$/u.test(request.path);
const deleted = (request: WriteRequest) =>
  request.method === "DELETE"
    ? /^\/api\/v2\/comments\/([^/?]+)(?:\?.*)?$/u.exec(request.path)?.[1]
    : undefined;
const namedRevision = (request: WriteRequest) =>
  new URL(request.path, "http://dispatch.test").searchParams.get("words_revision");
const isEdit = (request: WriteRequest) =>
  request.method === "PATCH" && request.path.startsWith("/api/v1/comments/");

function cutting(turn: Turn = () => undefined): Server["reply"] {
  const landed = new Map<string, unknown>();
  let made = 0;
  return async (server, request) => {
    const key = server.sent.at(-1)?.key ?? "";
    await turn(request);
    if (isCreate(request)) {
      if (!landed.has(key)) {
        made += 1;
        landed.set(key, create(server, request.body, `c-made-${made}`));
      }
      return landed.get(key);
    }
    const gone = deleted(request);
    if (gone !== undefined) {
      const id = decodeURIComponent(gone);
      const named = namedRevision(request);
      const held = server.nodes.find((node) => node.id === id);
      if (named !== null && held?.words_revision !== named)
        throw nodeChanged(server, `comment/${id}`);
      server.nodes = server.nodes.filter((node) => node.id !== id);
      return null;
    }
    return stores(server, request);
  };
}

function create(server: Server, body: unknown, id: string): unknown {
  const {
    after,
    under,
    body: text,
  } = body as {
    readonly after?: string;
    readonly under: string;
    readonly body: string;
  };
  const address = (node: ConversationNode) => `dispatch://${KEY}/${rowOf(node)}`;
  const parent =
    under === ISSUE ? null : (server.nodes.find((node) => address(node) === under) ?? null);
  const made = own(id, text, parent);
  const at = server.nodes.findIndex((node) => address(node) === after);
  server.nodes =
    at === -1
      ? [...server.nodes, made]
      : [...server.nodes.slice(0, at + 1), made, ...server.nodes.slice(at + 1)];
  return { id, words_revision: "1" };
}

function drawn(tree: Tree): string[] {
  const rows = tree.view.container.querySelectorAll<HTMLElement>(
    '[role="treeitem"][data-tree-row]'
  );
  return [...rows].map((row) => {
    const box = row.querySelector<HTMLTextAreaElement>("textarea:not([data-tree-negative])");
    return box?.value ?? row.querySelector("[data-tree-words]")?.textContent?.trim() ?? "";
  });
}

function caret(): {
  readonly row: string | null;
  readonly at: number | null;
  readonly to: number | null;
} {
  const box = document.activeElement;
  if (!(box instanceof HTMLTextAreaElement)) return { at: null, row: null, to: null };
  const row = box.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? null;
  return { at: box.selectionStart, row, to: box.selectionEnd };
}

async function caretIn(tree: Tree, id: string, start: number, end = start) {
  const field = await editRow(tree, id);
  act(() => field.setSelectionRange(start, end));
  return field;
}

const sentKinds = (server: Server) =>
  server.sent.map(({ request }) =>
    isCreate(request) ? "create" : isEdit(request) ? "edit" : deleted(request) ? "delete" : "other"
  );

const bodyOf = (request: WriteRequest | undefined) =>
  (request?.body ?? {}) as {
    readonly body?: string;
    readonly after?: string;
    readonly under?: string;
  };

const serverWords = (server: Server) => server.nodes.map((node) => node.text);

async function split(tree: Tree, at = 7) {
  await caretIn(tree, TWO, at);
  await tree.user.keyboard("{Enter}");
}

async function join(tree: Tree) {
  await caretIn(tree, TWO, 0);
  await tree.user.keyboard("{Backspace}");
}

test("Enter at the end of a saved post's words keeps them, and opens an empty row below at its level, as before", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, WORDS.length);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, WORDS, ""]));
    expect(caret().at).toBe(0);
    await rest(50);
    expect(sentKinds(server), "an empty row and unchanged words send nothing").toEqual([]);
  }));

test("Enter in the words of a saved post leaves the words before the caret in it and puts the words after it in a new row below, at its level, with the caret at its start, in the first paint; the new row is sent before the post's shorter words, and both stand after a reload", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    expect(drawn(tree)).toEqual([FIRST, "Ship it", "today."]);
    const here = caret();
    expect([here.at, here.to]).toEqual([0, 0]);
    expect(here.row).not.toBe(TWO);
    expect(here.row).not.toBe(ONE);
    await waitFor(() => expect(sentKinds(server)).toEqual(["create", "edit"]), { timeout: 5000 });
    expect(bodyOf(server.sent[0]?.request)).toEqual({
      after: `dispatch://${KEY}/${TWO}`,
      body: "today.",
      under: ISSUE,
    });
    expect(server.sent[1]?.request.path).toBe("/api/v1/comments/c-two");
    expect(bodyOf(server.sent[1]?.request)).toMatchObject({ body: "Ship it", words_revision: "1" });
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it", "today."]));
    expect(server.nodes[1]?.id, "the first half keeps its address").toBe("c-two");
    leavePage(tree);

    const again = await openTree(READER.id, undefined, ONE);
    await waitFor(() => expect(drawn(again)).toEqual([FIRST, "Ship it", "today."]));
    const other = await openTree("bob", undefined, ONE);
    await waitFor(() => expect(drawn(other)).toEqual([FIRST, "Ship it", "today."]));
  }));

test("selected words in the words go before Enter cuts: the row keeps what stands before them and a new row takes what stands after", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, 5, 8);
    await tree.user.keyboard("{Enter}");
    expect(drawn(tree)).toEqual([FIRST, "Ship", "today."]);
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship", "today."]), {
      timeout: 5000,
    });
  }));

test("selected words to the end go before Enter: the row keeps what stands before them, and an empty row opens below as at the end", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, 8, WORDS.length);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, "Ship it", ""]));
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it"]), { timeout: 5000 });
  }));

test("Enter at the start of a saved post's words opens an empty row above it; the post keeps its address, its words, its row below and the caret, and nothing is sent", () =>
  withServer(async (server) => {
    const two = { ...own("c-two", WORDS), child_count: 1 };
    server.nodes = [own("c-one", FIRST), two, own("c-under", "Under it.", two)];
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, 0);
    await tree.user.keyboard("{Enter}");
    expect(drawn(tree)).toEqual([FIRST, "", WORDS, "Under it."]);
    expect(caret()).toEqual({ at: 0, row: TWO, to: 0 });
    await rest(50);
    expect(sentKinds(server)).toEqual([]);
  }));

test("Backspace at the start of a saved post's words gives them to the end of the row above, with one space at the joint and the caret there, and the post goes, in the first paint; the longer words are saved before the post is removed, and both stand after a reload", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await join(tree);
    expect(drawn(tree)).toEqual([`${FIRST} ${WORDS}`]);
    expect(caret()).toEqual({ at: FIRST.length + 1, row: ONE, to: FIRST.length + 1 });
    await waitFor(() => expect(sentKinds(server)).toEqual(["edit", "delete"]), { timeout: 5000 });
    expect(bodyOf(server.sent[0]?.request)).toMatchObject({ body: `${FIRST} ${WORDS}` });
    expect(server.sent[1]?.request.path).toBe("/api/v2/comments/c-two?words_revision=1");
    await waitFor(() => expect(serverWords(server)).toEqual([`${FIRST} ${WORDS}`]));
    leavePage(tree);

    const again = await openTree(READER.id, undefined, ONE);
    await waitFor(() => expect(drawn(again)).toEqual([`${FIRST} ${WORDS}`]));
  }));

test("Backspace in an empty new row takes the row away, as before", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, WORDS.length);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, WORDS, ""]));
    await tree.user.keyboard("{Backspace}");
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, WORDS]));
    await rest(50);
    expect(sentKinds(server)).toEqual([]);
  }));

const REFUSED_JOINS: readonly {
  readonly why: string;
  readonly nodes: () => ConversationNode[];
  readonly lower: string;
}[] = [
  {
    lower: TWO,
    nodes: () => {
      const two = { ...own("c-two", WORDS), child_count: 1 };
      return [own("c-one", FIRST), two, own("c-under", "Under it.", two)];
    },
    why: "a row stands under it",
  },
  {
    lower: TWO,
    nodes: () => [
      own("c-one", FIRST),
      own("c-two", WORDS),
      treeNode({
        id: "c-answer",
        kind: "comment",
        responds_to: `dispatch://${KEY}/comment/c-two`,
        text: "An answer to it.",
      }),
    ],
    why: "another post answers it",
  },
  {
    lower: TWO,
    nodes: () => [treeNode({ id: "c-one", kind: "comment", text: FIRST }), own("c-two", WORDS)],
    why: "the row above is another person's",
  },
  {
    lower: "ask/a-two",
    nodes: () => [
      own("c-one", FIRST),
      treeNode({ author: [READER], id: "a-two", kind: "ask", text: WORDS, words_revision: "1" }),
    ],
    why: "it is a question",
  },
];

for (const { lower, nodes, why } of REFUSED_JOINS) {
  test(`Backspace at the start of a row's words does nothing when ${why}`, () =>
    withServer(async (server) => {
      server.nodes = nodes();
      server.reply = cutting();
      const tree = await openTree(READER.id, undefined, ONE);
      const before = drawn(tree);
      await caretIn(tree, lower, 0);
      await tree.user.keyboard("{Backspace}");
      await rest(50);
      expect(drawn(tree)).toEqual(before);
      expect(caret()).toEqual({ at: 0, row: lower, to: 0 });
      expect(sentKinds(server)).toEqual([]);
    }));
}

test("Enter and Backspace that an input method marks, by isComposing or by keyCode 229, leave the words and rows as they are", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    const field = await caretIn(tree, TWO, 7);
    for (const form of [COMPOSING, KEY_CODE_229]) pressInputMethodKey(field, "Enter", form);
    act(() => field.setSelectionRange(0, 0));
    for (const form of [COMPOSING, KEY_CODE_229]) pressInputMethodKey(field, "Backspace", form);
    await rest(50);
    expect(drawn(tree)).toEqual([FIRST, WORDS]);
    expect(sentKinds(server)).toEqual([]);
  }));

test("one Ctrl+Z after a split joins the two rows again as they were: the first row's words come back before the new row is removed", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it", "today."]), {
      timeout: 5000,
    });
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, "Ship it", "today."]));
    const sent = server.sent.length;
    act(() => tree.row(TWO).focus());
    await tree.user.keyboard("{Control>}z{/Control}");
    expect(drawn(tree)).toEqual([FIRST, WORDS]);
    await waitFor(() => expect(sentKinds(server).slice(sent)).toEqual(["edit", "delete"]), {
      timeout: 5000,
    });
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, WORDS]));
    expect(server.nodes.map((node) => node.id)).toEqual(["c-one", "c-two"]);
    await tree.user.keyboard("{Control>}z{/Control}");
    await rest(50);
    expect(server.sent.length, "the split was one step").toBe(sent + 2);
  }));

test("one Ctrl+Z after a join gives the row above its words back and makes the row below again, before the row above's words are shortened", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await join(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(serverWords(server)).toEqual([`${FIRST} ${WORDS}`]), {
      timeout: 5000,
    });
    const sent = server.sent.length;
    act(() => tree.row(ONE).focus());
    await tree.user.keyboard("{Control>}z{/Control}");
    expect(drawn(tree)).toEqual([FIRST, WORDS]);
    await waitFor(() => expect(sentKinds(server).slice(sent)).toEqual(["create", "edit"]), {
      timeout: 5000,
    });
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, WORDS]));
    await tree.user.keyboard("{Control>}z{/Control}");
    await rest(50);
    expect(server.sent.length, "the join was one step").toBe(sent + 2);
  }));

test("a new row refused by the server leaves the first row's shorter words unsent, also when it is left again and refused again: every word stays on the page, and the server keeps the words whole", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting((request) =>
      isCreate(request)
        ? Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "No new rows here." }))
        : undefined
    );
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(sentKinds(server)).toContain("create"), { timeout: 5000 });
    await rest(500);
    expect(new Set(sentKinds(server))).toEqual(new Set(["create"]));
    const rows = drawn(tree);
    expect(rows.slice(0, 2)).toEqual([FIRST, "Ship it"]);
    expect(rows[2], "the new row keeps its words, with the refusal's note").toStartWith("today.");
    expect(rows[2]).toContain("No new rows here.");
    expect(serverWords(server)).toEqual([FIRST, WORDS]);
  }));

test("a reload between the new row and the shorter words sends the new row again under its key, then the shorter words, and no word is lost or doubled", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    const reply = cutting();
    server.reply = () => new Promise(() => undefined);
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    await waitFor(() => expect(sentKinds(server)).toEqual(["create"]), { timeout: 5000 });
    const key = server.sent[0]?.key;
    closeTab(tree, server);
    server.reply = reply;

    const again = await openTree(READER.id, undefined, ONE);
    await waitFor(() => expect(server.sent[1]?.key).toBe(key ?? ""), { timeout: 5000 });
    await waitFor(() => expect(sentKinds(server)).toEqual(["create", "create", "edit"]), {
      timeout: 15_000,
    });
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it", "today."]));
    await waitFor(() => expect(drawn(again)).toEqual([FIRST, "Ship it", "today."]));
  }));

test("a reload between the longer words and the removal keeps the lower row out of sight, saves the longer words, then removes the row", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    const reply = cutting();
    server.reply = cutting((request) =>
      isEdit(request) ? new Promise(() => undefined) : undefined
    );
    const tree = await openTree(READER.id, undefined, ONE);
    await join(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(sentKinds(server)).toEqual(["edit"]), { timeout: 5000 });
    closeTab(tree, server);
    server.reply = reply;

    const again = await openTree(READER.id, undefined, ONE);
    expect(drawn(again)).toEqual([`${FIRST} ${WORDS}`]);
    await waitFor(() => expect(sentKinds(server)).toEqual(["edit", "edit", "delete"]), {
      timeout: 5000,
    });
    await waitFor(() => expect(serverWords(server)).toEqual([`${FIRST} ${WORDS}`]));
    expect(drawn(again)).toEqual([`${FIRST} ${WORDS}`]);
  }));

test("offline, the new row is sent again until it lands, and only then the shorter words", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    let out = true;
    server.reply = cutting((request) =>
      out && isCreate(request) ? Promise.reject(new TypeError("Failed to fetch")) : undefined
    );
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(sentKinds(server)).toContain("create"), { timeout: 5000 });
    await rest(300);
    expect(sentKinds(server), "the shorter words wait for the new row").not.toContain("edit");
    out = false;
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it", "today."]), {
      timeout: 15_000,
    });
    const kinds = sentKinds(server);
    expect(kinds.filter((kind) => kind === "edit")).toEqual(["edit"]);
    expect(kinds.indexOf("edit"), "the shorter words went after the last try of the new row").toBe(
      kinds.lastIndexOf("create") + 1
    );
    const creates = server.sent.filter(({ request }) => isCreate(request)).map(({ key }) => key);
    expect(new Set(creates).size, "every try of the new row goes under one key").toBe(1);
    expect(drawn(tree)).toEqual([FIRST, "Ship it", "today."]);
  }));

test("offline, the removal of a joined row is sent again until it lands, and the row stays out of sight meanwhile", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    let out = true;
    server.reply = cutting((request) =>
      out && deleted(request) !== undefined
        ? Promise.reject(new TypeError("Failed to fetch"))
        : undefined
    );
    const tree = await openTree(READER.id, undefined, ONE);
    await join(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(sentKinds(server).slice(0, 2)).toEqual(["edit", "delete"]), {
      timeout: 5000,
    });
    await rest(300);
    expect(drawn(tree)).toEqual([`${FIRST} ${WORDS}`]);
    out = false;
    await waitFor(() => expect(serverWords(server)).toEqual([`${FIRST} ${WORDS}`]), {
      timeout: 15_000,
    });
    const keys = server.sent
      .filter(({ request }) => deleted(request) !== undefined)
      .map((s) => s.key);
    expect(new Set(keys).size, "every removal goes under one key").toBe(1);
    expect(drawn(tree)).toEqual([`${FIRST} ${WORDS}`]);
  }));

test("a removal refused after the join was saved shows the lower row again: its words stand twice, never nowhere", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting((request) =>
      deleted(request) === undefined
        ? undefined
        : Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "Not removable." }))
    );
    const tree = await openTree(READER.id, undefined, ONE);
    await join(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(sentKinds(server)).toEqual(["edit", "delete"]), { timeout: 5000 });
    await waitFor(() => expect(drawn(tree)).toEqual([`${FIRST} ${WORDS}`, WORDS]));
    expect(serverWords(server)).toEqual([`${FIRST} ${WORDS}`, WORDS]);
  }));

const changeInAnotherTab = (server: Server, id: string) => {
  server.nodes = server.nodes.map((node) =>
    node.id === id ? { ...node, text: CHANGED, words_revision: "2" } : node
  );
};

test("the lower post changed in another tab after Backspace took its words keeps its new words: once the page has read them no removal goes, and the row says why", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    const upper = Promise.withResolvers<void>();
    server.reply = cutting((request) => (isEdit(request) ? upper.promise : undefined));
    const tree = await openTree(READER.id, undefined, ONE);
    await join(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(sentKinds(server)).toEqual(["edit"]), { timeout: 5000 });
    expect(bodyOf(server.sent[0]?.request).body).toBe(`${FIRST} ${WORDS}`);
    changeInAnotherTab(server, "c-two");
    await act(() => tree.client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await rest(50);
    upper.resolve();
    await waitFor(() => expect(drawn(tree)).toEqual([`${FIRST} ${WORDS}`, CHANGED]), {
      timeout: 5000,
    });
    expect(noteOf(tree.row(TWO))).toBe(TREE_WORDS.notes.changed);
    await rest(300);
    expect(sentKinds(server)).toEqual(["edit"]);
    expect(serverWords(server)).toEqual([`${FIRST} ${WORDS}`, CHANGED]);
  }));

test("the removal after Backspace names the words revision the join read, so a change the page has not read yet is refused by the server and the lower post shows again with its new words", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting((request) => {
      if (deleted(request) !== undefined) changeInAnotherTab(server, "c-two");
      return undefined;
    });
    const tree = await openTree(READER.id, undefined, ONE);
    await join(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(sentKinds(server)).toEqual(["edit", "delete"]), { timeout: 5000 });
    const removal = server.sent.find(({ request }) => deleted(request) !== undefined)?.request;
    expect(removal === undefined ? null : namedRevision(removal)).toBe("1");
    await waitFor(() => expect(drawn(tree)).toEqual([`${FIRST} ${WORDS}`, CHANGED]), {
      timeout: 5000,
    });
    expect(noteOf(tree.row(TWO))).toBe(TREE_WORDS.notes.changed);
    expect(serverWords(server)).toEqual([`${FIRST} ${WORDS}`, CHANGED]);
  }));

test("one Ctrl+Z after a split does not remove the new row once it changed in another tab: it keeps its new words and says why", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    let gate: ReturnType<typeof Promise.withResolvers<void>> | undefined;
    server.reply = cutting((request) => (isEdit(request) ? gate?.promise : undefined));
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it", "today."]), {
      timeout: 5000,
    });
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, "Ship it", "today."]));
    const sent = server.sent.length;
    gate = Promise.withResolvers<void>();
    act(() => tree.row(TWO).focus());
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(sentKinds(server).slice(sent)).toEqual(["edit"]), { timeout: 5000 });
    changeInAnotherTab(server, "c-made-1");
    await act(() => tree.client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await rest(50);
    gate.resolve();
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, WORDS, CHANGED]), { timeout: 5000 });
    expect(noteOf(tree.row("comment/c-made-1"))).toBe(TREE_WORDS.notes.changed);
    await rest(300);
    expect(sentKinds(server).slice(sent)).toEqual(["edit"]);
    expect(serverWords(server)).toEqual([FIRST, WORDS, CHANGED]);
  }));

const DRAFT = " Local draft.";

const readAgainNow = async (tree: Tree) => {
  await act(() => tree.client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
  await rest(50);
};

test("a draft typed in the lower post, then another tab's words read, then Backspace at its start: the draft goes up, the other tab's words stay in the lower post, also after a reload", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    const box = await caretIn(tree, TWO, WORDS.length);
    await tree.user.keyboard(DRAFT);
    changeInAnotherTab(server, "c-two");
    await readAgainNow(tree);
    act(() => box.setSelectionRange(0, 0));
    await tree.user.keyboard("{Backspace}");
    await tree.user.keyboard("{Escape}");
    const joined = `${FIRST} ${WORDS}${DRAFT}`;
    await waitFor(() => expect(serverWords(server)).toContain(joined), { timeout: 5000 });
    await rest(500);
    expect(serverWords(server)).toEqual([joined, CHANGED]);
    await waitFor(() => expect(drawn(tree)).toEqual([joined, CHANGED]));
    expect(noteOf(tree.row(TWO))).toBe(TREE_WORDS.notes.changed);
    leavePage(tree);
    const again = await openTree(READER.id, undefined, ONE);
    await waitFor(() => expect(drawn(again)).toEqual([joined, CHANGED]));
    await rest(300);
    expect(serverWords(server)).toEqual([joined, CHANGED]);
  }));

test("Enter in the words of a new row not yet sent cuts it into two new rows, each sent once, in their order", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, WORDS.length);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, WORDS, ""]));
    await tree.user.keyboard("Alpha beta");
    const field = document.activeElement as HTMLTextAreaElement;
    act(() => field.setSelectionRange(5, 5));
    await tree.user.keyboard("{Enter}");
    expect(drawn(tree)).toEqual([FIRST, WORDS, "Alpha", "beta"]);
    expect(caret().at).toBe(0);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, WORDS, "Alpha", "beta"]), {
      timeout: 5000,
    });
    expect(sentKinds(server)).toEqual(["create", "create"]);
  }));

test("one Ctrl+Z after a split undoes nothing once the new row's draft was refused over another tab's words: the new row keeps those words, and the draft stands", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it", "today."]), {
      timeout: 5000,
    });
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, "Ship it", "today."]));
    await caretIn(tree, "comment/c-made-1", "today.".length);
    await tree.user.keyboard(DRAFT);
    changeInAnotherTab(server, "c-made-1");
    await readAgainNow(tree);
    act(() => tree.row(TWO).focus());
    await waitFor(
      () => expect(noteOf(tree.row("comment/c-made-1"))).toBe(TREE_WORDS.notes.textChanged),
      { timeout: 5000 }
    );
    const sent = server.sent.length;
    await tree.user.keyboard("{Control>}z{/Control}");
    await rest(1500);
    expect(server.sent.length, "the Undo sent nothing").toBe(sent);
    expect(serverWords(server)).toEqual([FIRST, "Ship it", CHANGED]);
    expect(drawn(tree).join("\n"), "the draft stands").toContain(DRAFT.trim());
  }));

test("Backspace at the start of a post whose draft the server refused over another tab's words joins nothing: no row goes, and both texts stand", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    server.reply = cutting();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, WORDS.length);
    await tree.user.keyboard(DRAFT);
    changeInAnotherTab(server, "c-two");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(noteOf(tree.row(TWO))).toBe(TREE_WORDS.notes.textChanged), {
      timeout: 5000,
    });
    await readAgainNow(tree);
    await caretIn(tree, TWO, 0);
    await tree.user.keyboard("{Backspace}");
    await rest(500);
    expect(sentKinds(server)).toEqual(["edit"]);
    expect(bodyOf(server.sent[0]?.request)).toMatchObject({
      body: `${WORDS}${DRAFT}`,
      words_revision: "1",
    });
    expect(serverWords(server)).toEqual([FIRST, CHANGED]);
    expect(drawn(tree)[0]).toBe(FIRST);
    expect(drawn(tree).join("\n"), "the draft stands").toContain(DRAFT.trim());
  }));

test("one Ctrl+Z after a split, while the new row's draft is sent and not answered and another tab's words were read: the draft goes up, no removal names a revision past the draft's, and the other tab's words stay", () =>
  withServer(async (server) => {
    server.nodes = twoRows();
    const made = "/api/v1/comments/c-made-1";
    server.reply = cutting((request) =>
      isEdit(request) && request.path === made ? new Promise(() => undefined) : undefined
    );
    const tree = await openTree(READER.id, undefined, ONE);
    await split(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, "Ship it", "today."]), {
      timeout: 5000,
    });
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, "Ship it", "today."]));
    await caretIn(tree, "comment/c-made-1", "today.".length);
    await tree.user.keyboard(DRAFT);
    changeInAnotherTab(server, "c-made-1");
    await readAgainNow(tree);
    act(() => tree.row(TWO).focus());
    await waitFor(() =>
      expect(server.sent.some(({ request }) => request.path === made)).toBe(true)
    );
    await tree.user.keyboard("{Control>}z{/Control}");
    const joined = `Ship it today.${DRAFT}`;
    await waitFor(() => expect(serverWords(server)).toEqual([FIRST, joined, CHANGED]), {
      timeout: 5000,
    });
    await rest(300);
    const removals = server.sent.flatMap(({ request }) =>
      deleted(request) === undefined ? [] : [namedRevision(request)]
    );
    expect(removals.filter((named) => named !== "1")).toEqual([]);
    expect(serverWords(server)).toEqual([FIRST, joined, CHANGED]);
    await waitFor(() => expect(drawn(tree)).toEqual([FIRST, joined, CHANGED]));
    expect(noteOf(tree.row("comment/c-made-1"))).toBe(TREE_WORDS.notes.changed);
  }));
