import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { LensKindsRead } from "@legion/contracts/dispatch-api-v2";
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
import { lensAddress, lensRead, PRE_MORTEM } from "./analysis-fixtures";
import { analysisRowId } from "./analysis-rows";

const WORDS = TREE_WORDS.analyses;
const PERSON = { id: "alice@example.com", kind: "user" } as const;
const POST_ROW = `comment/${IDS.post}`;
const POST_ADDRESS = `dispatch://${KEY}/comment/${IDS.post}`;
const LENS_ROW = analysisRowId("lens", lensAddress(1));

const KINDS: LensKindsRead = {
  items: [
    { id: "pre-mortem", ref: "lens_kind/pre-mortem", sources: [], words: PRE_MORTEM.words },
    { id: "inversion", ref: "lens_kind/inversion", sources: [], words: "Inversion" },
  ],
  limit: 50,
  offset: 0,
  total: 2,
};

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: (() => void)[] = [];

afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

function post(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode({
    author: [PERSON],
    id: IDS.post,
    kind: "comment",
    text: "Ship the canary first.",
    ...partial,
  });
}

interface Server {
  page: ConversationPage;
  kinds: () => Promise<LensKindsRead>;
  send: (request: WriteRequest) => Promise<unknown>;
}

interface Drawn {
  readonly gets: () => readonly string[];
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
    if (path === "/api/v2/lens-kinds") return server.kinds();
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
      gets: () => get.mock.calls.map((call) => String(call[0])),
      row: (id) => view.container.querySelector<HTMLElement>(`[data-tree-row="${CSS.escape(id)}"]`),
      sent: () => send.mock.calls.map((call) => call[0] as WriteRequest),
      user: userEvent.setup({ pointerEventsCheck: PointerEventsCheckLevel.Never }),
    });
  } finally {
    view.unmount();
  }
}

async function openLens(drawn: Drawn): Promise<void> {
  const bullet = drawn.row(POST_ROW)?.querySelector<HTMLElement>("[data-tree-bullet]");
  if (bullet == null) throw new Error("the post draws no bullet");
  await drawn.user.click(bullet);
  const lens = await waitFor(() => {
    const found = document.querySelector<HTMLElement>("[data-tree-lens]");
    if (found === null) throw new Error("the menu offers no Lens item");
    return found;
  });
  act(() => lens.focus());
  await drawn.user.keyboard("{ArrowRight}");
  await waitFor(() => expect(document.querySelector("[data-tree-lens-menu]")).not.toBeNull());
}

async function pick(drawn: Drawn, name: string): Promise<void> {
  const item = await screen.findByRole("menuitem", { name });
  act(() => item.focus());
  await drawn.user.keyboard("{Enter}");
}

test("an issue with no lens and no reading sends no lens request", async () => {
  const server: Server = {
    kinds: () => Promise.resolve(KINDS),
    page: conversationPage([post()]),
    send: () => Promise.reject(new Error("nothing is sent")),
  };
  await withTree(server, async ({ gets, row }) => {
    expect(row(POST_ROW)).not.toBeNull();
    expect(gets().filter((path) => path !== "/api/v2/issues/{key}/tree")).toEqual([]);
  });
});

test("a row's Lens item lists the lens kinds; a pick adds the lens, reads the tree again, and the new lens row takes the focus on screen", async () => {
  const scrolled: Element[] = [];
  const scroll = spyOn(HTMLElement.prototype, "scrollIntoView").mockImplementation(function (
    this: HTMLElement
  ) {
    scrolled.push(this);
  });
  restores.push(() => scroll.mockRestore());
  const server: Server = {
    kinds: () => Promise.resolve(KINDS),
    page: conversationPage([post()]),
    send: () => {
      server.page = conversationPage([post({ lenses: [lensRead(1, POST_ADDRESS)] })]);
      return Promise.resolve({
        address: lensAddress(1),
        author: { id: PERSON.id, kind: "person" },
        created_at: "2026-12-21T01:00:00Z",
        findings: [],
        id: lensAddress(1).slice("dispatch://lens/".length),
        kind: "inversion",
        on: POST_ADDRESS,
        state: "live",
        triggered_by: null,
        verdict: null,
        visibility: "project",
      });
    },
  };
  await withTree(server, async (drawn) => {
    await openLens(drawn);
    await screen.findByRole("menuitem", { name: "Inversion" });
    expect(screen.getByRole("menuitem", { name: PRE_MORTEM.words })).not.toBeNull();
    await pick(drawn, "Inversion");
    await waitFor(() => expect(document.activeElement).toBe(drawn.row(LENS_ROW)));
    expect(scrolled).toContain(drawn.row(LENS_ROW) as Element);
    expect(drawn.row(LENS_ROW)?.getAttribute("data-tree-parent")).toBe(POST_ROW);
    expect(screen.queryByRole("menu")).toBeNull();
    const [request] = drawn.sent();
    expect(request?.method).toBe("POST");
    expect(request?.path).toBe(`/api/v2/issues/${KEY}/lenses`);
    expect(request?.body).toEqual({ kind: "inversion", on: POST_ADDRESS });
    expect(drawn.gets().filter((path) => path === "/api/v2/issues/{key}/tree").length).toBe(2);
    await openLens(drawn);
    await screen.findByRole("menuitem", { name: "Inversion" });
    expect(drawn.gets().filter((path) => path === "/api/v2/lens-kinds").length).toBe(1);
  });
});

test("a refused pick adds no row and says why in one line", async () => {
  const server: Server = {
    kinds: () => Promise.resolve(KINDS),
    page: conversationPage([post()]),
    send: () => Promise.reject(new ApiError(409, { code: "NODE_GONE" })),
  };
  await withTree(server, async (drawn) => {
    await openLens(drawn);
    await pick(drawn, "Inversion");
    const said = await waitFor(() => {
      const found = document.querySelector("[data-tree-lens-refusal]");
      if (found === null) throw new Error("the menu says no refusal");
      return found;
    });
    expect(said.textContent).toBe(WORDS.refusals.gone);
    expect(said.getAttribute("role")).toBe("alert");
    expect(drawn.row(LENS_ROW)).toBeNull();
    expect(document.querySelectorAll('[data-tree-kind="lens"]').length).toBe(0);
  });
});

test("lens kinds that cannot be read say so, and Read again reads them", async () => {
  let reads = 0;
  const server: Server = {
    kinds: () => {
      reads += 1;
      return reads === 1
        ? Promise.reject(new ApiError(503, { code: "UNAVAILABLE" }))
        : Promise.resolve(KINDS);
    },
    page: conversationPage([post()]),
    send: () => Promise.reject(new Error("nothing is sent")),
  };
  await withTree(server, async (drawn) => {
    await openLens(drawn);
    await waitFor(() =>
      expect(document.querySelector("[data-tree-lens-menu]")?.textContent).toContain(
        WORDS.kindsFailed
      )
    );
    await pick(drawn, WORDS.readAgain);
    expect(await screen.findByRole("menuitem", { name: "Inversion" })).not.toBeNull();
    expect(reads).toBe(2);
  });
});
