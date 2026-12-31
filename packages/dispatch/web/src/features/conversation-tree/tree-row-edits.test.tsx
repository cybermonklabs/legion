import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { SendStoppedError } from "../writes/keyed-write";
import "../writes/kinds";
import { plainWrite, writesOf } from "../writes/write-store";
import ConversationTreeTab from "./ConversationTreeTab";
import { type ConversationNode, nodeOperationsRequest } from "./conversation-wire";
import {
  keptLinesEntry,
  LINE_SAVES_MS,
  lineSavesAnswered,
  rowLineKey,
  unsentLines,
} from "./kept-lines";
import {
  askReadOf,
  conversationPage,
  IDS,
  KEY,
  onShortWait,
  READER,
  sampleAsks,
  sampleNodes,
  treeNode,
} from "./tree-fixtures";
import {
  forgetTreeLineStores,
  POST_PAUSE_MS,
  resetTreeLineStores,
  treeLineStore,
} from "./tree-line-store";
import { editRequest, keepLines, readLines, type StoredNode } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  resetTreeLineStores();
});

const MY_QUESTION = "a-ask-mine";
const POST = `comment/${IDS.post}`;
const QUESTION = `ask/${MY_QUESTION}`;
const R1 = `requirement/${IDS.r1}`;
const C1 = `check/${IDS.c1}`;

const EDITS = [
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

interface Sent {
  readonly key: string;
  readonly login: string | undefined;
  readonly request: WriteRequest;
}

interface Server {
  nodes: ConversationNode[];
  readonly sent: Sent[];
  reply: (server: Server, request: WriteRequest) => Promise<unknown>;
  reads?: Promise<void>;
}

interface Tree {
  readonly client: QueryClient;
  readonly row: (id: string) => HTMLElement;
  readonly user: UserEvent;
  readonly view: RenderResult;
}

function nodesWithMyQuestion(): ConversationNode[] {
  return [
    ...sampleNodes(),
    treeNode({
      author: [READER],
      id: MY_QUESTION,
      kind: "ask",
      made_at: "2026-12-21T10:30:00Z",
      text: "How wide should the map be on a phone?",
    }),
  ];
}

function rowOf(node: ConversationNode): string {
  return `${node.kind}/${node.id}`;
}

function textOf(server: Server, row: string): string {
  return server.nodes.find((node) => rowOf(node) === row)?.text ?? "";
}

function opsOf(sent: Sent | undefined): readonly Op[] {
  return (sent?.request.body as { readonly ops?: readonly Op[] } | undefined)?.ops ?? [];
}

function changed(server: Server, row: string, text: string): void {
  server.nodes = server.nodes.map((node) =>
    rowOf(node) === row ? { ...node, revision: String(Number(node.revision) + 1), text } : node
  );
}

function nodeChanged(server: Server, row: string): ApiError {
  const node = server.nodes.find((each) => rowOf(each) === row);
  return new ApiError(409, {
    code: "NODE_CHANGED",
    error: "The node changed.",
    ...({ current_revision: node?.revision, node: `dispatch://${row}` } as object),
  });
}

async function stores(server: Server, request: WriteRequest): Promise<unknown> {
  const body = request.body as {
    readonly body?: string;
    readonly question?: string;
    readonly ops?: readonly Op[];
  };
  const route = /^\/api\/(?:v1\/comments|v2\/asks)\/([^/]+)$/u.exec(request.path);
  if (request.method === "PATCH" && route !== null) {
    const id = decodeURIComponent(route[1] ?? "");
    const text = body.body ?? body.question ?? "";
    server.nodes = server.nodes.map((node) => (node.id === id ? { ...node, text } : node));
    return { id };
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

async function withServer(body: (server: Server) => Promise<void>): Promise<void> {
  const server: Server = { nodes: nodesWithMyQuestion(), reply: stores, sent: [] };
  answerRequests(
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
    return conversationPage(server.nodes);
  }) as never);
  const send = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    bounds: { readonly key: string; readonly login?: string }
  ) => {
    server.sent.push({ key: bounds.key, login: bounds.login, request });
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

function treeClient(login: string): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

async function openTree(
  login: string = READER.id,
  client = treeClient(login),
  shows: string = POST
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
  await waitFor(() => expect(row(shows)).toBeTruthy());
  return { client, row, user: userEvent.setup(), view };
}

function leavePage(tree: Tree): void {
  views.splice(views.indexOf(tree.view), 1);
  tree.view.unmount();
}

function closeTab(tree: Tree, server: Server): void {
  const entry = keptLinesEntry(READER.id, KEY);
  const kept = window.localStorage.getItem(entry) ?? "[]";
  const sent = server.sent.length;
  server.reply = () => new Promise(() => undefined);
  leavePage(tree);
  resetTreeLineStores();
  window.localStorage.setItem(entry, kept);
  server.sent.splice(sent);
}

function fieldOf(row: HTMLElement): HTMLTextAreaElement | null {
  return within(row).queryByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel });
}

async function editRow(tree: Tree, id: string): Promise<HTMLTextAreaElement> {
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

function noteOf(row: HTMLElement): string {
  return row.querySelector("[data-tree-note]")?.textContent ?? "";
}

const rest = (ms: number) => act(() => Bun.sleep(ms));

const keptWrites = () =>
  Object.keys(window.sessionStorage).filter((name) => name.startsWith("dispatch.write:"));

for (const { kind, row: id } of EDITS) {
  test(`an edit of a saved ${kind} refused after its page was left keeps the words in the row, with its note, when the tree opens again, and sends nothing more`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      await first.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const isNode = kind === "requirement" || kind === "check";
      if (isNode) {
        expect(opsOf(server.sent[0])).toEqual([
          {
            node: `dispatch://${id}`,
            op: "text",
            revision: kind === "check" ? "44" : "41",
            text: `${before} Mine.`,
          },
        ]);
      }
      leavePage(first);
      if (isNode) changed(server, id, "Somebody's newer words.");
      answer.reject(
        isNode
          ? nodeChanged(server, id)
          : new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." })
      );
      await rest(20);

      const again = await openTree();
      await waitFor(
        () => expect(again.row(id).textContent, "the refused words are gone").toContain(" Mine."),
        { timeout: 500 }
      );
      expect(noteOf(again.row(id))).toBe(
        isNode
          ? TREE_WORDS.notes.textChanged
          : TREE_WORDS.notes.textUnsaved("This row takes no edit.")
      );
      expect(fieldOf(again.row(id))).toBeNull();
      expect(
        again.row(id).querySelector("[data-tree-fields]"),
        "the row keeps its by-line"
      ).not.toBeNull();
      await rest(50);
      expect(server.sent).toHaveLength(1);
    }));

  test(`an edit of a saved ${kind} that gets no answer after its page was left is neither shown to nor sent for another person who signs in; its person's next opening sends it again under its key, and Ctrl+Z takes it back once`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      await first.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      leavePage(first);
      answer.reject(new SendStoppedError());
      await rest(20);
      server.reply = stores;

      const bob = await openTree("bob");
      await rest(50);
      expect(bob.row(id).textContent).not.toContain(" Mine.");
      expect(server.sent).toHaveLength(1);
      leavePage(bob);

      const again = await openTree();
      await waitFor(() => expect(server.sent, "the kept edit was not sent again").toHaveLength(2), {
        timeout: 500,
      });
      expect(server.sent[1]?.key).toBe(server.sent[0]?.key ?? "");
      expect(server.sent[1]?.login).toBe(READER.id);
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine.`));
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(again.row(id).textContent).toContain(" Mine.");

      act(() => again.row(id).focus());
      await again.user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(textOf(server, id)).toBe(before));
      await again.user.keyboard("{Control>}z{/Control}");
      await rest(50);
      expect(server.sent).toHaveLength(3);
    }));

  test(`words typed into a saved ${kind} stand in its open field when the tab was closed with the caret in it and the tree opens again, and leaving the field saves them`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      first.view.container.remove();
      forgetTreeLineStores();

      const again = await openTree();
      const kept = await waitFor(
        () => {
          const found = fieldOf(again.row(id));
          if (found === null) throw new Error("the words typed before the tab closed are gone");
          return found;
        },
        { timeout: 500 }
      );
      expect(kept.value).toBe(`${before} Mine.`);
      expect(document.activeElement).toBe(kept);
      expect(server.sent).toHaveLength(0);
      act(() => kept.blur());
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine.`));
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      leavePage(first);
      await rest(20);
      expect(server.sent).toHaveLength(1);
    }));

  test(`a saved ${kind} opened and left as it was sends nothing and leaves nothing in the browser, and one emptied shows its saved words again`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      await editRow(tree, id);
      expect(readLines(READER.id, KEY)).toEqual([]);
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(fieldOf(tree.row(id))).toBeNull());

      const field = await editRow(tree, id);
      await tree.user.clear(field);
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(fieldOf(tree.row(id))).toBeNull());
      expect(tree.row(id).textContent).toContain(before);
      await rest(50);
      expect(server.sent, "the emptied row was sent").toEqual([]);
      expect(readLines(READER.id, KEY)).toEqual([]);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind !== "post" && each.kind !== "question"
)) {
  test(`a saved ${kind} whose edit the server answers as already stored, opened again before the tree is read again, takes the next words at the revision that edit gave`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const reads = Promise.withResolvers<void>();
      server.reply = async (each, request) => {
        await stores(each, request);
        each.reply = stores;
        each.reads = reads.promise;
        throw new ApiError(409, { code: "KEY_COMMITTED", error: "It is stored." });
      };
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await rest(20);
      const again = await editRow(tree, id);
      expect(again.value).toBe(`${before} Mine.`);
      await tree.user.type(again, " More.");
      await tree.user.keyboard("{Escape}");
      await rest(20);
      reads.resolve();
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine. More.`));
      expect(server.sent).toHaveLength(2);
      expect(noteOf(tree.row(id))).toBe("");
    }));
}

for (const [refused, writing, kinds] of [
  [POST, R1, ["post", "requirement"]],
  [R1, POST, ["requirement", "post"]],
] as const) {
  test(`a refusal of the edit of a saved ${kinds[0]} while the person writes in a ${kinds[1]} leaves the ${kinds[1]} open with its words, and the ${kinds[0]} keeps its words closed with the note`, () =>
    withServer(async (server) => {
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const tree = await openTree();
      const first = await editRow(tree, refused);
      await tree.user.type(first, " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const writingBefore = textOf(server, writing);
      const field = await editRow(tree, writing);
      await tree.user.type(field, " Still here.");
      const isNode = refused === R1;
      if (isNode) changed(server, refused, "Somebody's newer words.");
      answer.reject(
        isNode
          ? nodeChanged(server, refused)
          : new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." })
      );
      await rest(50);
      const open = fieldOf(tree.row(writing));
      expect(open?.value, "the words of the open row are gone").toBe(
        `${writingBefore} Still here.`
      );
      expect(document.activeElement).toBe(open);
      expect(fieldOf(tree.row(refused)), "the refused words took the open field").toBeNull();
      expect(tree.row(refused).textContent).toContain(" Mine.");
      expect(noteOf(tree.row(refused))).toBe(
        isNode
          ? TREE_WORDS.notes.textChanged
          : TREE_WORDS.notes.textUnsaved("This row takes no edit.")
      );
      expect(server.sent).toHaveLength(1);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "question"
)) {
  test(`an edit of a saved ${kind} whose send had no answer when the page was left, over which somebody saves newer words, sends nothing when the same tab opens the tree again within five minutes, and its words stay in the row with the note`, () =>
    withServer(async (server) => {
      server.reply = () => new Promise(() => undefined);
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      await first.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      leavePage(first);
      forgetTreeLineStores();
      expect(keptWrites(), "the page's store of writes keeps the edit").toEqual([]);
      changed(server, id, "Somebody's newer words.");
      server.reply = stores;

      const again = await openTree();
      await waitFor(() => expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textChanged), {
        timeout: 500,
      });
      expect(again.row(id).textContent).toContain(" Mine.");
      await rest(50);
      expect(server.sent).toHaveLength(1);
      expect(textOf(server, id)).toBe("Somebody's newer words.");
      expect(keptWrites()).toEqual([]);
    }));

  test(`Ctrl+Z of an edit of a saved ${kind} goes out from the kept rows: an undo whose send had no answer when the page was left sends nothing over newer words when the same tab opens the tree again, and its words stay in the row with the note`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine.`));
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      server.reply = () => new Promise(() => undefined);
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(server.sent).toHaveLength(2));
      leavePage(tree);
      forgetTreeLineStores();
      expect(keptWrites(), "the page's store of writes keeps the undo").toEqual([]);
      changed(server, id, "Somebody's newer words.");
      server.reply = stores;

      const again = await openTree();
      await waitFor(() => expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textChanged), {
        timeout: 500,
      });
      expect(again.row(id).textContent).toContain(before);
      await rest(50);
      expect(server.sent).toHaveLength(2);
      expect(textOf(server, id)).toBe("Somebody's newer words.");
    }));
}

for (const { kind, row: id } of EDITS) {
  test(`a first edit of a saved ${kind} that gets no answer and a second one that is stored: the first is never sent again`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const tree = await openTree();
      const first = await editRow(tree, id);
      await tree.user.type(first, " One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const second = await editRow(tree, id);
      await tree.user.type(second, " Two.");
      await tree.user.keyboard("{Escape}");
      server.reply = stores;
      answer.reject(new SendStoppedError());
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} One. Two.`));
      const count = server.sent.length;
      await rest(80);
      leavePage(tree);
      const again = await openTree();
      await rest(80);
      expect(server.sent, "the first edit went out again").toHaveLength(count);
      expect(textOf(server, id)).toBe(`${before} One. Two.`);
      expect(again.row(id).textContent).toContain(" One. Two.");
      expect(readLines(READER.id, KEY)).toEqual([]);
      expect(keptWrites()).toEqual([]);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "requirement" || each.kind === "check"
)) {
  for (const meanwhile of ["nobody else changes it", "somebody else changes it"] as const) {
    test(`a saved ${kind} whose first edit is stored but not yet answered, and whose second words wait for that answer when the page is loaded again: ${meanwhile}, and after the load the second words ${meanwhile === "nobody else changes it" ? "go out at the revision the read brings" : "stand in the row with the note"}`, () =>
      withServer(async (server) => {
        const before = textOf(server, id);
        const held = Promise.withResolvers<void>();
        server.reply = async (now, request) => {
          const answer = await stores(now, request);
          await held.promise;
          return answer;
        };
        const first = await openTree();
        await first.user.type(await editRow(first, id), " One.");
        await first.user.keyboard("{Escape}");
        await waitFor(() => expect(textOf(server, id)).toBe(`${before} One.`));
        await first.user.type(await editRow(first, id), " Two.");
        await first.user.keyboard("{Escape}");
        await rest(50);
        expect(server.sent, "the second words did not wait for the first answer").toHaveLength(1);
        leavePage(first);
        forgetTreeLineStores();
        if (meanwhile === "somebody else changes it") changed(server, id, "Somebody's words.");
        const read = server.nodes.find((node) => rowOf(node) === id)?.revision;
        server.reply = stores;

        const again = await openTree();
        if (meanwhile === "nobody else changes it") {
          await waitFor(() => expect(textOf(server, id)).toBe(`${before} One. Two.`));
          expect(opsOf(server.sent.at(-1)).map((op) => op.revision)).toEqual([read]);
          await waitFor(() => expect(noteOf(again.row(id))).toBe(""));
        } else {
          await waitFor(() => expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textChanged));
          expect(textOf(server, id)).toBe("Somebody's words.");
        }
        expect(again.row(id).textContent).toContain(`${before} One. Two.`);
        const count = server.sent.length;
        await rest(50);
        expect(server.sent).toHaveLength(count);
      }));
  }
}

function wordsSent(sent: Sent): string {
  const body = sent.request.body as { readonly body?: string; readonly question?: string };
  return body.body ?? body.question ?? "";
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "question"
)) {
  test(`a saved ${kind} edited three times, with the first answer held and the tree left for another page and opened again before the third edit, shows the second words when it comes back and ends with the third words on the server; no send of the second words comes after the third`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const held = Promise.withResolvers<void>();
      server.reply = async (now, request) => {
        server.reply = stores;
        await held.promise;
        return stores(now, request);
      };
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await tree.user.type(await editRow(tree, id), " Two.");
      await tree.user.keyboard("{Escape}");
      const second = `${before} One. Two.`;
      leavePage(tree);

      const back = await openTree(READER.id, tree.client);
      expect(back.row(id).textContent).toContain(second);
      const field = await editRow(back, id);
      expect(field.value).toBe(second);
      await back.user.type(field, " Three.");
      await back.user.keyboard("{Escape}");
      const third = `${second} Three.`;
      await rest(50);
      held.resolve();
      await waitFor(() => expect(textOf(server, id)).toBe(third));
      await rest(50);
      const words = server.sent.map(wordsSent);
      expect(words.lastIndexOf(second), "the second words went out after the third").toBeLessThan(
        Math.max(words.indexOf(third), 0)
      );
      expect(textOf(server, id)).toBe(third);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "requirement"
)) {
  test(`a saved ${kind} whose edit was stored but whose answer was lost loses its note at the first read made after the loss, before the next try`, () =>
    withServer(async (server) => {
      server.reply = async (now, request) => {
        server.reply = stores;
        await stores(now, request);
        throw new SendStoppedError();
      };
      const tree = await openTree();
      const read = Promise.withResolvers<void>();
      server.reads = read.promise;
      await tree.user.type(await editRow(tree, id), " Mine.");
      const mine = fieldOf(tree.row(id))?.value ?? "";
      await tree.user.keyboard("{Escape}");
      const unanswered = TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer);
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(unanswered));
      read.resolve();
      await rest(100);
      expect(noteOf(tree.row(id))).toBe("");
      expect(tree.row(id).textContent).toContain(mine);
      expect(server.sent).toHaveLength(1);
    }));
}

for (const { kind, row: id } of EDITS) {
  test(`Ctrl+Z on a saved ${kind} that shows refused words sends nothing and keeps the words with their note; once the row is emptied, Ctrl+Z puts back the words from before its last stored edit, and never over words somebody else has stored since`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      const isNode = kind === "requirement" || kind === "check";
      const theirs = "Somebody's newer words.";
      if (isNode) changed(server, id, theirs);
      else {
        server.reply = () =>
          Promise.reject(
            new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." })
          );
      }
      await tree.user.type(await editRow(tree, id), " Twice.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() =>
        expect(noteOf(tree.row(id))).toBe(
          isNode
            ? TREE_WORDS.notes.textChanged
            : TREE_WORDS.notes.textUnsaved("This row takes no edit.")
        )
      );
      server.reply = stores;
      const sent = server.sent.length;
      const stored = textOf(server, id);
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await rest(50);
      expect(server.sent, "the undo went to words the row does not show").toHaveLength(sent);
      expect(textOf(server, id)).toBe(stored);
      expect(tree.row(id).textContent).toContain(`${before} Mine. Twice.`);

      await tree.user.clear(await editRow(tree, id));
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      if (!isNode) {
        await waitFor(() => expect(textOf(server, id)).toBe(before));
        return;
      }
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(TREE_WORDS.notes.undoChanged));
      await rest(50);
      expect(server.sent, "the undo replaced somebody else's words").toHaveLength(sent);
      expect(textOf(server, id)).toBe(theirs);
      expect(tree.row(id).textContent).toContain(theirs);
    }));

  test(`Ctrl+Z twice after two edits of a saved ${kind} puts back the words between them and then the first ones`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      for (const more of [" Mine.", " Twice."]) {
        await tree.user.type(await editRow(tree, id), more);
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      }
      expect(textOf(server, id)).toBe(`${before} Mine. Twice.`);
      for (const words of [`${before} Mine.`, before]) {
        act(() => tree.row(id).focus());
        await tree.user.keyboard("{Control>}z{/Control}");
        await waitFor(() => expect(textOf(server, id)).toBe(words));
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      }
      expect(noteOf(tree.row(id))).toBe("");
    }));
}

const SHORT_PAUSE_MS = 100;

test("one Ctrl+Z after the words of a saved post were saved at each pause and when the row was left puts back the words from before the row was opened, and the next one those of the opening before", () =>
  onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withServer(async (server) => {
      const before = textOf(server, POST);
      const tree = await openTree();
      await editRow(tree, POST);
      await tree.user.paste(" One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      await editRow(tree, POST);
      for (const [words, stored] of [
        [" Two.", "One. Two."],
        [" Three.", "One. Two. Three."],
      ] as const) {
        await tree.user.paste(words);
        await waitFor(() => expect(textOf(server, POST)).toBe(`${before} ${stored}`));
        await rest(50);
      }
      await tree.user.paste(" Four.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, POST)).toBe(`${before} One. Two. Three. Four.`);
      for (const words of [`${before} One.`, before]) {
        act(() => tree.row(POST).focus());
        await tree.user.keyboard("{Control>}z{/Control}");
        await waitFor(() => expect(textOf(server, POST)).toBe(words));
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      }
      expect(noteOf(tree.row(POST))).toBe("");
    })
  ));

test("an edit of a saved post whose words went back to those from before at the next pause leaves nothing for Ctrl+Z", () =>
  onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withServer(async (server) => {
      const before = textOf(server, POST);
      const tree = await openTree();
      const field = await editRow(tree, POST);
      await tree.user.type(field, "!");
      await waitFor(() => expect(textOf(server, POST)).toBe(`${before}!`));
      await rest(50);
      await tree.user.keyboard("{Backspace}");
      await waitFor(() => expect(textOf(server, POST)).toBe(before));
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      const sent = server.sent.length;
      act(() => tree.row(POST).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await rest(50);
      expect(server.sent).toHaveLength(sent);
      expect(noteOf(tree.row(POST))).toBe("");
    })
  ));

async function withHeldPauses(body: (endPauses: () => void) => Promise<void>): Promise<void> {
  const held = new Map<unknown, () => void>();
  const { clearTimeout: clear, setTimeout: arm } = window;
  window.setTimeout = ((run: () => void, ms?: number) => {
    const timer = arm.call(window, run, ms);
    if (ms === POST_PAUSE_MS) held.set(timer, run);
    return timer;
  }) as typeof window.setTimeout;
  window.clearTimeout = ((timer?: number) => {
    held.delete(timer);
    clear.call(window, timer);
  }) as typeof window.clearTimeout;
  try {
    await body(() => {
      const pauses = [...held];
      for (const [timer] of pauses) window.clearTimeout(timer as number);
      act(() => {
        for (const [, run] of pauses) run();
      });
    });
  } finally {
    Object.assign(window, { clearTimeout: clear, setTimeout: arm });
  }
}

test("a saved post sends nothing at its pause while its calendar is open", async () => {
  await withHeldPauses((endPauses) =>
    withServer(async (server) => {
      answerRequests(
        http.get("/api/v1/issues/:key/collaborators", () => Response.json([])),
        http.get("/api/v2/users", () =>
          Response.json({ items: [], limit: 200, offset: 0, total: 0 })
        )
      );
      const before = textOf(server, POST);
      const tree = await openTree();
      const field = await editRow(tree, POST);
      await tree.user.paste(" Due ");
      await tree.user.keyboard("@date");
      await tree.user.keyboard("{Enter}");
      const calendar = await waitFor(() => {
        const found = document.querySelector<HTMLElement>('[aria-label="Pick a date"]');
        if (found === null) throw new Error("Enter opened no calendar");
        return found;
      });
      endPauses();
      await rest(20);
      expect(server.sent, "half of the words went out behind the calendar").toEqual([]);
      expect(fieldOf(tree.row(POST))).toBe(field);
      await tree.user.click(within(calendar).getByRole("button", { name: "Insert date" }));
      endPauses();
      await waitFor(() => expect(server.sent).toHaveLength(1));
      expect(textOf(server, POST)).toStartWith(`${before} Due `);
      expect(textOf(server, POST)).not.toContain("@date");
    })
  );
});

for (const { kind, row: id } of EDITS.slice(0, 2)) {
  test(`the words of a saved ${kind} put back after an edit that got no answer add no Ctrl+Z of their own: one Ctrl+Z takes back the edit before that`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      server.reply = () => Promise.reject(new SendStoppedError());
      await tree.user.type(await editRow(tree, id), " Not this.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(noteOf(tree.row(id))).not.toBe(""));
      const field = await editRow(tree, id);
      await tree.user.clear(field);
      await tree.user.paste(`${before} Mine.`);
      server.reply = stores;
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, id)).toBe(`${before} Mine.`);
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(textOf(server, id)).toBe(before), { timeout: 1_000 });
    }));
}

for (const { kind, row: id } of EDITS) {
  test(`the late answer of an edit of a saved ${kind} does not take newer words of the row away until the next read`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const request = server.sent[0]?.request as WriteRequest;
      const mine = await stores(server, request);
      expect(textOf(server, id)).toBe(`${before} Mine.`);
      changed(server, id, "Somebody's newer words.");
      await act(() => tree.client.invalidateQueries());

      const reads = Promise.withResolvers<void>();
      server.reads = reads.promise;
      answer.resolve(mine);
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      await rest(20);
      expect(tree.row(id).textContent).toContain("Somebody's newer words.");
      expect(tree.row(id).textContent).not.toContain("Mine.");
      reads.resolve();
      await rest(20);
      expect(tree.row(id).textContent).toContain("Somebody's newer words.");
      expect(server.sent).toHaveLength(1);
    }));
}

test("Reject of a requirement whose only check shows refused words keeps those words, and Ctrl+Z brings the check back with them and their note", () =>
  withServer(async (server) => {
    const before = textOf(server, C1);
    const refusal = TREE_WORDS.notes.textUnsaved("This row takes no edit.");
    server.reply = () =>
      Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." }));
    const tree = await openTree();
    await tree.user.type(await editRow(tree, C1), " Mine.");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(noteOf(tree.row(C1))).toBe(refusal));
    server.reply = stores;
    await tree.user.click(
      within(tree.row(R1)).getByRole("button", { name: TREE_WORDS.acts.reject })
    );
    await waitFor(() => expect(server.sent).toHaveLength(2));
    expect(opsOf(server.sent[1]).map((op) => [op.node, op.op])).toEqual([
      [`dispatch://${R1}`, "delete"],
      [`dispatch://${C1}`, "delete"],
    ]);
    const stateOf = (row: string) =>
      tree.row(row).querySelector("[data-tree-state]")?.getAttribute("data-tree-state");
    await waitFor(() => expect(stateOf(C1)).toBe("rejected"));
    await rest(50);
    act(() => tree.row(R1).focus());
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(server.sent).toHaveLength(3));
    expect(opsOf(server.sent[2]).map((op) => [op.node, op.op])).toEqual([
      [`dispatch://${R1}`, "restore"],
      [`dispatch://${C1}`, "restore"],
    ]);
    await waitFor(() => expect(stateOf(C1)).toBe("proposed"));
    expect(tree.row(C1).textContent, "the refused words are gone").toContain(`${before} Mine.`);
    expect(noteOf(tree.row(C1))).toBe(refusal);
    await rest(50);
    expect(server.sent).toHaveLength(3);
    expect(textOf(server, C1)).toBe(before);
  }));

test("a requirement whose edit was stored but whose answer was lost, opened again and typed on before the read ends its note, sends the next words at the revision the stored edit gave, and no note says that somebody changed it", () =>
  withServer(async (server) => {
    const before = textOf(server, R1);
    server.reply = async (now, request) => {
      server.reply = stores;
      await stores(now, request);
      throw new SendStoppedError();
    };
    const tree = await openTree();
    const read = Promise.withResolvers<void>();
    server.reads = read.promise;
    await tree.user.type(await editRow(tree, R1), " Mine.");
    await tree.user.keyboard("{Escape}");
    const unanswered = TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer);
    await waitFor(() => expect(noteOf(tree.row(R1))).toBe(unanswered));
    const field = await editRow(tree, R1);
    await tree.user.type(field, " Twice.");
    read.resolve();
    await rest(100);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(textOf(server, R1)).toBe(`${before} Mine. Twice.`));
    expect(opsOf(server.sent.at(-1))).toEqual([
      { node: `dispatch://${R1}`, op: "text", revision: "42", text: `${before} Mine. Twice.` },
    ]);
    await rest(50);
    expect(noteOf(tree.row(R1))).toBe("");
  }));

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "requirement"
)) {
  test(`a saved ${kind} whose send was stopped on its way and stored only after the read that followed the loss loses its note when the try two seconds later gets the stored answer under the same key`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const late = Promise.withResolvers<void>();
      const answers = new Map<string, Promise<unknown>>();
      server.reply = (now, request) => {
        const key = server.sent.at(-1)?.key ?? "";
        const held = answers.get(key);
        if (held !== undefined) return held;
        answers.set(
          key,
          late.promise.then(() => stores(now, request))
        );
        return Promise.reject(new SendStoppedError());
      };
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      const unanswered = TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer);
      await onFakeClock(async () => {
        await userOnFakeClock().type(field, "{Escape}", { skipClick: true });
        await tick(1_000, 50);
        expect(noteOf(tree.row(id)), "the read before the save was stored ended the note").toBe(
          unanswered
        );
        late.resolve();
        await tick(500, 50);
        expect(textOf(server, id)).toBe(`${before} Mine.`);
        expect(noteOf(tree.row(id)), "the note went before the second try").toBe(unanswered);
        await tick(1_000, 50);
        expect(noteOf(tree.row(id))).toBe("");
      });
      expect(server.sent.map((sent) => sent.key)).toEqual([
        server.sent[0]?.key ?? "",
        server.sent[0]?.key ?? "",
      ]);
      expect(tree.row(id).textContent).toContain(`${before} Mine.`);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "requirement" || each.kind === "check"
)) {
  test(`an edit of a saved ${kind} refused because somebody else stored the same words meanwhile loses its note at the read after the refusal, and nothing more is sent`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      changed(server, id, `${before} Mine.`);
      const read = Promise.withResolvers<void>();
      server.reads = read.promise;
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(TREE_WORDS.notes.textChanged));
      read.resolve();
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(""));
      await rest(50);
      expect(server.sent).toHaveLength(1);
      expect(tree.row(id).textContent).toContain(`${before} Mine.`);
    }));
}

test("a requirement saved as new words and emptied back to its old ones while that save is out, whose send is stopped and stored only after the read that followed, ends with the old words on the server and in the row and no note", () =>
  withServer(async (server) => {
    const old = textOf(server, R1);
    const late = Promise.withResolvers<void>();
    const stopped = Promise.withResolvers<void>();
    const answers = new Map<string, Promise<unknown>>();
    server.reply = (now, request) => {
      const key = server.sent.at(-1)?.key ?? "";
      const held = answers.get(key);
      if (held !== undefined) return held;
      if (answers.size > 0) return stores(now, request);
      answers.set(
        key,
        late.promise.then(() => stores(now, request))
      );
      return stopped.promise.then(() => Promise.reject(new SendStoppedError()));
    };
    const tree = await openTree();
    await tree.user.type(await editRow(tree, R1), " New.");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(1));
    await tree.user.clear(await editRow(tree, R1));
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(fieldOf(tree.row(R1))).toBeNull());
    expect(tree.row(R1).textContent).toContain(old);
    stopped.resolve();
    await rest(100);
    late.resolve();
    await waitFor(() => expect(server.sent).toHaveLength(3), { timeout: 3_000 });
    expect(server.sent[1]?.key, "the stopped save was not tried again under its key").toBe(
      server.sent[0]?.key ?? ""
    );
    expect(opsOf(server.sent[2])).toEqual([
      { node: `dispatch://${R1}`, op: "text", revision: "42", text: old },
    ]);
    await waitFor(() => expect(textOf(server, R1)).toBe(old));
    await rest(50);
    expect(noteOf(tree.row(R1))).toBe("");
    expect(tree.row(R1).textContent).toContain(old);
    expect(tree.row(R1).textContent).not.toContain(" New.");
  }));

test("when the tree opens, the last row with kept words stands open in its own place with its by-line; another row's kept words go out once the read shows it still holds what they were made on, and a row changed since keeps them with the note and sends nothing", () =>
  withServer(async (server) => {
    const post = textOf(server, POST);
    const rule = textOf(server, R1);
    const check = textOf(server, C1);
    const negative = server.nodes.find((node) => rowOf(node) === C1)?.attributes.negative_control;
    changed(server, C1, "Somebody's newer words.");
    const plain = await openTree();
    const drawnBefore = drawnRows(plain);
    leavePage(plain);
    resetTreeLineStores();
    keepLines(READER.id, KEY, [
      {
        after: null,
        key: `line:row:${R1}`,
        kind: "requirement",
        parent: null,
        savedText: rule,
        stored: { id: IDS.r1, kind: "requirement", revision: "41" },
        text: `${rule} Kept.`,
      },
      {
        after: null,
        key: `line:row:${C1}`,
        kind: "check",
        negative,
        parent: null,
        savedNegative: negative,
        savedText: check,
        stored: { id: IDS.c1, kind: "check", revision: "44" },
        text: `${check} Kept.`,
      },
      {
        after: null,
        key: `line:row:${POST}`,
        kind: "post",
        parent: null,
        savedText: post,
        stored: { id: IDS.post, kind: "comment" },
        text: `${post} Kept.`,
      },
    ]);
    const tree = await openTree();
    const field = await waitFor(
      () => {
        const found = fieldOf(tree.row(POST));
        if (found === null) throw new Error("the post's kept words are not open in its own row");
        return found;
      },
      { timeout: 500 }
    );
    expect(field.value).toBe(`${post} Kept.`);
    expect(tree.row(POST).querySelector("[data-tree-fields]")).not.toBeNull();
    expect(drawnRows(tree)).toEqual(drawnBefore);
    await waitFor(() => expect(textOf(server, R1)).toBe(`${rule} Kept.`));
    expect(server.sent.map(opsOf)).toEqual([
      [{ node: `dispatch://${R1}`, op: "text", revision: "41", text: `${rule} Kept.` }],
    ]);
    await waitFor(() => expect(noteOf(tree.row(C1))).toBe(TREE_WORDS.notes.textChanged));
    expect(tree.row(C1).textContent).toContain(`${check} Kept.`);
    await rest(50);
    expect(server.sent).toHaveLength(1);
  }));

function drawnRows(tree: Tree): string[] {
  return [...tree.view.container.querySelectorAll("[data-tree-row]")].map(
    (each) => each.getAttribute("data-tree-row") ?? ""
  );
}

test("a second tab of the same browser follows an edit of a saved row: it shows the words typed in the first, takes up a change made there, and the words are saved once", () =>
  withServer(async (server) => {
    const before = textOf(server, POST);
    const first = await openTree();
    const field = await editRow(first, POST);
    await first.user.type(field, " Mine.");
    first.view.container.remove();
    forgetTreeLineStores();

    const second = await openTree();
    const shown = await waitFor(
      () => {
        const found = fieldOf(second.row(POST));
        if (found === null) throw new Error("the second tab does not show the words of the first");
        return found;
      },
      { timeout: 500 }
    );
    expect(shown.value).toBe(`${before} Mine.`);
    await second.user.type(shown, " More.");
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry(READER.id, KEY) }));
    });
    await waitFor(() => expect(fieldOf(first.row(POST))?.value).toBe(`${before} Mine. More.`));
    act(() => shown.blur());
    await waitFor(() => expect(textOf(server, POST)).toBe(`${before} Mine. More.`));
    await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry(READER.id, KEY) }));
    });
    leavePage(first);
    leavePage(second);
    await rest(20);
    expect(server.sent).toHaveLength(1);
  }));

test("letters typed in a new row under a proposal, while a second tab stores that row, stay in the row: none of them accepts or deletes the proposal", () =>
  withServer(async (server) => {
    const lost = () => Promise.reject(new SendStoppedError());
    server.reply = lost;
    const tree = await openTree();
    act(() => tree.row(C1).focus());
    await waitFor(() => expect(tree.row(C1).getAttribute("aria-selected")).toBe("true"));
    await tree.user.keyboard("{Enter}");
    const newRow = () =>
      tree.view.container.querySelector<HTMLTextAreaElement>("[data-tree-line] textarea");
    const field = await waitFor(() => {
      const found = newRow();
      if (found === null) throw new Error("Enter opened no row to write in");
      return found;
    });
    await tree.user.type(field, "Begun.");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(1));
    await rest(5);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(newRow()?.value).toBe("Begun."));

    server.nodes = [
      ...server.nodes,
      treeNode({ author: [READER], id: "stored", kind: "comment", text: "Begun." }),
    ];
    const entry = keptLinesEntry(READER.id, KEY);
    act(() => {
      window.localStorage.removeItem(entry);
      window.dispatchEvent(new StorageEvent("storage", { key: entry }));
    });
    await tree.user.keyboard(" a r");
    await rest(20);
    expect(server.sent.slice(1).map(({ request }) => request)).toEqual([]);
    expect(newRow()?.value).toBe("Begun. a r");
    expect(document.activeElement).toBe(newRow());

    server.reply = () => Promise.resolve({ id: "stored" });
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(3));
    expect(server.sent[1]?.key).toBe(server.sent[0]?.key as string);
    expect(server.sent[2]?.request).toMatchObject({
      body: { body: "Begun. a r" },
      method: "PATCH",
    });
  }));

test("Enter in a new row that a second tab deleted opens the next row in its place", () =>
  withServer(async (server) => {
    const tree = await openTree();
    act(() => tree.row(C1).focus());
    await waitFor(() => expect(tree.row(C1).getAttribute("aria-selected")).toBe("true"));
    const lines = () => [
      ...tree.view.container.querySelectorAll<HTMLTextAreaElement>("[data-tree-line] textarea"),
    ];
    const placed = () => {
      const items = tree.view.getAllByRole("treeitem");
      const at = items.findIndex((item) => item.contains(lines()[0] ?? null));
      return [at, items[at]?.getAttribute("aria-level")];
    };
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(lines()).toHaveLength(1));
    await tree.user.keyboard("Begun.");
    const place = placed();
    expect(place[0]).toBeGreaterThan(0);
    const entry = keptLinesEntry(READER.id, KEY);
    act(() => {
      window.localStorage.removeItem(entry);
      window.dispatchEvent(new StorageEvent("storage", { key: entry }));
    });
    expect(lines().map(({ value }) => value)).toEqual(["Begun."]);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(lines().map(({ value }) => value)).toEqual([""]));
    expect(placed()).toEqual(place);
    await tree.user.keyboard("Next.{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(1));
    expect(server.sent[0]?.request.body).toMatchObject({
      after: `dispatch://${C1}`,
      body: "Next.",
      under: `dispatch://${C1}`,
    });
  }));

for (const key of ["{Enter}", "e"]) {
  test(`a new row that was saved and holds more words in another tab opens with ${key === "e" ? "e" : "Enter"} in this one, and its words are saved once when it is left`, () =>
    withServer(async (server) => {
      const tree = await openTree();
      const entry = keptLinesEntry(READER.id, KEY);
      const begun = "Begun in the other tab";
      const node = server.nodes.find((each) => rowOf(each) === POST);
      if (node === undefined) throw new Error("the fixture holds no post");
      server.nodes = [...server.nodes, { ...node, id: "c-new", text: begun }];
      const line = {
        after: null,
        key: "line:new",
        kind: "post",
        parent: null,
        savedText: begun,
        stored: { id: "c-new", kind: "comment" },
        text: `${begun}, and more.`,
      };
      act(() => {
        window.localStorage.setItem(entry, JSON.stringify([line]));
        window.dispatchEvent(new StorageEvent("storage", { key: entry }));
      });
      const shown = await waitFor(() => {
        const row = tree.view
          .getAllByRole("treeitem")
          .find((each) => each.textContent?.includes(line.text));
        if (row === undefined) throw new Error("this tab does not show the words of the other");
        return row;
      });
      act(() => shown.focus());
      await tree.user.keyboard(key);
      const field = await tree.view.findByDisplayValue(line.text, {}, { timeout: 500 });
      expect(document.activeElement).toBe(field);
      act(() => field.blur());
      await waitFor(() => expect(textOf(server, "comment/c-new")).toBe(line.text));
      await rest(20);
      expect(server.sent).toHaveLength(1);
    }));
}

for (const { kind, row: id } of EDITS) {
  for (const way of ["closed", "open"] as const) {
    test(`words typed into a saved ${kind}, whose row somebody else changed while ${way === "closed" ? "the tab was closed" : "it was open"}, are not sent over the newer words when the row is left; they stay with the note and go out once their person changes them`, () =>
      withServer(async (server) => {
        const before = textOf(server, id);
        const theirs = "Somebody's newer words.";
        const closed: Tree[] = [];
        let tree = await openTree();
        await tree.user.type(await editRow(tree, id), " Mine.");
        if (way === "closed") {
          closed.push(tree);
          tree.view.container.remove();
          forgetTreeLineStores();
          changed(server, id, theirs);
          tree = await openTree();
          await waitFor(() => expect(fieldOf(tree.row(id))?.value).toBe(`${before} Mine.`));
          await rest(100);
        } else {
          changed(server, id, theirs);
          await act(() => tree.client.invalidateQueries());
        }
        act(() => fieldOf(tree.row(id))?.blur());
        await waitFor(() => expect(noteOf(tree.row(id))).toBe(TREE_WORDS.notes.textChanged), {
          timeout: 2_000,
        });
        await act(() => tree.client.invalidateQueries());
        await rest(50);
        expect(noteOf(tree.row(id)), "the next read took the note away").toBe(
          TREE_WORDS.notes.textChanged
        );
        expect(textOf(server, id), "the newer words were replaced").toBe(theirs);
        expect(tree.row(id).textContent).toContain(`${before} Mine.`);

        for (const each of closed) leavePage(each);
        await rest(20);
        expect(textOf(server, id), "the closed tab sent its words").toBe(theirs);
        await tree.user.type(await editRow(tree, id), " Still.");
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine. Still.`));
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        expect(noteOf(tree.row(id))).toBe("");
      }));
  }
}

for (const { kind, row: id } of EDITS) {
  test(`a saved ${kind} opened in one tab is not seen by a second tab until a letter is typed, and the second tab never takes away a letter it has not read`, () => {
    const node = nodesWithMyQuestion().find((each) => rowOf(each) === id);
    if (node === undefined) throw new Error(`the fixture holds no ${id}`);
    const [type, held] = id.split("/") as [StoredNode["kind"], string];
    const line = {
      after: null,
      key: rowLineKey(id),
      kind,
      parent: null,
      savedText: node.text,
      stored: { id: held, kind: type },
      text: node.text,
    };
    const entry = keptLinesEntry(READER.id, KEY);
    const heard = () => window.dispatchEvent(new StorageEvent("storage", { key: entry }));
    const first = treeLineStore(READER.id, KEY);
    forgetTreeLineStores();
    const second = treeLineStore(READER.id, KEY);
    const textIn = (store: typeof first) => store.snapshot().lines.map((each) => each.text);

    first.open(line);
    heard();
    expect(textIn(first)).toEqual([node.text]);
    expect(textIn(second), "a row with nothing unsaved reached the second tab").toEqual([]);

    first.type(line.key, "N");
    heard();
    expect(textIn(second)).toEqual(["N"]);

    first.type(line.key, node.text);
    heard();
    expect(textIn(first), "the first tab lost its open row").toEqual([node.text]);
    expect(textIn(second)).toEqual([]);

    first.type(line.key, "Ne");
    second.drop([line.key]);
    heard();
    expect(textIn(first), "the second tab took the letters away").toEqual(["Ne"]);
    expect(textIn(second)).toEqual(["Ne"]);
  });
}

for (const { kind, row: id } of EDITS) {
  test(`signing out asks about words of a saved ${kind} that are not saved: while the field is open, after a save without an answer and after a refusal, and not once they are saved; it waits for a save on its way, for two seconds at most`, () =>
    withServer(async (server) => {
      const asked = [{ key: expect.any(String), label: `Words in the conversation of ${KEY}` }];
      const held = Promise.withResolvers<never>();
      server.reply = () => held.promise;
      const tree = await openTree();
      expect(unsentLines(READER.id)).toEqual([]);
      const field = await editRow(tree, id);
      expect(unsentLines(READER.id), "an open field with nothing typed").toEqual([]);
      await tree.user.type(field, " Mine.");
      expect(unsentLines(READER.id), "typed, not left").toEqual(asked);
      expect(unsentLines("bob"), "another person").toEqual([]);
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await onFakeClock(async () => {
        let ended = false;
        void lineSavesAnswered(READER.id)?.then(() => {
          ended = true;
        });
        await tick(LINE_SAVES_MS - 100, 50);
        expect(ended, "the wait ended before its two seconds").toBe(false);
        await tick(200, 50);
        expect(ended, "the wait went on after its two seconds").toBe(true);
      });
      expect(unsentLines(READER.id), "still on its way").toEqual(asked);
      const answered = lineSavesAnswered(READER.id);
      await act(async () => held.reject(new SendStoppedError()));
      const refusedAt = Date.now();
      await act(async () => answered);
      expect(Date.now() - refusedAt, "an answer ends the wait").toBeLessThan(LINE_SAVES_MS / 2);
      expect(unsentLines(READER.id), "without an answer").toEqual(asked);

      leavePage(tree);
      forgetTreeLineStores();
      server.reply = () =>
        Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." }));
      const again = await openTree();
      await waitFor(() =>
        expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textUnsaved("This row takes no edit."))
      );
      expect(unsentLines(READER.id), "refused").toEqual(asked);

      server.reply = stores;
      await again.user.type(await editRow(again, id), " Again.");
      await again.user.keyboard("{Escape}");
      await waitFor(() => expect(textOf(server, id)).toContain("Mine. Again."));
      await waitFor(() => expect(unsentLines(READER.id)).toEqual([]));
    }));
}

const EARLIER_KEY = "0b5a8c1e-6f2d-4a37-9c84-1d7e3f5b2a60";

function keptByAnEarlierPage(server: Server, row: string, text: string): void {
  const [kind = "", id = ""] = row.split("/");
  const revision = server.nodes.find((node) => rowOf(node) === row)?.revision ?? "";
  const request =
    editRequest({ id, kind: kind as StoredNode["kind"] }, text) ??
    nodeOperationsRequest(KEY, [{ node: `dispatch://${row}`, op: "text", revision, text }]);
  window.sessionStorage.setItem(
    `dispatch.write:${EARLIER_KEY}`,
    JSON.stringify({
      carried: request.method,
      detail: null,
      issue: KEY,
      key: EARLIER_KEY,
      keyed: true,
      kind: plainWrite.name,
      label: "Save the words",
      login: READER.id,
      made: "saved",
      presentation: "indicator",
      pressedAt: Date.now() - 1_000,
      request,
      sent: true,
      state: { status: "sending" },
      target: null,
      version: 1,
    })
  );
}

async function reloaded(): Promise<Tree> {
  const client = treeClient(READER.id);
  writesOf(client).resume(READER.id);
  return openTree(READER.id, client);
}

for (const { kind, row: id } of EDITS) {
  const isNode = kind === "requirement" || kind === "check";

  test(`an edit of a saved ${kind} that a page of an earlier build kept without an answer ${isNode ? "goes out once, at its own revision and under its key" : "stands in the row with the note, is not sent by itself, and is stored once the person opens the row and leaves it"}`, () =>
    withServer(async (server) => {
      const mine = `${textOf(server, id)} Mine.`;
      keptByAnEarlierPage(server, id, mine);
      const tree = await reloaded();
      if (!isNode) {
        await waitFor(
          () =>
            expect(noteOf(tree.row(id))).toBe(
              TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer)
            ),
          { timeout: 500 }
        );
        expect(tree.row(id).textContent).toContain(mine);
        expect(fieldOf(tree.row(id)), "the row took the caret").toBeNull();
        await act(() => tree.client.invalidateQueries());
        await rest(50);
        expect(server.sent).toEqual([]);
        expect((await editRow(tree, id)).value).toBe(mine);
        await tree.user.keyboard("{Escape}");
      }
      await waitFor(() => expect(textOf(server, id)).toBe(mine), { timeout: 500 });
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]), { timeout: 500 });
      await rest(50);
      expect(server.sent).toHaveLength(1);
      if (isNode) expect(server.sent[0]?.key).toBe(EARLIER_KEY);
      expect(noteOf(tree.row(id))).toBe("");
      expect(tree.row(id).textContent).toContain(mine);
      expect(keptWrites()).toEqual([]);
    }));

  test(`an edit of a saved ${kind} that a page of an earlier build kept without an answer, over which somebody saved newer words, does not replace them and stays in the row with a note`, () =>
    withServer(async (server) => {
      const mine = `${textOf(server, id)} Mine.`;
      keptByAnEarlierPage(server, id, mine);
      changed(server, id, "Somebody's newer words.");
      const tree = await reloaded();
      await waitFor(
        () =>
          expect(noteOf(tree.row(id))).toBe(
            isNode
              ? TREE_WORDS.notes.textChanged
              : TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer)
          ),
        { timeout: 500 }
      );
      await rest(50);
      expect(tree.row(id).textContent).toContain(mine);
      expect(textOf(server, id)).toBe("Somebody's newer words.");
      expect(server.sent).toEqual([]);
      expect(keptWrites()).toEqual([]);
    }));

  test(`an edit of a saved ${kind} that a page of an earlier build kept without an answer, though it was stored, leaves no note and nothing kept`, () =>
    withServer(async (server) => {
      const mine = `${textOf(server, id)} Mine.`;
      keptByAnEarlierPage(server, id, mine);
      changed(server, id, mine);
      const tree = await reloaded();
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]), { timeout: 500 });
      await rest(50);
      expect(tree.row(id).textContent).toContain(mine);
      expect(noteOf(tree.row(id))).toBe("");
      expect(server.sent).toEqual([]);
    }));
}

for (const { kind, row: id } of EDITS) {
  test(`words typed into a saved ${kind} that somebody deletes while the tab is closed stand in an open field when the tree opens again, say why they are not saved once the field is left, and leave the keys working`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const first = await openTree();
      await first.user.type(await editRow(first, id), " Mine.");
      closeTab(first, server);
      server.nodes = server.nodes.filter((node) => rowOf(node) !== id);
      server.reply = () =>
        Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "This row was deleted." }));

      const line = `line:row:${id}`;
      const again = await openTree(READER.id, undefined, line);
      const field = within(again.row(line)).getByRole<HTMLTextAreaElement>("textbox", {
        name: TREE_WORDS.fieldLabel,
      });
      expect(field.value).toBe(`${before} Mine.`);
      expect(document.activeElement).toBe(field);
      await rest(100);
      await again.user.keyboard("{Escape}");
      await waitFor(() =>
        expect(again.row(line).textContent).toContain(
          TREE_WORDS.notes.textUnsaved("This row was deleted.")
        )
      );
      expect(again.row(line).textContent).toContain(`${before} Mine.`);
      expect(again.row(line).getAttribute("aria-selected")).toBe("true");
      await again.user.keyboard("j");
      expect(again.row(line).getAttribute("aria-selected"), "j moved nothing").toBe("false");
      const sent = server.sent.length;
      await act(() => again.client.invalidateQueries());
      await rest(50);
      expect(server.sent, "the refused words were sent again").toHaveLength(sent);
      expect(again.row(line).textContent).toContain(`${before} Mine.`);
    }));
}
