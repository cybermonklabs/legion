import { expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode, ConversationPage } from "./conversation-wire";
import { keptLinesEntry } from "./kept-lines";
import {
  askReadOf,
  conversationPage,
  IDS,
  KEY,
  nodeId,
  READ_MARK_ANSWERS,
  READER,
  sampleAsks,
  sampleNodes,
  treeNode,
} from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { TREE_WORDS } from "./tree-words";

const MY_QUESTION = "a-ask-mine";
export const POST = `comment/${IDS.post}`;
const QUESTION = `ask/${MY_QUESTION}`;
export const R1 = `requirement/${IDS.r1}`;
export const C1 = `check/${IDS.c1}`;

export const EDITS = [
  { kind: "post", row: POST },
  { kind: "question", row: QUESTION },
  { kind: "requirement", row: R1 },
  { kind: "check", row: C1 },
] as const;

interface Op {
  readonly node: string;
  readonly op: string;
  readonly text?: string;
  readonly revision?: string;
}

interface Placed {
  readonly after?: string;
  readonly kind?: "requirement" | "check";
  readonly op?: string;
  readonly text?: string;
  readonly under?: string;
}

export interface Sent {
  readonly key: string;
  readonly login: string | undefined;
  readonly request: WriteRequest;
}

export interface Server {
  nodes: ConversationNode[];
  readonly sent: Sent[];
  reply: (server: Server, request: WriteRequest) => Promise<unknown>;
  reads?: Promise<void>;
  page?: Partial<ConversationPage>;
  readonly answers: Map<string, { readonly request: string; readonly answer: Promise<unknown> }>;
}

export interface Tree {
  readonly client: QueryClient;
  readonly row: (id: string) => HTMLElement;
  readonly user: UserEvent;
  readonly view: RenderResult;
}

const isPosted = (node: ConversationNode) => node.kind === "comment" || node.kind === "ask";

export function nodesWithMyQuestion(): ConversationNode[] {
  const nodes = [
    ...sampleNodes(),
    treeNode({
      author: [READER],
      id: MY_QUESTION,
      kind: "ask",
      made_at: "2026-12-21T10:30:00Z",
      text: "How wide should the map be on a phone?",
    }),
  ];
  return nodes.map((node) => (isPosted(node) ? { ...node, words_revision: "3" } : node));
}

export function rowOf(node: ConversationNode): string {
  return `${node.kind}/${node.id}`;
}

export function textOf(server: Server, row: string): string {
  return server.nodes.find((node) => rowOf(node) === row)?.text ?? "";
}

export function opsOf(sent: Sent | undefined): readonly Op[] {
  return (sent?.request.body as { readonly ops?: readonly Op[] } | undefined)?.ops ?? [];
}

export function changed(server: Server, row: string, text: string): void {
  server.nodes = server.nodes.map((node) => {
    if (rowOf(node) !== row) return node;
    return isPosted(node)
      ? { ...node, text, words_revision: String(Number(node.words_revision) + 1) }
      : { ...node, revision: String(Number(node.revision) + 1), text };
  });
}

export function nodeChanged(server: Server, row: string): ApiError {
  const node = server.nodes.find((each) => rowOf(each) === row);
  const current =
    node !== undefined && isPosted(node)
      ? { current_words_revision: node.words_revision }
      : { current_revision: node?.revision };
  return new ApiError(409, {
    code: "NODE_CHANGED",
    error: "The node changed.",
    ...({ ...current, node: `dispatch://${row}` } as object),
  });
}

const keyOf = new WeakMap<WriteRequest, string>();

export function stores(server: Server, request: WriteRequest): Promise<unknown> {
  const key = keyOf.get(request);
  const asked = JSON.stringify(request);
  const before = key === undefined ? undefined : server.answers.get(key);
  if (before !== undefined) {
    if (before.request === asked) return before.answer;
    return Promise.reject(new ApiError(422, { code: "KEY_REUSED", error: "Key reused." }));
  }
  const answer = written(server, request);
  answer.catch(() => undefined);
  if (key !== undefined) server.answers.set(key, { answer, request: asked });
  return answer;
}

export function answerOf(server: Server, sent: Sent | undefined): Promise<unknown> | undefined {
  return server.answers.get(sent?.key ?? "")?.answer;
}

let made = 100;

const idIn = (address: unknown): string => String(address).split("/").at(-1) ?? "";

function created(server: Server, { body, method, path }: WriteRequest): unknown {
  const given = body as Placed & {
    readonly body?: string;
    readonly ops?: readonly Placed[];
    readonly question?: string;
  };
  const op = given.ops?.[0];
  const route = /\/(comment|ask)s$/u.exec(path)?.[1] as "comment" | "ask" | undefined;
  const kind = route ?? (op?.op === "create" ? op.kind : undefined);
  if (method !== "POST" || kind === undefined) return undefined;
  const { after, under } = route === undefined ? (op ?? {}) : given;
  const id = nodeId(made++);
  const parent = server.nodes.find((node) => node.id === idIn(under)) ?? null;
  const text = given.body ?? given.question ?? op?.text ?? "";
  const node = treeNode({ author: [READER], id, kind, revision: "1", text }, parent);
  const above = server.nodes.findIndex((each) => each.id === idIn(after));
  const at = above === -1 ? (after === undefined ? server.nodes.length : 0) : above + 1;
  server.nodes = [...server.nodes.slice(0, at), node, ...server.nodes.slice(at)];
  return route === undefined
    ? { nodes: [{ address: `dispatch://${kind}/${id}`, revision: "1" }] }
    : { id };
}

function takenBack(server: Server, { method, path }: WriteRequest): boolean {
  const gone = /^\/api\/(?:v2\/comments\/([^/]+)|v1\/asks\/([^/]+)\/resolve)$/u.exec(path);
  if (gone === null || method !== (gone[1] === undefined ? "POST" : "DELETE")) return false;
  const id = decodeURIComponent(gone[1] ?? gone[2] ?? "");
  if (!server.nodes.some((node) => node.id === id)) {
    throw new ApiError(404, { code: "NOT_FOUND", error: "No such node." });
  }
  server.nodes = server.nodes.filter((node) => node.id !== id);
  return true;
}

async function written(server: Server, request: WriteRequest): Promise<unknown> {
  const creation = created(server, request);
  if (creation !== undefined) return creation;
  if (takenBack(server, request)) return {};
  const body = request.body as {
    readonly body?: string;
    readonly question?: string;
    readonly ops?: readonly Op[];
    readonly words_revision?: string | null;
  };
  const route = /^\/api\/(?:v1\/comments|v2\/asks)\/([^/]+)$/u.exec(request.path);
  if (request.method === "PATCH" && route !== null) {
    const id = decodeURIComponent(route[1] ?? "");
    const kind = request.path.startsWith("/api/v1/comments/") ? "comment" : "ask";
    const node = server.nodes.find((each) => each.id === id && each.kind === kind);
    if (node === undefined) throw new ApiError(404, { code: "NOT_FOUND", error: "No such node." });
    if (typeof body.words_revision === "string" && body.words_revision !== node.words_revision) {
      throw nodeChanged(server, rowOf(node));
    }
    const text = body.body ?? body.question ?? "";
    const words_revision = String(Number(node.words_revision ?? "0") + 1);
    server.nodes = server.nodes.map((each) =>
      each === node ? { ...each, text, words_revision } : each
    );
    return { id, words_revision };
  }
  const ops = body.ops ?? [];
  const nodeAt = (op: Op) => server.nodes.find((node) => `dispatch://${rowOf(node)}` === op.node);
  for (const op of ops) {
    const node = nodeAt(op);
    if (node === undefined) throw new ApiError(404, { code: "NOT_FOUND", error: "No such node." });
    if (op.revision !== undefined && op.revision !== node.revision) {
      throw nodeChanged(server, rowOf(node));
    }
  }
  const nodes = ops.map((op) => {
    const node = nodeAt(op);
    const revision = String(Number(node?.revision) + 1);
    const state = op.op === "delete" ? "rejected" : op.op === "restore" ? "proposed" : node?.state;
    server.nodes = server.nodes.map((each) =>
      each === node
        ? {
            ...each,
            revision,
            ...(state === undefined ? {} : { state }),
            ...(op.op === "text" ? { text: op.text ?? "" } : {}),
          }
        : each
    );
    return {
      address: op.node,
      revision,
      state: op.op === "delete" ? "gone" : (state ?? "proposed"),
    };
  });
  return { nodes };
}

const views: RenderResult[] = [];

export async function withServer(body: (server: Server) => Promise<void>): Promise<void> {
  const server: Server = {
    answers: new Map(),
    nodes: nodesWithMyQuestion(),
    reply: stores,
    sent: [],
  };
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json(sampleAsks(server.nodes))),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(sampleAsks(server.nodes), String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    await server.reads;
    return conversationPage(server.nodes, server.page);
  }) as never);
  const send = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    bounds: { readonly key: string; readonly login?: string }
  ) => {
    server.sent.push({ key: bounds.key, login: bounds.login, request });
    keyOf.set(request, bounds.key);
    return server.reply(server, request);
  }) as never);
  try {
    await body(server);
  } finally {
    for (const view of views.splice(0)) view.unmount();
    await act(() => Bun.sleep(0));
    get.mockRestore();
    send.mockRestore();
  }
}

export function treeClient(login: string): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

export async function openTree(
  login: string = READER.id,
  client = treeClient(login),
  shows: string | null = POST
): Promise<Tree> {
  const view = render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab isClosed={false} issueKey={KEY} />
      </KeymapProvider>
    </QueryClientProvider>
  );
  views.push(view);
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`the tree draws no row ${id}`);
    return found;
  };
  if (shows !== null) await waitFor(() => expect(row(shows)).toBeTruthy());
  return { client, row, user: userEvent.setup(), view };
}

export function leavePage(tree: Tree): void {
  views.splice(views.indexOf(tree.view), 1);
  tree.view.unmount();
}

export function closeTab(tree: Tree, server: Server): void {
  const entry = keptLinesEntry(READER.id, KEY);
  const kept = window.localStorage.getItem(entry) ?? "[]";
  const sent = server.sent.length;
  server.reply = () => new Promise(() => undefined);
  leavePage(tree);
  resetTreeLineStores();
  window.localStorage.setItem(entry, kept);
  server.sent.splice(sent);
}

export function fieldOf(row: HTMLElement): HTMLTextAreaElement | null {
  return within(row).queryByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel });
}

export async function editRow(tree: Tree, id: string): Promise<HTMLTextAreaElement> {
  const row = tree.row(id);
  act(() => row.focus());
  await waitFor(() => expect(row.getAttribute("aria-selected")).toBe("true"));
  await tree.user.keyboard("e");
  return waitFor(() => {
    const field = fieldOf(tree.row(id));
    if (field === null) throw new Error(`e opened no field in ${id}`);
    return field;
  });
}

export function noteOf(row: HTMLElement): string {
  return row.querySelector("[data-tree-note]")?.textContent ?? "";
}

export const rest = (ms: number) => act(() => Bun.sleep(ms));

export const keptWrites = () =>
  Object.keys(window.sessionStorage).filter((name) => name.startsWith("dispatch.write:"));
