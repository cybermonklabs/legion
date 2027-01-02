import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent, { PointerEventsCheckLevel, type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { answerRequests } from "../../../__tests__/network";
import { ApiError, api, type WriteRequest } from "../../../api/client";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import ConversationTreeTab from "../ConversationTreeTab";
import type { ConversationNode, ConversationPage } from "../conversation-wire";
import { conversationPage, IDS, KEY, READ_MARK_ANSWERS, treeNode } from "../tree-fixtures";
import { TREE_WORDS } from "../tree-words";

const PERSON = { id: "alice@example.com", kind: "user" } as const;
const POST_ROW = `comment/${IDS.post}`;
const POST_ADDRESS = `dispatch://${KEY}/comment/${IDS.post}`;
const LATER_ROW = "comment/c-post-2";
const CRITERION = "0b5c7a52-1c0e-4d8e-9a1f-3f0c6d2b7e41";
const CRITERION_ROW = `criterion/${CRITERION}`;
const TYPED = "It ships by Friday.";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: (() => void)[] = [];

afterEach(() => {
  for (const restore of restores.splice(0)) restore();
  window.localStorage.clear();
});

function post(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode({
    author: [PERSON],
    id: IDS.post,
    kind: "comment",
    text: "Ship it.",
    ...partial,
  });
}

function laterPost(): ConversationNode {
  return treeNode({
    author: [PERSON],
    id: "c-post-2",
    kind: "comment",
    made_at: "2026-12-20T11:00:00Z",
    rank: "a1",
    text: "Then roll out.",
  });
}

function writable(
  nodes: readonly ConversationNode[],
  partial: Partial<ConversationPage> = {}
): ConversationPage {
  return conversationPage(nodes, { may_write_criteria: true, ...partial });
}

function criterion(text = TYPED): ConversationNode {
  return treeNode({ author: [PERSON], id: CRITERION, kind: "criterion", text }, post());
}

interface Server {
  page: ConversationPage;
  send: (request: WriteRequest) => Promise<unknown>;
}

interface Drawn {
  readonly reads: () => readonly unknown[];
  readonly row: (id: string) => HTMLElement | null;
  readonly sent: () => readonly WriteRequest[];
  readonly user: UserEvent;
}

async function withTree(server: Server, body: (drawn: Drawn) => Promise<void>): Promise<void> {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json([]))
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: PERSON.id });
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path === "/api/v2/issues/{key}/tree") return server.page;
    throw new ApiError(404, { code: "NOT_FOUND" });
  }) as never);
  const send = spyOn(api, "send").mockImplementation(((request: WriteRequest) =>
    server.send(request)) as never);
  restores.push(
    () => get.mockRestore(),
    () => send.mockRestore()
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ConversationTreeTab isClosed={false} issueKey={KEY} target={null} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelector(`[data-tree-row="${POST_ROW}"]`)).not.toBeNull()
    );
    await body({
      reads: () =>
        get.mock.calls
          .filter((call) => call[0] === "/api/v2/issues/{key}/tree")
          .map((call) => call[2]),
      row: (id) => view.container.querySelector<HTMLElement>(`[data-tree-row="${CSS.escape(id)}"]`),
      sent: () => send.mock.calls.map((call) => call[0] as WriteRequest),
      user: userEvent.setup({ pointerEventsCheck: PointerEventsCheckLevel.Never }),
    });
  } finally {
    view.unmount();
  }
}

async function openMenu(drawn: Drawn, id: string): Promise<void> {
  const bullet = drawn.row(id)?.querySelector<HTMLElement>("[data-tree-bullet]");
  if (bullet == null) throw new Error(`${id} draws no bullet`);
  await drawn.user.click(bullet);
  await waitFor(() => expect(screen.queryAllByRole("menuitem").length).toBeGreaterThan(0));
}

function offered(): boolean {
  return screen.queryByRole("menuitem", { name: TREE_WORDS.menu.criterion }) !== null;
}

async function writeCriterion(drawn: Drawn): Promise<HTMLElement> {
  await openMenu(drawn, POST_ROW);
  const item = await screen.findByRole("menuitem", { name: TREE_WORDS.menu.criterion });
  act(() => item.focus());
  await drawn.user.keyboard("{Enter}");
  return waitFor(() => {
    const box = screen.getByRole("textbox", { name: /^Criterion under the post by / });
    expect(document.activeElement).toBe(box);
    return box;
  });
}

function watchScroll(): Element[] {
  const scrolled: Element[] = [];
  const scroll = spyOn(HTMLElement.prototype, "scrollIntoView").mockImplementation(function (
    this: HTMLElement
  ) {
    scrolled.push(this);
  });
  restores.push(() => scroll.mockRestore());
  return scrolled;
}

function written(
  server: Server,
  held?: Promise<void>
): (request: WriteRequest) => Promise<unknown> {
  return async (request) => {
    await held;
    const ops = (request.body as { readonly ops: readonly { readonly text: string }[] }).ops;
    server.page = writable([post(), criterion(ops[0]?.text), laterPost()]);
    return {
      nodes: [{ address: `dispatch://criterion/${CRITERION}`, revision: "1", state: "live" }],
    };
  };
}

test("the tree read asks for criteria, and a criterion stands under its comment with its kind", async () => {
  const server: Server = {
    page: writable([post(), criterion()]),
    send: () => Promise.reject(new Error("nothing is sent")),
  };
  await withTree(server, async ({ reads, row }) => {
    expect(reads()[0]).toMatchObject({ include: ["criteria"], view: "conversation" });
    const drawn = row(CRITERION_ROW);
    expect(drawn?.getAttribute("data-tree-kind")).toBe("criterion");
    expect(drawn?.getAttribute("data-tree-parent")).toBe(POST_ROW);
    expect(drawn?.textContent).toContain(TYPED);
    expect(drawn?.textContent).toContain(TREE_WORDS.kinds.criterion);
  });
});

test("Write a criterion stands on a comment of this issue, and not on a criterion or another issue's comment", async () => {
  const other = treeNode({
    author: [PERSON],
    id: "c-other",
    issue: "INFRA-1",
    kind: "comment",
    rank: "a2",
    text: "From the parent.",
  });
  const server: Server = {
    page: writable([post(), criterion(), other]),
    send: () => Promise.reject(new Error("nothing is sent")),
  };
  await withTree(server, async (drawn) => {
    await openMenu(drawn, POST_ROW);
    expect(offered()).toBe(true);
    await drawn.user.keyboard("{Escape}");
    await openMenu(drawn, CRITERION_ROW);
    expect(offered()).toBe(false);
    await drawn.user.keyboard("{Escape}");
    await openMenu(drawn, "comment/c-other");
    expect(offered()).toBe(false);
  });
});

test("a writer whose read does not say may_write_criteria true gets no Write a criterion", async () => {
  for (const page of [
    conversationPage([post()]),
    writable([post()], { may_write_criteria: false }),
  ]) {
    const server: Server = { page, send: () => Promise.reject(new Error("nothing is sent")) };
    await withTree(server, async (drawn) => {
      await openMenu(drawn, POST_ROW);
      expect(offered()).toBe(false);
    });
  }
});

test("Enter in the middle of a criterion's words sends the whole words under the comment, splits nothing, and lands on the new row", async () => {
  const scrolled = watchScroll();
  const server: Server = {
    page: writable([post(), laterPost()]),
    send: () => Promise.resolve(),
  };
  server.send = written(server);
  await withTree(server, async (drawn) => {
    await writeCriterion(drawn);
    await drawn.user.keyboard(TYPED);
    await drawn.user.keyboard("{ArrowLeft}{ArrowLeft}{ArrowLeft}{Enter}");
    await waitFor(() => expect(drawn.sent().length).toBe(1));
    const sent = drawn.sent()[0];
    expect(sent?.path).toBe(`/api/v2/issues/${KEY}/node-operations`);
    expect((sent?.body as { ops: unknown[] } | undefined)?.ops).toEqual([
      { after: POST_ADDRESS, kind: "criterion", op: "create", text: TYPED, under: POST_ADDRESS },
    ]);
    await waitFor(() => expect(document.activeElement).toBe(drawn.row(CRITERION_ROW)));
    expect(scrolled).toContain(drawn.row(CRITERION_ROW) as Element);
    expect(document.querySelectorAll("[data-tree-line]").length).toBe(0);
    expect(drawn.row(CRITERION_ROW)?.getAttribute("data-tree-parent")).toBe(POST_ROW);
  });
});

test("a reader who moved on is not pulled back to the new criterion", async () => {
  const scrolled = watchScroll();
  const held = Promise.withResolvers<void>();
  const server: Server = {
    page: writable([post(), laterPost()]),
    send: () => Promise.resolve(),
  };
  server.send = written(server, held.promise);
  await withTree(server, async (drawn) => {
    await writeCriterion(drawn);
    await drawn.user.keyboard(`${TYPED}{Enter}`);
    await waitFor(() => expect(drawn.sent().length).toBe(1));
    const later = drawn.row(LATER_ROW);
    act(() => later?.focus());
    await act(async () => held.resolve());
    await waitFor(() => expect(drawn.row(CRITERION_ROW)).not.toBeNull());
    expect(document.activeElement).toBe(drawn.row(LATER_ROW));
    expect(scrolled).not.toContain(drawn.row(CRITERION_ROW) as Element);
  });
});

test("a refused criterion keeps the typed words and says why", async () => {
  const why = "The comment cannot hold a criterion.";
  const server: Server = {
    page: writable([post()]),
    send: () =>
      Promise.reject(new ApiError(400, { code: "NODE_NEEDS_SOURCE", error: why } as never)),
  };
  await withTree(server, async (drawn) => {
    await writeCriterion(drawn);
    await drawn.user.keyboard(`${TYPED}{Enter}`);
    await waitFor(() =>
      expect(document.querySelector("[data-tree-unsaved]")?.textContent).toBe(why)
    );
    expect(document.querySelector("[data-tree-line]")?.textContent).toContain(TYPED);
    expect(drawn.row(CRITERION_ROW)).toBeNull();
  });
});
