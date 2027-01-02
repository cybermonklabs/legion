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
import { treeRowOf, treeRowPath } from "../../refs/page-routes";
import ConversationTreeTab from "../ConversationTreeTab";
import type { ConversationNode, ConversationPage } from "../conversation-wire";
import { conversationPage, IDS, KEY, READ_MARK_ANSWERS, treeNode } from "../tree-fixtures";
import { TREE_WORDS } from "../tree-words";
import { findingRead, lensAddress, lensRead, PRE_MORTEM } from "./analysis-fixtures";
import { analysisRowId } from "./analysis-nodes";

const WORDS = TREE_WORDS.analyses;
const PERSON = { id: "alice@example.com", kind: "user" } as const;
const POST_ROW = `comment/${IDS.post}`;
const POST_ADDRESS = `dispatch://${KEY}/comment/${IDS.post}`;
const LENS_ROW = analysisRowId("lens", lensAddress(1));
const LATER_POST = "c-post-2";
const LATER_ROW = `comment/${LATER_POST}`;

const INVOKED = lensRead(1, POST_ADDRESS, {
  author: { id: PERSON.id, kind: "person" },
  kind: { id: "inversion", words: "Inversion" },
  verdict: null,
});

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
  window.localStorage.clear();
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
  readonly show: (id: string) => void;
  readonly sent: () => readonly WriteRequest[];
  readonly user: UserEvent;
}

async function withTree(
  server: Server,
  body: (drawn: Drawn) => Promise<void>,
  target: string | null = null
): Promise<void> {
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
  const tab = (at: string | null) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ConversationTreeTab isClosed={false} issueKey={KEY} target={at} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tab(target));
  try {
    await waitFor(() =>
      expect(view.container.querySelector(`[data-tree-row="${POST_ROW}"]`)).not.toBeNull()
    );
    await body({
      gets: () => get.mock.calls.map((call) => String(call[0])),
      row: (id) => view.container.querySelector<HTMLElement>(`[data-tree-row="${CSS.escape(id)}"]`),
      sent: () => send.mock.calls.map((call) => call[0] as WriteRequest),
      show: (id) => view.rerender(tab(id)),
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

async function frames(count: number): Promise<void> {
  await act(async () => {
    for (let frame = 0; frame < count; frame += 1) {
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    }
  });
}

async function leaveMenu(drawn: Drawn): Promise<void> {
  for (
    let press = 0;
    press < 3 && document.querySelector("[data-tree-menu]") !== null;
    press += 1
  ) {
    await drawn.user.keyboard("{Escape}");
  }
  await waitFor(() => expect(document.querySelector("[data-tree-menu]")).toBeNull());
  await waitFor(() => expect(document.activeElement).toBe(drawn.row(POST_ROW)));
}

function laterPost(): ConversationNode {
  return treeNode({
    author: [PERSON],
    id: LATER_POST,
    kind: "comment",
    made_at: "2026-12-20T11:00:00Z",
    rank: "a1",
    text: "Then roll out to everyone.",
  });
}

function lensAddedLater(): { readonly server: Server; readonly answer: () => void } {
  const answer = Promise.withResolvers<unknown>();
  const server: Server = {
    kinds: () => Promise.resolve(KINDS),
    page: conversationPage([post(), laterPost()]),
    send: () => {
      server.page = conversationPage([post({ lenses: [INVOKED] }), laterPost()]);
      return answer.promise;
    },
  };
  return { answer: () => answer.resolve(INVOKED), server };
}

test("a row's Lens item lists the lens kinds; a pick adds the lens, reads the tree again, and the new lens row takes the focus on screen", async () => {
  const scrolled = watchScroll();
  const server: Server = {
    kinds: () => Promise.resolve(KINDS),
    page: conversationPage([post()]),
    send: () => {
      server.page = conversationPage([post({ lenses: [INVOKED] })]);
      return Promise.resolve(INVOKED);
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

test("a reader who moves to another row while the lens is being added keeps their focus and scroll", async () => {
  const scrolled = watchScroll();
  const { answer, server } = lensAddedLater();
  await withTree(server, async (drawn) => {
    await openLens(drawn);
    await pick(drawn, "Inversion");
    await waitFor(() => expect(drawn.sent().length).toBe(1));
    await leaveMenu(drawn);
    await drawn.user.keyboard("{ArrowDown}");
    await waitFor(() => expect(document.activeElement).toBe(drawn.row(LATER_ROW)));
    const before = scrolled.length;
    answer();
    await waitFor(() => expect(drawn.row(LENS_ROW)).not.toBeNull());
    await frames(40);
    expect(document.activeElement).toBe(drawn.row(LATER_ROW));
    expect(scrolled.slice(before)).toEqual([]);
  });
});

test("a reader who begins to write while the lens is being added keeps the caret", async () => {
  const scrolled = watchScroll();
  const { answer, server } = lensAddedLater();
  await withTree(server, async (drawn) => {
    await openLens(drawn);
    await pick(drawn, "Inversion");
    await waitFor(() => expect(drawn.sent().length).toBe(1));
    await leaveMenu(drawn);
    await drawn.user.keyboard("{Enter}");
    const field = await waitFor(() => {
      const found = document.activeElement;
      if (!(found instanceof HTMLTextAreaElement)) throw new Error("no field holds the caret");
      return found;
    });
    await drawn.user.keyboard("Also");
    const before = scrolled.length;
    answer();
    await waitFor(() => expect(drawn.row(LENS_ROW)).not.toBeNull());
    await frames(40);
    expect(document.activeElement).toBe(field);
    expect(field.value).toBe("Also");
    expect(scrolled.slice(before)).toEqual([]);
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

test("lenses on the issue itself stand among the top rows of the drawn tree", async () => {
  const issueLens = lensRead(2, `dispatch://${KEY}`, { created_at: "2026-12-20T10:30:00Z" });
  const server: Server = {
    kinds: () => Promise.resolve(KINDS),
    page: { ...conversationPage([post(), laterPost()]), lenses: [issueLens] },
    send: () => Promise.reject(new Error("nothing is sent")),
  };
  await withTree(server, async ({ row }) => {
    const lens = await waitFor(() => {
      const found = row(analysisRowId("lens", lensAddress(2)));
      if (found === null) throw new Error("the issue's lens draws no row");
      return found;
    });
    expect(lens.getAttribute("data-tree-parent")).toBeNull();
    const tops = [...document.querySelectorAll("[data-tree-row]:not([data-tree-parent])")].map(
      (drawn) => drawn.getAttribute("data-tree-row")
    );
    expect(tops).toEqual([POST_ROW, analysisRowId("lens", lensAddress(2)), LATER_ROW]);
  });
});

const FINDING = findingRead(1, "f1", "The canary hides the error.");
const FINDING_ROW = analysisRowId("finding", FINDING.address);

function withFinding(): Server {
  return {
    kinds: () => Promise.resolve(KINDS),
    page: conversationPage([post({ lenses: [{ ...INVOKED, findings: [FINDING] }] }), laterPost()]),
    send: () => Promise.reject(new Error("nothing is sent")),
  };
}

async function landsOn(drawn: Drawn, scrolled: readonly Element[]): Promise<void> {
  const finding = await waitFor(() => {
    const found = drawn.row(FINDING_ROW);
    if (found === null) throw new Error("the finding draws no row");
    return found;
  });
  await waitFor(() => expect(document.activeElement).toBe(finding));
  expect(scrolled).toContain(finding);
  expect(document.querySelector(`#${finding.id}`)).toBe(finding);
}

test("a tree opened on a finding row's id focuses that row on screen, and the row's element id is a fragment that finds it", async () => {
  expect(FINDING_ROW).toContain("#");
  const address = new URL(treeRowPath(KEY, FINDING_ROW), "https://dispatch.test");
  expect([address.hash, treeRowOf(address.search)]).toEqual(["", FINDING_ROW]);
  const scrolled = watchScroll();
  await withTree(withFinding(), (drawn) => landsOn(drawn, scrolled), FINDING_ROW);
});

test("a finding row picked by its id after the tree opened takes the focus on screen", async () => {
  const scrolled = watchScroll();
  await withTree(withFinding(), async (drawn) => {
    await waitFor(() => expect(drawn.row(FINDING_ROW)).not.toBeNull());
    await frames(4);
    act(() => drawn.show(FINDING_ROW));
    await landsOn(drawn, scrolled);
  });
});
