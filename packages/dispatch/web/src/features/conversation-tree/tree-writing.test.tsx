import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Comment, IssueAskRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { readTextReferences } from "../refs/text-references";
import { KeymapProvider } from "../shell/KeymapProvider";
import { SendStoppedError } from "../writes/keyed-write";
import ConversationTreeTab from "./ConversationTreeTab";
import {
  type ConversationNode,
  conversationTreeKey,
  type SupersedeOperation,
} from "./conversation-wire";
import {
  answered,
  askReadOf,
  branchSuperseded,
  conversationPage,
  IDS,
  KEY,
  MarkServer,
  onShortWait,
  READER,
  sampleAsks,
  sampleNodes,
  supersessionOf,
  treeNode,
  withShortWait,
} from "./tree-fixtures";
import { forgetTreeLineStores } from "./tree-line-store";
import { keepLines, readLines } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";
import { NEW_POST_PAUSE_MS, POST_PAUSE_MS } from "./useTreeLines";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
});

const Q1 = `ask/${IDS.q1}`;
const ANSWER = `${Q1}/answer`;
const Q1_ADDRESS = `dispatch://${KEY}/ask/${IDS.q1}`;

interface Sent {
  readonly body: {
    readonly body: string;
    readonly under: string;
    readonly after?: string;
    readonly responds_to?: string;
    readonly ops?: readonly Record<string, unknown>[];
  };
}

interface Store {
  nodes: ConversationNode[];
  readonly sent: Sent[];
  held: Promise<void> | undefined;
  heldRead?: Promise<void>;
  deleted?: string[];
  asked?: string[];
  reworded?: { readonly id: string; readonly words: string }[];
  retracted?: string[];
  askedAt?: Record<string, unknown>[];
  holdDelete?: Promise<void>;
  refuseDelete?: ApiError;
  refuseWrite?: ApiError;
  refuseReword?: Error;
  refuseRead?: Error;
  rewordTries?: number;
  asks?: IssueAskRow[];
  comments?: Record<string, Comment>;
  readonly marks?: MarkServer;
  holdMark?: Promise<void>;
  refuseMark?: ApiError;
}

function addressOf(node: ConversationNode): string {
  return `dispatch://${KEY}/${node.kind}/${node.id}`;
}

function write(store: Store, body: Sent["body"]): { readonly id: string } {
  const top = body.under === `dispatch://${KEY}`;
  const parent = store.nodes.find(
    (node) => addressOf(node) === body.under || `dispatch://${node.kind}/${node.id}` === body.under
  );
  if (parent === undefined && !top) throw new ApiError(400, { code: "UNDER_INPUT" });
  const above = store.nodes.findIndex(
    (node) =>
      addressOf(node) === (body.after ?? body.under) ||
      `dispatch://${node.kind}/${node.id}` === (body.after ?? body.under)
  );
  const id = `c-new-${store.sent.length - 1}`;
  const written: ConversationNode = {
    attributes: {},
    author: [READER],
    child_count: 0,
    id,
    kind: "comment",
    made_at: new Date().toISOString(),
    parent:
      parent === undefined
        ? null
        : { first_line: "", id: parent.id, kind: parent.kind, supertag: parent.supertag },
    rank: "a0",
    role: "tree",
    state: "live",
    supertag: "comment",
    text: body.body,
    visibility: "project",
  };
  const at = body.after === undefined || above === -1 ? store.nodes.length : above + 1;
  store.nodes = [...store.nodes.slice(0, at), written, ...store.nodes.slice(at)];
  return { id };
}

async function withTree(
  store: Store,
  body: (tree: {
    readonly client: QueryClient;
    readonly readAt: () => number | undefined;
    readonly row: (id: string) => HTMLElement;
    readonly user: ReturnType<typeof userEvent.setup>;
  }) => Promise<void>
): Promise<void> {
  const client = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, retryDelay: 0 },
    },
  });
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () =>
      Response.json(store.asks ?? sampleAsks(store.nodes))
    ),
    http.get("/api/v1/comments/:id", ({ params }) => {
      const comment = store.comments?.[String(params.id)];
      return comment === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json({ comment, replaced_session: null, replies: [] });
    }),
    http.get("/api/v1/issues/:key/collaborators", () => Response.json([])),
    http.get("/api/v2/users", () => Response.json({ items: [], limit: 200, offset: 0, total: 0 })),
    http.get("/api/v2/projects/:project/architecture", () =>
      Response.json({ components: [], edges: [] })
    ),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(store.asks ?? sampleAsks(store.nodes), String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER.id });
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    await store.heldRead;
    if (store.refuseRead !== undefined) throw store.refuseRead;
    return conversationPage(store.nodes);
  }) as never);
  const send = spyOn(api, "send").mockImplementation((async (request: {
    method: string;
    path: string;
    body: unknown;
  }) => {
    const deleting = /^\/api\/v2\/comments\/([^/]+)$/u.exec(request.path);
    if (request.method === "DELETE" && deleting !== null) {
      const id = decodeURIComponent(deleting[1] ?? "");
      store.deleted = [...(store.deleted ?? []), id];
      await store.holdDelete;
      if (store.refuseDelete !== undefined) throw store.refuseDelete;
      store.nodes = store.nodes.map((node) =>
        node.id === id
          ? { ...node, deleted_at: new Date().toISOString(), deleted_by: READER, state: "deleted" }
          : node
      );
      return null;
    }
    const rewording = /^\/api\/v2\/asks\/([^/]+)$/u.exec(request.path);
    if (request.method === "PATCH" && rewording !== null) {
      store.rewordTries = (store.rewordTries ?? 0) + 1;
      if (store.refuseReword !== undefined) throw store.refuseReword;
      await store.held;
      const id = decodeURIComponent(rewording[1] ?? "");
      const words = (request.body as { readonly question: string }).question;
      store.reworded = [...(store.reworded ?? []), { id, words }];
      store.nodes = store.nodes.map((node) => (node.id === id ? { ...node, text: words } : node));
      return { id };
    }
    const editing = /^\/api\/v1\/comments\/([^/]+)$/u.exec(request.path);
    if (request.method === "PATCH" && editing !== null) {
      store.rewordTries = (store.rewordTries ?? 0) + 1;
      if (store.refuseReword !== undefined) throw store.refuseReword;
      await store.held;
      const id = decodeURIComponent(editing[1] ?? "");
      const words = (request.body as { readonly body: string }).body;
      store.reworded = [...(store.reworded ?? []), { id, words }];
      store.nodes = store.nodes.map((node) => (node.id === id ? { ...node, text: words } : node));
      return { id };
    }
    const retracting = /^\/api\/v1\/asks\/([^/]+)\/resolve$/u.exec(request.path);
    if (request.method === "POST" && retracting !== null) {
      const id = decodeURIComponent(retracting[1] ?? "");
      store.retracted = [...(store.retracted ?? []), id];
      store.nodes = store.nodes.map((node) =>
        node.id === id
          ? { ...node, resolution: { kind: "retracted", reason: "", by: READER, at: "" } as never }
          : node
      );
      return null;
    }
    if (request.path.endsWith("/asks")) {
      const asked = request.body as { readonly question: string; readonly under: string };
      store.askedAt = [...(store.askedAt ?? []), request.body as Record<string, unknown>];
      store.asked = [...(store.asked ?? []), asked.question];
      return { id: `a-new-${(store.asked ?? []).length - 1}` };
    }
    if (request.path.endsWith("/node-operations")) {
      const ops = (request.body as { readonly ops: readonly { readonly kind?: string }[] }).ops;
      store.sent.push({ body: request.body as Sent["body"] });
      if (store.refuseWrite !== undefined) throw store.refuseWrite;
      await store.held;
      if (ops[0]?.kind === "supersession") {
        await store.holdMark;
        if (store.refuseMark !== undefined) throw store.refuseMark;
      }
      const marked = store.marks?.answer(
        store.nodes,
        ops[0] as SupersedeOperation,
        String(100 + store.sent.length)
      );
      if (marked !== undefined) {
        store.nodes = marked.nodes;
        return { nodes: [marked.result] };
      }
      return {
        nodes: ops.map((op, index) => ({
          address: `dispatch://${KEY}/${op.kind ?? "requirement"}/n-new-${index}`,
          revision: "1",
          state: "settled",
        })),
      };
    }
    if (!request.path.endsWith("/comments")) throw new ApiError(404, { code: "NOT_FOUND" });
    const sent = { body: request.body as Sent["body"] };
    store.sent.push(sent);
    if (store.refuseWrite !== undefined) throw store.refuseWrite;
    await store.held;
    return write(store, sent.body);
  }) as never);
  const user = userEvent.setup();
  const view = render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab isClosed={false} issueKey={KEY} />
      </KeymapProvider>
    </QueryClientProvider>
  );
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`the tree draws no row ${id}`);
    return found;
  };
  try {
    await waitFor(() => expect(view.container.querySelector("[role=tree]")).not.toBeNull());
    const readAt = () => client.getQueryState(conversationTreeKey(KEY))?.dataUpdatedAt;
    await body({ client, readAt, row, user });
  } finally {
    view.unmount();
    get.mockRestore();
    send.mockRestore();
  }
}

const SHORT_PAUSE_MS = 1_000;

const onShortPause = (body: () => Promise<void>) =>
  onShortWait(NEW_POST_PAUSE_MS, SHORT_PAUSE_MS, body);

async function openLineUnder(post: HTMLElement, user: ReturnType<typeof userEvent.setup>) {
  act(() => post.focus());
  await waitFor(() => expect(post.getAttribute("aria-selected")).toBe("true"));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(document.querySelector("[data-tree-line]")).not.toBeNull());
}

const drawnRows = () =>
  [...document.querySelectorAll("[data-tree-row]")].map(
    (each) => each.getAttribute("data-tree-row") ?? ""
  );

const levelOf = (element: HTMLElement) => Number(element.getAttribute("aria-level"));

async function openUnderAnswer(
  row: (id: string) => HTMLElement,
  user: ReturnType<typeof userEvent.setup>
): Promise<HTMLElement> {
  await user.click(row(ANSWER).querySelector<HTMLElement>(":scope > div") ?? row(ANSWER));
  expect(row(ANSWER).getAttribute("aria-selected")).toBe("true");
  await user.keyboard("{Enter}");
  const line = await waitFor(() => {
    const found = document.querySelector<HTMLElement>("[data-tree-line]");
    if (found === null) throw new Error("Enter opened no row");
    return found;
  });
  await waitFor(() =>
    expect(document.activeElement).toBe(
      within(line).getByRole("textbox", { name: TREE_WORDS.fieldLabel })
    )
  );
  return line;
}

test("Enter on the person's own answer opens the new row right under it, first; it is stored under the question at its first place, stays there, and keeps the focus", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const line = await openUnderAnswer(row, user);
    const key = line.getAttribute("data-tree-row") ?? "";
    const drawn = drawnRows();
    expect(drawn.indexOf(key)).toBe(drawn.indexOf(ANSWER) + 1);
    expect(levelOf(line)).toBe(levelOf(row(ANSWER)) + 1);
    await user.keyboard("A note right under the answer.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(store.sent).toHaveLength(1));
    expect(store.sent[0]?.body).toEqual({
      after: Q1_ADDRESS,
      body: "A note right under the answer.",
      under: Q1_ADDRESS,
    });
    const stored = "comment/c-new-0";
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).toBeNull());
    const after = drawnRows();
    expect(after.indexOf(stored)).toBe(after.indexOf(ANSWER) + 1);
    expect(levelOf(row(stored))).toBe(levelOf(row(ANSWER)) + 1);
    expect(after.filter((id) => id !== stored)).toEqual(drawn.filter((id) => id !== key));
    await waitFor(() => expect(document.activeElement).toBe(row(stored)));
  });
});

test("the answer to one post sends nothing of the next one while the person writes it, and Enter then sends it whole", async () => {
  const answer = Promise.withResolvers<void>();
  const store: Store = { held: answer.promise, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    await openUnderAnswer(row, user);
    await user.keyboard("The first note.{Enter}");
    const bodies = () => store.sent.map((sent) => sent.body.body);
    await waitFor(() => expect(bodies()).toEqual(["The first note."]));
    const field = document.activeElement;
    await user.keyboard("Ship it only");
    await act(async () => answer.resolve());
    await waitFor(() =>
      expect(store.nodes.some((node) => node.text === "The first note.")).toBe(true)
    );
    await act(() => Bun.sleep(50));
    expect(document.activeElement).toBe(field);
    expect(bodies(), "the first answer sent half of the next post").toEqual(["The first note."]);
    await user.keyboard(" if the gate holds.{Enter}");
    await waitFor(() =>
      expect(bodies()).toEqual(["The first note.", "Ship it only if the gate holds."])
    );
  });
});

test("a row opened after a sibling is sent after the sibling's stored address, once the sibling has one", async () => {
  let release = (): void => {};
  const store: Store = {
    held: new Promise((resolve) => {
      release = resolve;
    }),
    nodes: sampleNodes(),
    sent: [],
  };
  await withTree(store, async ({ row, user }) => {
    await openUnderAnswer(row, user);
    await user.keyboard("The first note.");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(store.sent).toHaveLength(1));
    await user.keyboard("The second note.");
    await user.keyboard("{Escape}");
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(store.sent).toHaveLength(1);
    release();
    await waitFor(() => expect(store.sent).toHaveLength(2));
    expect(store.sent[1]?.body).toEqual({
      after: `dispatch://${KEY}/comment/c-new-0`,
      body: "The second note.",
      under: Q1_ADDRESS,
    });
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).toBeNull());
    const drawn = drawnRows();
    const at = drawn.indexOf(ANSWER);
    expect(drawn.slice(at, at + 4)).toEqual([
      ANSWER,
      "comment/c-new-0",
      "comment/c-new-1",
      `comment/${IDS.reply1}`,
    ]);
  });
});

async function writeOnePost(
  row: (id: string) => HTMLElement,
  user: ReturnType<typeof userEvent.setup>,
  store: Store
): Promise<HTMLElement> {
  await openUnderAnswer(row, user);
  await user.keyboard("A post to take back.");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(store.sent).toHaveLength(1));
  await waitFor(() => expect(document.querySelector("[data-tree-line]")).toBeNull());
  const stored = row("comment/c-new-0");
  await waitFor(() => expect(document.activeElement).toBe(stored));
  return stored;
}

test("Ctrl+Z after writing a post takes the post back: it is deleted, and the row says so in place", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    await writeOnePost(row, user, store);
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(store.deleted).toEqual(["c-new-0"]));
    await waitFor(() =>
      expect(row("comment/c-new-0").getAttribute("data-tree-state")).toBe("deleted")
    );
    expect(document.querySelector("[data-tree-line]")).toBeNull();
  });
});

test("Ctrl+Z on a post the server will not delete leaves the post and says why on its row", async () => {
  const store: Store = {
    held: undefined,
    nodes: sampleNodes(),
    refuseDelete: new ApiError(403, {
      code: "NOT_AUTHOR",
      error: "Only its author may delete it.",
    }),
    sent: [],
  };
  await withTree(store, async ({ row, user }) => {
    await writeOnePost(row, user, store);
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(store.deleted).toEqual(["c-new-0"]));
    await waitFor(() =>
      expect(row("comment/c-new-0").querySelector("[data-tree-note]")?.textContent ?? "").toContain(
        "Only its author may delete it."
      )
    );
    expect(row("comment/c-new-0").getAttribute("data-tree-state")).toBe("live");
  });
});

test("Enter after a row the writer tagged opens a plain row, not another of that kind", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const line = await openUnderAnswer(row, user);
    await user.keyboard("Which writer leaves the row first? #question");
    await waitFor(() => expect(line.getAttribute("data-tree-kind")).toBe("question"));
    await user.keyboard("{Enter}");
    const next = await waitFor(() => {
      const lines = [...document.querySelectorAll<HTMLElement>("[data-tree-line]")];
      const found = lines.find((each) => each !== line);
      if (found === undefined) throw new Error("Enter opened no row");
      return found;
    });
    expect(next.getAttribute("data-tree-kind"), "the next row repeated the kind").toBe("post");
    await waitFor(() => expect(store.asked).toEqual(["Which writer leaves the row first?"]));
  });
});

const MY_QUESTION = "a-ask-mine";

function nodesWithMyQuestion(): ConversationNode[] {
  const nodes = sampleNodes();
  const post = nodes.find((node) => node.id === IDS.post);
  if (post === undefined) throw new Error("the fixture holds no post of the reader");
  return [
    ...nodes,
    treeNode(
      {
        author: [READER],
        id: MY_QUESTION,
        kind: "ask",
        made_at: "2026-12-21T10:30:00Z",
        text: "How wide should the map be on a phone?",
        under: `dispatch://${KEY}/comment/${IDS.post}`,
      },
      post
    ),
  ];
}

test("the reader edits her own saved post in place, and her own open question, each through its own route", async () => {
  const store: Store = { held: undefined, nodes: nodesWithMyQuestion(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const post = row(`comment/${IDS.post}`);
    act(() => post.focus());
    await waitFor(() => expect(post.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    const field = await waitFor(() =>
      within(post).getByRole("textbox", { name: TREE_WORDS.editLabel })
    );
    await user.type(field, " Keep it quiet.");
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(store.reworded?.at(-1)).toEqual({
        id: IDS.post,
        words: expect.stringContaining("Keep it quiet."),
      })
    );

    const question = row(`ask/${MY_QUESTION}`);
    act(() => question.focus());
    await waitFor(() => expect(question.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    const words = await waitFor(() =>
      within(question).getByRole("textbox", { name: TREE_WORDS.editLabel })
    );
    await user.clear(words);
    await user.type(words, "How wide is the map on a phone?");
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(store.reworded?.at(-1)).toEqual({
        id: MY_QUESTION,
        words: "How wide is the map on a phone?",
      })
    );
  });
});

test("of two edits of a post the second goes out only after the first is answered, so the older words never come last", async () => {
  const id = `comment/${IDS.post}`;
  const answer = Promise.withResolvers<void>();
  const store: Store = { held: answer.promise, nodes: nodesWithMyQuestion(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const edit = async (words: string) => {
      act(() => row(id).focus());
      await waitFor(() => expect(row(id).getAttribute("aria-selected")).toBe("true"));
      await user.keyboard("e");
      const field = await waitFor(() =>
        within(row(id)).getByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel })
      );
      await user.type(field, words);
      const typed = field.value;
      await user.keyboard("{Escape}");
      return typed;
    };
    const first = await edit(" First.");
    await waitFor(() => expect(store.rewordTries).toBe(1));
    const second = await edit(" Second.");
    expect(second).toBe(`${first} Second.`);
    await act(() => Bun.sleep(50));
    expect(store.rewordTries, "the second edit did not wait for the first").toBe(1);
    act(() => answer.resolve());
    await waitFor(() => expect(store.reworded?.map(({ words }) => words)).toEqual([first, second]));
    await waitFor(() => expect(row(id).textContent).toContain("First. Second."));
  });
});

function pressAtAnswer(client: QueryClient, row: () => HTMLElement): void {
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated" || event.action.type !== "invalidate") return;
    stop();
    row().dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "e" }));
  });
}

test("a field opened the moment its save is answered, before the page draws that answer, holds the stored words, so the next save keeps them", async () => {
  const id = `comment/${IDS.post}`;
  const answer = Promise.withResolvers<void>();
  const store: Store = { held: answer.promise, nodes: nodesWithMyQuestion(), sent: [] };
  await withTree(store, async ({ client, row, user }) => {
    const field = () =>
      within(row(id)).getByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel });
    act(() => row(id).focus());
    await waitFor(() => expect(row(id).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    await user.type(await waitFor(field), " First.");
    const first = field().value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(store.rewordTries).toBe(1));
    pressAtAnswer(client, () => row(id));
    act(() => answer.resolve());
    await waitFor(() => expect(field().value).toBe(first));
    await user.type(field(), " Second.");
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(store.reworded?.map(({ words }) => words)).toEqual([first, `${first} Second.`])
    );
  });
});

test("a stored edit of a post stands in its row before the next read of the tree, and the row opened again holds it", async () => {
  const id = `comment/${IDS.post}`;
  const store: Store = { held: undefined, nodes: nodesWithMyQuestion(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const field = () =>
      within(row(id)).getByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel });
    const read = Promise.withResolvers<void>();
    store.heldRead = read.promise;
    act(() => row(id).focus());
    await waitFor(() => expect(row(id).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    await user.type(await waitFor(field), " First.");
    const first = field().value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(store.reworded).toHaveLength(1));
    await act(() => Bun.sleep(20));
    expect(row(id).querySelector("[data-tree-words]")?.textContent).toContain("First.");
    await user.keyboard("e");
    expect((await waitFor(field)).value).toBe(first);
    act(() => read.resolve());
  });
});

test("a refused edit of the reader's own post, or one whose send failed, closes the row, says why and draws the words they typed; opened again the field holds them, and left unchanged it sends nothing", async () => {
  const store: Store = {
    held: undefined,
    nodes: nodesWithMyQuestion(),
    refuseReword: new ApiError(409, {
      code: "COMMENT_LOCKED",
      error: "the post is held by a review",
    }),
    sent: [],
  };
  await withTree(store, async ({ row, user }) => {
    const field = (id: string) =>
      within(row(id)).queryByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel });
    const post = `comment/${IDS.post}`;
    act(() => row(post).focus());
    await waitFor(() => expect(row(post).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    const opened = await waitFor(() => {
      const found = field(post);
      if (found === null) throw new Error("e opened no field");
      return found;
    });
    await user.type(opened, " Keep it quiet.");
    const typed = opened.value;
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(row(post).querySelector("[data-tree-note]")?.textContent).toBe(
        "the post is held by a review; yours stay here, not saved."
      )
    );
    expect(field(post), "the refusal opened the field again").toBeNull();
    expect(row(post).querySelector("[data-tree-words]")?.textContent).toBe(typed);
    await user.keyboard("e");
    expect(field(post)?.value).toBe(typed);
    await user.keyboard("{Escape}");
    expect(field(post)).toBeNull();
    await act(() => Bun.sleep(50));
    expect(store.rewordTries, "unchanged words were sent again").toBe(1);
    expect(row(post).querySelector("[data-tree-words]")?.textContent).toBe(typed);

    store.refuseReword = new SendStoppedError();
    const question = `ask/${MY_QUESTION}`;
    act(() => row(question).focus());
    await waitFor(() => expect(row(question).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    const words = await waitFor(() => {
      const found = field(question);
      if (found === null) throw new Error("e opened no field");
      return found;
    });
    await user.clear(words);
    await user.type(words, "How wide is the map on a phone?");
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(row(question).querySelector("[data-tree-note]")?.textContent).toBe(
        "Dispatch did not answer; yours stay here, not saved."
      )
    );
    expect(field(question)).toBeNull();
    expect(row(question).querySelector("[data-tree-words]")?.textContent).toBe(
      "How wide is the map on a phone?"
    );
    await user.keyboard("e");
    expect(field(question)?.value).toBe("How wide is the map on a phone?");
    await user.keyboard("{Escape}");
    await act(() => Bun.sleep(50));
    expect(store.rewordTries, "unchanged words were sent again").toBe(2);
  });
});

for (const [what, stored, request] of [
  [
    "post",
    { id: IDS.post, kind: "comment" },
    {
      body: { body: "Alice's other words." },
      method: "PATCH",
      path: `/api/v1/comments/${IDS.post}`,
    },
  ],
  [
    "question",
    { id: MY_QUESTION, kind: "ask" },
    {
      body: { question: "Alice's other words." },
      method: "PATCH",
      path: `/api/v2/asks/${MY_QUESTION}`,
    },
  ],
] as const) {
  test(`an edit of the reader's own ${what} that got no answer, found over newer words when the tree opens, is not sent: her words stand in the row's place and say the words changed meanwhile, also when she leaves the tree and opens it again, until she empties them and the newer words show`, async () => {
    keepLines(READER.id, KEY, [
      {
        after: null,
        edit: {
          key: "edit-1",
          over: [{ text: "The words this browser saved." }],
          request,
          text: "Alice's other words.",
        },
        key: "line:edit-1",
        kind: what,
        parent: null,
        savedText: "The words this browser saved.",
        stored,
        text: "Alice's other words.",
      },
    ]);
    const store: Store = { held: undefined, nodes: nodesWithMyQuestion(), sent: [] };
    const newer = store.nodes.find((node) => node.id === stored.id)?.text ?? "";
    const id = `${stored.kind}/${stored.id}`;
    const standing = async (row: (id: string) => HTMLElement) => {
      await waitFor(() =>
        expect(row("line:edit-1").querySelector("[data-tree-unsaved]")?.textContent).toBe(
          TREE_WORDS.notes.textChanged
        )
      );
      expect(row("line:edit-1").textContent).toContain("Alice's other words.");
      expect(within(row("line:edit-1")).queryByRole("textbox")).toBeNull();
      expect(readLines(READER.id, KEY).map((line) => line.text)).toEqual(["Alice's other words."]);
    };
    await withTree(store, ({ row }) => standing(row));
    forgetTreeLineStores();
    await withTree(store, async ({ row, user }) => {
      await standing(row);
      act(() => row("line:edit-1").focus());
      await user.keyboard("{Enter}");
      const field = await waitFor(() =>
        within(row("line:edit-1")).getByRole<HTMLTextAreaElement>("textbox", {
          name: TREE_WORDS.fieldLabel,
        })
      );
      expect(field.value).toBe("Alice's other words.");
      await user.clear(field);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(row(id).textContent).toContain(newer));
      await waitFor(() => expect(row(id).getAttribute("aria-selected")).toBe("true"));
      expect(readLines(READER.id, KEY)).toEqual([]);
      await act(() => Bun.sleep(50));
      expect(store.reworded).toBeUndefined();
    });
  });
}

for (const [changed, kept, typed, other] of [
  ["row words", "Fails when", "Alice's changed main words.", "Bob's newer condition."],
  ["Fails when", "row words", "Alice's changed condition.", "Bob's newer words."],
] as const) {
  test(`after both fields of a check were refused as changed meanwhile, changing only its ${changed} sends that field alone, and the other writer's ${kept} stands`, async () => {
    const isText = changed === "row words";
    const check = { id: "check-both", kind: "check", revision: "88" } as const;
    const changedMeanwhile = {
      code: "NODE_CHANGED",
      current_revision: check.revision,
      error: "It changed.",
    };
    const stored = {
      negative: isText ? other : "The old condition.",
      text: isText ? "The old words." : other,
    };
    keepLines(READER.id, KEY, [
      {
        after: null,
        key: "line:both",
        kind: "check",
        negative: "Alice's refused condition.",
        parent: null,
        savedNegative: "The old condition.",
        savedText: "The old words.",
        stored: { id: check.id, kind: "check", revision: "1" },
        text: "Alice's refused words.",
      },
    ]);
    const store: Store = {
      held: undefined,
      nodes: [
        ...sampleNodes(),
        treeNode({
          ...check,
          attributes: { negative_control: stored.negative },
          text: stored.text,
        }),
      ],
      refuseWrite: new ApiError(409, changedMeanwhile),
      sent: [],
    };
    await withTree(store, async ({ row, user }) => {
      const note = () => row("line:both").querySelector("[data-tree-unsaved]")?.textContent;
      const words = () =>
        within(row("line:both")).getByRole<HTMLTextAreaElement>("textbox", {
          name: TREE_WORDS.fieldLabel,
        });
      const condition = () => {
        const found = row("line:both").querySelector<HTMLTextAreaElement>("[data-tree-negative]");
        if (found === null) throw new Error("a check line offers no Fails when field");
        return found;
      };
      act(() => words().focus());
      await user.keyboard("{Escape}");
      await waitFor(() => expect(note()).toBe(TREE_WORDS.notes.textChanged));
      expect(store.sent.map(({ body }) => body.ops?.map((op) => op.op))).toEqual([["text", "set"]]);
      const drawn = document.querySelector("[role=tree]")?.textContent ?? "";
      expect(drawn.includes(other), "a row of the tree shows the newer words").toBe(false);
      store.refuseWrite = undefined;
      act(() => row("line:both").focus());
      await user.keyboard("{Enter}");
      const field = await waitFor(() => (isText ? words() : condition()));
      await user.clear(field);
      await user.type(field, typed);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(store.sent).toHaveLength(2));
      const node = { node: `dispatch://check/${check.id}`, revision: "88" };
      expect(store.sent[1]?.body.ops).toEqual([
        isText
          ? { ...node, op: "text", text: typed }
          : { ...node, fields: { negative_control: typed }, op: "set" },
      ]);
      await act(() => Bun.sleep(50));
      expect(store.sent, "the refused field was sent again").toHaveLength(2);
      expect(note()).toBe(TREE_WORDS.notes.textChanged);
      act(() => row("line:both").focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(words()).toBeDefined());
      expect([words().value, condition().value]).toEqual(
        isText ? [typed, "Alice's refused condition."] : ["Alice's refused words.", typed]
      );
    });
  });
}

test("a question a person already answered, and a row somebody else wrote, offer no edit", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const answered1 = row(`ask/${IDS.q1}`);
    act(() => answered1.focus());
    await waitFor(() => expect(answered1.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    expect(within(answered1).queryByRole("textbox", { name: TREE_WORDS.editLabel })).toBeNull();
    const agents = row(`comment/${IDS.reply2}`);
    act(() => agents.focus());
    await waitFor(() => expect(agents.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    expect(within(agents).queryByRole("textbox", { name: TREE_WORDS.editLabel })).toBeNull();
  });
});

const BARE_CHECK = "c-check-bare";

function nodesWithBareCheck(): ConversationNode[] {
  const nodes = sampleNodes();
  const rule = nodes.find((node) => node.id === IDS.r3);
  if (rule === undefined) throw new Error("the fixture holds no requirement r3");
  return [
    ...nodes,
    treeNode(
      {
        attributes: { when: "before_merge" },
        id: BARE_CHECK,
        kind: "check",
        made_at: "2026-12-21T10:20:00Z",
        serves: [`dispatch://requirement/${IDS.r3}`],
        state: "proposed",
        text: "The map draws one row for each row of the tree.",
      },
      rule
    ),
  ];
}

test("a check written in the tree carries how it could fail, and a check with none says so in place", async () => {
  const store: Store = { held: undefined, nodes: nodesWithBareCheck(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const rule = row(`requirement/${IDS.r3}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("Enter opened no row");
      return found;
    });
    await user.keyboard("#check ");
    await waitFor(() => expect(line.getAttribute("data-tree-kind")).toBe("check"));
    await user.keyboard("The map holds every row.");
    const fails = await waitFor(() => {
      const found = line.querySelector<HTMLTextAreaElement>("[data-tree-negative]");
      if (found === null) throw new Error("a check line offers no Fails when field");
      return found;
    });
    expect(fails.placeholder, "the field names itself and says nothing more").toBe("Fails when");
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(fails);
    await user.keyboard("A row is left out and the map still says it is whole.{Enter}");
    await waitFor(() =>
      expect(store.sent.at(-1)?.body).toMatchObject({
        ops: [
          {
            fields: { negative_control: "A row is left out and the map still says it is whole." },
            kind: "check",
            text: "The map holds every row.",
          },
        ],
      })
    );
    const standing = row(`check/${BARE_CHECK}`);
    expect(standing.querySelector("[data-tree-no-fails]")?.textContent).toBe(
      TREE_WORDS.noFailsWhen
    );
    expect(row(`check/${IDS.c2}`).querySelector("[data-tree-no-fails]")).toBeNull();
  });
});

const MY_RULE = "a1b2c3d4-0000-4000-8000-00000000mine";

function nodesWithMyRule(): ConversationNode[] {
  const nodes = nodesWithMyQuestion();
  const post = nodes.find((node) => node.id === IDS.post);
  if (post === undefined) throw new Error("the fixture holds no post of the reader");
  return [
    ...nodes,
    treeNode(
      {
        author: [READER],
        id: MY_RULE,
        kind: "requirement",
        made_at: "2026-12-21T10:40:00Z",
        revision: "61",
        state: "settled",
        text: "The map stays on screen while the tree scrolls.",
      },
      post
    ),
  ];
}

const menuActsOf = (element: HTMLElement): (string | null)[] => {
  const bullet = element.querySelector<HTMLElement>("[data-tree-bullet]");
  if (bullet === null) throw new Error("the row draws no bullet");
  act(() => bullet.click());
  const acts = [...document.querySelectorAll("[data-tree-menu-act]")].map((each) =>
    each.getAttribute("data-tree-menu-act")
  );
  act(() => bullet.click());
  return acts;
};

async function pressMenu(
  element: HTMLElement,
  item: string,
  user: ReturnType<typeof userEvent.setup>
): Promise<void> {
  const bullet = element.querySelector<HTMLElement>("[data-tree-bullet]");
  if (bullet === null) throw new Error("the row draws no bullet");
  await user.click(bullet);
  const found = await waitFor(() => {
    const each = document.querySelector<HTMLElement>(`[data-tree-menu-act="${item}"]`);
    if (each === null) throw new Error(`the menu offers no ${item}`);
    return each;
  });
  await user.click(found);
}

test("Delete in the menu takes away the reader's own question and requirement, and Ctrl+Z puts each back where it stood", async () => {
  const store: Store = { held: undefined, nodes: nodesWithMyRule(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    expect(menuActsOf(row(`comment/${IDS.reply2}`))).not.toContain("delete");
    expect(menuActsOf(row(`comment/${IDS.post}`))).not.toContain("delete");

    const rule = row(`requirement/${MY_RULE}`);
    await pressMenu(rule, "delete", user);
    await waitFor(() =>
      expect(store.sent.at(-1)?.body.ops).toEqual([
        { node: `dispatch://requirement/${MY_RULE}`, op: "delete", revision: "61" },
      ])
    );
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(store.sent.at(-1)?.body.ops).toMatchObject([
        { node: `dispatch://requirement/${MY_RULE}`, op: "restore" },
      ])
    );

    const question = row(`ask/${MY_QUESTION}`);
    await pressMenu(question, "delete", user);
    await waitFor(() => expect(store.retracted).toEqual([MY_QUESTION]));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(store.askedAt?.at(-1)).toEqual({
        after: `dispatch://requirement/${IDS.r3}`,
        kind: "question",
        multiple: false,
        options: [],
        question: "How wide should the map be on a phone?",
        under: `dispatch://${KEY}/comment/${IDS.post}`,
        urgency: "med",
      })
    );
  });
});

test("a change that an act makes in the page's own copy of the tree does not count as a read of the tree", async () => {
  const answer = Promise.withResolvers<void>();
  const store: Store = { held: answer.promise, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ readAt, row, user }) => {
    const first = readAt();
    expect(first).toBeGreaterThan(0);
    await Bun.sleep(5);
    const proposed = `requirement/${IDS.r1}`;
    const reject = () =>
      within(row(proposed)).queryAllByRole("button", { name: TREE_WORDS.acts.reject })[0];
    await user.click(reject() ?? row(proposed));
    await waitFor(() => expect(store.sent).toHaveLength(1));
    await waitFor(() => expect(row(proposed).textContent).toContain("rejected"));
    expect(readAt(), "the page's own change passed for a read").toBe(first);
    await act(async () => answer.resolve());
    await waitFor(() => expect(readAt()).toBeGreaterThan(first ?? 0));
  });
});

test("Delete and Ctrl+Z of the reader's own question opens it again with its options, several choices, its named person and its urgency", async () => {
  const store: Store = { held: undefined, nodes: nodesWithMyQuestion(), sent: [] };
  store.asks = sampleAsks(store.nodes).map((ask) =>
    ask.id === MY_QUESTION
      ? {
          ...ask,
          asked_of: "bob",
          multiple: true,
          options: [
            {
              description: "Narrow enough to leave the tree room.",
              id: "o-1",
              label: "A narrow column",
            },
            { id: "o-2", label: "A quarter of the screen" },
          ],
          urgency: "high",
        }
      : ask
  );
  await withTree(store, async ({ row, user }) => {
    await pressMenu(row(`ask/${MY_QUESTION}`), "delete", user);
    await waitFor(() => expect(store.retracted).toEqual([MY_QUESTION]));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(store.askedAt?.at(-1)).toEqual({
        after: `dispatch://requirement/${IDS.r3}`,
        asked_of: "bob",
        kind: "question",
        multiple: true,
        options: [
          { description: "Narrow enough to leave the tree room.", label: "A narrow column" },
          { label: "A quarter of the screen" },
        ],
        question: "How wide should the map be on a phone?",
        under: `dispatch://${KEY}/comment/${IDS.post}`,
        urgency: "high",
      })
    );
  });
});

test("a question with a field the tree cannot send again is deleted with no way back: Ctrl+Z sends nothing and says so on its row", async () => {
  const store: Store = { held: undefined, nodes: nodesWithMyQuestion(), sent: [] };
  store.asks = sampleAsks(store.nodes).map((ask) =>
    ask.id === MY_QUESTION ? { ...ask, artifact_id: "d-spec", block_id: "b-1" } : ask
  );
  await withTree(store, async ({ row, user }) => {
    await pressMenu(row(`ask/${MY_QUESTION}`), "delete", user);
    await waitFor(() => expect(store.retracted).toEqual([MY_QUESTION]));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(row(`ask/${MY_QUESTION}`).querySelector("[data-tree-note]")?.textContent).toBe(
        TREE_WORDS.notes.keptDeleted
      )
    );
    expect(store.askedAt).toBeUndefined();
    expect(store.sent).toEqual([]);
  });
});

const MY_REPLY = "c-my-reply";

test("Delete and Ctrl+Z of the reader's own post opens it again with its mentions, their delivery, the post it responds to and its place", async () => {
  const nodes = sampleNodes();
  const post = nodes.find((node) => node.id === IDS.post);
  if (post === undefined) throw new Error("the fixture holds no post");
  const reply = treeNode({
    author: [READER],
    id: MY_REPLY,
    kind: "comment",
    made_at: "2026-12-21T10:50:00Z",
    text: "A session should read this before the morning run.",
  });
  const store: Store = {
    comments: {
      [MY_REPLY]: {
        body: "A session should read this before the morning run.",
        id: MY_REPLY,
        mentions: [{ delivery: "aside", session_id: "s-7", target: "session:s-7" }],
      } as Comment,
    },
    held: undefined,
    nodes: [...nodes, { ...reply, responds_to: `dispatch://${KEY}/comment/${IDS.post}` }],
    sent: [],
  };
  await withTree(store, async ({ row, user }) => {
    await pressMenu(row(`comment/${MY_REPLY}`), "delete", user);
    await waitFor(() => expect(store.deleted).toEqual([MY_REPLY]));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(store.sent.at(-1)?.body as unknown).toEqual({
        after: expect.any(String),
        body: "A session should read this before the morning run.",
        delivery: "aside",
        mentions: [{ target: "session:s-7" }],
        responds_to: `dispatch://${KEY}/comment/${IDS.post}`,
        under: `dispatch://${KEY}`,
      })
    );
  });
});

for (const outcome of ["lands", "is refused"] as const) {
  test(`Delete says that the row is deleted only once its write lands: it ${outcome}`, async () => {
    const nodes = sampleNodes();
    const post = nodes.find((node) => node.id === IDS.post);
    if (post === undefined) throw new Error("the sample holds no post");
    let answer = () => {};
    const store: Store = {
      comments: { [MY_REPLY]: { body: "Mine.", id: MY_REPLY, mentions: [] } as unknown as Comment },
      held: undefined,
      holdDelete: new Promise((resolve) => {
        answer = resolve;
      }),
      nodes: [
        ...nodes,
        {
          ...post,
          author: [READER],
          child_count: 0,
          id: MY_REPLY,
          kind: "comment",
          made_at: "2026-12-21T10:50:00Z",
          text: "Mine.",
        },
      ],
      ...(outcome === "lands"
        ? {}
        : {
            refuseDelete: new ApiError(403, {
              code: "NOT_AUTHOR",
              error: "Only its author may delete it.",
            }),
          }),
      sent: [],
    };
    await withTree(store, async ({ row, user }) => {
      const words = () =>
        row(`comment/${MY_REPLY}`).querySelector("[data-tree-note]")?.textContent ?? "";
      await pressMenu(row(`comment/${MY_REPLY}`), "delete", user);
      await waitFor(() => expect(store.deleted).toEqual([MY_REPLY]));
      await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
      expect(words()).toBe("");
      await act(async () => answer());
      await waitFor(() =>
        outcome === "lands"
          ? expect(words()).toBe(TREE_WORDS.reports.deleted)
          : expect(words()).toContain("Only its author may delete it.")
      );
    });
  });
}

test("[[ in a tree row offers this tree's requirements and checks, and the picked row is stored as its address", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const rule = row(`requirement/${IDS.r3}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("Enter opened no row");
      return found;
    });
    const field = within(line).getByRole<HTMLTextAreaElement>("textbox", {
      name: TREE_WORDS.fieldLabel,
    });
    await user.type(field, "It follows [[[[requirement stands");
    const option = await waitFor(() => {
      const found = screen.getAllByRole("option").at(0);
      if (found === undefined) throw new Error("[[ offered no row");
      return found;
    });
    expect(option.textContent).toContain("Each requirement stands under");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(field.value).toContain(`dispatch://requirement/${IDS.r1}`));
    expect(readTextReferences(field.value).references.map((each) => each.reference)).toContain(
      `dispatch://requirement/${IDS.r1}`
    );
  });
});

test("ten seconds without a key in the middle of a new post send nothing, so nobody is told half of it, and Enter sends the whole text once", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withTree(store, async ({ row, user }) => {
      await openLineUnder(row(`comment/${IDS.post}`), user);
      await user.keyboard("@Architect Ship it only");
      await act(() => Bun.sleep(SHORT_PAUSE_MS + 500));
      expect(store.sent, "the pause sent half of the post").toEqual([]);
      await user.keyboard(" if the gate holds.{Enter}");
      await waitFor(() => expect(store.sent).toHaveLength(1));
      expect(store.sent[0]?.body.body).toBe("@Architect Ship it only if the gate holds.");
      await waitFor(() => expect(store.nodes.some((node) => node.id === "c-new-0")).toBe(true));
      await act(() => Bun.sleep(SHORT_PAUSE_MS + 500));
      expect(store.sent).toHaveLength(1);
      expect(store.reworded, "a part of the post went out as an edit").toBeUndefined();
    })
  );
});

test("a new post that is left alone with the caret in it goes out whole after the longer pause, and words typed on are saved ten seconds after the last key", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    onShortPause(() =>
      withTree(store, async ({ row, user }) => {
        await openLineUnder(row(`comment/${IDS.post}`), user);
        await user.keyboard("Ship it only if the gate holds.");
        await waitFor(() => expect(store.sent).toHaveLength(1), {
          timeout: SHORT_PAUSE_MS + 5_000,
        });
        expect(store.sent[0]?.body.body).toBe("Ship it only if the gate holds.");
        await waitFor(() => expect(store.nodes.some((node) => node.id === "c-new-0")).toBe(true));
        await user.keyboard(" Then tell me.");
        await waitFor(
          () =>
            expect(store.reworded).toEqual([
              { id: "c-new-0", words: "Ship it only if the gate holds. Then tell me." },
            ]),
          { timeout: SHORT_PAUSE_MS + 5_000 }
        );
        expect(store.sent).toHaveLength(1);
      })
    )
  );
});

test("a line that saved itself while the caret stayed in it moves its stored row with Tab, through the server", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await onShortPause(() =>
    withTree(store, async ({ row, user }) => {
      const check = row(`check/${IDS.c2}`);
      act(() => check.focus());
      await waitFor(() => expect(check.getAttribute("aria-selected")).toBe("true"));
      await user.keyboard("{Enter}");
      const line = await waitFor(() => {
        const found = document.querySelector<HTMLElement>("[data-tree-line]");
        if (found === null) throw new Error("Enter opened no row");
        return found;
      });
      await user.keyboard("A thought that saves itself after the pause.");
      await waitFor(() => expect(store.sent).toHaveLength(1), { timeout: SHORT_PAUSE_MS + 5_000 });
      await waitFor(() => expect(store.nodes.some((node) => node.id === "c-new-0")).toBe(true));
      expect(document.querySelector("[data-tree-line]")).toBe(line);
      await user.keyboard("{Shift>}{Tab}{/Shift}");
      await waitFor(() =>
        expect(store.sent.at(-1)?.body.ops).toMatchObject([
          {
            node: `dispatch://${KEY}/comment/c-new-0`,
            op: "move",
            under: `dispatch://requirement/${IDS.r3}`,
          },
        ])
      );
    })
  );
});

test("a line holding only the kind a writer is choosing waits through the pause and is stored as the kind, never as a post whose words are #", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await onShortPause(() =>
    withTree(store, async ({ row, user }) => {
      const rule = row(`requirement/${IDS.r3}`);
      act(() => rule.focus());
      await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
      await user.keyboard("{Enter}");
      const line = await waitFor(() => {
        const found = document.querySelector<HTMLElement>("[data-tree-line]");
        if (found === null) throw new Error("Enter opened no row");
        return found;
      });
      await user.keyboard("#");
      await new Promise((rest) => setTimeout(rest, SHORT_PAUSE_MS + 1_000));
      expect(store.sent, "nothing is stored while the writer chooses a kind").toEqual([]);
      expect(document.querySelector("[data-tree-line]")).toBe(line);

      await user.keyboard("check ");
      await waitFor(() => expect(line.getAttribute("data-tree-kind")).toBe("check"));
      await user.keyboard("The map holds every row.{Enter}");
      await user.keyboard("A row is left out and the map still says it is whole.{Escape}");
      await waitFor(() => expect(store.sent).toHaveLength(1));
      expect(store.sent[0]?.body.ops).toMatchObject([
        {
          fields: { negative_control: "A row is left out and the map still says it is whole." },
          kind: "check",
          op: "create",
          text: "The map holds every row.",
        },
      ]);
    })
  );
});

test("a line that saved itself as a post offers no kind, so no row shows a kind the store does not hold", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await onShortPause(() =>
    withTree(store, async ({ row, user }) => {
      const post = row(`comment/${IDS.post}`);
      act(() => post.focus());
      await waitFor(() => expect(post.getAttribute("aria-selected")).toBe("true"));
      await user.keyboard("{Enter}");
      const line = await waitFor(() => {
        const found = document.querySelector<HTMLElement>("[data-tree-line]");
        if (found === null) throw new Error("Enter opened no row");
        return found;
      });
      await user.keyboard("A thought that saves itself after the pause.");
      await waitFor(() => expect(store.sent).toHaveLength(1), { timeout: SHORT_PAUSE_MS + 5_000 });
      await waitFor(() => expect(store.nodes.some((node) => node.id === "c-new-0")).toBe(true));
      expect(line.getAttribute("data-tree-kind")).toBe("post");

      await user.keyboard(" #q");
      expect(line.querySelector("[data-tree-kinds]"), "a saved line offers no kind").toBeNull();
      await user.keyboard("uestion ");
      expect(line.getAttribute("data-tree-kind"), "and it stays the post the store holds").toBe(
        "post"
      );
      expect(store.sent).toHaveLength(1);
    })
  );
});

test("a check line is not sent until it says how its run could fail: Enter at the end of its words goes to that field, and the line says what it needs once it is left", async () => {
  const store: Store = { held: undefined, nodes: nodesWithBareCheck(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const rule = row(`requirement/${IDS.r3}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("Enter opened no row");
      return found;
    });
    await user.keyboard("#check ");
    await waitFor(() => expect(line.getAttribute("data-tree-kind")).toBe("check"));
    expect(
      line.querySelector("[data-tree-needs]"),
      "a check just chosen needs nothing yet"
    ).toBeNull();
    await user.keyboard("The map holds every row.");
    expect(
      line.querySelector("[data-tree-needs]"),
      "a check being written does not say what it needs"
    ).toBeNull();
    const fails = line.querySelector<HTMLTextAreaElement>("[data-tree-negative]");
    if (fails === null) throw new Error("a check line offers no Fails when field");

    await user.keyboard("{Enter}");
    expect(document.activeElement).toBe(fails);
    expect(
      line.querySelector("[data-tree-needs]"),
      "going on to the Fails when field is not a try to save"
    ).toBeNull();

    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    expect(store.sent.length).toBe(0);
    const kept = document.querySelector<HTMLElement>("[data-tree-line]");
    expect(kept?.textContent).toContain("The map holds every row.");
    await waitFor(() =>
      expect(kept?.querySelector("[data-tree-needs]")?.textContent).toBe(TREE_WORDS.needsFailsWhen)
    );
  });
});

test("a new check that holds Fails-when words alone keeps them through Backspace, Escape and a press elsewhere, and its closed row shows them", async () => {
  const store: Store = { held: undefined, nodes: nodesWithBareCheck(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const rule = row(`requirement/${IDS.r3}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).not.toBeNull());
    await user.keyboard("#check ");
    const lineNow = () => document.querySelector<HTMLElement>("[data-tree-line]");
    await waitFor(() => expect(lineNow()?.getAttribute("data-tree-kind")).toBe("check"));
    const words = lineNow()?.querySelector("textarea");
    const fails = lineNow()?.querySelector<HTMLTextAreaElement>("[data-tree-negative]");
    if (words == null || fails == null) throw new Error("the check line holds one field only");
    await user.type(fails, "A row is missing.");
    await user.click(words);
    await user.keyboard("{Backspace}");
    expect(fails.isConnected, "Backspace in the empty words took the row away").toBe(true);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(lineNow()?.querySelector("textarea")).toBeNull());
    expect(lineNow()?.textContent).toContain("A row is missing.");
    expect(store.sent.length).toBe(0);
  });
});

test("a refusal the tree shows gives the server's words without the op it counted", async () => {
  const store: Store = {
    held: undefined,
    nodes: nodesWithBareCheck(),
    refuseWrite: new ApiError(400, {
      code: "NEGATIVE_CONTROL_REQUIRED",
      error:
        "op 1 (create): a before_merge check needs a negative_control: how its run is shown able to fail",
    }),
    sent: [],
  };
  await withTree(store, async ({ row, user }) => {
    const rule = row(`requirement/${IDS.r3}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    await user.keyboard("A thought of my own.{Escape}");
    const said = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-unsaved]");
      if (found === null || found.textContent === "") throw new Error("the row says nothing yet");
      return found;
    });
    expect(said.textContent).toBe(
      "a before_merge check needs a negative_control: how its run is shown able to fail"
    );
  });
});

test("the Enter that picks the kind of a new row stays in its words, and the Enter after the words goes on to Fails when", async () => {
  const store: Store = { held: undefined, nodes: nodesWithBareCheck(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const rule = row(`requirement/${IDS.r3}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("Enter opened no row");
      return found;
    });
    await user.keyboard("#check ");
    await waitFor(() => expect(line.getAttribute("data-tree-kind")).toBe("check"));
    const words = line.querySelector("textarea");
    const fails = line.querySelector<HTMLTextAreaElement>("[data-tree-negative]");
    if (words === null || fails === null) throw new Error("the check line holds one field only");

    await user.keyboard("{Enter}");
    expect(document.activeElement, "the kind's Enter kept the caret in the words").toBe(words);
    await user.keyboard("The map holds every row.");
    expect(words.value, "the words land in the row, with no space before them").toBe(
      "The map holds every row."
    );
    expect(fails.value).toBe("");

    await user.keyboard("{Enter}");
    expect(document.activeElement, "the Enter after the words goes on to Fails when").toBe(fails);
  });
});

test("a row opened under a requirement that holds a check opens after the check, and is sent to stand there", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const rule = row(`requirement/${IDS.r3}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("Enter opened no row");
      return found;
    });
    const key = line.getAttribute("data-tree-row") ?? "";
    const order = drawnRows();
    expect(
      order.indexOf(key),
      `the row opened above the check: ${order.join(", ")}`
    ).toBeGreaterThan(order.indexOf(`check/${IDS.c2}`));

    await user.keyboard("A thought under the rule.{Escape}");
    await waitFor(() => expect(store.sent.length).toBeGreaterThan(0));
    expect(store.sent.at(-1)?.body).toMatchObject({
      after: `dispatch://check/${IDS.c2}`,
      under: `dispatch://requirement/${IDS.r3}`,
    });
  });
});

const POST = `comment/${IDS.post}`;
const POST_ADDRESS = `dispatch://${KEY}/comment/${IDS.post}`;

async function lineFrom(
  row: HTMLElement,
  user: ReturnType<typeof userEvent.setup>
): Promise<HTMLElement> {
  act(() => row.focus());
  await waitFor(() => expect(row.getAttribute("aria-selected")).toBe("true"));
  await user.keyboard("{Enter}");
  return waitFor(() => {
    const found = document.querySelector<HTMLElement>("[data-tree-line]");
    if (found === null) throw new Error("Enter opened no row");
    return found;
  });
}

const respondsToOf = (key: string) =>
  readLines(READER.id, KEY).find((line) => line.key === key)?.respondsTo;

test("Enter on a post opens the reply at the post's own level, right after it and what stands under it, and Tab moves a second reply one level under the post", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const before = drawnRows();
    const line = await lineFrom(row(POST), user);
    const key = line.getAttribute("data-tree-row") ?? "";
    expect(drawnRows(), "the reply stands after the post's own branch").toEqual([
      ...before.slice(0, before.indexOf(`check/${IDS.c2}`) + 1),
      key,
      ...before.slice(before.indexOf(`check/${IDS.c2}`) + 1),
    ]);
    expect(levelOf(line)).toBe(levelOf(row(POST)));
    expect(respondsToOf(key)).toBe(POST);
    await user.keyboard("A first reply at the post's level.{Escape}");
    await waitFor(() => expect(store.sent).toHaveLength(1));
    expect(store.sent[0]?.body).toEqual({
      after: POST_ADDRESS,
      body: "A first reply at the post's level.",
      responds_to: POST_ADDRESS,
      under: `dispatch://${KEY}`,
    });
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).toBeNull());
    const first = "comment/c-new-0";
    expect(levelOf(row(first))).toBe(levelOf(row(POST)));
    const saved = drawnRows();
    expect(
      saved.filter((id) => id !== first),
      "no other row moved"
    ).toEqual(before);
    expect(saved.indexOf(first)).toBe(saved.indexOf(`check/${IDS.c2}`) + 1);

    const second = await lineFrom(row(POST), user);
    const secondKey = second.getAttribute("data-tree-row") ?? "";
    const opened = drawnRows();
    expect(
      opened.indexOf(secondKey),
      "the second reply opens above the first, where the store puts it"
    ).toBe(opened.indexOf(first) - 1);
    await user.keyboard("{Tab}");
    await waitFor(() => expect(levelOf(second)).toBe(levelOf(row(POST)) + 1));
    expect(respondsToOf(secondKey), "Tab keeps the post it responds to").toBe(POST);
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    await waitFor(() => expect(levelOf(second)).toBe(levelOf(row(POST))));
    expect(respondsToOf(secondKey), "Shift+Tab keeps it too").toBe(POST);
    await user.keyboard("{Tab}");
    await waitFor(() => expect(levelOf(second)).toBe(levelOf(row(POST)) + 1));
    await user.keyboard("A second reply one level under the post.{Escape}");
    await waitFor(() => expect(store.sent).toHaveLength(2));
    expect(store.sent[1]?.body, "under the post its place says what it answers").toEqual({
      after: `dispatch://requirement/${IDS.r3}`,
      body: "A second reply one level under the post.",
      under: POST_ADDRESS,
    });
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).toBeNull());
    const under = "comment/c-new-1";
    expect(levelOf(row(under))).toBe(levelOf(row(POST)) + 1);
    const end = drawnRows();
    expect(end.indexOf(under)).toBe(end.indexOf(`check/${IDS.c2}`) + 1);
    expect(end.indexOf(first)).toBe(end.indexOf(under) + 1);
  });
});

test("the menu of a post offers Write beside it with Enter, and Write under it with no key; a requirement keeps Enter on Write under it", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const menuOf = (element: HTMLElement) => {
      const bullet = element.querySelector<HTMLElement>("[data-tree-bullet]");
      if (bullet === null) throw new Error("the row draws no bullet");
      act(() => bullet.click());
      const items = [...document.querySelectorAll("[data-tree-menu-act]")].map((each) => [
        each.getAttribute("data-tree-menu-act"),
        each.querySelector("kbd")?.textContent ?? null,
      ]);
      act(() => bullet.click());
      return items;
    };
    expect(menuOf(row(POST)).slice(0, 2)).toEqual([
      ["beside", "Enter"],
      ["write", null],
    ]);
    const rule = menuOf(row(`requirement/${IDS.r3}`));
    expect(rule.map(([each]) => each)).not.toContain("beside");
    expect(rule).toContainEqual(["write", "Enter"]);

    await pressMenu(row(POST), "beside", user);
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("Write beside it opened no row");
      return found;
    });
    expect(levelOf(line)).toBe(levelOf(row(POST)));
  });
});

test("a read of the tree that fails while the person types the first line of an empty issue keeps the field, its words and the focus", async () => {
  const store: Store = { held: undefined, nodes: [], sent: [] };
  await withTree(store, async ({ client, user }) => {
    const tree = screen.getByRole("tree", { name: TREE_WORDS.treeLabel });
    const field = await waitFor(() => {
      const found = within(tree).getByRole<HTMLTextAreaElement>("textbox", {
        name: TREE_WORDS.fieldLabel,
      });
      expect(document.activeElement).toBe(found);
      return found;
    });
    await user.keyboard("The first words of the issue");
    store.refuseRead = new Error("the tree read failed");
    await act(async () => {
      await client.refetchQueries({ queryKey: conversationTreeKey(KEY) });
    });
    expect(client.getQueryState(conversationTreeKey(KEY))?.status, "the read did not fail").toBe(
      "error"
    );
    expect(
      screen.queryByText(TREE_WORDS.failed),
      "the tree gave its place to the error"
    ).toBeNull();
    expect(field.isConnected, "the field left the page").toBe(true);
    expect(field.value).toBe("The first words of the issue");
    expect(document.activeElement, "the field lost the focus").toBe(field);
  });
});

test("in a zoom, Enter on the post that is open writes under it, its menu offers no Write beside it, and Shift+Tab keeps a new row and a row that stands right under it in sight", async () => {
  const store: Store = { held: undefined, nodes: sampleNodes(), sent: [] };
  await withTree(store, async ({ row, user }) => {
    const lineDrawn = () => document.querySelector<HTMLElement>("[data-tree-line]");
    await pressMenu(row(POST), "zoom", user);
    await waitFor(() => expect(levelOf(row(POST))).toBe(1));
    const bullet = row(POST).querySelector<HTMLElement>("[data-tree-bullet]");
    act(() => bullet?.click());
    const offered = [...document.querySelectorAll("[data-tree-menu-act]")].map((each) => [
      each.getAttribute("data-tree-menu-act"),
      each.querySelector("kbd")?.textContent ?? null,
    ]);
    act(() => bullet?.click());
    expect(offered.map(([each]) => each)).not.toContain("beside");
    expect(offered).toContainEqual(["write", "Enter"]);

    act(() => row(POST).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(lineDrawn(), "Enter opened no row that shows").not.toBeNull());
    expect(levelOf(lineDrawn() as HTMLElement)).toBe(2);
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    expect(lineDrawn(), "Shift+Tab took the new row out of sight").not.toBeNull();
    expect(levelOf(lineDrawn() as HTMLElement)).toBe(2);
    await user.keyboard("A reply in the zoom.{Escape}");
    const reply = "comment/c-new-0";
    await waitFor(() => expect(drawnRows()).toContain(reply));
    await waitFor(() => expect(lineDrawn()).toBeNull());
    expect(store.sent[0]?.body).toMatchObject({ under: POST_ADDRESS });
    act(() => row(reply).focus());
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    await waitFor(() => expect(row(reply).textContent).toContain(TREE_WORDS.reports.topLevel));
    expect(levelOf(row(reply))).toBe(2);
    expect(store.sent).toHaveLength(1);
  });
});

const Q2 = `ask/${IDS.q2}`;
const MARKED = `[data-tree-superseded]`;

const markable = (nodes: ConversationNode[] = sampleNodes()): Store => ({
  held: undefined,
  marks: new MarkServer(),
  nodes,
  sent: [],
});

async function pickInMenu(
  row: HTMLElement,
  words: string,
  user: ReturnType<typeof userEvent.setup>
): Promise<void> {
  await user.click(within(row).getByRole("button", { name: TREE_WORDS.menu.label }));
  await user.click(await screen.findByRole("menuitem", { name: words }));
}

async function lineWithCaret(): Promise<HTMLElement> {
  return waitFor(() => {
    const line = document.querySelector<HTMLElement>("[data-tree-line]");
    if (line === null) throw new Error("no row opened");
    expect(document.activeElement).toBe(
      within(line).getByRole("textbox", { name: TREE_WORDS.fieldLabel })
    );
    return line;
  });
}

test("the person who marks a branch gets an empty row right above its head, at its level and with the caret; the words are stored there with what the head responds to, and Ctrl+Z takes back the words and then the mark", async () => {
  const responds_to = `dispatch://${KEY}/ask/${IDS.q2}`;
  const store = markable(
    sampleNodes().map((node) => (node.id === IDS.post ? { ...node, responds_to } : node))
  );
  await withTree(store, async ({ row, user }) => {
    const drawn = drawnRows();
    await pickInMenu(row(POST), TREE_WORDS.menu.supersede, user);
    const line = await lineWithCaret();
    const key = line.getAttribute("data-tree-row") ?? "";
    const withLine = drawnRows();
    expect(withLine.indexOf(key)).toBe(withLine.indexOf(POST) - 1);
    expect(withLine.filter((id) => id !== key)).toEqual(drawn);
    expect(levelOf(line)).toBe(levelOf(row(POST)));
    await waitFor(() => expect(document.querySelectorAll(MARKED)).toHaveLength(4));
    await user.keyboard("The fact as it is.{Escape}");
    await waitFor(() => expect(store.sent).toHaveLength(2));
    expect(store.sent[1]?.body).toEqual({
      after: `dispatch://${KEY}/ask/${IDS.q2}`,
      body: "The fact as it is.",
      responds_to,
      under: `dispatch://${KEY}`,
    });
    const stored = "comment/c-new-1";
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).toBeNull());
    const after = drawnRows();
    expect(after.indexOf(stored)).toBe(after.indexOf(POST) - 1);
    expect(row(stored).getAttribute("data-tree-superseded")).toBeNull();
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(store.deleted).toEqual(["c-new-1"]));
    expect(document.querySelectorAll(MARKED)).toHaveLength(4);
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(document.querySelectorAll(MARKED)).toHaveLength(0));
    expect(store.sent.at(-1)?.body.ops).toMatchObject([
      { node: "dispatch://supersession/mark-1", op: "delete" },
    ]);
  });
});

test("a row in the place of the first row of its level is stored at the first place", async () => {
  const store = markable();
  await withTree(store, async ({ row, user }) => {
    await pickInMenu(row(Q1), TREE_WORDS.menu.supersede, user);
    await lineWithCaret();
    await user.keyboard("Asked anew.{Escape}");
    await waitFor(() => expect(store.sent).toHaveLength(2));
    expect(store.sent[1]?.body).toEqual({
      after: `dispatch://${KEY}`,
      body: "Asked anew.",
      under: `dispatch://${KEY}`,
    });
  });
});

test("Escape in the empty row in its place leaves nothing behind and goes back to the head, whose menu opens the same row again, once", async () => {
  const store = markable();
  await withTree(store, async ({ row, user }) => {
    const drawn = drawnRows();
    await pickInMenu(row(POST), TREE_WORDS.menu.supersede, user);
    await lineWithCaret();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(document.activeElement).toBe(row(POST)));
    expect(drawnRows()).toEqual(drawn);
    await waitFor(() => expect(document.querySelectorAll(MARKED)).toHaveLength(4));

    await pickInMenu(row(POST), TREE_WORDS.menu.replace, user);
    const again = await lineWithCaret();
    const place = drawnRows();
    expect(place.indexOf(again.getAttribute("data-tree-row") ?? "")).toBe(place.indexOf(POST) - 1);
    store.held = new Promise(() => undefined);
    await user.keyboard("Held words.");
    await pickInMenu(row(POST), TREE_WORDS.menu.replace, user);
    await lineWithCaret();
    expect(document.querySelectorAll("[data-tree-line]")).toHaveLength(1);
    expect(store.sent.filter(({ body }) => body.ops === undefined).length).toBeLessThanOrEqual(1);
  });
});

test("a mark that somebody else writes opens no row, and the head's menu offers one", async () => {
  const store = markable();
  await withTree(store, async ({ client, row, user }) => {
    act(() => row(Q2).focus());
    store.nodes = branchSuperseded(store.nodes, [IDS.post, IDS.reply2, IDS.r3, IDS.c2]);
    await act(() => client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await waitFor(() => expect(document.querySelectorAll(MARKED)).toHaveLength(4));
    expect(document.querySelector("[data-tree-line]")).toBeNull();
    expect(document.activeElement).toBe(row(Q2));
    await pickInMenu(row(POST), TREE_WORDS.menu.replace, user);
    await lineWithCaret();
  });
});

test("a superseded answer's row takes no writing and no change, and its words are drawn whole", async () => {
  const text = "In a list of its own.";
  const asked: ConversationNode = {
    ...answered(treeNode({ id: IDS.q1, kind: "ask", text: "Where should it stand?" }), {
      at: "2026-12-20T13:00:00Z",
      text: "Under the post.",
    }),
    superseded_answers: [
      {
        at: "2026-12-20T11:00:00Z",
        by: READER,
        first_at: "2026-12-20T11:00:00Z",
        replaced_at: "2026-12-20T13:00:00Z",
        selected: ["A list"],
        supersession: supersessionOf({ id: "mark-old", of: "answer", state: "settled" }),
        text,
      },
    ],
  };
  await withTree(markable([asked]), async ({ row, user }) => {
    const OLD = `${ANSWER}/mark-old`;
    expect(drawnRows()).toEqual([Q1, ANSWER, OLD]);
    expect(levelOf(row(OLD))).toBe(levelOf(row(ANSWER)));
    expect(row(OLD).textContent).toContain(text);
    expect(row(OLD).textContent).toContain("A list");
    expect(row(OLD).querySelector("[data-tree-superseded-by]")).not.toBeNull();
    expect(row(OLD).getAttribute("data-tree-superseded")).toBe("settled");
    await user.click(within(row(OLD)).getByRole("button", { name: TREE_WORDS.menu.label }));
    const menu = await screen.findByRole("menu");
    const acts = [...menu.querySelectorAll("[data-tree-menu-act]")].map((each) =>
      each.getAttribute("data-tree-menu-act")
    );
    expect(acts).toEqual(["unsupersede", "zoom"]);
    await user.keyboard("{Escape}");
    await user.keyboard("{Enter}");
    expect(document.querySelector("[data-tree-line]")).toBeNull();
  });
});

const REPLY2 = `comment/${IDS.reply2}`;
const ISSUE_ADDRESS = `dispatch://${KEY}`;

const posted = (store: Store) => store.sent.filter(({ body }) => body.ops === undefined);

const keyOf = (line: HTMLElement) => line.getAttribute("data-tree-row") ?? "";

test("words typed in the row in its place before Dispatch answers the mark stay there unsaved when the mark is refused, and are stored before the head once a mark is made", async () => {
  const store = markable();
  const answer = Promise.withResolvers<void>();
  store.holdMark = answer.promise;
  store.refuseMark = new ApiError(400, {
    code: "NODE_NEEDS_SOURCE",
    error: "Every reader must see the head.",
  });
  await withTree(store, async ({ row, user }) => {
    await pickInMenu(row(POST), TREE_WORDS.menu.supersede, user);
    const key = keyOf(await lineWithCaret());
    await user.keyboard("The fact as it is.{Escape}");
    await act(async () => answer.resolve());
    await waitFor(() =>
      expect(row(key).querySelector("[data-tree-unsaved]")?.textContent).toBe(
        TREE_WORDS.notes.unmarked
      )
    );
    expect(row(POST).getAttribute("data-tree-superseded")).toBeNull();
    expect(posted(store)).toEqual([]);
    expect(readLines(READER.id, KEY).map(({ text }) => text)).toEqual(["The fact as it is."]);
    const place = drawnRows();
    expect(place.indexOf(key)).toBe(place.indexOf(POST) - 1);

    store.refuseMark = undefined;
    await pickInMenu(row(POST), TREE_WORDS.menu.supersede, user);
    expect(keyOf(await lineWithCaret()), "the same row opens again").toBe(key);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(posted(store)).toHaveLength(1));
    expect(posted(store)[0]?.body).toEqual({
      after: `${ISSUE_ADDRESS}/ask/${IDS.q2}`,
      body: "The fact as it is.",
      under: ISSUE_ADDRESS,
    });
    expect(store.sent.map(({ body }) => (body.ops === undefined ? "post" : "mark"))).toEqual([
      "mark",
      "mark",
      "post",
    ]);
    await waitFor(() => expect(document.querySelectorAll(MARKED)).toHaveLength(4));
  });
});

test("words left in the row in its place before Dispatch makes the mark wait for it, and are stored before the head once it is made", async () => {
  const store = markable();
  const answer = Promise.withResolvers<void>();
  store.holdMark = answer.promise;
  await withTree(store, async ({ row, user }) => {
    await pickInMenu(row(POST), TREE_WORDS.menu.supersede, user);
    const key = keyOf(await lineWithCaret());
    await user.keyboard("Written while it waits.{Escape}");
    await act(() => Bun.sleep(50));
    expect(posted(store)).toEqual([]);
    expect(row(key).querySelector("[data-tree-unsaved]")).toBeNull();
    await act(async () => answer.resolve());
    await waitFor(() => expect(posted(store)).toHaveLength(1));
    expect(posted(store)[0]?.body).toEqual({
      after: `${ISSUE_ADDRESS}/ask/${IDS.q2}`,
      body: "Written while it waits.",
      under: ISSUE_ADDRESS,
    });
    expect(store.sent.map(({ body }) => (body.ops === undefined ? "post" : "mark"))).toEqual([
      "mark",
      "post",
    ]);
  });
});

test("a row in the place of a head that another page moved is stored at the head's new place", async () => {
  const store = markable();
  await withTree(store, async ({ client, row, user }) => {
    await pickInMenu(row(REPLY2), TREE_WORDS.menu.supersede, user);
    const key = keyOf(await lineWithCaret());
    await user.keyboard("Said again at the top.");
    const head = await waitFor(() => {
      const marked = store.nodes.find((node) => node.id === IDS.reply2);
      expect(marked?.supersession).toBeDefined();
      return marked as ConversationNode;
    });
    store.nodes = [
      ...store.nodes.filter((node) => node.id !== IDS.reply2),
      { ...head, parent: null },
    ];
    await act(() => client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await waitFor(() => expect(levelOf(row(REPLY2))).toBe(levelOf(row(POST))));
    const drawn = drawnRows();
    expect(drawn.indexOf(key)).toBe(drawn.indexOf(REPLY2) - 1);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(posted(store)).toHaveLength(1));
    expect(posted(store)[0]?.body).toEqual({
      after: `dispatch://constraint/${IDS.constraint}`,
      body: "Said again at the top.",
      under: ISSUE_ADDRESS,
    });
  });
});

test("Tab and Shift+Tab take the row in a head's place away from it like any new row, and it is stored where it went", async () => {
  const under = markable();
  await withTree(under, async ({ row, user }) => {
    await pickInMenu(row(Q2), TREE_WORDS.menu.supersede, user);
    const key = keyOf(await lineWithCaret());
    await user.keyboard("Under the first question.{Tab}");
    await waitFor(() => expect(levelOf(row(key))).toBe(levelOf(row(Q1)) + 1));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(posted(under)).toHaveLength(1));
    expect(posted(under)[0]?.body).toEqual({
      after: Q1_ADDRESS,
      body: "Under the first question.",
      under: Q1_ADDRESS,
    });
  });
  const out = markable();
  await withTree(out, async ({ row, user }) => {
    await pickInMenu(row(REPLY2), TREE_WORDS.menu.supersede, user);
    const key = keyOf(await lineWithCaret());
    await user.keyboard("Beside the post.{Shift>}{Tab}{/Shift}");
    await waitFor(() => expect(levelOf(row(key))).toBe(levelOf(row(POST))));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(posted(out)).toHaveLength(1));
    expect(posted(out)[0]?.body).toEqual({
      after: POST_ADDRESS,
      body: "Beside the post.",
      under: ISSUE_ADDRESS,
    });
  });
});

test("a kept row in the place of a head stands right above it after a reload, and stays there when the head leaves the read", async () => {
  const store = markable();
  await withTree(store, async ({ row, user }) => {
    await pickInMenu(row(POST), TREE_WORDS.menu.supersede, user);
    await lineWithCaret();
    await user.keyboard("Kept for later.");
    await waitFor(() => expect(document.querySelectorAll(MARKED)).toHaveLength(4));
  });
  forgetTreeLineStores();
  await withTree(store, async ({ client, row }) => {
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("the kept row is not drawn");
      return found;
    });
    const key = keyOf(line);
    const field = within(line).getByRole<HTMLTextAreaElement>("textbox", {
      name: TREE_WORDS.fieldLabel,
    });
    expect(field.value).toBe("Kept for later.");
    const drawn = drawnRows();
    expect(drawn.indexOf(key)).toBe(drawn.indexOf(POST) - 1);
    store.nodes = store.nodes.filter((node) => node.id !== IDS.post);
    await act(() => client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await waitFor(() => expect(row(POST).getAttribute("data-tree-state")).toBe("withdrawn"));
    const after = drawnRows();
    expect(after.indexOf(key)).toBe(after.indexOf(POST) - 1);
  });
});

test("a row written in the place of a head does not answer a row whose mark holds", async () => {
  const held = (id: string) => {
    const supersession = supersessionOf({ id, state: "settled" });
    return { superseded: { by: id, state: supersession.state }, supersession };
  };
  const fact = treeNode({ id: "c-fact", kind: "comment", text: "It runs hourly.", ...held("m-f") });
  const wish = treeNode({
    id: "c-wish",
    kind: "comment",
    responds_to: `${ISSUE_ADDRESS}/comment/c-fact`,
    text: "Then copy it hourly.",
    ...held("m-w"),
  });
  const store = markable([fact, wish]);
  await withTree(store, async ({ row, user }) => {
    await pickInMenu(row("comment/c-wish"), TREE_WORDS.menu.replace, user);
    await lineWithCaret();
    await user.keyboard("Copy it once a day.{Escape}");
    await waitFor(() => expect(posted(store)).toHaveLength(1));
    expect(posted(store)[0]?.body).toEqual({
      after: `${ISSUE_ADDRESS}/comment/c-fact`,
      body: "Copy it once a day.",
      under: ISSUE_ADDRESS,
    });
  });
});
