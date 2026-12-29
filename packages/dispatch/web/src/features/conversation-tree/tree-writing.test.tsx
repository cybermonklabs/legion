import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode } from "./conversation-wire";
import {
  askReadOf,
  conversationPage,
  IDS,
  KEY,
  READER,
  sampleAsks,
  sampleNodes,
  treeNode,
} from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";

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
  readonly body: { readonly body: string; readonly under: string; readonly after?: string };
}

interface Store {
  nodes: ConversationNode[];
  readonly sent: Sent[];
  held: Promise<void> | undefined;
  deleted?: string[];
  asked?: string[];
  reworded?: { readonly id: string; readonly words: string }[];
  refuseDelete?: ApiError;
}

function addressOf(node: ConversationNode): string {
  return `dispatch://${KEY}/${node.kind}/${node.id}`;
}

function write(store: Store, body: Sent["body"]): { readonly id: string } {
  const parent = store.nodes.find((node) => addressOf(node) === body.under);
  if (parent === undefined) throw new ApiError(400, { code: "UNDER_INPUT" });
  const above = store.nodes.findIndex((node) => addressOf(node) === (body.after ?? body.under));
  const id = `c-new-${store.sent.length - 1}`;
  const written: ConversationNode = {
    attributes: {},
    author: [READER],
    child_count: 0,
    id,
    kind: "comment",
    made_at: new Date().toISOString(),
    parent: { first_line: "", id: parent.id, kind: parent.kind, supertag: parent.supertag },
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
    readonly row: (id: string) => HTMLElement;
    readonly user: ReturnType<typeof userEvent.setup>;
  }) => Promise<void>
): Promise<void> {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => Response.json(sampleAsks(store.nodes))),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(sampleAsks(store.nodes), String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER.id });
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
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
      if (store.refuseDelete !== undefined) throw store.refuseDelete;
      store.nodes = store.nodes.map((node) =>
        node.id === id
          ? { ...node, deleted_at: new Date().toISOString(), deleted_by: READER, state: "deleted" }
          : node
      );
      return null;
    }
    if (request.path.endsWith("/asks")) {
      const asked = request.body as { readonly question: string; readonly under: string };
      store.asked = [...(store.asked ?? []), asked.question];
      return { id: `a-new-${(store.asked ?? []).length - 1}` };
    }
    if (!request.path.endsWith("/comments")) throw new ApiError(404, { code: "NOT_FOUND" });
    const sent = { body: request.body as Sent["body"] };
    store.sent.push(sent);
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
    await body({ row, user });
  } finally {
    view.unmount();
    get.mockRestore();
    send.mockRestore();
  }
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
