import { afterEach, beforeEach, expect, test } from "bun:test";
import type { DispatchEvent, IssueSummary } from "@legion/contracts";
import { DISPATCH_WEB_READ_HEADER } from "@legion/contracts/dispatch-api-limits";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import { StrictMode, Suspense } from "react";
import { MemoryRouter, Route, Routes, useNavigate } from "react-router-dom";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { nextFrame } from "../../__tests__/frames";
import { issueSummary } from "../../__tests__/issue-picks";
import { layRowsOut } from "../../__tests__/laid-out-rows";
import { answerRequests } from "../../__tests__/network";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { eventRefreshTargets } from "../../api/event-refresh";
import { issuesAcrossRowsKey } from "../../api/issue-query";
import { userStateQuery, whoAmIQuery } from "../../api/queries";
import { queryRetry } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap } from "../../hooks/keymap";
import { AgentRegistryPoller } from "../refs/agent-registry";
import { IssuesAcrossPage } from "./IssuesAcrossPage";
import { issuesAcrossListKey } from "./issues-across-model";

const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");

const sent = { bubbles: true, cancelable: true, composed: true } as const;

const fire = {
  keyDown: (target: EventTarget, init: KeyboardEventInit) =>
    dispatched(target, new KeyboardEvent("keydown", { ...sent, ...init })),
  mouseDown: (target: EventTarget, init: MouseEventInit) =>
    dispatched(target, new MouseEvent("mousedown", { ...sent, ...init })),
  mouseMove: (target: EventTarget, init: MouseEventInit) =>
    dispatched(target, new MouseEvent("mousemove", { ...sent, ...init })),
  mouseUp: (target: EventTarget, init: MouseEventInit) =>
    dispatched(target, new MouseEvent("mouseup", { ...sent, ...init })),
  scroll: (target: EventTarget) => dispatched(target, new Event("scroll")),
  wheel: (target: EventTarget, init: WheelEventInit) =>
    dispatched(target, new WheelEvent("wheel", { ...sent, ...init })),
};

function dispatched(target: EventTarget, event: Event): boolean {
  let kept = false;
  act(() => {
    kept = target.dispatchEvent(event);
  });
  return kept;
}

beforeEach(() => {
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "issues-across-scroll" ? 600 : clientHeight?.get?.call(this);
    },
  });
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.hasAttribute("data-issue-row") ? 64 : offsetHeight?.get?.call(this);
    },
  });
});

afterEach(() => {
  cleanup();
  if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
  if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
  else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
});

function issue(key: string): IssueSummary {
  return { ...issueSummary, key, title: `Work ${key}`, rank: key, status: "todo", labels: [] };
}

function renderPage(
  items: IssueSummary[],
  readPage: (offset: number, key: string | null) => Response | Promise<Response> = (offset) =>
    pageOf(items, offset),
  strict = false
) {
  const reads: string[] = [];
  const purposes: (string | null)[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const params = new URL(request.url);
      reads.push(params.search);
      purposes.push(request.headers.get(DISPATCH_WEB_READ_HEADER));
      return readPage(
        Number(params.searchParams.get("page_token") ?? 0),
        params.searchParams.get("key")
      );
    })
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  client.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Infinity });
  client.setQueryDefaults(userStateQuery().queryKey, { staleTime: Infinity });
  client.setQueryData(userStateQuery().queryKey, {});
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const page = (
    <MemoryRouter initialEntries={["/issues"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <AgentRegistryPoller />
          <Routes>
            <Route path="/issues" element={<IssuesAcrossPage />} />
            <Route path="/issues/:key/*" element={<BackToIssues />} />
          </Routes>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  render(strict ? <StrictMode>{page}</StrictMode> : page);
  return { client, purposes, reads };
}

function layScrollBoxOut(height: number): void {
  Object.defineProperty(screen.getByTestId("issues-across-scroll"), "getBoundingClientRect", {
    configurable: true,
    value: () => new DOMRect(0, 0, 200, height),
  });
}

function BackToIssues() {
  const navigate = useNavigate();
  return (
    <button type="button" onClick={() => navigate(-1)}>
      Back to Issues
    </button>
  );
}

const shownKeys = () =>
  Array.from(document.querySelectorAll("[data-issue-row]"), (row) =>
    row.getAttribute("data-issue-row")
  );

function pageOf(items: IssueSummary[], offset: number, size = 100): Response {
  return Response.json({
    items: items.slice(offset, offset + size),
    limit: 100,
    next: offset + size < items.length ? `/api/v2/issues?page_token=${offset + size}` : null,
    offset,
    total: items.length,
  });
}

function refreshRank(client: QueryClient, type: "issue.updated" | "project.access_changed") {
  const event = {
    id: 1,
    type,
    issue_key: "AA-1",
    project: "AA",
    payload: { changed: ["rank"], project: "AA" },
  } as DispatchEvent;
  refreshQueries(client, eventRefreshTargets(event, "alice"));
}

function focusIssue(key: string): void {
  act(() => screen.getByRole("row", { name: `${key} Work ${key}` }).focus());
}

test("/issues reads the first page of open issues of every project in board order", async () => {
  const { reads } = renderPage([issue("BB-1"), issue("AA-2")]);
  expect(await screen.findByRole("table", { name: "Issues across projects" })).toBeTruthy();
  expect(screen.getByText(/^2 open issues in board order/)).toBeTruthy();
  expect(reads).toEqual(["?limit=100&open=true&sort=rank&continuation=true"]);
  expect(shownKeys()).toEqual(["BB-1", "AA-2"]);
});

test("the count updates in a persistent status region and move instructions stay in shortcut help", async () => {
  const page = Promise.withResolvers<void>();
  const items = [issue("AA-1")];
  renderPage(items, async (offset) => {
    await page.promise;
    return pageOf(items, offset);
  });
  const status = document.querySelector("p[role=status]");
  expect(status).toBeEmptyDOMElement();
  await act(async () => page.resolve());
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  act(() => row.focus());
  expect(screen.getByText(/^1 open issue in board order/) === status).toBe(true);
  expect(screen.getByText(/^Legion reads this order/)).toBeTruthy();
  expect(screen.queryByText(/On a phone, press and hold|With a row focused/)).toBeNull();
  expect(screen.getByText(/focus an issue row and press shift\+j/i)).toBeTruthy();
  expect(screen.getByRole("table").querySelector(".cursor-col-resize")).toBeNull();
  expect(appKeymap.describe().filter(({ id }) => id.startsWith("issues-move-"))).toMatchObject([
    { scope: "issues" },
    { scope: "issues" },
  ]);
});

test("the first up and last down arrows are held while they retain keyboard focus", async () => {
  renderPage([issue("AA-1"), issue("BB-1")]);
  const up = await screen.findByRole("button", { name: "Move AA-1 up" });
  const down = screen.getByRole("button", { name: "Move BB-1 down" });
  for (const button of [up, down]) {
    act(() => button.focus());
    expect(button).toHaveFocus();
    expect(button).toHaveAttribute("aria-disabled", "true");
    await userEvent.setup().keyboard("{Enter}");
    expect(button).toHaveFocus();
  }
  expect(shownKeys()).toEqual(["AA-1", "BB-1"]);
});

test("a drag keeps its preview when the original row scrolls out of the virtual table", async () => {
  const items = Array.from({ length: 100 }, (_, index) => issue(`AA-${index + 1}`));
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    layScrollBoxOut(600);
    await act(async () => fire.mouseDown(row, { button: 0, clientX: 10, clientY: 50 }));
    await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 70 }));
    const box = screen.getByTestId("issues-across-scroll");
    await act(async () => {
      box.scrollTop = 4_000;
      fire.scroll(box);
      await nextFrame();
    });
    await waitFor(() => expect(row.isConnected).toBe(false));
    expect(screen.getByTestId("ranked-issue-drag-preview")).toHaveTextContent("AA-1 Work AA-1");
  } finally {
    await act(async () => {
      fire.keyDown(document, { key: "Escape", code: "Escape" });
    });
    restoreLayout();
  }
});

test.each([
  ["J", "K", 0, { after: "BB-1", before: "CC-1" }],
  ["K", "J", 2, { before: "CC-1", after: "BB-1" }],
] as const)(
  "Shift+%s sends the shown neighbours of its destination, and a refusal reads the list again",
  async (direction, pastEdge, from, rank) => {
    const user = userEvent.setup();
    const items = [issue("BB-1"), issue("CC-1")];
    items.splice(from, 0, issue("AA-1"));
    const original = items.map(({ key }) => key);
    const answer = Promise.withResolvers<void>();
    const writes: unknown[] = [];
    answerRequests(
      http.patch("/api/v1/issues/AA-1", async ({ request }) => {
        writes.push(await request.json());
        await answer.promise;
        return Response.json(
          { code: "RANK_INPUT", error: "rank neighbour does not exist" },
          { status: 400 }
        );
      })
    );
    const { reads } = renderPage(items);
    await screen.findByRole("table", { name: "Issues across projects" });
    const row = () => screen.getByRole("row", { name: "AA-1 Work AA-1" });
    act(() => row().focus());
    try {
      await user.keyboard(`{Shift>}${pastEdge}{/Shift}`);
      expect(shownKeys()).toEqual(original);
      expect(writes).toEqual([]);
      await user.keyboard(`{Shift>}${direction}{/Shift}`);
      await waitFor(() => expect(writes).toEqual([{ rank }]), { timeout: 1500 });
      expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1"]);
      expect(row()).toHaveFocus();
      await act(async () => answer.resolve());
      expect(await screen.findByText("rank neighbour does not exist")).toHaveAttribute(
        "role",
        "alert"
      );
      await waitFor(() => expect(shownKeys()).toEqual(original));
      expect(reads).toHaveLength(2);
    } finally {
      await act(async () => answer.resolve());
    }
  }
);

test("a drop on the last row moves the issue after it, and the list is read again once the move lands", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.push(...items.splice(0, 1));
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { reads } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    layScrollBoxOut(300);
    await act(async () => {
      fire.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fire.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fire.mouseMove(document, { clientX: 10, clientY: 150 });
    });
    await act(async () => {
      fire.mouseUp(document, { clientX: 10, clientY: 250 });
    });
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "CC-1" } }]), {
      timeout: 1500,
    });
  } finally {
    restoreLayout();
  }
  await waitFor(() => expect(reads).toHaveLength(2));
  expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
});

test("a drop below every row writes nothing", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { client, reads } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    layScrollBoxOut(300);
    await act(async () => {
      fire.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fire.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fire.mouseMove(document, { clientX: 10, clientY: 350 });
    });
    await act(async () => {
      fire.mouseUp(document, { clientX: 10, clientY: 350 });
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
  } finally {
    restoreLayout();
  }
  expect(writes).toEqual([]);
  expect(reads).toHaveLength(1);
  expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]);
});

test("a drop on the part of a row that the scroll box clips writes nothing", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { client, reads } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    layScrollBoxOut(150);
    await act(async () => fire.mouseDown(row, { button: 0, clientX: 10, clientY: 50 }));
    await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 60 }));
    await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 250 }));
    await act(async () => fire.mouseUp(document, { clientX: 10, clientY: 250 }));
    expect(await screen.findByText("AA-1 was not moved.")).toBeTruthy();
    expect(client.isMutating()).toBe(0);
  } finally {
    restoreLayout();
  }
  expect(writes).toEqual([]);
  expect(reads).toHaveLength(1);
  expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]);
});

test.each(["paused", "quick"] as const)(
  "a %s drop over the sticky heading writes nothing",
  async (release) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
    const writes: unknown[] = [];
    answerRequests(
      http.patch("/api/v1/issues/CC-1", async ({ request }) => {
        writes.push(await request.json());
        return Response.json({});
      })
    );
    const restoreLayout = layRowsOut("[data-issue-row]", 0);
    const { client } = renderPage(items);
    try {
      const row = await screen.findByRole("row", { name: "CC-1 Work CC-1" });
      layScrollBoxOut(300);
      const heading = screen.getByRole("columnheader", { name: "Key" });
      Object.defineProperty(heading, "getBoundingClientRect", {
        value: () => new DOMRect(0, 0, 88, 75),
      });
      await act(async () => fire.mouseDown(row, { button: 0, clientX: 10, clientY: 250 }));
      try {
        await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 235 }));
        await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 90 }));
        expect(screen.getByText("Over AA-1.")).toBeTruthy();
        if (release === "paused") {
          await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 50 }));
          await nextFrame();
          expect(screen.getByText("No issue at the drop point.")).toBeTruthy();
        }
      } finally {
        await act(async () => {
          if (release === "quick") fire.mouseMove(document, { clientX: 10, clientY: 50 });
          fire.mouseUp(document, { clientX: 10, clientY: 50 });
        });
      }
      expect(screen.getByText("CC-1 was not moved.")).toBeTruthy();
      expect(client.isMutating()).toBe(0);
      expect(writes).toEqual([]);
    } finally {
      restoreLayout();
    }
  }
);

test("two Shift+J presses while a write is pending send two successive drawn neighbours", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  const first = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await first.promise;
      return Response.json({});
    })
  );
  renderPage(items);
  await screen.findByRole("table", { name: "Issues across projects" });
  focusIssue("AA-1");
  try {
    const user = userEvent.setup();
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1"]));
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
    expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
    await act(async () => first.resolve());
    await waitFor(() =>
      expect(writes).toEqual([
        { rank: { after: "BB-1", before: "CC-1" } },
        { rank: { after: "CC-1" } },
      ])
    );
  } finally {
    await act(async () => first.resolve());
  }
});

test("an accepted queued move still sends after the reader opens an issue and comes back", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  const first = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await first.promise;
      return Response.json({});
    })
  );
  renderPage(items);
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  const user = userEvent.setup();
  try {
    await user.keyboard("{Shift>}JJ{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
    await user.click(screen.getByRole("link", { name: "AA-1 Work AA-1" }));
    await user.click(await screen.findByRole("button", { name: "Back to Issues" }));
    await act(async () => first.resolve());
    await waitFor(() =>
      expect(writes).toEqual([
        { rank: { after: "BB-1", before: "CC-1" } },
        { rank: { after: "CC-1" } },
      ])
    );
  } finally {
    await act(async () => first.resolve());
  }
});

test("Back waits for a fresh list before drawing rows after a revocation", async () => {
  const privateRow = issue("BB-1");
  const fresh = Promise.withResolvers<void>();
  let revoked = false;
  const { client, reads } = renderPage([privateRow], async (offset) => {
    if (revoked) await fresh.promise;
    return pageOf(revoked ? [] : [privateRow], offset);
  });
  const user = userEvent.setup();
  try {
    await user.click(await screen.findByRole("link", { name: "BB-1 Work BB-1" }));
    revoked = true;
    await user.click(await screen.findByRole("button", { name: "Back to Issues" }));
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(shownKeys()).toEqual([]);
    expect(screen.queryByText(/1 open issue /)).toBeNull();
    expect(client.getQueryData(issuesAcrossListKey("alice"))).toBeUndefined();
    await act(async () => fresh.resolve());
    await screen.findByText(/0 open issues/);
  } finally {
    await act(async () => fresh.resolve());
  }
});

function renameEvent(client: QueryClient, key: string) {
  refreshQueries(
    client,
    eventRefreshTargets(
      {
        id: 1,
        type: "issue.updated",
        issue_key: key,
        project: "AA",
        payload: { changed: ["title"] },
      } as DispatchEvent,
      "alice"
    )
  );
}

function statusEvent(client: QueryClient, key: string) {
  refreshQueries(
    client,
    eventRefreshTargets(
      {
        id: 2,
        type: "issue.updated",
        issue_key: key,
        project: "AA",
        payload: { changed: ["status"], closed_at: null, status: "in_progress" },
      } as DispatchEvent,
      "alice"
    )
  );
}

test("a rename during paging refreshes the changed row in the background when its older page lands", async () => {
  const first = issue("AA-1");
  const later = issue("AA-2");
  const page = Promise.withResolvers<void>();
  const { client, purposes, reads } = renderPage([first, later], async (offset, key) => {
    if (key === later.key) return pageOf([{ ...later, title: "Renamed" }], 0);
    if (offset > 0) await page.promise;
    return pageOf([first, later], offset, 1);
  });
  try {
    await waitFor(() => expect(reads).toHaveLength(2));
    act(() => renameEvent(client, later.key));
    await act(async () => page.resolve());
    await screen.findByRole("row", { name: "AA-2 Renamed" });
    expect(reads.map((read) => new URLSearchParams(read).get("key"))).toEqual([
      null,
      null,
      later.key,
    ]);
    expect(purposes[2]).toBe("background");
  } finally {
    await act(async () => page.resolve());
  }
});

test("a rename keeps its key answer when the next page lands while the key read is out", async () => {
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const keyReply = Promise.withResolvers<void>();
  const { client, reads } = renderPage(items, async (offset, key) => {
    if (key === null) return pageOf(items, offset);
    await keyReply.promise;
    return pageOf([{ ...items[0], title: "Renamed" } as IssueSummary], 0);
  });
  const more = await screen.findByRole("button", { name: "Show more" });
  try {
    act(() => renameEvent(client, "AA-1"));
    await waitFor(() => expect(reads).toHaveLength(2));
    await userEvent.setup().click(more);
    await screen.findByText(/^101 open issues/);
    await act(async () => keyReply.resolve());
    await screen.findByRole("row", { name: "AA-1 Renamed" });
  } finally {
    await act(async () => keyReply.resolve());
  }
});

test("an empty key answer takes the row and its count away with no further read", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const { client, reads } = renderPage(items, (offset, key) =>
    pageOf(key === null ? items : [], offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  act(() => renameEvent(client, "AA-1"));
  await waitFor(() => expect(shownKeys()).toEqual(["BB-1"]));
  await screen.findByText(/^1 open issue /);
  await nextFrame();
  expect(reads.map((read) => new URLSearchParams(read).get("key"))).toEqual([null, "AA-1"]);
});

test("a key answer that lands before the next page survives the append", async () => {
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const keyReply = Promise.withResolvers<void>();
  const nextPage = Promise.withResolvers<void>();
  const { client, reads } = renderPage(items, async (offset, key) => {
    if (key !== null) {
      await keyReply.promise;
      return pageOf([{ ...items[0], last_seq: 9, title: "Renamed" } as IssueSummary], 0);
    }
    if (offset > 0) await nextPage.promise;
    return pageOf(items, offset);
  });
  const more = await screen.findByRole("button", { name: "Show more" });
  try {
    act(() => renameEvent(client, "AA-1"));
    await waitFor(() => expect(reads).toHaveLength(2));
    await userEvent.setup().click(more);
    await waitFor(() => expect(reads).toHaveLength(3));
    await act(async () => keyReply.resolve());
    await act(async () => nextPage.resolve());
    await screen.findByText(/^101 open issues/);
    await screen.findByRole("row", { name: "AA-1 Renamed" });
  } finally {
    await act(async () => {
      keyReply.resolve();
      nextPage.resolve();
    });
  }
});

test("a refresh that began while the tab showed reads no further page while it is hidden", async () => {
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const firstPage = Promise.withResolvers<void>();
  let refreshing = false;
  const { client, reads } = renderPage(items, async (offset) => {
    if (refreshing && offset === 0) await firstPage.promise;
    return pageOf(items, offset);
  });
  await userEvent.setup().click(await screen.findByRole("button", { name: "Show more" }));
  await screen.findByText(/^101 open issues/);
  try {
    refreshing = true;
    act(() => refreshRank(client, "issue.updated"));
    await waitFor(() => expect(reads).toHaveLength(3));
    act(() => focusManager.setFocused(false));
    await act(async () => firstPage.resolve());
    await act(() => Bun.sleep(50));
    expect(reads).toHaveLength(3);
    act(() => focusManager.setFocused(true));
    await waitFor(() => expect(reads).toHaveLength(4));
  } finally {
    act(() => focusManager.setFocused(undefined));
    await act(async () => firstPage.resolve());
  }
});

test("a refused event refresh of the list reads once and offers Retry", async () => {
  const items = [issue("AA-1")];
  let failing = false;
  const { client, reads } = renderPage(items, (offset) =>
    failing
      ? Response.json({ code: "BUSY", error: "Try again" }, { status: 503 })
      : pageOf(items, offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  failing = true;
  act(() => refreshRank(client, "issue.updated"));
  await screen.findByRole("button", { name: "Retry" });
  expect(reads).toHaveLength(2);
});

test("a refused key read offers Retry that rereads the list and shows the new status", async () => {
  const items = [issue("AA-1")];
  let keyRefused = true;
  const { client, reads } = renderPage(items, (offset, key) => {
    if (key !== null && keyRefused) {
      return Response.json({ code: "BUSY", error: "Try again" }, { status: 503 });
    }
    return pageOf(items, offset);
  });
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  act(() => statusEvent(client, "AA-1"));
  const retry = await screen.findByRole("button", { name: "Retry" });
  expect(reads).toHaveLength(2);
  items[0] = { ...issue("AA-1"), status: "in_progress" };
  keyRefused = false;
  await userEvent.setup().click(retry);
  await screen.findByText("In progress");
  expect(reads).toHaveLength(3);
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
});

test.each(["stays", "moves on"] as const)(
  "focus on a row that an access refresh takes away goes to the heading when the reader %s",
  async (reader) => {
    const items = [issue("AA-1"), issue("BB-1")];
    const reread = Promise.withResolvers<void>();
    let refreshed = false;
    const { client } = renderPage(items, async (offset) => {
      if (refreshed) await reread.promise;
      return pageOf(items, offset);
    });
    render(<button type="button">Outside the ranked list</button>);
    await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    focusIssue("AA-1");
    const outside = screen.getByRole("button", { name: "Outside the ranked list" });
    try {
      refreshed = true;
      if (reader === "moves on") act(() => outside.focus());
      act(() =>
        refreshQueries(client, [
          { discardData: true, exact: true, queryKey: issuesAcrossListKey("alice") },
        ])
      );
      await waitFor(() => expect(shownKeys()).toEqual([]));
      expect(
        reader === "stays" ? screen.getByRole("heading", { name: "Issues" }) : outside
      ).toHaveFocus();
    } finally {
      await act(async () => reread.resolve());
    }
  }
);

test("renames while a page read is out and the tab is hidden take one key read once it shows", async () => {
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const page = Promise.withResolvers<void>();
  const { client, reads } = renderPage(items, async (offset, key) => {
    if (key !== null) return pageOf([{ ...items[0], title: "Renamed" } as IssueSummary], 0);
    if (offset > 0) await page.promise;
    return pageOf(items, offset);
  });
  const keyReads = () => reads.filter((read) => new URLSearchParams(read).has("key")).length;
  const listKey = issuesAcrossListKey("alice");
  const more = await screen.findByRole("button", { name: "Show more" });
  try {
    await userEvent.setup().click(more);
    await waitFor(() => expect(reads).toHaveLength(2));
    act(() => renameEvent(client, "AA-1"));
    act(() => focusManager.setFocused(false));
    act(() => renameEvent(client, "AA-1"));
    await act(async () => page.resolve());
    await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("idle"));
    await act(() => Bun.sleep(50));
    expect(keyReads()).toBe(0);
    act(() => focusManager.setFocused(true));
    await screen.findByRole("row", { name: "AA-1 Renamed" });
    await act(() => Bun.sleep(1_100));
    expect(keyReads()).toBe(1);
  } finally {
    act(() => focusManager.setFocused(undefined));
    await act(async () => page.resolve());
  }
});

test("an empty exact-key answer leaves the ranked read to the close event", async () => {
  const first = issue("AA-1");
  const { client, reads } = renderPage([first], (offset, key) =>
    pageOf(key === null ? [first] : [], offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  act(() => renameEvent(client, first.key));
  await waitFor(() => {
    expect(reads).toHaveLength(2);
    expect(client.isFetching()).toBe(0);
  });
  await nextFrame();
  expect(reads.map((read) => new URLSearchParams(read).get("key"))).toEqual([null, first.key]);
});

test("a rename waits for visibility if the tab hides while its list read is still pending", async () => {
  const first = issue("AA-1");
  const full = Promise.withResolvers<void>();
  let hold = false;
  const { client, reads } = renderPage([first], async (offset, key) => {
    if (key !== null) return pageOf([{ ...first, title: "Renamed" }], 0);
    if (hold) await full.promise;
    return pageOf([first], offset);
  });
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  try {
    hold = true;
    const listKey = issuesAcrossListKey("alice");
    act(() => refreshQueries(client, [{ queryKey: listKey }]));
    await waitFor(() => expect(reads).toHaveLength(2));
    act(() => {
      renameEvent(client, first.key);
      focusManager.setFocused(false);
    });
    await act(async () => full.resolve());
    await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("idle"));
    await nextFrame();
    expect(reads).toHaveLength(2);
    act(() => focusManager.setFocused(true));
    await screen.findByRole("row", { name: "AA-1 Renamed" });
    expect(reads).toHaveLength(3);
  } finally {
    act(() => focusManager.setFocused(undefined));
    await act(async () => full.resolve());
  }
});

test("renaming a loaded issue takes one key read with two pages loaded", async () => {
  const first = issue("AA-1");
  const items = [first, issue("AA-2"), issue("AA-3"), issue("AA-4")];
  const { client, reads } = renderPage(items, (offset, key) =>
    key === null
      ? pageOf(items, offset, 2)
      : pageOf(
          items.filter((row) => row.key === key),
          0
        )
  );
  const untouched = await screen.findByRole("row", { name: "AA-4 Work AA-4" });
  expect(reads).toHaveLength(2);
  items[0] = { ...first, title: "Renamed", last_seq: 5 };
  act(() =>
    refreshQueries(
      client,
      eventRefreshTargets(
        {
          id: 1,
          type: "issue.updated",
          issue_key: "AA-1",
          project: "AA",
          payload: { changed: ["title"] },
        } as DispatchEvent,
        "alice"
      )
    )
  );
  await screen.findByRole("row", { name: "AA-1 Renamed" });
  expect(reads.slice(2).map((read) => new URLSearchParams(read).get("key"))).toEqual(["AA-1"]);
  expect(screen.getByRole("row", { name: "AA-4 Work AA-4" })).toBe(untouched);
});

test("an exact-key answer cannot overwrite newer holder liveness with the same sequence", async () => {
  const first = {
    ...issue("AA-1"),
    claim_liveness: { holder_state: "live", last_seen: null, takeable_at: null },
  };
  const gone = { ...first, claim_liveness: { ...first.claim_liveness, holder_state: "gone" } };
  const exactReply = Promise.withResolvers<void>();
  let fullReads = 0;
  const { client, reads } = renderPage([first], async (offset, key) => {
    if (key !== null) {
      await exactReply.promise;
      return pageOf([first], 0);
    }
    fullReads += 1;
    return pageOf(fullReads === 1 ? [first] : [gone], offset);
  });
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  const rowKey = [...issuesAcrossRowsKey, first.key, "alice"];
  const listKey = issuesAcrossListKey("alice");
  try {
    act(() => refreshQueries(client, [{ queryKey: rowKey }]));
    await waitFor(() => expect(reads).toHaveLength(2));
    const holder = () =>
      client.getQueryData(listKey)?.pages[0]?.items[0]?.claim_liveness?.holder_state;
    act(() => refreshQueries(client, [{ queryKey: listKey }]));
    await waitFor(() => expect(holder()).toBe("gone"));
    await act(async () => exactReply.resolve());
    await waitFor(() => expect(client.getQueryState(rowKey)?.fetchStatus).toBe("idle"));
    expect(holder()).toBe("gone");
  } finally {
    await act(async () => exactReply.resolve());
  }
});

test("an idle ranked list with a session holder makes no polling requests", async () => {
  let agentReads = 0;
  answerRequests(
    http.get("/api/v2/agents/states", () => {
      agentReads += 1;
      return Response.json({ items: [], total: 0, limit: 100, offset: 0 });
    })
  );
  const row = issue("AA-1");
  await onFakeClock(async () => {
    const { reads } = renderPage([
      {
        ...row,
        claim: { actor: { kind: "session", id: "0123456789abcdef" }, at: row.created_at },
        claim_liveness: { holder_state: "live", last_seen: null, takeable_at: null },
      },
    ]);
    await screen.findByTestId("issue-claim");
    await tick(47_000);
    expect(reads).toHaveLength(1);
    expect(agentReads).toBe(0);
  });
});

test("a rank event during a move preserves the pending order and reads after settlement", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const answer = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async () => {
      started.resolve();
      await answer.promise;
      items.push(...items.splice(0, 1));
      return Response.json({});
    })
  );
  const { client, reads } = renderPage(items);
  await screen.findByRole("table", { name: "Issues across projects" });
  focusIssue("AA-1");
  try {
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await started.promise;
    act(() => refreshRank(client, "issue.updated"));
    await waitFor(() => expect(client.isFetching()).toBe(1));
    expect(reads).toHaveLength(1);
    expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1"]);
    await act(async () => answer.resolve());
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]));
  } finally {
    await act(async () => answer.resolve());
  }
});

test.each(["keyboard", "arrow"] as const)(
  "%s movement at the page boundary loads the next row before a second press moves it",
  async (control) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1"), issue("DD-1")];
    const secondPage = Promise.withResolvers<void>();
    const writes: unknown[] = [];
    answerRequests(
      http.patch("/api/v1/issues/BB-1", async ({ request }) => {
        writes.push(await request.json());
        items.splice(2, 0, ...items.splice(1, 1));
        return Response.json({});
      })
    );
    renderPage(items, async (offset) => {
      if (offset === 2) await secondPage.promise;
      return pageOf(items, offset, 2);
    });
    await screen.findByRole("row", { name: "BB-1 Work BB-1" });
    focusIssue("BB-1");
    try {
      const user = userEvent.setup();
      const press = () =>
        control === "keyboard"
          ? user.keyboard("{Shift>}J{/Shift}")
          : user.click(screen.getByRole("button", { name: "Move BB-1 down" }));
      await press();
      await act(async () => secondPage.resolve());
      await screen.findByRole("row", { name: "CC-1 Work CC-1" });
      expect(writes).toEqual([]);
      await press();
      await waitFor(() => expect(writes).toEqual([{ rank: { after: "CC-1", before: "DD-1" } }]));
    } finally {
      await act(async () => secondPage.resolve());
    }
  }
);

test("moving past the last loaded row waits for the next page's other neighbour", async () => {
  const rows = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const later = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      rows.splice(1, 0, ...rows.splice(0, 1));
      return Response.json({});
    })
  );
  const { client } = renderPage(rows, async (offset) => {
    if (offset > 0) await later.promise;
    return pageOf(rows, offset, 2);
  });
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  const user = userEvent.setup();
  try {
    await user.keyboard("{Shift>}J{/Shift}");
    expect(client.isMutating()).toBe(0);
    expect(writes).toEqual([]);
    await act(async () => later.resolve());
    await screen.findByRole("row", { name: "CC-1 Work CC-1" });
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
  } finally {
    await act(async () => later.resolve());
  }
});

test.each(["PAGE_TOKEN_EXPIRED", "PAGE_TOKEN_INVALID", "PAGE_TOKEN_FILTERS"])(
  "%s starts a new continued list from the first page",
  async (code) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
    let refused = false;
    const { reads } = renderPage(items, (offset) => {
      if (offset > 0 && !refused) {
        refused = true;
        return Response.json({ code, error: "Read the list again" }, { status: 410 });
      }
      return pageOf(items, offset, 2);
    });
    await waitFor(() => expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]));
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      "2",
      null,
      "2",
    ]);
  }
);

test("a refused refresh hides the list and its count while the reader has no access", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  let allowed = true;
  const { client, reads } = renderPage(items, (offset) =>
    allowed ? pageOf(items, offset) : Response.json({ error: "Access denied" }, { status: 403 })
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  allowed = false;
  await act(async () => {
    await client.refetchQueries({ exact: true, queryKey: issuesAcrossListKey("alice") });
  });
  expect(shownKeys()).toEqual([]);
  expect(screen.queryByText(/^2 open issues/)).toBeNull();
  expect(screen.getByRole("alert")).toHaveTextContent("Could not load open issues.");
  expect(client.getQueryData(issuesAcrossListKey("alice"))).toBeUndefined();
  expect(reads).toHaveLength(2);
});

test("an access change drops queued moves and keeps the in-flight refusal's reason", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const reply = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  let allowed = true;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await reply.promise;
      return Response.json(
        { code: "ISSUE_FORBIDDEN", error: "This issue can no longer be moved" },
        { status: 403 }
      );
    })
  );
  const { client } = renderPage(items, (offset) => pageOf(allowed ? items : [], offset));
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  const user = userEvent.setup();
  try {
    await user.keyboard("{Shift>}JJ{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
    allowed = false;
    act(() => refreshRank(client, "project.access_changed"));
    await waitFor(() => expect(shownKeys()).toEqual([]));
    expect(screen.queryByText(/3 open issues/)).toBeNull();
    expect(await screen.findByRole("alert")).toHaveTextContent("1 later move was not sent.");
    await act(async () => reply.resolve());
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expect(await screen.findByRole("alert")).toHaveTextContent("This issue can no longer be moved");
    expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]);
    expect(shownKeys()).toEqual([]);
  } finally {
    await act(async () => reply.resolve());
  }
});

test("a late refusal cannot replace the unsent count from a newer batch", async () => {
  const rows = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const older = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  let version = 0;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await older.promise;
      return Response.json(
        { code: "ISSUE_FORBIDDEN", error: "Older request was refused" },
        { status: 403 }
      );
    })
  );
  const { client } = renderPage(rows, (offset) =>
    pageOf(
      rows.map((row) => ({ ...row, title: `List ${version}` })),
      offset
    )
  );
  const user = userEvent.setup();
  try {
    const original = await screen.findByRole("row", { name: "AA-1 List 0" });
    act(() => original.focus());
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
    version = 1;
    act(() => refreshRank(client, "project.access_changed"));
    const reloaded = await screen.findByRole("row", { name: "AA-1 List 1" });
    act(() => reloaded.focus());
    await user.keyboard("{Shift>}JJ{/Shift}");
    expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
    version = 2;
    act(() => refreshRank(client, "project.access_changed"));
    expect(await screen.findByRole("alert")).toHaveTextContent("2 later moves were not sent.");
    await act(async () => older.resolve());
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expect(screen.getByRole("alert")).toHaveTextContent("2 later moves were not sent.");
    expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]);
  } finally {
    await act(async () => older.resolve());
  }
});

test("a rank move refused by a reused idempotency key reports a definite refusal", async () => {
  const rows = [issue("AA-1"), issue("BB-1")];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", () =>
      Response.json(
        { code: "KEY_REUSED", error: "The internal key abc-123 names another request." },
        { status: 422 }
      )
    )
  );
  renderPage(rows);
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  await userEvent.setup().keyboard("{Shift>}J{/Shift}");
  expect(await screen.findByRole("alert")).toHaveTextContent(/^Dispatch did not make the move\.$/);
  expect(shownKeys()).toEqual(["AA-1", "BB-1"]);
});

test("unordered shown neighbours refuse the move, restore the list, and reread", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1"), issue("DD-1")];
  const reply = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/CC-1", async ({ request }) => {
      writes.push(await request.json());
      await reply.promise;
      return Response.json(
        { code: "RANK_INPUT", error: "rank neighbours are not ordered" },
        { status: 400 }
      );
    })
  );
  const { reads } = renderPage(items);
  await screen.findByRole("row", { name: "CC-1 Work CC-1" });
  focusIssue("CC-1");
  try {
    await userEvent.setup().keyboard("{Shift>}K{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { before: "BB-1", after: "AA-1" } }]));
    expect(shownKeys()).toEqual(["AA-1", "CC-1", "BB-1", "DD-1"]);
    await act(async () => reply.resolve());
    expect(await screen.findByRole("alert")).toHaveTextContent("rank neighbours are not ordered");
    expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1", "DD-1"]);
    await waitFor(() => expect(reads).toHaveLength(2));
  } finally {
    await act(async () => reply.resolve());
  }
});

test("a confirmed sign-in can return to a viewer whose earlier identity check mismatched", async () => {
  const rows = [issue("AA-1"), issue("BB-1")];
  const identity = (login: string) => ({ login, kind: "user" as const, event_head: "0" });
  let login = "alice";
  answerRequests(
    http.get("/auth/whoami", () => Response.json(identity(login))),
    http.patch("/api/v1/issues/AA-1", () => {
      login = "bob";
      return Response.json({ code: "LOGIN_CHANGED", error: "Sign-in changed" }, { status: 409 });
    })
  );
  const { client } = renderPage(rows, (offset) =>
    pageOf(login === "alice" ? rows : [issue("ZZ-1")], offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  await userEvent.setup().keyboard("{Shift>}J{/Shift}");
  await screen.findByRole("row", { name: "ZZ-1 Work ZZ-1" });
  login = "alice";
  act(() => client.setQueryData(whoAmIQuery().queryKey, identity(login)));
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
});

test("the mounted query stays in the cache when React repeats effect setup", async () => {
  const rows = [issue("AA-1"), issue("BB-1")];
  const { client } = renderPage(rows, (offset) => pageOf(rows, offset), true);
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  expect(client.getQueryData(issuesAcrossListKey("alice"))).toBeDefined();
});

test("a page that Suspense hid reads the list again before it draws a row", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const held = Promise.withResolvers<void>();
  const reads: string[] = [];
  let revoked = false;
  answerRequests(
    http.get("/api/v2/issues", async ({ request }) => {
      reads.push(new URL(request.url).search);
      if (!revoked) return pageOf(items, 0);
      await held.promise;
      return pageOf(items.slice(1), 0);
    })
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  client.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Infinity });
  client.setQueryDefaults(userStateQuery().queryKey, { staleTime: Infinity });
  client.setQueryData(userStateQuery().queryKey, {});
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const opened = Promise.withResolvers<void>();
  let drawn = false;
  const IssueDetail = () => {
    if (drawn) return <p>Issue drawn</p>;
    throw opened.promise.then(() => {
      drawn = true;
    });
  };
  render(
    <MemoryRouter initialEntries={["/issues"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <AgentRegistryPoller />
          <Suspense fallback={<BackToIssues />}>
            <Routes>
              <Route path="/issues" element={<IssuesAcrossPage />} />
              <Route path="/issues/:key/*" element={<IssueDetail />} />
            </Routes>
          </Suspense>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const user = userEvent.setup();
  await user.click(await screen.findByRole("link", { name: "AA-1" }));
  const back = await screen.findByRole("button", { name: "Back to Issues" });
  revoked = true;
  try {
    await user.click(back);
    expect(document.body.innerHTML).not.toContain("AA-1");
    expect(reads).toHaveLength(2);
    await nextFrame();
    expect(document.body.innerHTML).not.toContain("AA-1");
    await act(async () => held.resolve());
    await screen.findByRole("row", { name: "BB-1 Work BB-1" });
    expect(document.body.innerHTML).not.toContain("AA-1");
    expect(reads).toHaveLength(2);
  } finally {
    await act(async () => held.resolve());
  }
});

test("a move inside the loaded page cancels an older next-page read and resumes paging in server order", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1"), issue("DD-1")];
  const oldPage = Promise.withResolvers<void>();
  const oldRead = Promise.withResolvers<void>();
  let triedLaterPage = false;
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.splice(1, 0, ...items.splice(0, 1));
      return Response.json({});
    })
  );
  const { reads } = renderPage(items, async (offset) => {
    if (offset > 0 && !triedLaterPage) {
      triedLaterPage = true;
      oldRead.resolve();
      await oldPage.promise;
      return pageOf([issue("AA-1"), issue("CC-1"), issue("BB-1"), issue("DD-1")], offset, 3);
    }
    return pageOf(items, offset, 3);
  });
  try {
    await act(async () => oldRead.promise);
    focusIssue("AA-1");
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1", "DD-1"]));
    await act(async () => oldPage.resolve());
    expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1", "DD-1"]);
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      "3",
      null,
      "3",
    ]);
  } finally {
    await act(async () => oldPage.resolve());
  }
});

test("changing login stops old queued moves and lets the new reader page before they settle", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const oldReply = Promise.withResolvers<void>();
  const writes: unknown[] = [];
  let signedInAsBob = false;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await oldReply.promise;
      return Response.json({});
    })
  );
  const newItems = [issue("DD-1"), issue("EE-1"), issue("FF-1")];
  const { client } = renderPage(items, (offset) =>
    signedInAsBob ? pageOf(newItems, offset, 2) : pageOf(items, offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  try {
    await userEvent.setup().keyboard("{Shift>}JJ{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
    signedInAsBob = true;
    act(() =>
      client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "bob" })
    );
    await screen.findByRole("row", { name: "FF-1 Work FF-1" });
    expect(shownKeys()).toEqual(["DD-1", "EE-1", "FF-1"]);
    await act(async () => oldReply.resolve());
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]);
    expect(shownKeys()).toEqual(["DD-1", "EE-1", "FF-1"]);
  } finally {
    await act(async () => oldReply.resolve());
  }
});

test("automatic paging stops when the replacement page token is also refused", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const { reads } = renderPage(items, (offset) =>
    offset === 0
      ? pageOf(items, offset, 2)
      : Response.json({ code: "PAGE_TOKEN_EXPIRED", error: "Read again" }, { status: 410 })
  );
  await waitFor(() =>
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      "2",
      null,
      "2",
    ])
  );
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load open issues.");
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  expect(shownKeys()).toEqual([]);
});

test.each([
  [403, "ISSUE_FORBIDDEN", "This issue cannot be ranked"],
  [404, "ISSUE_NOT_FOUND", "The issue does not exist"],
  [409, "RANK_CONTENDED", "Rank changed during the move"],
] as const)(
  "HTTP %s reports a refused move and stops later moves in the queue",
  async (status, code, reason) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
    const reply = Promise.withResolvers<void>();
    const reread = Promise.withResolvers<void>();
    let attempts = 0;
    let refused = false;
    answerRequests(
      http.patch("/api/v1/issues/AA-1", async () => {
        attempts += 1;
        await reply.promise;
        refused = true;
        return Response.json({ code, error: reason }, { status });
      })
    );
    const { reads } = renderPage(items, async (offset) => {
      if (refused) await reread.promise;
      return pageOf(items, offset);
    });
    await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    focusIssue("AA-1");
    try {
      await userEvent.setup().keyboard("{Shift>}JJ{/Shift}");
      await waitFor(() => expect(attempts).toBe(1));
      await act(async () => reply.resolve());
      expect(await screen.findByRole("alert")).toHaveTextContent(reason);
      expect(screen.getByRole("alert")).toHaveTextContent("1 later move was not sent.");
      expect(shownKeys()).toEqual(status === 409 ? ["AA-1", "BB-1", "CC-1"] : []);
      await act(async () => reread.resolve());
      await waitFor(() => expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]));
      expect(reads).toHaveLength(2);
      expect(attempts).toBe(1);
    } finally {
      await act(async () => {
        reply.resolve();
        reread.resolve();
      });
    }
  }
);

test("a missing neighbour refusal hides old rows and their count until sight is checked again", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const nextRead = Promise.withResolvers<void>();
  const reply = Promise.withResolvers<void>();
  let refused = false;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async () => {
      await reply.promise;
      refused = true;
      return Response.json(
        { code: "RANK_INPUT", error: "rank neighbor does not exist" },
        { status: 400 }
      );
    })
  );
  renderPage(items, async (offset) => {
    if (!refused) return pageOf(items, offset);
    await nextRead.promise;
    return pageOf([issue("AA-1")], offset);
  });
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  try {
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1"]));
    await act(async () => reply.resolve());
    expect(await screen.findByRole("alert")).toHaveTextContent("rank neighbor does not exist");
    expect(shownKeys()).toEqual([]);
    expect(screen.queryByText(/^2 open issues/)).toBeNull();
    await act(async () => nextRead.resolve());
    await waitFor(() => expect(shownKeys()).toEqual(["AA-1"]));
  } finally {
    await act(async () => {
      reply.resolve();
      nextRead.resolve();
    });
  }
});

test.each(["stays", "moves on"] as const)(
  "a missing neighbour refusal of an arrow's move hands focus to the heading when the reader %s",
  async (reader) => {
    const items = [issue("AA-1"), issue("BB-1")];
    const reply = Promise.withResolvers<void>();
    answerRequests(
      http.patch("/api/v1/issues/AA-1", async () => {
        await reply.promise;
        return Response.json(
          { code: "RANK_INPUT", error: "rank neighbor does not exist" },
          { status: 400 }
        );
      })
    );
    renderPage(items);
    render(<button type="button">Outside the ranked list</button>);
    const down = await screen.findByRole("button", { name: "Move AA-1 down" });
    act(() => down.focus());
    try {
      await userEvent.setup().keyboard("{Shift>}J{/Shift}");
      await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1"]));
      const outside = screen.getByRole("button", { name: "Outside the ranked list" });
      if (reader === "moves on") act(() => outside.focus());
      await act(async () => reply.resolve());
      await screen.findByRole("alert");
      await waitFor(() => expect(shownKeys()).toEqual(["AA-1", "BB-1"]));
      expect(
        reader === "stays" ? screen.getByRole("heading", { name: "Issues" }) : outside
      ).toHaveFocus();
    } finally {
      await act(async () => reply.resolve());
    }
  }
);

test("Show more refused by an expired continuation hands focus to the heading", async () => {
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  let refused = false;
  const { reads } = renderPage(items, (offset) => {
    if (offset > 0 && !refused) {
      refused = true;
      return Response.json({ code: "PAGE_TOKEN_EXPIRED", error: "Read again" }, { status: 410 });
    }
    return pageOf(items, offset);
  });
  await userEvent.setup().click(await screen.findByRole("button", { name: "Show more" }));
  await waitFor(() => expect(reads).toHaveLength(3));
  await screen.findByRole("button", { name: "Show more" });
  expect(screen.getByRole("heading", { name: "Issues" })).toHaveFocus();
});

test("a stopped move after a network error reports doubt and reads the server's order", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const sent = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", () => {
      items.push(
        ...items.splice(
          items.findIndex(({ key }) => key === "AA-1"),
          1
        )
      );
      sent.resolve();
      return HttpResponse.error();
    })
  );
  const { client } = renderPage(items);
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  await onFakeClock(async () => {
    await act(async () => {
      fire.keyDown(screen.getByRole("row", { name: "AA-1 Work AA-1" }), {
        key: "J",
        code: "KeyJ",
        shiftKey: true,
      });
      await sent.promise;
    });
    await stopTheLateWrite(client);
    await tick(1_000);
    expect(screen.getByRole("alert")).toHaveTextContent("it may have been made");
    expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1"]);
  });
});

test("a drop on a later page writes the two shown neighbours of the destination", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1"), issue("DD-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.splice(2, 0, ...items.splice(0, 1));
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { reads } = renderPage(items, (offset) => pageOf(items, offset, 2));
  try {
    await screen.findByRole("row", { name: "CC-1 Work CC-1" });
    const row = screen.getByRole("row", { name: "AA-1 Work AA-1" });
    layScrollBoxOut(400);
    await act(async () => {
      fire.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fire.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fire.mouseMove(document, { clientX: 10, clientY: 250 });
    });
    await act(async () => {
      fire.mouseUp(document, { clientX: 10, clientY: 250 });
    });
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "CC-1", before: "DD-1" } }]));
    expect(await screen.findByText("Moving AA-1 before DD-1.")).toBeTruthy();
    await waitFor(() => expect(reads).toHaveLength(4));
    expect(shownKeys()).toEqual(["BB-1", "CC-1", "AA-1", "DD-1"]);
  } finally {
    restoreLayout();
  }
});

test("a keypress immediately places the issue beside the drawn neighbour even after a refresh", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  const reply = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      await reply.promise;
      return Response.json({});
    })
  );
  const { client } = renderPage(items);
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  try {
    await act(async () => {
      client.setQueryData(issuesAcrossListKey("alice"), {
        pageParams: [undefined],
        pages: [{ items: [issue("AA-1"), issue("CC-1")], next: undefined, total: 2 }],
      });
      fire.keyDown(row, { key: "J", code: "KeyJ", shiftKey: true });
    });
    await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1", before: "CC-1" } }]));
    expect(shownKeys()).toEqual(["BB-1", "AA-1", "CC-1"]);
  } finally {
    await act(async () => reply.resolve());
  }
});

test("a failed reread after a refused move offers Retry alongside the restored order", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  let failRead = false;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", () => {
      failRead = true;
      return Response.json({ code: "RANK_CONTENDED", error: "The rank changed" }, { status: 409 });
    })
  );
  renderPage(items, (offset) =>
    failRead ? Response.json({ error: "Try later" }, { status: 503 }) : pageOf(items, offset)
  );
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  const user = userEvent.setup();
  await user.keyboard("{Shift>}J{/Shift}");
  expect(await screen.findByText("The rank changed")).toHaveAttribute("role", "alert");
  expect(await screen.findByText("Could not load open issues.")).toBeTruthy();
  expect(shownKeys()).toEqual(["AA-1", "BB-1"]);
  failRead = false;
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(shownKeys()).toEqual(["AA-1", "BB-1"]));
});

test("a terminal continuation with a mismatched total shows an error instead of a count", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  renderPage(items, (offset) =>
    offset === 0
      ? pageOf(items, offset, 2)
      : Response.json({ items: items.slice(2), limit: 100, next: null, offset, total: 4 })
  );
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load open issues.");
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  expect(shownKeys()).toEqual([]);
});

test.each(["same row", "missing row", "focus left"] as const)(
  "a move waiting for an expired page handles recovery focus when %s",
  async (scenario) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
    const page = Promise.withResolvers<void>();
    const writes: unknown[] = [];
    let expired = false;
    answerRequests(
      http.patch("/api/v1/issues/BB-1", async ({ request }) => {
        writes.push(await request.json());
        return Response.json({});
      })
    );
    renderPage(items, async (offset) => {
      if (offset > 0 && !expired) {
        await page.promise;
        expired = true;
        return Response.json({ code: "PAGE_TOKEN_EXPIRED", error: "Read again" }, { status: 410 });
      }
      return pageOf(
        expired && scenario === "missing row" ? items.filter((row) => row.key !== "BB-1") : items,
        offset,
        2
      );
    });
    render(<button type="button">Outside the ranked list</button>);
    await screen.findByRole("row", { name: "BB-1 Work BB-1" });
    focusIssue("BB-1");
    try {
      await userEvent.setup().keyboard("{Shift>}J{/Shift}");
      const outside = screen.getByRole("button", { name: "Outside the ranked list" });
      if (scenario === "focus left") act(() => outside.focus());
      await act(async () => page.resolve());
      await screen.findByRole("row", { name: "CC-1 Work CC-1" });
      expect(await screen.findByRole("alert")).toHaveTextContent(
        /could not load the next page.*try again/i
      );
      const target =
        scenario === "same row"
          ? screen.getByRole("row", { name: "BB-1 Work BB-1" })
          : scenario === "missing row"
            ? screen.getByRole("heading", { name: "Issues" })
            : outside;
      expect(target).toHaveFocus();
      expect(writes).toEqual([]);
    } finally {
      await act(async () => page.resolve());
    }
  }
);

test("an expired continuation whose replacement is refused focuses the page heading", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const page = Promise.withResolvers<void>();
  let expired = false;
  const { client } = renderPage(items, async (offset) => {
    if (offset > 0) {
      await page.promise;
      expired = true;
      return Response.json({ code: "PAGE_TOKEN_EXPIRED" }, { status: 410 });
    }
    return expired
      ? Response.json({ code: "FORBIDDEN", error: "List access changed" }, { status: 403 })
      : pageOf(items, 0, 2);
  });
  await screen.findByRole("row", { name: "BB-1 Work BB-1" });
  focusIssue("BB-1");
  try {
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await act(async () => page.resolve());
    await waitFor(() =>
      expect(client.getQueryState(issuesAcrossListKey("alice"))?.error).toMatchObject({
        status: 403,
      })
    );
    expect(screen.getByRole("heading", { name: "Issues" })).toHaveFocus();
  } finally {
    await act(async () => page.resolve());
  }
});

test("a wheel action cancels expired-page focus while the recovered row is still virtual", async () => {
  const target = issue("BB-1");
  const first = issue("CC-1");
  const items = [issue("AA-1"), target, first];
  const replacement = [
    first,
    ...Array.from({ length: 40 }, (_, index) => issue(`DD-${index + 1}`)),
    target,
  ];
  const page = Promise.withResolvers<void>();
  let expired = false;
  renderPage(items, async (offset) => {
    if (offset > 0) {
      await page.promise;
      expired = true;
      return Response.json({ code: "PAGE_TOKEN_EXPIRED" }, { status: 410 });
    }
    return expired ? pageOf(replacement, 0) : pageOf(items, 0, 2);
  });
  await screen.findByRole("row", { name: "BB-1 Work BB-1" });
  focusIssue("BB-1");
  try {
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await act(async () => page.resolve());
    await screen.findByRole("row", { name: "CC-1 Work CC-1" });
    expect(screen.queryByRole("row", { name: "BB-1 Work BB-1" })).toBeNull();
    const scroller = screen.getByTestId("issues-across-scroll");
    await act(async () => {
      fire.wheel(scroller, { deltaY: 500 });
      scroller.scrollTop = 2_300;
      fire.scroll(scroller);
      await nextFrame();
    });
    const mounted = await screen.findByRole("row", { name: "BB-1 Work BB-1" });
    expect(mounted).not.toHaveFocus();
  } finally {
    await act(async () => page.resolve());
  }
});

test.each([false, true])(
  "a malformed third-page link restarts the list once (repeats: %s)",
  async (repeats) => {
    const items = [issue("AA-1"), issue("BB-1"), issue("CC-1"), issue("DD-1")];
    let malformed = false;
    const { reads } = renderPage(items, (offset) => {
      if (offset !== 2 || (malformed && !repeats)) return pageOf(items, offset, 1);
      malformed = true;
      return Response.json({ items: items.slice(2, 3), next: "http://[", total: 4 });
    });
    if (repeats) {
      await waitFor(() => expect(reads).toHaveLength(6));
      await screen.findByText("Could not load open issues.");
      expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
      expect(shownKeys()).toEqual([]);
    } else {
      await screen.findByRole("row", { name: "DD-1 Work DD-1" });
    }
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual(
      repeats ? [null, "1", "2", null, "1", "2"] : [null, "1", "2", null, "1", "2", "3"]
    );
  }
);

test("a continuation skips an issue closed since the first page", async () => {
  const closed = { ...issue("CC-1"), closed_at: issueSummary.created_at, status: "done" } as const;
  const items = [issue("AA-1"), issue("BB-1"), closed, issue("DD-1")];
  renderPage(items, (offset) => pageOf(items, offset, 2));
  await screen.findByRole("row", { name: "DD-1 Work DD-1" });
  expect(shownKeys()).toEqual(["AA-1", "BB-1", "DD-1"]);
  expect(screen.getByText(/^3 open issues/)).toBeTruthy();
});

test("rows use the reader's last read sequence for the unread mark", async () => {
  const { client } = renderPage([{ ...issue("AA-1"), last_seq: 5 }]);
  act(() => {
    client.setQueryData(userStateQuery().queryKey, {
      "AA-1": { dismissed: null, last_read_seq: 5, pinned: false, seq: 1 },
    });
  });
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  expect(within(row).queryByLabelText("Unread")).toBeNull();
});

test("the row describes keyboard moves and a pointer can move it without dragging", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      items.reverse();
      return Response.json({});
    })
  );
  renderPage(items);
  const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  const instructions = row.getAttribute("aria-describedby");
  expect(document.getElementById(instructions ?? "")).toHaveTextContent("Shift+J");
  await userEvent.setup().click(within(row).getByRole("button", { name: "Move AA-1 down" }));
  await waitFor(() => expect(writes).toEqual([{ rank: { after: "BB-1" } }]));
  await waitFor(() => expect(shownKeys()).toEqual(["BB-1", "AA-1"]));
});

test("dragging from an issue link does not move the row", async () => {
  const items = [issue("AA-1"), issue("BB-1"), issue("CC-1")];
  const writes: unknown[] = [];
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      return Response.json({});
    })
  );
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { client } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    const link = within(row).getByRole("link", { name: "AA-1" });
    layScrollBoxOut(300);
    await act(async () => fire.mouseDown(link, { button: 0, clientX: 10, clientY: 50 }));
    await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 60 }));
    await act(async () => fire.mouseMove(document, { clientX: 10, clientY: 250 }));
    await act(async () => fire.mouseUp(document, { clientX: 10, clientY: 250 }));
    expect(client.isMutating()).toBe(0);
    expect(writes).toEqual([]);
    expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]);
  } finally {
    restoreLayout();
  }
});

test("Show more pressed during a refresh uses the next token from the refresh", async () => {
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const refresh = Promise.withResolvers<void>();
  const entered = Promise.withResolvers<void>();
  let refreshed = false;
  const { client, reads } = renderPage(items, async (offset) => {
    if (!refreshed) return pageOf(items, offset);
    if (offset > 0) return pageOf(items, offset === 700 ? 100 : offset);
    entered.resolve();
    await refresh.promise;
    return Response.json({
      items: items.slice(0, 100),
      limit: 100,
      next: "/api/v2/issues?page_token=700",
      offset: 0,
      total: items.length,
    });
  });
  const button = await screen.findByRole("button", { name: "Show more" });
  const box = screen.getByTestId("issues-across-scroll");
  Object.defineProperty(box, "scrollHeight", { value: items.length * 64 });
  Object.defineProperty(box, "scrollTo", {
    value: (options: ScrollToOptions) => {
      box.scrollTop = options.top ?? 0;
      queueMicrotask(() => box.dispatchEvent(new Event("scroll")));
    },
  });
  try {
    refreshed = true;
    act(() => void client.refetchQueries({ exact: true, queryKey: issuesAcrossListKey("alice") }));
    await act(async () => entered.promise);
    await userEvent.setup().click(button);
    await act(async () => {
      refresh.resolve();
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => frame.resolve());
      await frame.promise;
    });
    await screen.findByText(/^101 open issues/);
    await waitFor(() =>
      expect(screen.getByRole("row", { name: "AA-101 Work AA-101" })).toHaveFocus()
    );
    expect(reads.map((read) => new URLSearchParams(read).get("page_token"))).toEqual([
      null,
      null,
      "700",
    ]);
  } finally {
    await act(async () => refresh.resolve());
  }
});

test("a missing-issue refusal hides the old page while access is checked again", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const reread = Promise.withResolvers<void>();
  let lostAccess = false;
  answerRequests(
    http.patch("/api/v1/issues/AA-1", () => {
      lostAccess = true;
      return Response.json(
        { code: "ISSUE_NOT_FOUND", error: "The issue does not exist" },
        {
          status: 404,
        }
      );
    })
  );
  const { client } = renderPage(items, async (offset) => {
    if (!lostAccess) return pageOf(items, offset);
    await reread.promise;
    return pageOf(items.slice(1), offset);
  });
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  try {
    focusIssue("AA-1");
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await screen.findByText("The issue does not exist");
    expect(shownKeys()).toEqual([]);
    expect(screen.queryByText(/^2 open issues/)).toBeNull();
    expect(client.getQueryData(issuesAcrossListKey("alice"))).toBeUndefined();
    await act(async () => reread.resolve());
    await screen.findByRole("row", { name: "BB-1 Work BB-1" });
    expect(shownKeys()).toEqual(["BB-1"]);
  } finally {
    await act(async () => reread.resolve());
  }
});

test("a paging token owned by another login hides the old rows until sign-in is checked", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const identity = Promise.withResolvers<void>();
  const checking = Promise.withResolvers<void>();
  let signedInAsBob = false;
  answerRequests(
    http.get("/auth/whoami", async () => {
      checking.resolve();
      await identity.promise;
      return Response.json({ login: "bob", kind: "user", event_head: "0" });
    })
  );
  const { reads } = renderPage(items, (offset) => {
    if (offset !== 0) {
      signedInAsBob = true;
      return Response.json({ code: "PAGE_TOKEN_CALLER", error: "Wrong caller" }, { status: 400 });
    }
    return signedInAsBob ? pageOf([issue("ZZ-1")], offset) : pageOf(items, offset, 1);
  });
  try {
    await waitFor(() => {
      expect(reads).toHaveLength(2);
      expect(shownKeys()).toEqual([]);
    });
    await act(async () => checking.promise);
    expect(screen.queryByText(/^Showing 1 of 2/)).toBeNull();
    expect(reads).toHaveLength(2);
    await act(async () => identity.resolve());
    await screen.findByRole("row", { name: "ZZ-1 Work ZZ-1" });
  } finally {
    await act(async () => identity.resolve());
  }
});

test("a rank write from the previous login waits for sign-in before rereading", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  const identity = Promise.withResolvers<void>();
  let signedInAsBob = false;
  answerRequests(
    http.get("/auth/whoami", async () => {
      await identity.promise;
      return Response.json({ login: "bob", kind: "user", event_head: "0" });
    }),
    http.patch("/api/v1/issues/AA-1", () => {
      signedInAsBob = true;
      return Response.json({ code: "LOGIN_CHANGED", error: "Sign-in changed" }, { status: 409 });
    })
  );
  const { client, reads } = renderPage(items, (offset) =>
    pageOf(signedInAsBob ? [issue("ZZ-1")] : items, offset)
  );
  try {
    await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    focusIssue("AA-1");
    await userEvent.setup().keyboard("{Shift>}J{/Shift}");
    await screen.findByText("Sign-in changed");
    await waitFor(() =>
      expect(client.isFetching({ queryKey: issuesAcrossListKey("alice") })).toBe(1)
    );
    expect(reads).toHaveLength(1);
    expect(shownKeys()).toEqual([]);
    await act(async () => identity.resolve());
    await screen.findByRole("row", { name: "ZZ-1 Work ZZ-1" });
  } finally {
    await act(async () => identity.resolve());
  }
});

test("Retry checks sign-in again after the first identity read fails", async () => {
  const items = [issue("AA-1"), issue("BB-1")];
  let identityAvailable = false;
  answerRequests(
    http.get("/auth/whoami", () =>
      identityAvailable
        ? Response.json({ login: "alice", kind: "user", event_head: "0" })
        : Response.json({ error: "Try later" }, { status: 503 })
    ),
    http.patch("/api/v1/issues/AA-1", () =>
      Response.json({ code: "LOGIN_CHANGED", error: "Sign-in changed" }, { status: 409 })
    )
  );
  renderPage(items);
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
  focusIssue("AA-1");
  const user = userEvent.setup();
  await user.keyboard("{Shift>}J{/Shift}");
  await screen.findByText("Could not load open issues.");
  expect(shownKeys()).toEqual([]);
  identityAvailable = true;
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await screen.findByRole("row", { name: "AA-1 Work AA-1" });
});

test.each(["wheel", "focus"] as const)(
  "Show more leaves the scroll in place after a reader %s change",
  async (change) => {
    const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
    const next = Promise.withResolvers<void>();
    renderPage(items, async (offset) => {
      if (offset > 0) await next.promise;
      return pageOf(items, offset);
    });
    const button = await screen.findByRole("button", { name: "Show more" });
    const box = screen.getByTestId("issues-across-scroll");
    Object.defineProperty(box, "scrollHeight", { value: items.length * 64 });
    Object.defineProperty(box, "scrollTo", {
      value: (options: ScrollToOptions) => {
        box.scrollTop = options.top ?? 0;
        queueMicrotask(() => box.dispatchEvent(new Event("scroll")));
      },
    });
    try {
      await userEvent.setup().click(button);
      if (change === "wheel") {
        fire.wheel(box, { deltaY: -500 });
      } else {
        const heading = screen.getByRole("heading", { name: "Issues" });
        heading.tabIndex = -1;
        act(() => {
          heading.focus();
          button.focus();
        });
      }
      await act(async () => next.resolve());
      await screen.findByText(/^101 open issues/);
      expect(box.scrollTop).toBe(0);
      expect(screen.queryByRole("row", { name: "AA-101 Work AA-101" })).toBeNull();
    } finally {
      await act(async () => next.resolve());
    }
  }
);
