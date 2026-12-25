import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { eventRefreshTargets } from "../../api/event-refresh";
import { whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, IssueSummary } from "../../api/types";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { IssuesAcrossPage } from "./IssuesAcrossPage";

const PREVIEW_KEY = userPreferenceStorageKey("alice", "issues.across");
const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
let viewportHeight = 600;

beforeEach(() => {
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "issues-across-scroll"
        ? viewportHeight
        : clientHeight?.get?.call(this);
    },
  });
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.hasAttribute("data-issue-row") ? 48 : offsetHeight?.get?.call(this);
    },
  });
});

afterEach(() => {
  cleanup();
  viewportHeight = 600;
  window.localStorage.removeItem(PREVIEW_KEY);
  if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
  if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
  else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
});

function issue(key: string) {
  return {
    key,
    advances: [],
    advances_revision: 0,
    title: `Work ${key}`,
    status: "todo",
    priority: null,
    resolved_priority: null,
    priority_from: null,
    rank: key,
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    assignee: null,
    claim: null,
    components: {
      mode: "inherit" as const,
      ids: [],
      unknown: [],
      reason: null,
      inherited_from: null,
    },
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    last_seq: 2,
    open_asks: 0,
    progress: { tasks: null, children: null },
    primary_artifact_id: "spec",
    created_by: { kind: "user" as const, id: "alice" },
    created_at: "2026-09-10T00:00:00Z",
    updated_at: "2026-09-10T00:00:00Z",
    closed_at: null,
  } satisfies IssueSummary;
}

function renderPage(
  items: IssueSummary[] = [issue("BB-1"), issue("AA-2")],
  rankReply: (keys: string[]) => Response | Promise<Response> = (keys) =>
    Response.json({
      order: keys.map((key) => ({
        done_boundary: [],
        inherits: false,
        issue: key,
        rank_chain: [],
        rank_inputs: [],
      })),
      read_at: items[0]?.updated_at,
      stack_lending: [],
    }),
  holdReread?: Promise<void>
) {
  const reads: string[] = [];
  const rankReads: string[][] = [];
  answerRequests(
    http.get("/api/v2/issues", async ({ request }) => {
      const query = new URL(request.url);
      reads.push(query.search);
      if (reads.length > 1) await holdReread;
      const offset = Number(query.searchParams.get("offset"));
      return Response.json({
        items: items.slice(offset, offset + 100),
        limit: 100,
        offset,
        total: items.length,
      });
    }),
    http.post("/api/v2/delivery-rank", async ({ request }) => {
      const { issues } = (await request.json()) as { issues: string[] };
      rankReads.push(issues);
      return rankReply(issues);
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter initialEntries={["/issues"]}>
      <QueryClientProvider client={client}>
        <IssuesAcrossPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, reads, rankReads };
}

type IssueWrite = Extract<
  DispatchEvent,
  { type: "issue.updated" | "issue.closed" | "issue.created" }
>;

function issueWrite(type: IssueWrite["type"], payload: IssueWrite["payload"]): IssueWrite {
  return {
    actor: { kind: "user", id: "alice" },
    created_at: payload.updated_at,
    id: payload.last_seq,
    issue_key: payload.key,
    notify: false,
    payload,
    project: payload.project,
    seq: payload.last_seq,
    type,
  };
}

test("with the Issues across projects preview off, /issues is not found and reads no issues", async () => {
  const { reads, rankReads } = renderPage();
  expect(await screen.findByRole("heading", { name: "Page not found" })).toBeTruthy();
  expect(reads).toEqual([]);
  expect(rankReads).toEqual([]);
});

test("with the preview on, /issues reads the first page of open issues in board order", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const { rankReads, reads } = renderPage();
  expect(await screen.findByRole("table", { name: "Issues across projects" })).toBeTruthy();
  expect(screen.getByText("2 open issues in board order.")).toBeTruthy();
  expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
  expect(screen.queryByRole("heading", { name: "Page not found" })).toBeNull();
  const rows = screen.getAllByRole("row", { name: /Work / });
  expect(rows.map((row) => row.getAttribute("data-issue-row"))).toEqual(["BB-1", "AA-2"]);
  for (const row of rows) {
    expect(await within(row).findByText("Own delivery rank")).toBeVisible();
  }
  expect(rankReads).toEqual([["AA-2", "BB-1"]]);
});

test("a delivery rank answer keeps keyboard focus on the existing title link", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const items = [issue("BB-1"), issue("AA-2")];
  const rankAnswer = Promise.withResolvers<Response>();
  const { rankReads } = renderPage(items, () => rankAnswer.promise);
  const titleName = "BB-1 Work BB-1";
  let title: HTMLElement;
  try {
    title = await screen.findByRole("link", { name: titleName });
    await waitFor(() => expect(rankReads).toEqual([["AA-2", "BB-1"]]));
    expect(screen.queryByText("Own delivery rank")).toBeNull();
    act(() => title.focus());
    expect(title).toHaveFocus();
  } finally {
    await act(async () => {
      rankAnswer.resolve(
        Response.json({
          order: items.map(({ key }) => ({
            done_boundary: [],
            inherits: false,
            issue: key,
            rank_chain: [],
            rank_inputs: [],
          })),
          read_at: items[0]?.updated_at,
          stack_lending: [],
        })
      );
    });
  }
  const row = within(screen.getByRole("row", { name: titleName }));
  expect(await row.findByText("Own delivery rank")).toBeVisible();
  expect(title).toHaveFocus();
  expect(row.getByRole("link", { name: titleName })).toBe(title);
});

test.each(["HTTP refusal", "unread answer"] as const)(
  "the Issues list still draws its rows after a rank %s",
  async (failure) => {
    window.localStorage.setItem(PREVIEW_KEY, "on");
    const items = [issue("BB-1"), issue("AA-2")];
    const { client, rankReads } = renderPage(items, () =>
      failure === "HTTP refusal"
        ? Response.json({ code: "FORBIDDEN", error: "Forbidden" }, { status: 403 })
        : Response.json({
            read_at: items[0]?.updated_at,
            unread: { code: "RANK_INPUT_MISSING", reason: "An issue key is missing" },
          })
    );
    await waitFor(() => {
      expect(rankReads).toEqual([["AA-2", "BB-1"]]);
      expect(client.isFetching()).toBe(0);
    });
    const rows = screen.getAllByRole("row", { name: /Work / });
    expect(rows.map((row) => row.getAttribute("data-issue-row"))).toEqual(["BB-1", "AA-2"]);
    expect(screen.queryByText(/Own delivery rank|Ranked by|Stack rank from/)).toBeNull();
  }
);

test("loading a second offset page sends a separate rank request for its sorted keys", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const first = Array.from({ length: 100 }, (_, index) => issue(`AA-${index + 1}`));
  const { rankReads, reads } = renderPage([...first, issue("CC-1"), issue("BB-1")]);
  await waitFor(() => expect(rankReads).toEqual([first.map(({ key }) => key).sort()]));
  await userEvent.setup().click(screen.getByRole("button", { name: "Show more" }));
  await waitFor(() =>
    expect(rankReads).toEqual([first.map(({ key }) => key).sort(), ["BB-1", "CC-1"]])
  );
  expect(reads).toEqual([
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=100&open=true&sort=rank",
  ]);
  expect(await screen.findByText("102 open issues in board order.")).toBeVisible();
});

test("a blocker change refreshes rank and keeps focus on the unchanged title link", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const lender = { ...issue("AA-2"), blocked_by: ["BB-1"], needs: ["BB-1"] };
  const items = [lender, issue("BB-1")];
  let lends = true;
  const rankAnswer = Promise.withResolvers<void>();
  const { client, reads, rankReads } = renderPage(items, async (keys) => {
    if (!lends) await rankAnswer.promise;
    return Response.json({
      order: keys.map((key) => {
        const inherits = lends && key === "BB-1";
        return {
          done_boundary: [],
          inherits,
          issue: key,
          rank_chain: inherits ? [{ issue: "AA-2", blocked_by: "BB-1" }] : [],
          rank_inputs: inherits ? ["AA-2"] : [],
          ...(inherits ? { rank_source: "AA-2" } : {}),
        };
      }),
      read_at: lender.updated_at,
      stack_lending: [],
    });
  });
  const blocker = within(await screen.findByRole("row", { name: "BB-1 Work BB-1" }));
  expect(await blocker.findByText(/^Ranked by/)).toBeVisible();
  expect(rankReads).toEqual([["AA-2", "BB-1"]]);
  const title = blocker.getByRole("link", { name: "BB-1 Work BB-1" });
  act(() => title.focus());
  expect(title).toHaveFocus();
  lends = false;
  const changed = { ...lender, blocked_by: [], needs: [], title: "Renamed lender", last_seq: 3 };
  items[0] = changed;
  const incoming = issueWrite("issue.updated", {
    ...changed,
    ancestors: [],
    changed: ["title", "blocked_by"],
    external_links: [],
    number: 2,
    project: "AA",
  });
  try {
    await act(async () => {
      refreshQueries(client, eventRefreshTargets(incoming, "alice"));
    });
    await waitFor(() => {
      expect(reads).toHaveLength(2);
      expect(rankReads).toEqual([
        ["AA-2", "BB-1"],
        ["AA-2", "BB-1"],
      ]);
    });
  } finally {
    await act(async () => rankAnswer.resolve());
  }
  expect(await screen.findByRole("row", { name: "AA-2 Renamed lender" })).toBeVisible();
  expect(await blocker.findByText("Own delivery rank")).toBeVisible();
  expect(blocker.queryByText(/^Ranked by/)).toBeNull();
  expect(title).toHaveFocus();
  expect(blocker.getByRole("link", { name: "BB-1 Work BB-1" })).toBe(title);
});

test.each(["new", "cached"] as const)(
  "closing a visible issue rereads the List once and asks for rank only for its %s settled keys",
  async (settled) => {
    window.localStorage.setItem(PREVIEW_KEY, "on");
    const closing = issue("BB-1");
    const items = [closing, issue("AA-2")];
    const listAnswer = Promise.withResolvers<void>();
    const { client, reads, rankReads } = renderPage(items, undefined, listAnswer.promise);
    expect(await screen.findAllByText("Own delivery rank")).toHaveLength(2);
    if (settled === "cached") {
      client.setQueryData(["issues-across-rank", ["AA-2"]], {
        order: [
          { done_boundary: [], inherits: false, issue: "AA-2", rank_chain: [], rank_inputs: [] },
        ],
        read_at: closing.updated_at,
        stack_lending: [],
      });
    }
    items.shift();
    try {
      await act(async () => {
        refreshQueries(
          client,
          eventRefreshTargets(
            issueWrite("issue.closed", {
              ...closing,
              ancestors: [],
              changed: ["status", "closed_at"],
              closed_at: closing.updated_at,
              external_links: [],
              last_seq: 3,
              number: 1,
              project: "BB",
              status: "done",
            }),
            "alice"
          )
        );
      });
      await waitFor(() => expect(reads).toHaveLength(2));
    } finally {
      await act(async () => listAnswer.resolve());
    }
    expect(await screen.findByText("1 open issue in board order.")).toBeVisible();
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(rankReads).toEqual([["AA-2", "BB-1"], ["AA-2"]]);
    expect(reads).toEqual(Array(2).fill("?limit=100&offset=0&open=true&sort=rank"));
  }
);

function createIssueLive(client: QueryClient, items: IssueSummary[], key: string): Promise<void> {
  const created = issue(key);
  items.push(created);
  return act(async () => {
    refreshQueries(
      client,
      eventRefreshTargets(
        issueWrite("issue.created", {
          ...created,
          ancestors: [],
          changed: ["title"],
          external_links: [],
          last_seq: 3,
          number: items.length,
          project: "AA",
        }),
        "alice"
      )
    );
  });
}

function scrollTo(scroller: HTMLElement, top: number, wheel: boolean): Promise<void> {
  return act(async () => {
    if (wheel) scroller.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: top }));
    scroller.scrollTop = top;
    scroller.dispatchEvent(new Event("scroll"));
    await Bun.sleep(300);
  });
}

test("a create event with the last row drawn leaves the next page for Show more", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  viewportHeight = 4740;
  const items = Array.from({ length: 100 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(items);
  expect(await screen.findByRole("row", { name: "AA-100 Work AA-100" })).toBeVisible();
  await createIssueLive(client, items, "AA-101");
  await waitFor(() => {
    expect(reads.length).toBeGreaterThanOrEqual(2);
    expect(client.isFetching()).toBe(0);
  });
  expect(reads).toEqual(Array(2).fill("?limit=100&offset=0&open=true&sort=rank"));
  expect(screen.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await userEvent.setup().click(screen.getByRole("button", { name: "Show more" }));
  expect(await screen.findByRole("row", { name: "AA-101 Work AA-101" })).toBeVisible();
  expect(reads.at(-1)).toBe("?limit=100&offset=100&open=true&sort=rank");
});

test.each([true, false])(
  "scrolling to the end reads the next page (wheel input: %p)",
  async (wheel) => {
    window.localStorage.setItem(PREVIEW_KEY, "on");
    const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
    const { client, reads } = renderPage(items);
    expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
    await scrollTo(screen.getByTestId("issues-across-scroll"), 48 * 100, wheel);
    await waitFor(() => expect(reads.at(-1)).toBe("?limit=100&offset=100&open=true&sort=rank"));
    await waitFor(() => expect(client.isFetching()).toBe(0));
  }
);

async function withRowSizes(
  run: (resize: (row: HTMLElement, height: number) => void) => Promise<void>
): Promise<void> {
  const observers: ((entries: ResizeObserverEntry[]) => void)[] = [];
  const original = window.ResizeObserver;
  window.ResizeObserver = class {
    constructor(callback: (entries: ResizeObserverEntry[]) => void) {
      observers.push(callback);
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  const heights = new Map<string, number>();
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      const key = this.getAttribute("data-issue-row");
      if (key === null) return offsetHeight?.get?.call(this);
      return heights.get(key) ?? 48;
    },
  });
  try {
    await run((row, height) => {
      const key = row.getAttribute("data-issue-row");
      if (key === null) throw new Error("not an issue row");
      heights.set(key, height);
      act(() => {
        for (const observe of observers) {
          observe([{ target: row } as unknown as ResizeObserverEntry]);
        }
      });
    });
  } finally {
    window.ResizeObserver = original;
  }
}

function lastDrawnIndex(): number {
  return Math.max(
    ...screen
      .getAllByRole("row", { name: /^AA-\d+ Work / })
      .map((row) => Number(row.getAttribute("data-index")))
  );
}

test("a row that grows above the view moves the scroll without reading the next page", () =>
  withRowSizes(async (resize) => {
    window.localStorage.setItem(PREVIEW_KEY, "on");
    const items = Array.from({ length: 100 }, (_, index) => issue(`AA-${index + 1}`));
    const { client, reads } = renderPage(items);
    expect(await screen.findByText("100 open issues in board order.")).toBeVisible();
    const scroller = screen.getByTestId("issues-across-scroll");
    await scrollTo(scroller, 48 * 76, true);
    expect(await screen.findByRole("row", { name: "AA-85 Work AA-85" })).toBeVisible();
    await createIssueLive(client, items, "AA-101");
    await waitFor(() => {
      expect(screen.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
      expect(client.isFetching()).toBe(0);
    });
    const [row] = screen.getAllByRole("row", { name: /^AA-\d+ Work / });
    if (row === undefined) throw new Error("no drawn row");
    await act(async () => {
      await Bun.sleep(300);
    });
    const before = scroller.scrollTop;
    resize(row, 80);
    expect(scroller.scrollTop).toBeGreaterThan(before);
    await act(async () => {
      scroller.dispatchEvent(new Event("scroll"));
      await Bun.sleep(300);
    });
    expect(reads).toEqual(Array(2).fill("?limit=100&offset=0&open=true&sort=rank"));
  }));

test("a live edit that shortens a drawn row draws one more row without reading the next page", () =>
  withRowSizes(async (resize) => {
    window.localStorage.setItem(PREVIEW_KEY, "on");
    viewportHeight = 3240;
    const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
    const { client, reads } = renderPage(items);
    expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
    await waitFor(() => expect(client.isFetching()).toBe(0));
    await act(async () => {
      await Bun.sleep(300);
    });
    const scroller = screen.getByTestId("issues-across-scroll");
    expect(lastDrawnIndex()).toBe(79);
    resize(screen.getByRole("row", { name: "AA-10 Work AA-10" }), 16);
    await act(async () => {
      await Bun.sleep(300);
    });
    expect(lastDrawnIndex()).toBeGreaterThanOrEqual(80);
    expect(scroller.scrollTop).toBe(0);
    expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
  }));
