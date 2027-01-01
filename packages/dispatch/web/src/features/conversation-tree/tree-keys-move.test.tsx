import { afterEach, beforeAll, expect, test } from "bun:test";
import { isMac } from "@legion/proof-editor/outliner-keys";
import { act, screen, waitFor, within } from "@testing-library/react";
import { ApiError, NetworkError, type WriteRequest } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import type { ConversationNode } from "./conversation-wire";
import { answered, KEY, READER, treeNode } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import {
  editRow,
  leavePage,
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
const THREE = "comment/c-three";
const FIRST = "The first row.";
const SECOND = "The second row.";
const THIRD = "The third row.";
const ISSUE = `dispatch://${KEY}`;
const OTHER_READER = "second-reader";

/** The key held with Shift and an arrow to move a row here, and the one that is not it. */
const HELD = isMac() ? "Meta" : "Alt";
const NOT_HELD = isMac() ? "Alt" : "Meta";

const moveKeys = (way: "up" | "down", held: string = HELD) =>
  `{${held}>}{Shift>}{${way === "up" ? "ArrowUp" : "ArrowDown"}}{/Shift}{/${held}}`;

const own = (id: string, text: string, parent: ConversationNode | null = null) =>
  treeNode(
    { author: [READER], id, kind: "comment", revision: "1", text, words_revision: "1" },
    parent
  );

function threeRows(): ConversationNode[] {
  return [own("c-one", FIRST), own("c-two", SECOND), own("c-three", THIRD)];
}

interface MoveOp {
  readonly node: string;
  readonly op: string;
  readonly under: string;
  readonly after?: string;
  readonly revision?: string;
}

const addressOf = (node: ConversationNode) =>
  node.kind === "comment" || node.kind === "ask"
    ? `dispatch://${KEY}/${rowOf(node)}`
    : `dispatch://${rowOf(node)}`;

const isMove = (request: WriteRequest) => request.path.endsWith("/node-operations");
const isCreate = (request: WriteRequest) =>
  request.method === "POST" && /^\/api\/v2\/issues\/[^/]+\/comments$/u.test(request.path);

const movesOf = (server: Server): MoveOp[] =>
  server.sent.flatMap(({ request }) =>
    isMove(request) ? ((request.body as { readonly ops: readonly MoveOp[] }).ops ?? []) : []
  );

/** The nodes with the node `op` names moved under `under`, after `after` (first when it names
 *  `under`), its revision one higher, as the server writes a move; an old revision is refused. */
function movedOn(nodes: readonly ConversationNode[], op: MoveOp): ConversationNode[] {
  const node = nodes.find((each) => addressOf(each) === op.node);
  if (node === undefined) throw new ApiError(404, { code: "NOT_FOUND", error: "No such node." });
  if (op.revision !== undefined && op.revision !== node.revision) {
    throw new ApiError(409, {
      code: "NODE_CHANGED",
      error: "The node changed.",
      ...({ current_revision: node.revision, node: op.node } as object),
    });
  }
  const parent =
    op.under === ISSUE ? null : (nodes.find((each) => addressOf(each) === op.under) ?? null);
  const { parent: _before, ...rest } = node;
  const moved = treeNode({ ...rest, revision: String(Number(node.revision) + 1) }, parent);
  const others = nodes.filter((each) => each !== node);
  const sameParent = (each: ConversationNode) =>
    parent === null
      ? each.parent === null || each.parent.kind === "issue"
      : each.parent?.id === parent.id && each.parent.kind === parent.kind;
  const first = op.after === undefined || op.after === op.under;
  const at = first
    ? others.findIndex(sameParent)
    : others.findIndex((each) => addressOf(each) === op.after) + 1;
  if (!first && at === 0) throw new ApiError(404, { code: "NOT_FOUND", error: "No such row." });
  const to = at === -1 ? others.length : at;
  return [...others.slice(0, to), moved, ...others.slice(to)];
}

function created(server: Server, body: unknown, id: string): unknown {
  const {
    after,
    under,
    body: text,
  } = body as {
    readonly after?: string;
    readonly under: string;
    readonly body: string;
  };
  const parent =
    under === ISSUE ? null : (server.nodes.find((node) => addressOf(node) === under) ?? null);
  const made = own(id, text, parent);
  const at = server.nodes.findIndex((node) => addressOf(node) === after);
  server.nodes =
    at === -1
      ? [...server.nodes, made]
      : [...server.nodes.slice(0, at + 1), made, ...server.nodes.slice(at + 1)];
  return { id, words_revision: "1" };
}

/** A turn of the server before it lands a request: undefined lands it at once, a promise lands it
 *  when it settles, and a refused promise lands nothing. */
type Turn = (request: WriteRequest) => Promise<void> | undefined;

/** Answers as the server does: each move of a batch in order, a post made once per key after the
 *  row it names, and an edit of a post's words. */
function moving(turn: Turn = () => undefined): Server["reply"] {
  const made = new Map<string, unknown>();
  return async (server, request) => {
    const key = server.sent.at(-1)?.key ?? "";
    await turn(request);
    if (isMove(request)) {
      const ops = (request.body as { readonly ops: readonly MoveOp[] }).ops;
      let nodes = server.nodes;
      for (const op of ops) nodes = movedOn(nodes, op);
      server.nodes = nodes;
      return {
        nodes: ops.map((op) => {
          const node = nodes.find((each) => addressOf(each) === op.node);
          return { address: op.node, revision: node?.revision ?? "", state: node?.state ?? "live" };
        }),
      };
    }
    if (isCreate(request)) {
      if (!made.has(key)) made.set(key, created(server, request.body, `c-made-${made.size + 1}`));
      return made.get(key);
    }
    return stores(server, request);
  };
}

/** Each move waits at the server until the test lands it, or refuses it, in the order they came. */
function gated(server: Server): {
  readonly land: () => Promise<void>;
  readonly refuse: (error: Error) => Promise<void>;
} {
  const gates: { readonly resolve: () => void; readonly reject: (error: Error) => void }[] = [];
  server.reply = moving((request) => {
    if (!isMove(request)) return undefined;
    const { promise, reject, resolve } = Promise.withResolvers<void>();
    gates.push({ reject, resolve });
    return promise;
  });
  let ended = 0;
  const next = async () => {
    await waitFor(() => expect(gates.length).toBeGreaterThan(ended));
    ended += 1;
    return gates[ended - 1];
  };
  return {
    land: async () => (await next())?.resolve(),
    refuse: async (error) => (await next())?.reject(error),
  };
}

const ids = (tree: Tree): string[] =>
  [...tree.view.container.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')].map(
    (row) => row.getAttribute("data-tree-row") ?? ""
  );

function drawn(tree: Tree): string[] {
  const rows = tree.view.container.querySelectorAll<HTMLElement>(
    '[role="treeitem"][data-tree-row]'
  );
  return [...rows].map((row) => {
    const box = row.querySelector<HTMLTextAreaElement>("textarea:not([data-tree-negative])");
    return box?.value ?? row.querySelector("[data-tree-words]")?.textContent?.trim() ?? "";
  });
}

const serverOrder = (server: Server) => server.nodes.map(rowOf);

/** Every order of rows the tree drew, each once, from now on. */
function watchOrder(tree: Tree): { readonly orders: string[][]; readonly stop: () => void } {
  const orders: string[][] = [];
  const take = () => {
    const now = ids(tree);
    if (orders.at(-1)?.join() !== now.join()) orders.push(now);
  };
  take();
  const observer = new MutationObserver(take);
  observer.observe(tree.view.container, { childList: true, subtree: true });
  return { orders, stop: () => observer.disconnect() };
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

async function selectRow(tree: Tree, id: string) {
  const row = tree.row(id);
  act(() => row.focus());
  await waitFor(() => expect(row.getAttribute("aria-selected")).toBe("true"));
}

const MOVES = new Set(["up", "down", "indent", "outdent"]);
const menuMoves = () =>
  [...(screen.queryByRole("menu")?.querySelectorAll("[data-tree-menu-act]") ?? [])]
    .map((each) => each.getAttribute("data-tree-menu-act") ?? "")
    .filter((act) => MOVES.has(act));

const menuItem = (act: string) => {
  const item = screen.getByRole("menu").querySelector<HTMLElement>(`[data-tree-menu-act="${act}"]`);
  if (item === null) throw new Error(`the menu has no ${act}`);
  return item;
};

test(`${HELD}+Shift+Down moves the selected row below the row after it in the frame of the key, sends one move after that row, and the order stands after a reload and for another reader`, () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([TWO, ONE, THREE]);
    expect(document.activeElement).toBe(tree.row(ONE));
    expect(tree.row(ONE).getAttribute("aria-selected")).toBe("true");
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
    expect(movesOf(server)).toEqual([
      {
        after: `dispatch://${KEY}/${TWO}`,
        node: `dispatch://${KEY}/${ONE}`,
        op: "move",
        under: ISSUE,
      },
    ]);
    leavePage(tree);

    const again = await openTree(READER.id, undefined, ONE);
    expect(ids(again)).toEqual([TWO, ONE, THREE]);
    leavePage(again);
    const other = await openTree(OTHER_READER, undefined, ONE);
    expect(ids(other)).toEqual([TWO, ONE, THREE]);
  }));

test(`${HELD}+Shift+Up moves the selected row above the row before it; at the first row Up, and at the last row Down, send nothing, move nothing and say nothing`, () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(moveKeys("up"));
    await selectRow(tree, THREE);
    await tree.user.keyboard(moveKeys("down"));
    await rest(50);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
    expect(tree.view.container.textContent).not.toContain(TREE_WORDS.reports.standsNowhere);

    await tree.user.keyboard(moveKeys("up"));
    expect(ids(tree)).toEqual([ONE, THREE, TWO]);
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, THREE, TWO]));
    expect(movesOf(server)).toMatchObject([
      { after: `dispatch://${KEY}/${ONE}`, node: `dispatch://${KEY}/${THREE}`, under: ISSUE },
    ]);
  }));

test("two presses before the first move is answered move the row two places: the rows change place once per press and never go back, the second move waits for the answer to the first, and nothing is refused", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    const watch = watchOrder(tree);
    await tree.user.keyboard(moveKeys("down"));
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([TWO, THREE, ONE]);
    await rest(30);
    expect(movesOf(server), "the second move waits for the answer to the first").toHaveLength(1);
    await server_.land();
    await server_.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, THREE, ONE]));
    await rest(100);
    watch.stop();
    expect(watch.orders).toEqual([
      [ONE, TWO, THREE],
      [TWO, ONE, THREE],
      [TWO, THREE, ONE],
    ]);
    expect(movesOf(server).map((op) => op.after)).toEqual([
      `dispatch://${KEY}/${TWO}`,
      `dispatch://${KEY}/${THREE}`,
    ]);
    expect(tree.view.container.textContent).not.toContain(TREE_WORDS.notes.changed);
  }));

const QUESTION = "ask/a-q";
const ANSWER = `${QUESTION}/answer`;
const RULES = ["requirement/r-one", "requirement/r-two", "requirement/r-three"];

/** An answered question of the reader's with three requirements written before its answer: the
 *  answer row stands last under it, and a requirement stands only under an answered question. */
function rulesUnderAQuestion(): ConversationNode[] {
  const question = answered(
    treeNode({
      author: [READER],
      child_count: 3,
      id: "a-q",
      kind: "ask",
      text: "Which reader holds the lease?",
      words_revision: "1",
    }),
    { at: "2026-12-20T11:00:00Z", text: "The first one." }
  );
  const rule = (id: string, text: string) =>
    treeNode({ id, kind: "requirement", revision: "1", state: "proposed", text }, question);
  return [
    question,
    rule("r-one", "The first reader holds it."),
    rule("r-two", "A second reader waits."),
    rule("r-three", "The lease ends with its reader."),
  ];
}

test("a requirement moved twice before the first answer sends the second move with the revision the first answer gave, so the server takes both", () =>
  withServer(async (server) => {
    server.nodes = rulesUnderAQuestion();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const [one, two, three] = RULES as [string, string, string];
    await selectRow(tree, one);
    await tree.user.keyboard(moveKeys("down"));
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([QUESTION, two, three, one, ANSWER]);
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree), "no row passes the answer").toEqual([QUESTION, two, three, one, ANSWER]);
    await server_.land();
    await server_.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([QUESTION, two, three, one]));
    expect(movesOf(server).map((op) => op.revision)).toEqual(["1", "2"]);
    await rest(100);
    expect(ids(tree)).toEqual([QUESTION, two, three, one, ANSWER]);
    expect(tree.view.container.textContent).not.toContain(TREE_WORDS.notes.changed);
  }));

test("in the field of a saved row, the key moves the row in the frame of the key, before the server answers, with the same field holding the focus, the words and the selection; the answer and the read after it move nothing", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    const field = await caretIn(tree, TWO, 4, 10);
    const watch = watchOrder(tree);
    await tree.user.keyboard(moveKeys("up"));
    expect(drawn(tree)).toEqual([SECOND, FIRST, THIRD]);
    expect(document.activeElement).toBe(field);
    expect(caret()).toEqual({ at: 4, row: TWO, to: 10 });
    expect(movesOf(server)).toHaveLength(1);
    await server_.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
    await rest(100);
    watch.stop();
    expect(watch.orders).toEqual([
      [ONE, TWO, THREE],
      [TWO, ONE, THREE],
    ]);
    expect(document.activeElement).toBe(field);
    expect(caret()).toEqual({ at: 4, row: TWO, to: 10 });
    expect(field.value).toBe(SECOND);
  }));

test("a move the server refuses puts the row back, and its field keeps the words not yet saved, the focus and the selection", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    const field = await caretIn(tree, TWO, SECOND.length);
    await tree.user.keyboard(" More");
    act(() => field.setSelectionRange(2, 6));
    await tree.user.keyboard(moveKeys("up"));
    expect(ids(tree)).toEqual([TWO, ONE, THREE]);
    await server_.refuse(new ApiError(403, { code: "FORBIDDEN", error: "Not yours." }));
    await waitFor(() => expect(ids(tree)).toEqual([ONE, TWO, THREE]));
    await rest(50);
    expect(document.activeElement).toBe(field);
    expect(field.value).toBe(`${SECOND} More`);
    expect(caret()).toEqual({ at: 2, row: TWO, to: 6 });
    expect(serverOrder(server)).toEqual([ONE, TWO, THREE]);
  }));

/** Whether the tree took each arrow key the page heard from now on, read once the key has gone
 *  through the whole page. */
function heardArrows(): { readonly taken: boolean[]; readonly stop: () => void } {
  const taken: boolean[] = [];
  const listen = (event: KeyboardEvent) => {
    if (event.key.startsWith("Arrow")) taken.push(event.defaultPrevented);
  };
  window.addEventListener("keydown", listen);
  return { stop: () => window.removeEventListener("keydown", listen), taken };
}

test("in a field, the key is the field's where the row cannot move that way: it is not taken, and nothing moves or is sent; where the row can move, it is taken", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, ONE, 3);
    const heard = heardArrows();
    await tree.user.keyboard(moveKeys("up"));
    await rest(50);
    expect(heard.taken, "Up at the first row is not taken").toEqual([false]);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
    expect(caret()).toEqual({ at: 3, row: ONE, to: 3 });

    await tree.user.keyboard(moveKeys("down"));
    heard.stop();
    expect(heard.taken, "Down at the first row is taken").toEqual([false, true]);
    expect(ids(tree)).toEqual([TWO, ONE, THREE]);
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
  }));

test(`Ctrl+Shift+Arrow, and ${NOT_HELD}+Shift+Arrow, are left to the field and to the page: nothing takes them, moves or is sent`, () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, 3);
    const heard = heardArrows();
    for (const way of ["up", "down"] as const) {
      await tree.user.keyboard(moveKeys(way, "Control"));
      await tree.user.keyboard(moveKeys(way, NOT_HELD));
    }
    expect(heard.taken).toEqual([false, false, false, false]);
    await selectRow(tree, TWO);
    await tree.user.keyboard(moveKeys("up", "Control"));
    await tree.user.keyboard(moveKeys("down", NOT_HELD));
    heard.stop();
    await rest(50);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
  }));

test("while a move cannot reach the server the row stays where the key put it and a second press waits; when the network is back both land in order and no row goes back", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    let offline = true;
    const reply = moving();
    server.reply = (given, request) =>
      offline && isMove(request)
        ? Promise.reject(new NetworkError(request.path, new TypeError("Failed to fetch")))
        : reply(given, request);
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    const watch = watchOrder(tree);
    await tree.user.keyboard(moveKeys("down"));
    await tree.user.keyboard(moveKeys("down"));
    await waitFor(() => expect(movesOf(server).length).toBeGreaterThan(0));
    await rest(100);
    expect(ids(tree)).toEqual([TWO, THREE, ONE]);
    expect(new Set(movesOf(server).map((op) => op.after)), "only the first move was tried").toEqual(
      new Set([`dispatch://${KEY}/${TWO}`])
    );
    offline = false;
    act(() => {
      window.dispatchEvent(new Event("online"));
    });
    // The write store tries again no sooner than 1 s after the failed try, on the page's own
    // clock, even when the network is back, so this waits on that clock.
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, THREE, ONE]), {
      timeout: 10_000,
    });
    await rest(100);
    watch.stop();
    expect(watch.orders).toEqual([
      [ONE, TWO, THREE],
      [TWO, ONE, THREE],
      [TWO, THREE, ONE],
    ]);
  }));

test("one Undo takes a move by the key back: the row goes back to its place on the server and in the tree", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(moveKeys("down"));
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
    await rest(50);
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, TWO, THREE]));
    await waitFor(() => expect(ids(tree)).toEqual([ONE, TWO, THREE]));
    expect(movesOf(server)).toHaveLength(2);
    expect(movesOf(server)[1]).toMatchObject({
      after: ISSUE,
      node: `dispatch://${KEY}/${ONE}`,
      under: ISSUE,
    });
  }));

test("a new row being written moves up and down past the rows beside it, and past another new row, with its words and caret; it is made where it was left, and stands there after a reload", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, THREE, THIRD.length);
    await tree.user.keyboard("{Enter}One new.{Enter}Two new.");
    expect(drawn(tree)).toEqual([FIRST, SECOND, THIRD, "One new.", "Two new."]);
    const line = caret().row;
    expect(line).not.toBeNull();
    act(() => (document.activeElement as HTMLTextAreaElement).setSelectionRange(1, 3));

    await tree.user.keyboard(moveKeys("up"));
    expect(drawn(tree)).toEqual([FIRST, SECOND, THIRD, "Two new.", "One new."]);
    expect(caret()).toEqual({ at: 1, row: line, to: 3 });
    await tree.user.keyboard(moveKeys("up"));
    await tree.user.keyboard(moveKeys("up"));
    expect(drawn(tree)).toEqual([FIRST, "Two new.", SECOND, THIRD, "One new."]);
    expect(caret()).toEqual({ at: 1, row: line, to: 3 });
    await tree.user.keyboard(moveKeys("down"));
    expect(drawn(tree)).toEqual([FIRST, SECOND, "Two new.", THIRD, "One new."]);

    await tree.user.keyboard("{Escape}");
    await waitFor(
      () =>
        expect(server.nodes.map((node) => node.text)).toEqual([
          FIRST,
          SECOND,
          "Two new.",
          THIRD,
          "One new.",
        ]),
      { timeout: 5000 }
    );
    leavePage(tree);
    const again = await openTree(READER.id, undefined, ONE);
    await waitFor(() =>
      expect(drawn(again)).toEqual([FIRST, SECOND, "Two new.", THIRD, "One new."])
    );
  }));

test("a saved row's menu offers Move up and Move down where the row may take them, in the order up, down, indent, outdent, and its Move down moves the row", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.click(
      within(tree.row(ONE)).getByRole("button", { name: TREE_WORDS.menu.label })
    );
    await waitFor(() => expect(menuMoves()).toEqual(["down"]));
    await tree.user.keyboard("{Escape}");
    await tree.user.click(
      within(tree.row(TWO)).getByRole("button", { name: TREE_WORDS.menu.label })
    );
    await waitFor(() => expect(menuMoves()).toEqual(["up", "down", "indent"]));
    expect(menuItem("up").textContent).toContain(TREE_WORDS.menu.up);
    await tree.user.click(menuItem("down"));
    expect(ids(tree)).toEqual([ONE, THREE, TWO]);
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, THREE, TWO]));
  }));

test("the bullet of a new row being written opens a menu of its moves; Move up moves it, the field gets the focus back, and the row is not made while the menu is open", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, THREE, THIRD.length);
    await tree.user.keyboard("{Enter}A new row.");
    const line = caret().row;
    if (line === null) throw new Error("Enter opened no new row");
    const field = document.activeElement;
    const bullet = tree.view.container.querySelector<HTMLElement>(
      `[data-tree-bullet="${CSS.escape(line)}"]`
    );
    if (bullet === null) throw new Error("the new row draws no bullet");
    await tree.user.click(bullet);
    await waitFor(() => expect(menuMoves()).toEqual(["up", "indent"]));
    await tree.user.click(menuItem("up"));
    expect(drawn(tree)).toEqual([FIRST, SECOND, "A new row.", THIRD]);
    await waitFor(() => expect(document.activeElement).toBe(field));
    expect(server.sent.filter(({ request }) => isCreate(request))).toEqual([]);
  }));
