import { expect } from "bun:test";
import { isMac } from "@legion/proof-editor/outliner-keys";
import { act, waitFor } from "@testing-library/react";
import { ApiError, type WriteRequest } from "../../api/client";
import type { ConversationNode } from "./conversation-wire";
import { KEY, READER, treeNode } from "./tree-fixtures";
import { editRow, rowOf, type Server, stores, type Tree } from "./tree-row-edit-fixtures";

export const ONE = "comment/c-one";
export const TWO = "comment/c-two";
export const THREE = "comment/c-three";
export const FIRST = "The first row.";
export const SECOND = "The second row.";
export const THIRD = "The third row.";
export const ISSUE = `dispatch://${KEY}`;
export const OTHER_READER = "second-reader";

/** The key held with Shift and an arrow to move a row here, and the one that is not it. */
export const HELD = isMac() ? "Meta" : "Alt";
export const NOT_HELD = isMac() ? "Alt" : "Meta";

export const moveKeys = (way: "up" | "down", held: string = HELD) =>
  `{${held}>}{Shift>}{${way === "up" ? "ArrowUp" : "ArrowDown"}}{/Shift}{/${held}}`;

export const own = (id: string, text: string, parent: ConversationNode | null = null) =>
  treeNode(
    { author: [READER], id, kind: "comment", revision: "1", text, words_revision: "1" },
    parent
  );

export function threeRows(): ConversationNode[] {
  return [own("c-one", FIRST), own("c-two", SECOND), own("c-three", THIRD)];
}

export interface MoveOp {
  readonly node: string;
  readonly op: string;
  readonly under: string;
  readonly after?: string;
  readonly revision?: string;
}

export const addressOf = (node: ConversationNode) =>
  node.kind === "comment" || node.kind === "ask"
    ? `dispatch://${KEY}/${rowOf(node)}`
    : `dispatch://${rowOf(node)}`;

export const isMove = (request: WriteRequest) => request.path.endsWith("/node-operations");
export const isCreate = (request: WriteRequest) =>
  request.method === "POST" && /^\/api\/v2\/issues\/[^/]+\/comments$/u.test(request.path);

export const movesOf = (server: Server): MoveOp[] =>
  server.sent.flatMap(({ request }) =>
    isMove(request) ? ((request.body as { readonly ops: readonly MoveOp[] }).ops ?? []) : []
  );

/** The nodes with the node `op` names moved under `under`, after `after` (first when it names
 *  `under`), its revision one higher, as the server writes a move; an old revision is refused. */
export function movedOn(nodes: readonly ConversationNode[], op: MoveOp): ConversationNode[] {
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
export function moving(turn: Turn = () => undefined): Server["reply"] {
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
export function gated(server: Server): {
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

export const ids = (tree: Tree): string[] =>
  [...tree.view.container.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')].map(
    (row) => row.getAttribute("data-tree-row") ?? ""
  );

export function drawn(tree: Tree): string[] {
  const rows = tree.view.container.querySelectorAll<HTMLElement>(
    '[role="treeitem"][data-tree-row]'
  );
  return [...rows].map((row) => {
    const box = row.querySelector<HTMLTextAreaElement>("textarea:not([data-tree-negative])");
    return box?.value ?? row.querySelector("[data-tree-words]")?.textContent?.trim() ?? "";
  });
}

export const serverOrder = (server: Server) => server.nodes.map(rowOf);

/** Every order of rows the tree drew, each once, from now on. */
export function watchOrder(tree: Tree): { readonly orders: string[][]; readonly stop: () => void } {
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

export function caret(): {
  readonly row: string | null;
  readonly at: number | null;
  readonly to: number | null;
} {
  const box = document.activeElement;
  if (!(box instanceof HTMLTextAreaElement)) return { at: null, row: null, to: null };
  const row = box.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? null;
  return { at: box.selectionStart, row, to: box.selectionEnd };
}

export async function caretIn(tree: Tree, id: string, start: number, end = start) {
  const field = await editRow(tree, id);
  act(() => field.setSelectionRange(start, end));
  return field;
}

export async function selectRow(tree: Tree, id: string) {
  const row = tree.row(id);
  act(() => row.focus());
  await waitFor(() => expect(row.getAttribute("aria-selected")).toBe("true"));
}
